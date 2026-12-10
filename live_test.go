package main

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

// numberedCamera sends a new frame every 5 ms; each one carries its number.
func numberedCamera(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "multipart/x-mixed-replace;boundary=boundarydonotcross")
		_, _ = io.WriteString(w, "--boundarydonotcross\r\n")
		for n := 0; r.Context().Err() == nil; n++ {
			frame := fmt.Sprintf("frame %06d\r\n\x00\xff", n)
			if _, err := fmt.Fprintf(w, "Content-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n%s\r\n--boundarydonotcross\r\n",
				len(frame), frame); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(5 * time.Millisecond)
		}
	}))
}

// watch reads the live view of source for one second.
func watch(t *testing.T, source frameSource, frame func([]byte)) {
	t.Helper()
	done := make(chan struct{})
	h := liveStream(source)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		h(w, r)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	r := multipart.NewReader(resp.Body, params["boundary"])
	for {
		part, err := r.NextPart()
		if err != nil {
			break
		}
		b, err := io.ReadAll(part)
		if err != nil {
			break
		}
		frame(b)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not end after the viewer left")
	}
}

func TestLiveStreamPassesEveryFrame(t *testing.T) {
	cam := numberedCamera(t)
	defer cam.Close()
	count, last := 0, -1
	watch(t, newFrameSource(cam.URL, 0), func(frame []byte) {
		var n int
		if _, err := fmt.Sscanf(string(frame), "frame %d", &n); err != nil || !bytes.HasSuffix(frame, []byte("\r\n\x00\xff")) {
			t.Fatalf("damaged frame %q", frame)
		}
		if n <= last {
			t.Fatalf("frame %d after %d", n, last)
		}
		count, last = count+1, n
	})
	if count < 60 { // twice the camera's real rate
		t.Fatalf("got %d frames in 1 s", count)
	}
}

func TestLiveStreamCompresses(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	cam := mjpegServer(t) // 20 fps
	defer cam.Close()
	count := 0
	watch(t, newFrameSource(cam.URL, 10), func(frame []byte) {
		img, err := jpeg.Decode(bytes.NewReader(frame))
		if err != nil || img.Bounds().Dx() != 320 || img.Bounds().Dy() != 180 {
			t.Fatalf("bad frame: %v", err)
		}
		count++
	})
	if count < 10 {
		t.Fatalf("got %d frames in 1 s", count)
	}
}

func TestLiveStreamCompressesOnceForAllViewers(t *testing.T) {
	cam := numberedCamera(t)
	defer cam.Close()
	var started, running atomic.Int32
	source := func(ctx context.Context) (*multipart.Reader, func(), error) {
		started.Add(1)
		running.Add(1)
		frames, wait, err := cameraFrames(cam.URL)(ctx)
		return frames, func() { wait(); running.Add(-1) }, err
	}
	hub := &liveHub{source: source}

	first, leaveFirst := hub.join()
	second, leaveSecond := hub.join()
	<-first
	<-second
	leaveFirst()
	<-second // the others keep watching
	if n := started.Load(); n != 1 {
		t.Fatalf("source started %d times for two viewers", n)
	}
	leaveSecond()
	for end := time.Now().Add(5 * time.Second); running.Load() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the source still runs although nobody watches")
		}
	}

	third, leaveThird := hub.join()
	defer leaveThird()
	if _, ok := <-third; !ok || started.Load() != 2 {
		t.Fatalf("the next viewer got no new source: started=%d", started.Load())
	}
}

func TestLiveStreamReports503ForNonStream(t *testing.T) {
	cam := httptest.NewServer(http.NotFoundHandler())
	defer cam.Close()
	for _, quality := range []int{0, 10} {
		rec := httptest.NewRecorder()
		liveStream(newFrameSource(cam.URL, quality))(rec, httptest.NewRequest("GET", "/stream", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("quality %d: code=%d", quality, rec.Code)
		}
	}
}
