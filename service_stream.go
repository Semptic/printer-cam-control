package main

import (
	"errors"
	"log"
	"time"
)

// YouTubeStatus is the live stream part of the status.
type YouTubeStatus struct {
	Available     bool       `json:"available"`
	Active        bool       `json:"active"`
	State         string     `json:"state,omitempty"` // connecting, live or retrying
	Since         *time.Time `json:"since,omitempty"`
	Error         string     `json:"error,omitempty"`
	Auto          bool       `json:"auto"`
	AutoAvailable bool       `json:"autoAvailable"`
}

// tickStreaming ends a stream whose camera stopped and applies the auto-stream decision; the caller holds s.mu.
func (s *Service) tickStreaming(printerState string) {
	if s.stream == nil {
		return
	}
	cur, streaming := s.stream.Active()
	if streaming && s.camErr == "" && !s.obs.Running {
		log.Printf("youtube: camera stopped, ending the stream")
		s.stopStreaming()
		return
	}
	ro := RecObs{Known: s.obs.Known, Active: s.obs.Active, Offline: s.obs.Offline, CameraRunning: s.obs.Running,
		Recording: streaming, RecAuto: cur.Trigger == "auto", Now: s.obs.Now}
	switch s.autoStream.Decide(ro, s.streamTail) {
	case "start":
		log.Printf("auto: start streaming (printer %s)", printerState)
		if err := s.stream.Start("auto"); err != nil {
			log.Printf("auto stream: %v", err)
		}
	case "stop":
		log.Printf("auto: stop streaming (printer %s)", printerState)
		s.stopStreaming()
	}
}

// stopStreaming ends the stream if there is one; the caller holds s.mu.
func (s *Service) stopStreaming() {
	if s.stream == nil {
		return
	}
	if _, err := s.stream.Stop(); err != nil && !errors.Is(err, ErrNotStreaming) {
		log.Printf("youtube: stop: %v", err)
	}
}

// SetStreaming starts or ends the live stream by hand. Ending it during a print keeps auto mode
// from going live again until the printer changes state: a public stream must not come back by itself.
func (s *Service) SetStreaming(on bool) error {
	if s.stream == nil {
		return errors.New("YouTube streaming is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !on {
		if _, err := s.stream.Stop(); err != nil {
			return err
		}
		if s.obs.Active {
			s.autoStream.Suppressed = true
		}
		return nil
	}
	if !s.obs.Running {
		return errors.New("the camera is stopped")
	}
	return s.stream.Start("manual")
}

func (s *Service) SetAutoStream(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if enabled && (s.printer == nil || s.stream == nil) {
		return errors.New("auto streaming needs PrusaLink and a YouTube stream key")
	}
	s.autoStream.Enabled = enabled
	s.autoStream.Suppressed = false
	s.save()
	return nil
}

// youtubeStatus builds the status block; the caller holds s.mu.
func (s *Service) youtubeStatus() YouTubeStatus {
	if s.stream == nil {
		return YouTubeStatus{}
	}
	st := YouTubeStatus{Available: true, Auto: s.autoStream.Enabled, AutoAvailable: s.printer != nil}
	if info, ok := s.stream.Active(); ok {
		st.Active, st.State, st.Error, st.Since = true, info.State, info.Error, &info.Since
	}
	return st
}
