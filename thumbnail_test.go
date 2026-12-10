package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestThumbPicker(t *testing.T) {
	at := func(state string, z float64) PrinterStatus {
		return PrinterStatus{State: state, Telemetry: Telemetry{Z: &z}}
	}
	steps := []struct {
		name string
		st   PrinterStatus
		want bool
	}{
		{"bed still low while heating", at("PRINTING", 50), true},
		{"first layer", at("PRINTING", 0.2), true},
		{"next layers", at("PRINTING", 1.4), true},
		{"filament change lifts", at("PAUSED", 40), false},
		{"long pause", at("PAUSED", 40), false},
		{"longer pause", at("PAUSED", 40), false},
		{"still paused", at("PAUSED", 40), false},
		{"still lifted after resume", at("PRINTING", 40), false},
		{"back on the print", at("PRINTING", 1.6), true},
		{"no answer", PrinterStatus{}, false},
		{"no answer again", PrinterStatus{}, false},
		{"grown during the gap", at("PRINTING", 12), true},
		{"no Z", PrinterStatus{State: "PRINTING"}, false},
		{"small final lift", at("PRINTING", 13), true},
		{"bed dropping", at("PRINTING", 60), false},
		{"bed dropped", at("PRINTING", 150), false},
		{"stays rejected", at("PRINTING", 150), false},
		{"finished", at("FINISHED", 150), false},
	}
	var p thumbPicker
	for _, s := range steps {
		if got := p.accept(s.st); got != s.want {
			t.Errorf("%s: accept = %v, want %v", s.name, got, s.want)
		}
	}
}

// The camera serves the placeholder for a long while, then numbered frames; the bed drops after frame 3.
func TestRecorderThumbnailShowsFinishedPrint(t *testing.T) {
	var requests atomic.Int64
	cam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := requests.Add(1) - maxSnapFailure*2 // offline for longer than a failing camera is tolerated
		w.Header().Set("X-UStreamer-Online", strconv.FormatBool(n > 0))
		_, _ = w.Write([]byte(strconv.FormatInt(n, 10)))
	}))
	defer cam.Close()
	enc := &fakeEncoder{}
	r := NewRecorder(t.TempDir(), cam.URL, enc, 5*time.Millisecond)
	var reads atomic.Int64
	r.status = func(context.Context) (PrinterStatus, error) {
		z := 1.0
		if reads.Add(1) > 3 {
			z = 150
		}
		return PrinterStatus{State: "PRINTING", Telemetry: Telemetry{Z: &z}}, nil
	}
	m, err := r.Start("", "auto")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "frames", func() bool { a, _ := r.Active(); return a.Frames >= 6 })
	done, err := r.Stop()
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if got := string(enc.frames[0]); got != "1" {
		t.Errorf("first video frame = %q, want the first live one", got)
	}
	p, ok := r.File(m.ID, "thumb.jpg")
	if !ok {
		t.Fatal("no thumbnail")
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "3" {
		t.Errorf("thumbnail = %q %v, want frame 3", b, err)
	}
}
