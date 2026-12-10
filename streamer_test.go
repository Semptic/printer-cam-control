package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeBroadcaster struct {
	attempts atomic.Int64
	running  atomic.Int64
	run      func(ctx context.Context, attempt int64, progress func(int)) error
}

func (f *fakeBroadcaster) Run(ctx context.Context, progress func(int)) error {
	f.running.Add(1)
	defer f.running.Add(-1)
	n := f.attempts.Add(1)
	if f.run != nil {
		return f.run(ctx, n, progress)
	}
	progress(1)
	<-ctx.Done()
	return ctx.Err()
}

func fastStreamer(b Broadcaster) *Streamer {
	s := NewStreamer(b)
	s.minBackoff, s.maxBackoff = 5*time.Millisecond, 20*time.Millisecond
	return s
}

func stopAndWait(t *testing.T, s *Streamer) {
	t.Helper()
	done, err := s.Stop()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stream did not stop")
	}
}

func TestStreamerRetriesUntilStopped(t *testing.T) {
	release := make(chan struct{})
	b := &fakeBroadcaster{}
	b.run = func(ctx context.Context, n int64, progress func(int)) error {
		if n < 3 {
			return errors.New("connection refused")
		}
		<-release
		progress(10)
		<-ctx.Done()
		return ctx.Err()
	}
	s := fastStreamer(b)
	if err := s.Start("manual"); err != nil {
		t.Fatal(err)
	}
	if err := s.Start("manual"); err != ErrStreamBusy {
		t.Fatalf("second start: %v", err)
	}
	waitFor(t, "third attempt", func() bool { return b.attempts.Load() == 3 })
	if info, ok := s.Active(); !ok || info.Error != "connection refused" {
		t.Fatalf("error not reported while reconnecting: %+v", info)
	}
	close(release)
	waitFor(t, "live", func() bool { i, _ := s.Active(); return i.State == "live" && i.Error == "" })
	stopAndWait(t, s)
	if _, ok := s.Active(); ok || b.running.Load() != 0 {
		t.Fatal("still active after stop")
	}
	if _, err := s.Stop(); err != ErrNotStreaming {
		t.Fatalf("second stop: %v", err)
	}
}

func TestStreamerAbortsAStalledAttempt(t *testing.T) {
	b := &fakeBroadcaster{} // one frame, then silence
	s := fastStreamer(b)
	s.stall = 30 * time.Millisecond
	if err := s.Start("auto"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a second attempt", func() bool { return b.attempts.Load() >= 2 })
	s.Shutdown()
	if b.running.Load() != 0 {
		t.Fatal("process left running after shutdown")
	}
	if err := s.Start("auto"); err == nil {
		t.Fatal("start after shutdown must fail")
	}
}

func TestBroadcasterArgs(t *testing.T) {
	b := ffmpegBroadcaster{bin: "ffmpeg", streamURL: "http://cam/stream", ingestURL: youtubeIngestURL + "/", key: "abcd-1234", bitrate: 4_500_000}
	args := b.args()
	if got := args[len(args)-1]; got != "rtmps://a.rtmps.youtube.com:443/live2/abcd-1234" {
		t.Fatalf("output = %q", got)
	}
	for _, pair := range [][2]string{{"-i", "http://cam/stream"}, {"-b:v", "4500000"}, {"-bufsize", "9000000"}, {"-g", "60"}} {
		if i := slices.Index(args, pair[0]); i < 0 || args[i+1] != pair[1] {
			t.Errorf("want %s %s in %v", pair[0], pair[1], args)
		}
	}
}

func TestParseBitrate(t *testing.T) {
	for in, want := range map[string]int{"4500k": 4_500_000, "6M": 6_000_000} {
		if got, err := parseBitrate(in); err != nil || got != want {
			t.Errorf("%q: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "4500", "k", "-1k", "0k"} {
		if _, err := parseBitrate(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestBroadcasterNeverLeaksTheKey(t *testing.T) {
	const key = "s3cr-3tk3-y000"
	fake := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nfor a; do last=$a; done\necho frame=7\nprintf '%s: broken pipe' \"$last\" >&2\nexit 1\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	log.SetOutput(logs)
	defer log.SetOutput(os.Stderr)

	frames := 0
	b := ffmpegBroadcaster{bin: fake, ingestURL: "rtmp://host/live2", key: key, bitrate: 1000}
	err := b.Run(context.Background(), func(n int) { frames = n })
	if err == nil || !strings.Contains(err.Error(), "broken pipe") || frames != 7 {
		t.Fatalf("err=%v frames=%d", err, frames)
	}
	if strings.Contains(err.Error(), key) || strings.Contains(logs.String(), key) {
		t.Fatalf("key leaked: err=%v log=%s", err, logs)
	}
}

// mjpegServer imitates ustreamer's /stream.
func mjpegServer(t *testing.T) *httptest.Server {
	t.Helper()
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewRGBA(image.Rect(0, 0, 320, 180)), nil); err != nil {
		t.Fatal(err)
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "multipart/x-mixed-replace;boundary=boundarydonotcross")
		for {
			_, err := fmt.Fprintf(w, "--boundarydonotcross\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n%s\r\n", frame.Len(), frame.Bytes())
			if err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}))
}

// Runs the real ffmpeg with the real arguments, writing to a file instead of YouTube.
func TestBroadcasterWithFFmpeg(t *testing.T) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	cam := mjpegServer(t)
	defer cam.Close()
	dir := t.TempDir()
	b := ffmpegBroadcaster{bin: bin, streamURL: cam.URL + "/stream", ingestURL: dir, key: "out.flv", bitrate: 500_000}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	frames := 0
	_ = b.Run(ctx, func(n int) {
		frames = n
		if n >= 90 {
			cancel()
		}
	})
	if frames < 90 {
		t.Fatalf("only %d frames sent", frames)
	}
	out, err := exec.Command(probe, "-v", "error", "-show_entries", "stream=codec_name,r_frame_rate", "-of", "csv=p=0",
		filepath.Join(dir, "out.flv")).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "h264,30/1") || !strings.Contains(string(out), "aac") {
		t.Fatalf("probe: %v %s", err, out)
	}
}
