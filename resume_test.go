package main

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestServiceToleratesShortOutages(t *testing.T) {
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			panic(http.ErrAbortHandler) // the request fails, as in a timeout
		}
		_, _ = w.Write([]byte(`{"printer":{"state":"PRINTING"}}`))
	}))
	defer srv.Close()
	eng := &fakeEngine{running: map[string]bool{"ustreamer": true}}
	s := newTestService(t, eng, srv.URL)
	s.offlineAfter = 2 * time.Minute
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	tick := func(after time.Duration) {
		now = now.Add(after)
		s.Tick(context.Background())
	}

	tick(0)
	down.Store(true)
	tick(30 * time.Second)
	tick(time.Minute)
	if !eng.running["ustreamer"] {
		t.Fatal("camera stopped by a short outage")
	}
	down.Store(false)
	tick(30 * time.Second)
	down.Store(true)
	tick(30 * time.Second) // a new outage starts its own timer
	tick(time.Minute)
	if !eng.running["ustreamer"] {
		t.Fatal("the earlier outage was counted")
	}
	tick(time.Minute)
	if eng.running["ustreamer"] {
		t.Fatal("camera still running although the printer stayed offline")
	}
}

// record runs one auto recording of a job until it has a few more frames.
func record(t *testing.T, r *Recorder, name string, jobID int) Meta {
	t.Helper()
	m, err := r.StartJob(name, jobID)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "frames", func() bool { a, _ := r.Active(); return a.Frames >= m.Frames+3 })
	done, err := r.Stop()
	if err != nil {
		t.Fatal(err)
	}
	<-done
	got, err := r.read(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// videoEncoder is a fakeEncoder that leaves a video behind.
type videoEncoder struct{ fakeEncoder }

func (e *videoEncoder) Open(final string) (FrameSink, error) {
	if err := os.WriteFile(final, []byte("MP4"), 0o640); err != nil {
		return nil, err
	}
	return e.fakeEncoder.Open(final)
}

func TestRecorderContinuesTheSameJob(t *testing.T) {
	up := true
	cam := snapshotServer(t, &up)
	defer cam.Close()
	r := NewRecorder(t.TempDir(), cam.URL, &videoEncoder{}, 5*time.Millisecond)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	r.now = func() time.Time { return now }

	first := record(t, r, "benchy", 7)
	now = now.Add(time.Minute)
	again := record(t, r, "benchy", 7)
	if again.ID != first.ID || again.Frames <= first.Frames || len(r.List()) != 1 {
		t.Fatalf("not continued: %+v then %+v", first, again)
	}
	now = now.Add(time.Minute)
	if other := record(t, r, "benchy", 8); other.ID == first.ID {
		t.Fatal("another job continued the recording")
	}
	now = now.Add(time.Minute)
	if other := record(t, r, "cube", 8); len(r.List()) != 3 || other.Name != "cube" {
		t.Fatalf("another name continued the recording: %+v", r.List())
	}
	now = now.Add(2 * resumeWindow)
	record(t, r, "cube", 8)
	if len(r.List()) != 4 {
		t.Fatal("a day-old recording was continued")
	}
}

func TestRecorderRecoverKeepsTheLength(t *testing.T) {
	up := true
	cam := snapshotServer(t, &up)
	defer cam.Close()
	dir := t.TempDir()
	// one frame, then idle: it must not write while the "next process" reads
	r := NewRecorder(dir, cam.URL, &videoEncoder{}, time.Hour)
	m, err := r.StartJob("benchy", 7)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "saved frames", func() bool { got, err := r.read(m.ID); return err == nil && got.Frames == 1 })
	defer func() {
		if done, err := r.Stop(); err == nil {
			<-done
		}
	}()

	// what the next process finds after a restart
	restarted := NewRecorder(dir, cam.URL, &fakeEncoder{}, time.Second)
	restarted.Recover()
	got, err := restarted.read(m.ID)
	if err != nil || got.State != "interrupted" || got.Frames != 1 || got.Ended == nil || got.JobID != 7 {
		t.Fatalf("recovered: %+v %v", got, err)
	}
}

// Real ffmpeg: a second segment is appended to the video, and an unusable one does not harm it.
func TestFFmpegAppendsSegments(t *testing.T) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	final := filepath.Join(dir, "video.mp4")
	enc := ffmpegEncoder{bin: bin, fps: playbackFPS}
	frame := testJPEG(t)
	segment := func(frames int) {
		sink, err := enc.Open(final)
		if err != nil {
			t.Fatal(err)
		}
		for range frames {
			if err := sink.Write(frame); err != nil {
				t.Fatal(err)
			}
		}
		if err := sink.Close(); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		out, err := exec.Command(bin, "-hide_banner", "-i", final, "-map", "0:v", "-f", "framecrc", "-").Output()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if !strings.HasPrefix(line, "#") {
				n++
			}
		}
		return n
	}

	segment(30)
	segment(45)
	if got := count(); got != 75 {
		t.Fatalf("frames after appending = %d, want 75", got)
	}
	// the parts follow each other without a gap or an overlap
	if out, err := exec.Command(bin, "-v", "error", "-i", final, "-f", "null", "-").CombinedOutput(); err != nil || len(out) > 0 {
		t.Fatalf("joined video does not decode cleanly: %v %s", err, out)
	}
	info, _ := exec.Command(bin, "-hide_banner", "-i", final).CombinedOutput()
	if !strings.Contains(string(info), "Duration: 00:00:02.50") {
		t.Fatalf("duration is not 2.5 s: %s", info)
	}
	segment(0)
	if got := count(); got != 75 {
		t.Fatalf("frames after an empty segment = %d, want 75", got)
	}
	if err := os.WriteFile(partPath(final), []byte("broken"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := enc.Recover(final); err == nil {
		t.Fatal("a broken segment must be reported")
	}
	kept, _ := filepath.Glob(filepath.Join(dir, "segment-*.mp4"))
	if got := count(); got != 75 || len(kept) != 1 {
		t.Fatalf("frames = %d, kept = %v", got, kept)
	}
}

func testJPEG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 320, 180)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
