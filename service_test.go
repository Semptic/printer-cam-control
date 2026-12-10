package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeEngine struct{ running map[string]bool }

func (f *fakeEngine) Running(_ context.Context, n string) (bool, error) { return f.running[n], nil }
func (f *fakeEngine) Start(_ context.Context, n string) error           { f.running[n] = true; return nil }
func (f *fakeEngine) Stop(_ context.Context, n string) error            { f.running[n] = false; return nil }

func prusaLinkServer(t *testing.T, state *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "k" || r.URL.Path != "/api/v1/status" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"printer": map[string]any{"state": *state}})
	}))
}

func newTestService(t *testing.T, eng *fakeEngine, printerURL string) *Service {
	t.Helper()
	cfg := ServiceConfig{Camera: NewCamera(eng, []string{"ustreamer"}), StatePath: filepath.Join(t.TempDir(), "state.json"),
		Grace: time.Minute, ActiveStates: []string{"PRINTING"}}
	if printerURL != "" {
		cfg.Printer = NewPrusaLink(printerURL, "k")
	}
	s, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestServiceFollowsPrinter(t *testing.T) {
	state := "PRINTING"
	srv := prusaLinkServer(t, &state)
	defer srv.Close()
	eng := &fakeEngine{running: map[string]bool{"ustreamer": false}}
	s := newTestService(t, eng, srv.URL)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	s.Tick(context.Background())
	if !eng.running["ustreamer"] {
		t.Fatal("camera not started while printing")
	}
	state = "FINISHED"
	s.Tick(context.Background())
	if !eng.running["ustreamer"] {
		t.Fatal("camera stopped inside the grace period")
	}
	now = now.Add(2 * time.Minute)
	s.Tick(context.Background())
	if eng.running["ustreamer"] {
		t.Fatal("camera still running after the grace period")
	}
	if got := s.Status().Camera; got != "stopped" {
		t.Fatalf("status camera = %q", got)
	}
}

func TestServicePrinterErrorKeepsCamera(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", 500) }))
	defer srv.Close()
	eng := &fakeEngine{running: map[string]bool{"ustreamer": true}}
	s := newTestService(t, eng, srv.URL)
	s.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	s.Tick(context.Background())
	if !eng.running["ustreamer"] {
		t.Fatal("camera stopped although the printer state is unknown")
	}
	if s.Status().Printer.Error == "" {
		t.Fatal("printer error not reported")
	}
}

func TestServiceNoPrinterMeansNoAuto(t *testing.T) {
	s := newTestService(t, &fakeEngine{running: map[string]bool{}}, "")
	if s.Status().Auto || s.Status().AutoAvailable {
		t.Fatal("auto must be unavailable without PrusaLink")
	}
	if err := s.SetAuto(true); err == nil {
		t.Fatal("enabling auto without PrusaLink must fail")
	}
}

func TestStatePersists(t *testing.T) {
	state := "IDLE"
	srv := prusaLinkServer(t, &state)
	defer srv.Close()
	eng := &fakeEngine{running: map[string]bool{"ustreamer": false}}
	s := newTestService(t, eng, srv.URL)
	if err := s.SetAuto(false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCamera(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	s2, err := NewService(ServiceConfig{Camera: s.cam, Printer: s.printer, StatePath: s.statePath, Grace: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if st := s2.Status(); st.Auto || st.Override != "start" {
		t.Fatalf("state not restored: %+v", st)
	}
}

func TestHTTPRequiresHeaderForWrites(t *testing.T) {
	eng := &fakeEngine{running: map[string]bool{"ustreamer": false}}
	s := newTestService(t, eng, "")
	u, _ := url.Parse("http://127.0.0.1:1")
	h := NewHandler(s, u, 10)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/camera", strings.NewReader(`{"action":"start"}`)))
	if rec.Code != http.StatusForbidden || eng.running["ustreamer"] {
		t.Fatalf("write without header: code=%d running=%v", rec.Code, eng.running["ustreamer"])
	}

	req := httptest.NewRequest("POST", "/api/camera", strings.NewReader(`{"action":"start"}`))
	req.Header.Set("X-Requested-With", "printer-cam-control")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !eng.running["ustreamer"] {
		t.Fatalf("write with header: code=%d body=%s", rec.Code, rec.Body)
	}

	req = httptest.NewRequest("POST", "/api/camera", strings.NewReader(`{"action":"rm -rf"}`))
	req.Header.Set("X-Requested-With", "printer-cam-control")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad action: code=%d", rec.Code)
	}
}

func TestStreamProxyReports503WhenStopped(t *testing.T) {
	s := newTestService(t, &fakeEngine{running: map[string]bool{}}, "")
	u, _ := url.Parse("http://127.0.0.1:1") // nothing listens
	rec := httptest.NewRecorder()
	NewHandler(s, u, 10).ServeHTTP(rec, httptest.NewRequest("GET", "/stream", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d", rec.Code)
	}
}

func TestUploader(t *testing.T) {
	var got http.Header
	var body string
	connect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		if r.Method != http.MethodPut {
			w.WriteHeader(405)
		}
	}))
	defer connect.Close()
	cam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("JPEGDATA")) }))
	defer cam.Close()

	u := NewUploader(cam.URL+"/snapshot", connect.URL, "tok", "fp")
	if err := u.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Get("Token") != "tok" || got.Get("Fingerprint") != "fp" || got.Get("Content-Type") != "image/jpg" || body != "JPEGDATA" {
		t.Fatalf("headers=%v body=%q", got, body)
	}
	connect.Close()
	if err := u.Once(context.Background()); err == nil {
		t.Fatal("expected an error when Connect is down")
	}
}

