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
	"sync"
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

// compressedFrames re-encodes the stream. A single thread each way keeps ffmpeg from holding
// frames back.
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

// liveHub reads one source for all viewers, so the picture is compressed only once. The source
// runs while somebody watches.
type liveHub struct {
	source frameSource

	mu  sync.Mutex
	cur *broadcast // nil: nobody watches
}

// broadcast is one run of the source and those who receive it; liveHub.mu guards viewers.
type broadcast struct {
	viewers map[chan []byte]bool
	stop    context.CancelFunc
}

// join adds a viewer. The channel always holds the newest frame only and is closed when the
// source ends; leave must be called once the viewer is gone.
func (h *liveHub) join() (frames <-chan []byte, leave func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cur == nil {
		ctx, cancel := context.WithCancel(context.Background())
		h.cur = &broadcast{viewers: map[chan []byte]bool{}, stop: cancel}
		go h.run(ctx, h.cur)
	}
	b, ch := h.cur, make(chan []byte, 1)
	b.viewers[ch] = true
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(b.viewers, ch)
		if len(b.viewers) == 0 && h.cur == b {
			b.stop()
			h.cur = nil
		}
	}
}

func (h *liveHub) run(ctx context.Context, b *broadcast) {
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for ch := range b.viewers {
			close(ch)
		}
		b.viewers = nil
		if h.cur == b {
			h.cur = nil
		}
	}()

	frames, wait, err := h.source(ctx)
	if err != nil {
		return
	}
	defer wait()
	defer b.stop() // ends the source before waiting for it
	for {
		part, err := frames.NextPart()
		if err != nil {
			return
		}
		frame, err := io.ReadAll(io.LimitReader(part, maxFrameSize))
		if err != nil {
			return
		}
		h.send(b, frame)
	}
}

// send hands frame to every viewer, replacing one that a slow viewer has not taken yet.
func (h *liveHub) send(b *broadcast, frame []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range b.viewers {
		select {
		case <-ch:
		default:
		}
		ch <- frame // cannot block: only send fills the channel, under h.mu
	}
}

// liveStream relays the frames of source. A viewer whose connection is too slow skips frames
// instead of falling behind, without holding up the others.
func liveStream(source frameSource) http.HandlerFunc {
	hub := &liveHub{source: source}
	return func(w http.ResponseWriter, r *http.Request) {
		frames, leave := hub.join()
		defer leave()
		next := func() ([]byte, bool) {
			select {
			case frame, ok := <-frames:
				return frame, ok
			case <-r.Context().Done():
				return nil, false
			}
		}

		frame, ok := next()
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
		for ; ok; frame, ok = next() {
			if writeFrame(w, frame) != nil || flush() != nil {
				return
			}
		}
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
