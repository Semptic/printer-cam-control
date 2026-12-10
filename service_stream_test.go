package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type streamRig struct {
	s     *Service
	eng   *fakeEngine
	state string
	now   time.Time
}

func newStreamRig(t *testing.T) *streamRig {
	t.Helper()
	r := &streamRig{state: "PRINTING", eng: &fakeEngine{running: map[string]bool{}}, now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	printer := prusaLinkServer(t, &r.state)
	t.Cleanup(printer.Close)
	streamer := fastStreamer(&fakeBroadcaster{})
	t.Cleanup(streamer.Shutdown)
	s, err := NewService(ServiceConfig{Camera: NewCamera(r.eng, []string{"ustreamer"}), Printer: NewPrusaLink(printer.URL, "k"),
		Streamer: streamer, StreamTail: time.Minute, StatePath: filepath.Join(t.TempDir(), "state.json"),
		Grace: 10 * time.Minute, ActiveStates: []string{"PRINTING"}})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return r.now }
	r.s = s
	return r
}

func (r *streamRig) tick()           { r.s.Tick(context.Background()) }
func (r *streamRig) streaming() bool { return r.s.Status().YouTube.Active }

func TestAutoStreamIsOffUntilChosen(t *testing.T) {
	r := newStreamRig(t)
	r.tick()
	r.tick()
	if r.streaming() || r.s.Status().YouTube.Auto {
		t.Fatal("streamed without being asked")
	}
}

func TestAutoStreamFollowsThePrint(t *testing.T) {
	r := newStreamRig(t)
	if err := r.s.SetAutoStream(true); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if !r.streaming() {
		t.Fatal("not live during the print")
	}
	r.state = "FINISHED"
	r.tick()
	if !r.streaming() {
		t.Fatal("ended inside the tail")
	}
	r.now = r.now.Add(2 * time.Minute)
	r.tick()
	if r.streaming() {
		t.Fatal("still live after the tail")
	}
	p, _, err := loadState(r.s.statePath)
	if err != nil || p.AutoStream == nil || !*p.AutoStream {
		t.Fatalf("switch not persisted: %v %+v", err, p)
	}
}

func TestManualEndIsNotUndoneByAuto(t *testing.T) {
	r := newStreamRig(t)
	r.tick() // the camera starts, auto-stream still off
	if err := r.s.SetStreaming(true); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetAutoStream(true); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetStreaming(false); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.streaming() {
		t.Fatal("auto restarted a stream that was ended by hand")
	}
}

func TestStoppingTheCameraEndsTheStream(t *testing.T) {
	r := newStreamRig(t)
	if err := r.s.SetStreaming(true); err == nil {
		t.Fatal("went live without a camera")
	}
	r.tick()
	if err := r.s.SetStreaming(true); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetCamera(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r.streaming() {
		t.Fatal("still live after a manual camera stop")
	}
	// The same when the camera was stopped by someone else.
	if err := r.s.SetCamera(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetStreaming(true); err != nil {
		t.Fatal(err)
	}
	r.eng.running["ustreamer"] = false
	r.tick()
	if r.streaming() {
		t.Fatal("still live although the camera is gone")
	}
}

func TestStreamingRoutes(t *testing.T) {
	r := newStreamRig(t)
	r.tick()
	u, _ := url.Parse("http://127.0.0.1:1")
	h := NewHandler(r.s, u, 10)
	post := func(path, body string, header bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		if header {
			req.Header.Set("X-Requested-With", "printer-cam-control")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, path := range []string{"/api/youtube", "/api/autoyoutube"} {
		if got := post(path, `{"action":"start","enabled":true}`, false).Code; got != http.StatusForbidden {
			t.Fatalf("%s without header: %d", path, got)
		}
	}
	if r.streaming() {
		t.Fatal("started by a rejected request")
	}
	rec := post("/api/youtube", `{"action":"start"}`, true)
	var st Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || rec.Code != http.StatusOK || !st.YouTube.Active {
		t.Fatalf("start: %d %v %s", rec.Code, err, rec.Body)
	}
	if got := post("/api/youtube", `{"action":"start"}`, true).Code; got != http.StatusConflict {
		t.Fatalf("second start: %d", got)
	}
	if got := post("/api/youtube", `{"action":"stop"}`, true).Code; got != http.StatusOK || r.streaming() {
		t.Fatalf("stop: %d", got)
	}
}
