package main

import (
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"time"
)

const (
	liveBoundary = "frame"
	maxFrameSize = 20 << 20
)

// liveStream relays ustreamer's MJPEG stream with at most fps frames per second. Every camera
// frame is a full JPEG, so the camera's own rate can be more than the viewer's connection carries.
// Frames in between, and those a slow viewer has no time for, are skipped.
func liveStream(url string, fps int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel() // also ends readFrames

		resp, frames, err := openStream(ctx, url)
		if err != nil {
			http.Error(w, "camera stopped", http.StatusServiceUnavailable)
			return
		}
		defer resp.Body.Close()
		latest := make(chan []byte, 1)
		go readFrames(frames, latest)

		w.Header().Set("Content-Type", "multipart/x-mixed-replace;boundary="+liveBoundary)
		w.Header().Set("Cache-Control", "no-store")
		flush := http.NewResponseController(w).Flush
		if _, err := fmt.Fprintf(w, "--%s\r\n", liveBoundary); err != nil {
			return
		}
		tick := time.NewTicker(time.Second / time.Duration(fps))
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			select {
			case frame, ok := <-latest:
				if !ok || writeFrame(w, frame) != nil || flush() != nil {
					return
				}
			default: // no new picture since the last one
			}
		}
	}
}

// openStream connects to the camera and returns the reader for its frames.
func openStream(ctx context.Context, url string) (*http.Response, *multipart.Reader, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || resp.StatusCode != http.StatusOK || params["boundary"] == "" {
		_ = resp.Body.Close()
		return nil, nil, fmt.Errorf("camera stream: %s", resp.Status)
	}
	return resp, multipart.NewReader(resp.Body, params["boundary"]), nil
}

// readFrames keeps only the newest frame in latest and closes it when the stream ends.
// It must be the only sender.
func readFrames(frames *multipart.Reader, latest chan []byte) {
	defer close(latest)
	for {
		part, err := frames.NextPart()
		if err != nil {
			return
		}
		frame, err := io.ReadAll(io.LimitReader(part, maxFrameSize))
		if err != nil {
			return
		}
		select {
		case <-latest: // drop the frame nobody took
		default:
		}
		latest <- frame
	}
}

// writeFrame sends one frame and the boundary after it, so the browser shows it at once.
func writeFrame(w io.Writer, frame []byte) error {
	if _, err := fmt.Fprintf(w, "Content-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame)); err != nil {
		return err
	}
	if _, err := w.Write(frame); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "\r\n--%s\r\n", liveBoundary)
	return err
}
