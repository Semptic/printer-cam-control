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
	rec          *Recorder  // nil: recording is not available (no ffmpeg)
	recTail      time.Duration
	stream       *Streamer // nil: no YouTube stream key or no ffmpeg
	streamTail   time.Duration
	statePath    string
	grace        time.Duration
	offlineAfter time.Duration // how long OFFLINE must last before it is acted on
	activeStates map[string]bool
	now          func() time.Time

	details detailCache

	mu         sync.Mutex
	auto       Auto
	autoRec    AutoRecord
	autoStream AutoRecord // the same rules as auto-record, applied to the live stream
	connectUp  bool       // send snapshots to Prusa Connect
	jobName    string
	jobID      int       // PrusaLink's ID of the current job, 0 without one
	offline    time.Time // since when the printer has not answered; zero while it does
	obs        Observation
	printerSt  string
	printerErr string
	camErr     string
}

type ServiceConfig struct {
	Camera       *Camera
	Printer      *PrusaLink
	Uploader     *Uploader
	Recorder     *Recorder
	RecordTail   time.Duration
	Streamer     *Streamer
	StreamTail   time.Duration
	StatePath    string
	Grace        time.Duration
	OfflineAfter time.Duration
	ActiveStates []string
}

func NewService(c ServiceConfig) (*Service, error) {
	s := &Service{cam: c.Camera, printer: c.Printer, uploader: c.Uploader, rec: c.Recorder, recTail: c.RecordTail,
		stream: c.Streamer, streamTail: c.StreamTail, statePath: c.StatePath,
		grace: c.Grace, offlineAfter: c.OfflineAfter, activeStates: map[string]bool{}, now: time.Now}
	if s.rec != nil && s.printer != nil {
		s.rec.status = s.printer.Status
	}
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
	s.autoRec.Enabled = p.AutoRecord == nil || *p.AutoRecord
	s.autoStream.Enabled = p.AutoStream != nil && *p.AutoStream // off unless chosen: a stream is public
	s.connectUp = s.uploader != nil && (p.ConnectUpload == nil || *p.ConnectUpload)
	if s.printer == nil {
		s.auto.Enabled = false
	}
	if s.printer == nil || s.stream == nil {
		s.autoStream.Enabled = false
	}
	if s.printer == nil || s.rec == nil {
		s.autoRec.Enabled = false
	}
	return s, nil
}

func (s *Service) save() {
	ar, as := s.autoRec.Enabled, s.autoStream.Enabled
	p := persisted{Auto: s.auto.Enabled, Override: s.auto.Override, AutoRecord: &ar, AutoStream: &as}
	if s.uploader != nil { // without one, keep the choice undecided so adding a token later starts uploading
		up := s.connectUp
		p.ConnectUpload = &up
	}
	if err := saveState(s.statePath, p); err != nil {
		log.Printf("save state: %v", err)
	}
}