func TestDockerClient(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == "GET" && r.URL.Path == "/containers/ustreamer/json":
			_, _ = w.Write([]byte(`{"State":{"Running":true}}`))
		case r.Method == "POST":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	d := NewDockerHTTP(srv.URL, srv.Client())
	ctx := context.Background()
	if ok, err := d.Running(ctx, "ustreamer"); err != nil || !ok {
		t.Fatalf("running=%v err=%v", ok, err)
	}
	if err := d.Start(ctx, "ustreamer"); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(ctx, "ustreamer"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Running(ctx, "missing"); err == nil {
		t.Fatal("expected an error for an unknown container")
	}
	want := "POST /containers/ustreamer/stop?t=5"
	if calls[2] != want {
		t.Fatalf("calls=%v, want third = %s", calls, want)
	}
}

func TestServiceOfflinePrinterStopsTheCameraAtOnce(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens: connection refused, like a powered-off printer
	eng := &fakeEngine{running: map[string]bool{"ustreamer": true}}
	s := newTestService(t, eng, url)
	s.Tick(context.Background())
	st := s.Status()
	if st.Printer.State != "OFFLINE" || st.Printer.Error != "" {
		t.Fatalf("offline printer must not be an error: %+v", st.Printer)
	}
	if eng.running["ustreamer"] {
		t.Fatal("camera still running although the printer is off (no grace period expected)")
	}
	// A manual start holds while the printer stays off.
	if err := s.SetCamera(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	s.Tick(context.Background())
	if !eng.running["ustreamer"] {
		t.Fatal("manual start was undone while the printer is off")
	}
}

func TestConnectUploadSwitch(t *testing.T) {
	cfg := ServiceConfig{Camera: NewCamera(&fakeEngine{running: map[string]bool{"ustreamer": true}}, []string{"ustreamer"}),
		Uploader: NewUploader("http://cam", "http://connect", "tok", "fp"), StatePath: filepath.Join(t.TempDir(), "state.json")}
	newService := func() *Service {
		t.Helper()
		s, err := NewService(cfg)
		if err != nil {
			t.Fatal(err)
		}
		s.Tick(context.Background())
		return s
	}

	s := newService()
	if !s.Status().Upload.On || !s.ShouldUpload() {
		t.Fatal("upload must be on by default")
	}
	if err := s.SetConnectUpload(false); err != nil {
		t.Fatal(err)
	}
	if s.ShouldUpload() {
		t.Fatal("still uploading after switching off")
	}
	if s = newService(); s.Status().Upload.On || s.ShouldUpload() {
		t.Fatal("the choice was not remembered")
	}

	if err := newTestService(t, &fakeEngine{running: map[string]bool{}}, "").SetConnectUpload(true); err == nil {
		t.Fatal("enabling without Prusa Connect must fail")
	}
}
