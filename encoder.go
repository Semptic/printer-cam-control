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
	// Open starts a video that ends up at finalPath once the sink is closed. If a video is
	// already there, the new frames are appended to it.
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

// copyStreams runs ffmpeg without re-encoding and writes an MP4 with the index up front.
func (e ffmpegEncoder) copyStreams(out string, input ...string) error {
	args := append([]string{"-hide_banner", "-loglevel", "error", "-y"}, input...)
	msg, err := exec.Command(e.bin, append(args, "-c", "copy", "-movflags", "+faststart", out)...).CombinedOutput()
	if err != nil {
		_ = os.Remove(out)
		return fmt.Errorf("%v: %s", err, msg)
	}
	return nil
}

// finalize remuxes the fragmented file into the video, or appends it to the one already there.
func (e ffmpegEncoder) finalize(finalPath string) error {
	part := partPath(finalPath)
	tmp := filepath.Join(filepath.Dir(finalPath), ".remux.mp4")
	_, statErr := os.Stat(finalPath)
	resumed := statErr == nil
	if err := e.copyStreams(tmp, "-i", part); err != nil {
		if resumed {
			return keepApart(part, fmt.Errorf("remux failed: %w", err))
		}
		if rerr := os.Rename(part, finalPath); rerr != nil {
			return rerr
		}
		return fmt.Errorf("remux failed, kept the fragmented file: %w", err)
	}
	if resumed {
		if err := e.join(finalPath, tmp); err != nil {
			_ = os.Remove(tmp)
			return keepApart(part, fmt.Errorf("join failed: %w", err))
		}
		_ = os.Remove(tmp)
	} else if err := os.Rename(tmp, finalPath); err != nil {
		return err
	}
	return os.Remove(part)
}

// join appends the video next to finalPath to it. Both come from this encoder.
func (e ffmpegEncoder) join(finalPath, next string) error {
	dir := filepath.Dir(finalPath)
	list, joined := filepath.Join(dir, ".join.txt"), filepath.Join(dir, ".join.mp4")
	// names in the list are relative to it
	files := fmt.Sprintf("file '%s'\nfile '%s'\n", filepath.Base(finalPath), filepath.Base(next))
	if err := os.WriteFile(list, []byte(files), 0o640); err != nil {
		return err
	}
	defer os.Remove(list)
	if err := e.copyStreams(joined, "-f", "concat", "-safe", "0", "-i", list); err != nil {
		return err
	}
	return os.Rename(joined, finalPath)
}

// keepApart moves a segment that cannot be appended out of the way, so nothing overwrites it.
func keepApart(part string, cause error) error {
	name := fmt.Sprintf("segment-%d.mp4", time.Now().UnixNano())
	if err := os.Rename(part, filepath.Join(filepath.Dir(part), name)); err != nil {
		return err
	}
	return fmt.Errorf("%w; kept the new frames in %s", cause, name)
}

type ffmpegSink struct {
	enc   ffmpegEncoder
	cmd   *exec.Cmd
	stdin io.WriteCloser
	final string
	wrote bool
}

func (s *ffmpegSink) Write(jpeg []byte) error {
	_, err := s.stdin.Write(jpeg)
	s.wrote = s.wrote || err == nil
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
	if !s.wrote && isFile(s.final) {
		return os.RemoveAll(partPath(s.final)) // resumed, but no new picture arrived
	}
	return s.enc.finalize(s.final)
}
