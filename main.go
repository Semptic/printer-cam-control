// printer-cam-control serves a printer camera stream with a start/stop page, switches the
// camera on and off with the printer state (PrusaLink) and uploads snapshots to Prusa Connect, records timelapses and streams to YouTube.
package main

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return d
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	log.Fatalf("%s: invalid duration %q", key, v)
	return 0
}

// envQuality reads an ffmpeg JPEG quality (2 to 31), or 0 for no compression.
func envQuality(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	if n, err := strconv.Atoi(v); err == nil && (n == 0 || n >= 2 && n <= 31) {
		return n
	}
	log.Fatalf("%s: invalid quality %q (0 or 2 to 31)", key, v)
	return 0
}

func main() {
	streamURL, err := url.Parse(env("STREAM_URL", "http://ustreamer:1984"))
	if err != nil {
		log.Fatalf("STREAM_URL: %v", err)
	}
	containers := strings.Split(env("CAMERA_CONTAINERS", "ustreamer"), ",")
	cfg := ServiceConfig{
		Camera:       NewCamera(NewDockerSocket(env("DOCKER_SOCKET", "/var/run/docker.sock")), containers),
		StatePath:    env("STATE_FILE", "/data/state.json"),
		Grace:        envDuration("IDLE_GRACE", 10*time.Minute),
		OfflineAfter: envDuration("OFFLINE_AFTER", 2*time.Minute),
		ActiveStates: strings.Split(strings.ToUpper(env("ACTIVE_STATES", "PRINTING,PAUSED,BUSY,ATTENTION")), ","),
	}
	if base, key := os.Getenv("PRUSALINK_URL"), os.Getenv("PRUSALINK_API_KEY"); base != "" && key != "" {
		cfg.Printer = NewPrusaLink(base, key)
	} else {
		log.Printf("PRUSALINK_URL/PRUSALINK_API_KEY not set: auto mode is off")
	}
	if tok, fp := os.Getenv("CONNECT_TOKEN"), os.Getenv("CONNECT_FINGERPRINT"); tok != "" && fp != "" {
		cfg.Uploader = NewUploader(strings.TrimRight(streamURL.String(), "/")+"/snapshot", env("CONNECT_URL", connectSnapshotURL), tok, fp)
	} else {
		log.Printf("CONNECT_TOKEN/CONNECT_FINGERPRINT not set: no upload to Prusa Connect")
	}
	if bin, err := exec.LookPath("ffmpeg"); err != nil {
		log.Printf("ffmpeg not found: recording is off")
	} else {
		dir := env("RECORD_DIR", "/data/recordings")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			log.Fatalf("RECORD_DIR: %v", err)
		}
		fps := playbackFPS
		cfg.Recorder = NewRecorder(dir, strings.TrimRight(streamURL.String(), "/")+"/snapshot",
			ffmpegEncoder{bin: bin, fps: fps}, envDuration("RECORD_INTERVAL", 10*time.Second))
		cfg.Recorder.Recover()
		cfg.RecordTail = envDuration("RECORD_TAIL", 2*time.Minute)
	}
	cfg.Streamer = newYouTubeStreamer(streamURL)
	cfg.StreamTail = envDuration("YOUTUBE_TAIL", 2*time.Minute)
	svc, err := NewService(cfg)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go svc.Run(ctx, envDuration("POLL_INTERVAL", 30*time.Second))
	if cfg.Uploader != nil {
		go cfg.Uploader.Run(ctx, envDuration("UPLOAD_INTERVAL", 10*time.Second), svc.ShouldUpload)
	}

	srv := &http.Server{Addr: env("LISTEN_ADDR", ":8080"), Handler: NewHandler(svc, streamURL, envQuality("LIVE_QUALITY", 10)), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sh)
	}()
	log.Printf("listening on %s", srv.Addr)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
	if cfg.Streamer != nil {
		cfg.Streamer.Shutdown() // don't leave ffmpeg publishing
	}
}

// newYouTubeStreamer returns nil when streaming is not configured or ffmpeg is missing.
func newYouTubeStreamer(streamURL *url.URL) *Streamer {
	key := os.Getenv("YOUTUBE_STREAM_KEY")
	if key == "" {
		return nil
	}
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		log.Printf("ffmpeg not found: YouTube streaming is off")
		return nil
	}
	bitrate, err := parseBitrate(env("YOUTUBE_BITRATE", "4500k"))
	if err != nil {
		log.Fatalf("YOUTUBE_BITRATE: %v", err)
	}
	return NewStreamer(ffmpegBroadcaster{bin: bin, streamURL: strings.TrimRight(streamURL.String(), "/") + "/stream",
		ingestURL: env("YOUTUBE_URL", youtubeIngestURL), key: key, bitrate: bitrate})
}
