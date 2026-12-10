package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeSink struct {
	frames *[][]byte
	closed *bool
}

func (f fakeSink) Write(b []byte) error { *f.frames = append(*f.frames, b); return nil }
func (f fakeSink) Close() error         { *f.closed = true; return nil }

type fakeEncoder struct {
	frames    [][]byte
	closed    bool
	recovered []string
}

func (e *fakeEncoder) Open(final string) (FrameSink, error) {
	return fakeSink{frames: &e.frames, closed: &e.closed}, nil
}
func (e *fakeEncoder) Recover(final string) error {
	e.recovered = append(e.recovered, final)
	return nil
}

func snapshotServer(t *testing.T, ok *bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !*ok {
			http.Error(w, "stopped", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("JPEG"))
	}))
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestRecorderLifecycle(t *testing.T) {
	up := true
	cam := snapshotServer(t, &up)
	defer cam.Close()
	enc := &fakeEncoder{}
	r := NewRecorder(t.TempDir(), cam.URL, enc, 20*time.Millisecond)

	m, err := r.Start("Benchy.bgcode", "manual")
	if err != nil || !idPattern.MatchString(m.ID) {
		t.Fatalf("start: %v %+v", err, m)
	}
	if _, err := r.Start("again", "manual"); err != ErrRecordBusy {
		t.Fatalf("second start: %v", err)
	}
	waitFor(t, "frames", func() bool { a, _ := r.Active(); return a.Frames >= 3 })
	done, err := r.Stop()
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if !enc.closed {
		t.Fatal("encoder not finalized")
	}
	if _, ok := r.Active(); ok {
		t.Fatal("still active after stop")
	}
	list := r.List()
	if len(list) != 1 || list[0].State != "done" || list[0].Name != "Benchy.bgcode" || list[0].Frames < 3 {
		t.Fatalf("list: %+v", list)
	}
	if _, ok := r.File(m.ID, "thumb.jpg"); !ok {
		t.Fatal("no thumbnail")
	}
	if err := r.Delete(m.ID); err != nil {
		t.Fatal(err)
	}
	if len(r.List()) != 0 {
		t.Fatal("not deleted")
	}
	if _, err := r.Stop(); err != ErrNotRecording {
		t.Fatalf("stop when idle: %v", err)
	}
}

func TestRecorderEndsWhenSnapshotsKeepFailing(t *testing.T) {
	up := false
	cam := snapshotServer(t, &up)
	defer cam.Close()
	r := NewRecorder(t.TempDir(), cam.URL, &fakeEncoder{}, 5*time.Millisecond)
	if _, err := r.Start("", "auto"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "recording to end", func() bool { _, ok := r.Active(); return !ok })
	waitFor(t, "failed state", func() bool { l := r.List(); return len(l) == 1 && l[0].State == "failed" })
}

func TestRecorderRejectsBadIDs(t *testing.T) {
	r := NewRecorder(t.TempDir(), "http://x", &fakeEncoder{}, time.Second)
	for _, id := range []string{"../etc", "..", "20260101-000000/../..", "", "x"} {
		if err := r.Delete(id); err != ErrNotFound {
			t.Errorf("Delete(%q) = %v", id, err)
		}
		if _, ok := r.File(id, "video.mp4"); ok {
			t.Errorf("File(%q) found", id)
		}
	}
	if _, ok := r.File("20260101-000000", "meta.json"); ok {
		t.Error("meta.json must not be downloadable")
	}
}

func TestRecorderRecoverMarksInterrupted(t *testing.T) {
	dir := t.TempDir()
	enc := &fakeEncoder{}
	r := NewRecorder(dir, "http://x", enc, time.Second)
	id := "20260101-120000"
	_ = os.MkdirAll(filepath.Join(dir, id), 0o750)
	r.writeMeta(Meta{ID: id, Name: "x", State: "recording", Frames: 5})
	r.Recover()
	list := r.List()
	if len(list) != 1 || list[0].State != "interrupted" || len(enc.recovered) != 1 {
		t.Fatalf("list=%+v recovered=%v", list, enc.recovered)
	}
}

