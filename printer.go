package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// PrusaLink reads the printer state from the PrusaLink v1 API.
type PrusaLink struct {
	base   string
	key    string
	client *http.Client
}

func NewPrusaLink(base, key string) *PrusaLink {
	return &PrusaLink{base: strings.TrimRight(base, "/"), key: key, client: &http.Client{Timeout: 8 * time.Second}}
}

// StateOffline is reported when the printer does not answer at all (powered off, unplugged,
// no network): timeouts, refused connections and unreachable hosts. It counts as idle, so auto
// mode stops the camera after the grace period. HTTP errors (wrong key, server error) are real
// errors instead and leave the camera alone.
const StateOffline = "OFFLINE"

// PrinterStatus is the part of the PrusaLink status the service uses.
type PrinterStatus struct {
	State     string // upper case, e.g. IDLE, PRINTING or OFFLINE
	Telemetry Telemetry
	Job       *JobProgress // nil without a job
}

// Telemetry holds the printer's live values. All are optional: nil means not reported.
type Telemetry struct {
	TempNozzle   *float64 `json:"temp_nozzle,omitempty"`
	TargetNozzle *float64 `json:"target_nozzle,omitempty"`
	TempBed      *float64 `json:"temp_bed,omitempty"`
	TargetBed    *float64 `json:"target_bed,omitempty"`
	Z            *float64 `json:"axis_z,omitempty"`     // mm
	Speed        *float64 `json:"speed,omitempty"`      // percent
	Flow         *float64 `json:"flow,omitempty"`       // percent
	FanHotend    *float64 `json:"fan_hotend,omitempty"` // rpm
	FanPrint     *float64 `json:"fan_print,omitempty"`  // rpm
}

// JobProgress is how far the current print is.
type JobProgress struct {
	ID            int      `json:"id"`
	Progress      *float64 `json:"progress,omitempty"`       // percent
	TimeRemaining *int     `json:"time_remaining,omitempty"` // seconds
	TimePrinting  *int     `json:"time_printing,omitempty"`  // seconds
}

// State returns the printer state in upper case, e.g. IDLE, PRINTING or OFFLINE.
func (p *PrusaLink) State(ctx context.Context) (string, error) {
	st, err := p.Status(ctx)
	return st.State, err
}

// Status reads GET /api/v1/status.
func (p *PrusaLink) Status(ctx context.Context) (PrinterStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/api/v1/status", nil)
	if err != nil {
		return PrinterStatus{}, err
	}
	req.Header.Set("X-Api-Key", p.key)
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return PrinterStatus{}, err // we are shutting down, not the printer
		}
		return PrinterStatus{State: StateOffline}, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return PrinterStatus{}, fmt.Errorf("prusalink status: %s", resp.Status)
	}
	var out struct {
		Printer struct {
			State string `json:"state"`
			Telemetry
		} `json:"printer"`
		Job *JobProgress `json:"job"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return PrinterStatus{}, err
	}
	if out.Printer.State == "" {
		return PrinterStatus{}, fmt.Errorf("prusalink status has no printer.state")
	}
	return PrinterStatus{State: strings.ToUpper(out.Printer.State), Telemetry: out.Printer.Telemetry, Job: out.Job}, nil
}

// JobName returns the file name of the current print job, or "" if it cannot be read
// (best effort: it only labels recordings).
func (p *PrusaLink) JobName(ctx context.Context) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/api/v1/job", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-Api-Key", p.key)
	resp, err := p.client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var out struct {
		File struct {
			DisplayName string `json:"display_name"`
			Name        string `json:"name"`
		} `json:"file"`
	}
	if json.NewDecoder(resp.Body).Decode(&out) != nil {
		return ""
	}
	if out.File.DisplayName != "" {
		return out.File.DisplayName
	}
	return out.File.Name
}
