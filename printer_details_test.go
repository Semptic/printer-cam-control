package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestPrinterDetails(t *testing.T) {
	statusReads, jobReads, offline := 0, 0, false
	printer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		if r.URL.Path == "/api/v1/job" {
			jobReads++
			_, _ = io.WriteString(w, `{"file":{"display_name":"Benchy.bgcode"}}`)
			return
		}
		statusReads++
		_, _ = io.WriteString(w, `{"printer":{"state":"PRINTING","temp_nozzle":229.8,"target_nozzle":230,"axis_z":4.2},`+
			`"job":{"id":7,"progress":42,"time_remaining":600}}`)
	}))
	defer printer.Close()
	s, err := NewService(ServiceConfig{Printer: NewPrusaLink(printer.URL, "k"),
		StatePath: filepath.Join(t.TempDir(), "state.json")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.now = func() time.Time { return now }

	s.RefreshDetails(context.Background())
	s.RefreshDetails(context.Background())
	d := s.Status().Printer.Details
	if d == nil || d.JobName != "Benchy.bgcode" || *d.TempNozzle != 229.8 || *d.Z != 4.2 || *d.Job.Progress != 42 || d.TempBed != nil {
		t.Fatalf("details: %+v", d)
	}
	if statusReads != 1 {
		t.Fatalf("status reads = %d, want 1 (cached)", statusReads)
	}
	now = now.Add(detailsMaxAge)
	s.RefreshDetails(context.Background())
	if statusReads != 2 || jobReads != 1 {
		t.Fatalf("reads = %d status, %d job; want 2 and 1", statusReads, jobReads)
	}
	offline, now = true, now.Add(detailsMaxAge)
	s.RefreshDetails(context.Background())
	if d := s.Status().Printer.Details; d != nil {
		t.Fatalf("stale details kept: %+v", d)
	}
}