func TestRecordingRoutes(t *testing.T) {
	up := true
	cam := snapshotServer(t, &up)
	defer cam.Close()
	enc := &fakeEncoder{}
	rec := NewRecorder(t.TempDir(), cam.URL, enc, 10*time.Millisecond)
	eng := &fakeEngine{running: map[string]bool{"ustreamer": true}}
	s := newTestService(t, eng, "")
	s.rec = rec
	s.obs.Running = true
	u, _ := url.Parse(cam.URL)
	h := NewHandler(s, u, 10)
	do := func(method, path, body string, hdr bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if hdr {
			req.Header.Set("X-Requested-With", "printer-cam-control")
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	if rr := do("POST", "/api/record", `{"action":"start"}`, false); rr.Code != http.StatusForbidden {
		t.Fatalf("no header: %d", rr.Code)
	}
	if rr := do("POST", "/api/record", `{"action":"start"}`, true); rr.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rr.Code, rr.Body)
	}
	if st := s.Status(); !st.Recording.Active || !st.Recording.Available {
		t.Fatalf("status: %+v", st.Recording)
	}
	if rr := do("POST", "/api/record", `{"action":"start"}`, true); rr.Code != http.StatusBadGateway && rr.Code != http.StatusConflict {
		t.Fatalf("double start: %d", rr.Code)
	}
	waitFor(t, "frame", func() bool { a, _ := rec.Active(); return a.Frames >= 1 })
	if rr := do("POST", "/api/record", `{"action":"stop"}`, true); rr.Code != http.StatusOK {
		t.Fatalf("stop: %d %s", rr.Code, rr.Body)
	}
	waitFor(t, "done", func() bool { l := rec.List(); return len(l) == 1 && l[0].State == "done" })
	id := rec.List()[0].ID

	// a video file for the player
	_ = os.WriteFile(filepath.Join(rec.dir, id, "video.mp4"), []byte("0123456789"), 0o640)
	req := httptest.NewRequest("GET", "/recordings/"+id+"/video.mp4", nil)
	req.Header.Set("Range", "bytes=2-4")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent || rr.Body.String() != "234" {
		t.Fatalf("range: %d %q", rr.Code, rr.Body)
	}
	if rr := do("GET", "/recordings/"+id+"/meta.json", "", false); rr.Code != http.StatusNotFound {
		t.Fatalf("meta.json: %d", rr.Code)
	}
	if rr := do("DELETE", "/api/recordings/"+id, "", false); rr.Code != http.StatusForbidden {
		t.Fatalf("delete without header: %d", rr.Code)
	}
	if rr := do("DELETE", "/api/recordings/"+id, "", true); rr.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rr.Code)
	}
	if rr := do("DELETE", "/api/recordings/..%2f..%2fetc", "", true); rr.Code != http.StatusNotFound {
		t.Fatalf("traversal: %d", rr.Code)
	}
	if rr := do("GET", "/api/recordings", "", false); rr.Code != http.StatusOK {
		t.Fatalf("list: %d", rr.Code)
	}
}

func TestSetRecordingNeedsCamera(t *testing.T) {
	s := newTestService(t, &fakeEngine{running: map[string]bool{}}, "")
	s.rec = NewRecorder(t.TempDir(), "http://x", &fakeEncoder{}, time.Second)
	if err := s.SetRecording(true); err == nil {
		t.Fatal("recording must need a running camera")
	}
}

// Real ffmpeg: frames in, playable MP4 out.
func TestFFmpegTimelapse(t *testing.T) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	n := 0
	cam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		img := image.NewRGBA(image.Rect(0, 0, 320, 180))
		for x := 0; x < 320; x++ {
			for y := 0; y < 180; y++ {
				img.Set(x, y, color.RGBA{uint8(n * 20), uint8(x), uint8(y), 255})
			}
		}
		n++
		var b bytes.Buffer
		_ = jpeg.Encode(&b, img, nil)
		_, _ = w.Write(b.Bytes())
	}))
	defer cam.Close()
	r := NewRecorder(t.TempDir(), cam.URL, ffmpegEncoder{bin: bin, fps: 30}, 30*time.Millisecond)
	m, err := r.Start("test", "manual")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "frames", func() bool { a, _ := r.Active(); return a.Frames >= 25 })
	// The running recording can already be watched.
	still := filepath.Join(t.TempDir(), "still.jpg")
	waitFor(t, "a playable running video", func() bool {
		p, ok := r.File(m.ID, "video.mp4")
		if !ok {
			return false
		}
		_ = exec.Command(bin, "-v", "quiet", "-i", p, "-frames:v", "1", "-y", still).Run()
		_, err := os.Stat(still)
		return err == nil
	})
	done, _ := r.Stop()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("finalize timeout")
	}
	p, ok := r.File(m.ID, "video.mp4")
	if !ok {
		t.Fatal("no video")
	}
	out, err := exec.Command(bin, "-v", "error", "-i", p, "-f", "null", "-").CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("video does not decode cleanly: %v %s", err, out)
	}
	if _, err := os.Stat(partPath(p)); err == nil {
		t.Fatal("fragmented part file left behind")
	}
}

func TestServiceAutoRecordsAPrint(t *testing.T) {
	state := "PRINTING"
	pl := prusaLinkServer(t, &state)
	defer pl.Close()
	up := true
	cam := snapshotServer(t, &up)
	defer cam.Close()
	enc := &fakeEncoder{}
	eng := &fakeEngine{running: map[string]bool{"ustreamer": false}}
	s := newTestService(t, eng, pl.URL)
	s.rec = NewRecorder(t.TempDir(), cam.URL, enc, 10*time.Millisecond)
	s.recTail = time.Minute
	s.autoRec.Enabled = true
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	s.Tick(context.Background()) // camera starts
	if !eng.running["ustreamer"] {
		t.Fatal("camera not started")
	}
	s.Tick(context.Background()) // camera is up: recording starts
	if a, ok := s.rec.Active(); !ok || a.Trigger != "auto" {
		t.Fatalf("no auto recording: %+v %v", a, ok)
	}
	state = "FINISHED"
	now = now.Add(30 * time.Second)
	s.Tick(context.Background())
	if _, ok := s.rec.Active(); !ok {
		t.Fatal("recording ended inside the tail")
	}
	now = now.Add(2 * time.Minute)
	s.Tick(context.Background())
	waitFor(t, "recording to finish", func() bool { _, ok := s.rec.Active(); return !ok })
	if l := s.rec.List(); len(l) != 1 {
		t.Fatalf("list: %+v", l)
	}
}
