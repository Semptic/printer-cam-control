package main

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"
)

// Service ties the printer, the camera containers and the auto mode together.
type Service struct {
	cam          *Camera
	printer      *PrusaLink // nil: no PrusaLink configured, auto mode unavailable
	uploader     *Uploader  // nil: no Prusa Connect upload
	statePath    string
	grace        time.Duration
	activeStates map[string]bool
	now          func() time.Time

	mu         sync.Mutex
	auto       Auto
	obs        Observation
	printerSt  string
	printerErr string
	camErr     string
}

type ServiceConfig struct {
	Camera       *Camera
	Printer      *PrusaLink
	Uploader     *Uploader
	StatePath    string
	Grace        time.Duration
	ActiveStates []string
}

func NewService(c ServiceConfig) (*Service, error) {
	s := &Service{cam: c.Camera, printer: c.Printer, uploader: c.Uploader, statePath: c.StatePath,
		grace: c.Grace, activeStates: map[string]bool{}, now: time.Now}
	for _, st := range c.ActiveStates {
		s.activeStates[st] = true
	}
	p, ok, err := loadState(c.StatePath)
	if err != nil {
		return nil, err
	}
	if ok {
		s.auto = Auto{Enabled: p.Auto, Override: p.Override}
	} else {
		s.auto = Auto{Enabled: true}
	}
	if s.printer == nil {
		s.auto.Enabled = false
	}
	return s, nil
}

func (s *Service) save() {
	if err := saveState(s.statePath, persisted{Auto: s.auto.Enabled, Override: s.auto.Override}); err != nil {
		log.Printf("save state: %v", err)
	}
}

// Tick reads the printer and camera once and applies the auto decision.
func (s *Service) Tick(ctx context.Context) {
	running, camErr := s.cam.Running(ctx)
	var state string
	var perr error
	if s.printer != nil {
		state, perr = s.printer.State(ctx)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.camErr = ""
	if camErr != nil {
		s.camErr = camErr.Error()
	}
	s.printerSt, s.printerErr = state, ""
	if perr != nil {
		s.printerErr = perr.Error()
	}
	s.obs = Observation{Known: s.printer != nil && perr == nil && camErr == nil,
		Active: s.activeStates[state], Offline: state == StateOffline, Running: running, Now: s.now()}
	before := s.auto.Override
	action := s.auto.Decide(s.obs, s.grace)
	if s.auto.Override != before {
		s.save()
	}
	if action == "" {
		return
	}
	log.Printf("auto: %s camera (printer %s)", action, state)
	if err := s.cam.Set(ctx, action == "start"); err != nil {
		s.camErr = err.Error()
		return
	}
	s.obs.Running = action == "start"
}

// SetCamera is a manual start/stop; it overrides auto until the printer changes between active and idle.
func (s *Service) SetCamera(ctx context.Context, on bool) error {
	if err := s.cam.Set(ctx, on); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auto.Override = map[bool]string{true: "start", false: "stop"}[on]
	s.obs.Running = on
	s.save()
	return nil
}

func (s *Service) SetAuto(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if enabled && s.printer == nil {
		return errors.New("PrusaLink is not configured")
	}
	s.auto.Enabled = enabled
	s.auto.Override = ""
	s.save()
	return nil
}

// CameraRunning is the last known state, used by the uploader.
func (s *Service) CameraRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.obs.Running
}

type Status struct {
	Camera        string `json:"camera"` // running, stopped or error
	CameraError   string `json:"cameraError,omitempty"`
	Auto          bool   `json:"auto"`
	AutoAvailable bool   `json:"autoAvailable"`
	Override      string `json:"override,omitempty"`
	Printer       struct {
		Configured bool   `json:"configured"`
		State      string `json:"state,omitempty"`
		Error      string `json:"error,omitempty"`
	} `json:"printer"`
	StopsInSeconds *int `json:"stopsInSeconds,omitempty"`
	Upload         struct {
		Enabled bool       `json:"enabled"`
		LastOK  *time.Time `json:"lastOk,omitempty"`
		Error   string     `json:"error,omitempty"`
	} `json:"upload"`
}

func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	var st Status
	switch {
	case s.camErr != "":
		st.Camera, st.CameraError = "error", s.camErr
	case s.obs.Running:
		st.Camera = "running"
	default:
		st.Camera = "stopped"
	}
	st.Auto, st.AutoAvailable, st.Override = s.auto.Enabled, s.printer != nil, s.auto.Override
	st.Printer.Configured, st.Printer.State, st.Printer.Error = s.printer != nil, s.printerSt, s.printerErr
	if left, ok := s.auto.StopsIn(s.obs, s.grace); ok {
		n := int(left.Seconds())
		st.StopsInSeconds = &n
	}
	if s.uploader != nil {
		st.Upload.Enabled = true
		if l := s.uploader.Last(); !l.At.IsZero() {
			if l.OK {
				t := l.At
				st.Upload.LastOK = &t
			} else {
				st.Upload.Error = l.Error
			}
		}
	}
	return st
}

// Run polls until ctx ends.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	s.Tick(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Tick(ctx)
		}
	}
}
