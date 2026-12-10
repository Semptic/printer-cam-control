package main

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"
)

var (
	ErrStreamBusy   = errors.New("already streaming")
	ErrNotStreaming = errors.New("not streaming")
	errStalled      = errors.New("no frames sent for too long")
)

// Broadcaster makes one attempt at sending the camera to the ingest server.
type Broadcaster interface {
	// Run sends until ctx ends or sending fails; progress is called with the number of frames sent so far.
	Run(ctx context.Context, progress func(frames int)) error
}

// StreamInfo describes the stream that is wanted right now.
type StreamInfo struct {
	Trigger string    // auto or manual
	State   string    // connecting, live or retrying
	Since   time.Time // when the stream was started
	Error   string    // why the last attempt failed; cleared once frames flow again
}

type streamSession struct {
	info   StreamInfo
	cancel context.CancelFunc
	done   chan struct{}
}

// Streamer keeps a live stream running: a failed or stalled attempt is retried until Stop.
type Streamer struct {
	out         Broadcaster
	stall       time.Duration // an attempt that sends no new frame for this long is aborted
	minBackoff  time.Duration
	maxBackoff  time.Duration
	stableAfter time.Duration // an attempt that lasted this long resets the backoff

	mu     sync.Mutex
	cur    *streamSession
	last   chan struct{} // closed once the previous session's process is gone
	closed bool
}

func NewStreamer(out Broadcaster) *Streamer {
	return &Streamer{out: out, stall: 30 * time.Second, minBackoff: 5 * time.Second, maxBackoff: time.Minute, stableAfter: time.Minute}
}

// Active returns the wanted stream, if any.
func (s *Streamer) Active() (StreamInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil {
		return StreamInfo{}, false
	}
	return s.cur.info, true
}

// Start begins streaming and returns at once.
func (s *Streamer) Start(trigger string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur != nil {
		return ErrStreamBusy
	}
	if s.closed {
		return errors.New("shutting down")
	}
	ctx, cancel := context.WithCancel(context.Background())
	sess := &streamSession{info: StreamInfo{Trigger: trigger, State: "connecting", Since: time.Now()},
		cancel: cancel, done: make(chan struct{})}
	previous := s.last
	s.cur, s.last = sess, sess.done
	go s.run(ctx, sess, previous)
	return nil
}

// Stop ends the stream; the returned channel closes once the sending process is gone.
func (s *Streamer) Stop() (<-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil {
		return nil, ErrNotStreaming
	}
	s.cur.cancel()
	done := s.cur.done
	s.cur = nil
	return done, nil
}

// Shutdown ends the stream for good and waits until the sending process is gone.
func (s *Streamer) Shutdown() {
	s.mu.Lock()
	s.closed = true
	last := s.last
	s.mu.Unlock()
	_, _ = s.Stop()
	if last != nil {
		<-last
	}
}

func (s *Streamer) set(sess *streamSession, state, errText string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.info.State, sess.info.Error = state, errText
}

func (s *Streamer) run(ctx context.Context, sess *streamSession, previous chan struct{}) {
	defer close(sess.done)
	if previous != nil {
		<-previous // never two senders on one stream key
	}
	backoff, lastErr := s.minBackoff, ""
	for ctx.Err() == nil {
		s.set(sess, "connecting", lastErr)
		started := time.Now()
		err := s.attempt(ctx, sess)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= s.stableAfter {
			backoff = s.minBackoff
		}
		lastErr = "stream ended unexpectedly"
		if err != nil {
			lastErr = err.Error()
		}
		log.Printf("youtube: %s (retry in %s)", lastErr, backoff)
		s.set(sess, "retrying", lastErr)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, s.maxBackoff)
	}
}

// attempt runs one broadcast and aborts it when it stops making progress.
func (s *Streamer) attempt(ctx context.Context, sess *streamSession) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := time.AfterFunc(s.stall, func() { cancel(errStalled) })
	defer watchdog.Stop()

	sent := 0
	err := s.out.Run(ctx, func(frames int) {
		if frames <= sent {
			return
		}
		if sent == 0 {
			log.Printf("youtube: live")
		}
		sent = frames
		watchdog.Reset(s.stall)
		s.set(sess, "live", "")
	})
	if errors.Is(context.Cause(ctx), errStalled) {
		return errStalled
	}
	return err
}
