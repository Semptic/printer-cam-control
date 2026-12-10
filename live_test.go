package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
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

func TestLiveStreamLimitsFrameRate(t *testing.T) {
	cam := numberedCamera(t)
	defer cam.Close()
	const fps = 10
	srv := httptest.NewServer(liveStream(cam.URL, fps))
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
	count, last := 0, -1
	for {
		part, err := r.NextPart()
		if err != nil {
			break
		}
		frame, err := io.ReadAll(part)
		if err != nil {
			break
		}
		var n int
		if _, err := fmt.Sscanf(string(frame), "frame %d", &n); err != nil || !bytes.HasSuffix(frame, []byte("\r\n\x00\xff")) {
			t.Fatalf("damaged frame %q", frame)
		}
		if n <= last {
			t.Fatalf("frame %d after %d", n, last)
		}
		count, last = count+1, n
	}
	if count < fps/2 || count > fps+1 {
		t.Fatalf("got %d frames in 1 s, want about %d", count, fps)
	}
	if last < 5*fps {
		t.Fatalf("last frame is %d: old frames were queued instead of skipped", last)
	}
}

func TestLiveStreamReports503ForNonStream(t *testing.T) {
	cam := httptest.NewServer(http.NotFoundHandler())
	defer cam.Close()
	rec := httptest.NewRecorder()
	liveStream(cam.URL, 10)(rec, httptest.NewRequest("GET", "/stream", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d", rec.Code)
	}
}
