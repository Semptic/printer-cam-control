package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	youtubeIngestURL = "rtmps://a.rtmps.youtube.com:443/live2"
	streamFPS        = 30
)

var bitratePattern = regexp.MustCompile(`^([1-9][0-9]*)([kM])$`)

// ffmpegBroadcaster re-encodes ustreamer's MJPEG stream to H.264 and pushes it over RTMP.
type ffmpegBroadcaster struct {
	bin       string
	streamURL string // ustreamer /stream
	ingestURL string // without the key
	key       string // secret: must never reach logs or the API
	bitrate   int    // video bits per second
}

// parseBitrate reads values like "4500k" or "6M".
func parseBitrate(v string) (int, error) {
	m := bitratePattern.FindStringSubmatch(v)
	if m == nil {
		return 0, fmt.Errorf("invalid bitrate %q (examples: 4500k, 6M)", v)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, err
	}
	return n * map[string]int{"k": 1_000, "M": 1_000_000}[m[2]], nil
}

func (b ffmpegBroadcaster) args() []string {
	rate := strconv.Itoa(b.bitrate)
	gop := strconv.Itoa(2 * streamFPS) // YouTube wants a keyframe every 2 s
	return []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-nostats", "-progress", "pipe:1",
		// MJPEG carries no timestamps: stamp frames as they arrive.
		"-rw_timeout", "15000000", "-use_wallclock_as_timestamps", "1", "-f", "mpjpeg", "-i", b.streamURL,
		// YouTube expects audio; send silence.
		"-re", "-f", "lavfi", "-i", "anullsrc=channel_layout=stereo:sample_rate=44100",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", "-r", strconv.Itoa(streamFPS),
		"-g", gop, "-keyint_min", gop,
		"-b:v", rate, "-maxrate", rate, "-bufsize", strconv.Itoa(2 * b.bitrate),
		"-c:a", "aac", "-b:a", "128k",
		"-f", "flv", "-y", strings.TrimRight(b.ingestURL, "/") + "/" + b.key,
	}
}

func (b ffmpegBroadcaster) redact(s string) string {
	return strings.ReplaceAll(s, b.key, "<key>")
}

// Run implements Broadcaster. Errors carry ffmpeg's last message, without the stream key.
func (b ffmpegBroadcaster) Run(ctx context.Context, progress func(frames int)) error {
	cmd := exec.CommandContext(ctx, b.bin, b.args()...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second // then kill

	lastMsg := ""
	stdout := &lineWriter{line: func(l string) {
		if v, ok := strings.CutPrefix(l, "frame="); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				progress(n)
			}
		}
	}}
	stderr := &lineWriter{line: func(l string) {
		lastMsg = b.redact(l)
		log.Printf("youtube: ffmpeg: %s", lastMsg)
	}}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	stderr.flush()
	if err == nil {
		return nil
	}
	if lastMsg != "" {
		return errors.New("ffmpeg: " + lastMsg)
	}
	return fmt.Errorf("ffmpeg: %s", b.redact(err.Error()))
}

// lineWriter hands over complete lines, so a secret is never split across two calls.
type lineWriter struct {
	buf  []byte
	line func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.emit(w.buf[:i])
		w.buf = w.buf[i+1:]
	}
}

func (w *lineWriter) flush() {
	w.emit(w.buf)
	w.buf = nil
}

func (w *lineWriter) emit(b []byte) {
	if l := strings.TrimSpace(string(b)); l != "" {
		w.line(l)
	}
}
