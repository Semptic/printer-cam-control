package main

import (
	"testing"
	"time"
)

func ro(active, recording, auto bool, at time.Duration) RecObs {
	return RecObs{Known: true, Active: active, CameraRunning: true, Recording: recording, RecAuto: auto, Now: t0.Add(at)}
}

func TestAutoRecordStartsWithThePrint(t *testing.T) {
	a := &AutoRecord{Enabled: true}
	if got := a.Decide(ro(false, false, false, 0), time.Minute); got != "" {
		t.Fatalf("idle printer: %q", got)
	}
	if got := a.Decide(ro(true, false, false, time.Minute), time.Minute); got != "start" {
		t.Fatalf("got %q, want start", got)
	}
	if got := a.Decide(ro(true, true, true, 2*time.Minute), time.Minute); got != "" {
		t.Fatalf("already recording: %q", got)
	}
}

func TestAutoRecordStopsAfterTail(t *testing.T) {
	a := &AutoRecord{Enabled: true}
	tail := 2 * time.Minute
	a.Decide(ro(true, true, true, 0), tail)
	if got := a.Decide(ro(false, true, true, time.Minute), tail); got != "" {
		t.Fatalf("stopped inside the tail: %q", got)
	}
	if got := a.Decide(ro(false, true, true, time.Minute+tail), tail); got != "stop" {
		t.Fatalf("got %q, want stop after the tail", got)
	}
}

func TestAutoRecordNeedsCameraAndLeavesManualRecordingsAlone(t *testing.T) {
	a := &AutoRecord{Enabled: true}
	o := ro(true, false, false, 0)
	o.CameraRunning = false
	if got := a.Decide(o, time.Minute); got != "" {
		t.Fatalf("started without a camera: %q", got)
	}
	a.Decide(ro(false, true, false, 0), time.Minute)
	if got := a.Decide(ro(false, true, false, time.Hour), time.Minute); got != "" {
		t.Fatalf("manual recording stopped by auto: %q", got)
	}
}

func TestAutoRecordOfflineStopsAtOnce(t *testing.T) {
	a := &AutoRecord{Enabled: true}
	o := ro(false, true, true, 0)
	o.Offline = true
	if got := a.Decide(o, time.Hour); got != "stop" {
		t.Fatalf("got %q, want an immediate stop", got)
	}
}

func TestAutoRecordSuppressedUntilStateChange(t *testing.T) {
	a := &AutoRecord{Enabled: true, Suppressed: true}
	a.Decide(ro(true, false, false, 0), time.Minute) // first look: no change seen yet
	if got := a.Decide(ro(true, false, false, time.Minute), time.Minute); got != "" {
		t.Fatalf("restarted despite the manual stop: %q", got)
	}
	a.Decide(ro(false, false, false, 2*time.Minute), time.Minute) // print ends
	if got := a.Decide(ro(true, false, false, 3*time.Minute), time.Minute); got != "start" {
		t.Fatalf("got %q, want start for the next print", got)
	}
}

func TestAutoRecordDisabledAndUnknown(t *testing.T) {
	a := &AutoRecord{}
	if got := a.Decide(ro(true, false, false, 0), time.Minute); got != "" {
		t.Fatalf("disabled: %q", got)
	}
	b := &AutoRecord{Enabled: true}
	o := ro(true, false, false, 0)
	o.Known = false
	if got := b.Decide(o, time.Minute); got != "" {
		t.Fatalf("unknown printer: %q", got)
	}
}