// Tick reads the printer and camera once and applies the auto decision.
func (s *Service) Tick(ctx context.Context) {
	running, camErr := s.cam.Running(ctx)
	var st PrinterStatus
	var perr error
	if s.printer != nil {
		st, perr = s.printer.Status(ctx)
	}
	state := st.State

	job, fetched := "", false
	if s.rec != nil && s.printer != nil && perr == nil && s.activeStates[state] {
		if _, recording := s.rec.Active(); !recording {
			job, fetched = s.printer.JobName(ctx), true // for an auto recording that may start below
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if fetched {
		s.jobName = job
	}
	s.jobID = 0
	if st.Job != nil {
		s.jobID = st.Job.ID
	}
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
	// One failed request already reads as OFFLINE: until it lasts, change nothing.
	switch {
	case !s.obs.Offline:
		s.offline = time.Time{}
	case s.offline.IsZero():
		s.offline = s.obs.Now
	}
	if s.obs.Offline && s.obs.Now.Sub(s.offline) < s.offlineAfter {
		s.obs.Known = false
	}
	before := s.auto.Override
	action := s.auto.Decide(s.obs, s.grace)
	if s.auto.Override != before {
		s.save()
	}
	if action != "" {
		log.Printf("auto: %s camera (printer %s)", action, state)
		if err := s.cam.Set(ctx, action == "start"); err != nil {
			s.camErr = err.Error()
		} else {
			s.obs.Running = action == "start"
		}
	}
	s.tickRecording(state)
	s.tickStreaming(state)
}

// tickRecording applies the auto-record decision; the caller holds s.mu.
func (s *Service) tickRecording(printerState string) {
	if s.rec == nil {
		return
	}
	cur, recording := s.rec.Active()
	ro := RecObs{Known: s.obs.Known, Active: s.obs.Active, Offline: s.obs.Offline, CameraRunning: s.obs.Running,
		Recording: recording, RecAuto: cur.Trigger == "auto", Now: s.obs.Now}
	switch s.autoRec.Decide(ro, s.recTail) {
	case "start":
		log.Printf("auto: start recording (printer %s)", printerState)
		if _, err := s.rec.StartJob(s.jobName, s.jobID); err != nil {
			log.Printf("auto record: %v", err)
		}
	case "stop":
		log.Printf("auto: stop recording (printer %s)", printerState)
		if _, err := s.rec.Stop(); err != nil {
			log.Printf("auto record: %v", err)
		}
	}
}

// SetRecording starts or stops a recording by hand. Stopping an auto recording during a print keeps
// auto mode from restarting it until the printer changes state.
func (s *Service) SetRecording(on bool) error {
	if s.rec == nil {
		return errors.New("recording is not available")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !on {
		cur, recording := s.rec.Active()
		if _, err := s.rec.Stop(); err != nil {
			return err
		}
		if recording && cur.Trigger == "auto" && s.obs.Active {
			s.autoRec.Suppressed = true
		}
		return nil
	}
	if !s.obs.Running {
		return errors.New("the camera is stopped")
	}
	_, err := s.rec.Start(s.jobName, "manual")
	return err
}

func (s *Service) SetAutoRecord(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if enabled && (s.printer == nil || s.rec == nil) {
		return errors.New("auto recording needs PrusaLink and recording support")
	}
	s.autoRec.Enabled = enabled
	s.autoRec.Suppressed = false
	s.save()
	return nil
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
	if !on {
		s.stopStreaming()
	}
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

// SetConnectUpload switches the Prusa Connect snapshot upload on or off.
func (s *Service) SetConnectUpload(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.uploader == nil {
		return errors.New("Prusa Connect is not configured")
	}
	s.connectUp = enabled
	s.save()
	return nil
}

// ShouldUpload reports whether the uploader should send a snapshot now.
func (s *Service) ShouldUpload() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.obs.Running && s.connectUp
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
		// Details are the live values for the page; nil when the printer cannot be read.
		Details *PrinterDetails `json:"details,omitempty"`
	} `json:"printer"`
	StopsInSeconds *int `json:"stopsInSeconds,omitempty"`
	Recording      struct {
		Available     bool       `json:"available"`
		Active        bool       `json:"active"`
		Name          string     `json:"name,omitempty"`
		Started       *time.Time `json:"started,omitempty"`
		Frames        int        `json:"frames,omitempty"`
		Auto          bool       `json:"auto"`
		AutoAvailable bool       `json:"autoAvailable"`
	} `json:"recording"`
	YouTube YouTubeStatus `json:"youtube"`
	Upload  struct {
		Enabled bool       `json:"enabled"` // configured
		On      bool       `json:"on"`      // switched on by the user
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
	st.Printer.Details = s.details.get()
	if left, ok := s.auto.StopsIn(s.obs, s.grace); ok {
		n := int(left.Seconds())
		st.StopsInSeconds = &n
	}
	if s.rec != nil {
		st.Recording.Available = true
		st.Recording.Auto = s.autoRec.Enabled
		st.Recording.AutoAvailable = s.printer != nil
		if m, ok := s.rec.Active(); ok {
			st.Recording.Active, st.Recording.Name, st.Recording.Frames = true, m.Name, m.Frames
			t := m.Started
			st.Recording.Started = &t
		}
	}
	st.YouTube = s.youtubeStatus()
	if s.uploader != nil {
		st.Upload.Enabled, st.Upload.On = true, s.connectUp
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
