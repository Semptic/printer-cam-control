package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Encoder turns a slow series of JPEG snapshots into one MP4 (a timelapse).
type Encoder interface {
	// Open starts a new video that ends up at finalPath once the sink is closed.
	Open(finalPath string) (FrameSink, error)
	// Recover finishes a video that a crash left half written (best effort).
	Recover(finalPath string) error
}

// FrameSink receives JPEG frames; Close finalizes the file.
type FrameSink interface {
	Write(jpeg []byte) error
	Close() error
}

// ffmpegEncoder pipes frames into ffmpeg as they arrive, so no frames pile up on disk.
// While recording the file is a fragmented MP4 (playable while it grows, and even if the process
// dies); every frame is its own fragment and encoding is single-threaded, so the file trails the
// camera by only a dozen frames. Close
// remuxes it into a normal MP4 with the index up front (instant seeking, known duration).
type ffmpegEncoder struct {
	bin string
	fps int
}

func partPath(finalPath string) string {
	return strings.TrimSuffix(finalPath, ".mp4") + ".part.mp4"
}

func (e ffmpegEncoder) Open(finalPath string) (FrameSink, error) {
	cmd := exec.Command(e.bin, "-hide_banner", "-loglevel", "error",
		"-probesize", "32", "-analyzeduration", "0", "-threads", "1",
		"-f", "image2pipe", "-framerate", fmt.Sprint(e.fps), "-c:v", "mjpeg", "-i", "-",
		"-threads", "1", "-flush_packets", "1",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "26", "-pix_fmt", "yuv420p", "-g", fmt.Sprint(e.fps),
		"-movflags", "frag_every_frame+empty_moov+default_base_moof", "-y", partPath(finalPath))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &ffmpegSink{enc: e, cmd: cmd, stdin: stdin, final: finalPath}, nil
}

func (e ffmpegEncoder) Recover(finalPath string) error {
	if _, err := os.Stat(partPath(finalPath)); err != nil {
		return nil
	}
	return e.finalize(finalPath)
}

// finalize remuxes the fragmented file; if that fails the fragmented file is kept as the video.
func (e ffmpegEncoder) finalize(finalPath string) error {
	part := partPath(finalPath)
	tmp := filepath.Join(filepath.Dir(finalPath), ".remux.mp4")
	out, err := exec.Command(e.bin, "-hide_banner", "-loglevel", "error", "-y", "-i", part,
		"-c", "copy", "-movflags", "+faststart", tmp).CombinedOutput()
	if err != nil {
		_ = os.Remove(tmp)
		if rerr := os.Rename(part, finalPath); rerr != nil {
			return rerr
		}
		return fmt.Errorf("remux failed, kept the fragmented file: %v: %s", err, out)
	}
	if err := os.Rename(tmp, finalPath); err != nil {
		return err
	}
	return os.Remove(part)
}

type ffmpegSink struct {
	enc   ffmpegEncoder
	cmd   *exec.Cmd
	stdin io.WriteCloser
	final string
}

func (s *ffmpegSink) Write(jpeg []byte) error {
	_, err := s.stdin.Write(jpeg)
	return err
}

func (s *ffmpegSink) Close() error {
	_ = s.stdin.Close()
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(3 * time.Minute):
		_ = s.cmd.Process.Kill()
		<-done
	}
	return s.enc.finalize(s.final)
}
