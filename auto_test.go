package main

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func obs(active, running bool, at time.Duration) Observation {
	return Observation{Known: true, Active: active, Running: running, Now: t0.Add(at)}
}

func TestAutoStartsWhenPrinting(t *testing.T) {
	a := &Auto{Enabled: true}
	if got := a.Decide(obs(true, false, 0), 10*time.Minute); got != "start" {
		t.Fatalf("got %q, want start", got)
	}
	if got := a.Decide(obs(true, true, time.Minute), 10*time.Minute); got != "" {
		t.Fatalf("got %q, want nothing while already running", got)
	}
}

func TestAutoStopsOnlyAfterGrace(t *testing.T) {
	a := &Auto{Enabled: true}
	g := 10 * time.Minute
	a.Decide(obs(true, true, 0), g)                                   // printing
	if got := a.Decide(obs(false, true, time.Minute), g); got != "" { // print just ended
		t.Fatalf("stopped inside the grace period: %q", got)
	}
	if got := a.Decide(obs(false, true, time.Minute+g-time.Second), g); got != "" {
		t.Fatalf("stopped 1s early: %q", got)
	}
	if got := a.Decide(obs(false, true, time.Minute+g), g); got != "stop" {
		t.Fatalf("got %q, want stop after the grace period", got)
	}
}

func TestAutoIdleAfterRestartGetsFullGrace(t *testing.T) {
	a := &Auto{Enabled: true}
	g := 10 * time.Minute
	if got := a.Decide(obs(false, true, 0), g); got != "" {
		t.Fatalf("stopped right after startup: %q", got)
	}
	if got := a.Decide(obs(false, true, g), g); got != "stop" {
		t.Fatalf("got %q, want stop", got)
	}
}

func TestAutoDisabledNeverActs(t *testing.T) {
	a := &Auto{Enabled: false}
	if got := a.Decide(obs(true, false, 0), time.Minute); got != "" {
		t.Fatalf("got %q", got)
	}
	if got := a.Decide(obs(false, true, time.Hour), time.Minute); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestAutoUnknownPrinterLeavesCameraAlone(t *testing.T) {
	a := &Auto{Enabled: true}
	o := obs(false, true, time.Hour)
	o.Known = false
	if got := a.Decide(o, time.Minute); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestManualOverrideHoldsUntilPrinterChanges(t *testing.T) {
	a := &Auto{Enabled: true, Override: "start"}
	g := time.Minute
	a.Decide(obs(false, true, 0), g)
	if got := a.Decide(obs(false, true, time.Hour), g); got != "" {
		t.Fatalf("override ignored: %q", got)
	}
	a.Decide(obs(true, true, 2*time.Hour), g) // print starts: override ends
	if a.Override != "" {
		t.Fatalf("override not cleared on state change")
	}
	a.Decide(obs(false, true, 3*time.Hour), g) // print ends
	if got := a.Decide(obs(false, true, 3*time.Hour+g), g); got != "stop" {
		t.Fatalf("got %q, want stop after override ended", got)
	}
}

func TestStopsIn(t *testing.T) {
	a := &Auto{Enabled: true}
	g := 10 * time.Minute
	a.Decide(obs(false, true, 0), g)
	left, ok := a.StopsIn(obs(false, true, 4*time.Minute), g)
	if !ok || left != 6*time.Minute {
		t.Fatalf("left=%v ok=%v", left, ok)
	}
	if _, ok := a.StopsIn(obs(true, true, 0), g); ok {
		t.Fatal("no stop is pending while printing")
	}
}

func TestOfflineStopsWithoutGrace(t *testing.T) {
	a := &Auto{Enabled: true}
	o := obs(false, true, 0)
	o.Offline = true
	if got := a.Decide(o, 10*time.Minute); got != "stop" {
		t.Fatalf("got %q, want an immediate stop", got)
	}
	if _, ok := a.StopsIn(o, 10*time.Minute); ok {
		t.Fatal("no countdown while offline")
	}
	a = &Auto{Enabled: true, Override: "start"}
	if got := a.Decide(o, 10*time.Minute); got != "" {
		t.Fatalf("manual start ignored: %q", got)
	}
}
