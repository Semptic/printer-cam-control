package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"strconv"
)

const (
	liveBoundary = "frame"
	maxFrameSize = 20 << 20
)

// frameSource starts delivering the camera's frames until ctx ends; wait releases what it holds
// and is only called once all frames have been read.
type frameSource func(ctx context.Context) (frames *multipart.Reader, wait func(), err error)

// newFrameSource returns the camera's own frames for quality 0, otherwise frames that ffmpeg
// compresses to that JPEG quality (2 to 31, higher is smaller). The camera's full-quality JPEGs
// need about 50 Mbit/s at 30 fps, more than many uplinks carry.
func newFrameSource(streamURL string, quality int) frameSource {
	if quality == 0 {
		return cameraFrames(streamURL)
	}
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		log.Printf("ffmpeg not found: the live view is sent uncompressed")
		return cameraFrames(streamURL)
	}
	return compressedFrames(bin, streamURL, quality)
}

// cameraFrames reads ustreamer's MJPEG stream.
func cameraFrames(url string) frameSource {
	return func(ctx context.Context) (*multipart.Reader, func(), error) {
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
		return multipart.NewReader(resp.Body, params["boundary"]), func() { _ = resp.Body.Close() }, nil
	}
}

// compressedFrames re-encodes the stream, one ffmpeg per viewer. A single thread each way keeps
// ffmpeg from holding frames back.
func compressedFrames(bin, url string, quality int) frameSource {
	return func(ctx context.Context) (*multipart.Reader, func(), error) {
		cmd := exec.CommandContext(ctx, bin, "-hide_banner", "-loglevel", "error", "-nostdin",
			"-fflags", "nobuffer", "-probesize", "32", "-analyzeduration", "0", "-threads", "1",
			"-rw_timeout", "15000000", "-f", "mpjpeg", "-i", url,
			"-threads", "1", "-fps_mode", "passthrough", "-q:v", strconv.Itoa(quality),
			"-flush_packets", "1", "-f", "mpjpeg", "-boundary_tag", liveBoundary, "-")
		cmd.Stderr = os.Stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, err
		}
		return multipart.NewReader(out, liveBoundary), func() { _ = cmd.Wait() }, nil
	}
}

// liveStream relays the frames of source. A viewer whose connection is too slow skips frames
// instead of falling behind.
func liveStream(source frameSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		frames, wait, err := source(ctx)
		if err != nil {
			http.Error(w, "camera stopped", http.StatusServiceUnavailable)
			return
		}
		latest := make(chan []byte, 1)
		go readFrames(frames, latest)
		defer func() {
			cancel() // ends the source, and with it readFrames
			for range latest {
			}
			wait()
		}()

		frame, ok := <-latest
		if !ok {
			http.Error(w, "camera stopped", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "multipart/x-mixed-replace;boundary="+liveBoundary)
		w.Header().Set("Cache-Control", "no-store")
		flush := http.NewResponseController(w).Flush
		if _, err := fmt.Fprintf(w, "--%s\r\n", liveBoundary); err != nil {
			return
		}
		for ; ok; frame, ok = <-latest {
			if writeFrame(w, frame) != nil || flush() != nil {
				return
			}
		}
	}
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
