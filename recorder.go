package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	playbackFPS    = 30 // a recording plays back at this rate; the capture interval sets the speed-up
	maxSnapFailure = 6  // consecutive failed snapshots before a recording ends by itself
)

var (
	idPattern       = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}$`)
	ErrRecordBusy   = errors.New("already recording")
	ErrNotRecording = errors.New("not recording")
	ErrNotFound     = errors.New("recording not found")
	ErrInUse        = errors.New("recording is still being written")
)

// Meta describes one recording; it is stored as meta.json next to video.mp4 and thumb.jpg.
type Meta struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Started time.Time  `json:"started"`
	Ended   *time.Time `json:"ended,omitempty"`
	Frames  int        `json:"frames"`
	Trigger string     `json:"trigger"` // auto or manual
	JobID   int        `json:"jobId,omitempty"`
	State   string     `json:"state"` // recording, processing, done, interrupted or failed
	Bytes   int64      `json:"bytes"`
	Seconds float64    `json:"seconds"` // playback length
}

type activeRec struct {
	meta   Meta
	sink   FrameSink
	cancel context.CancelFunc
	done   chan struct{}
	frames atomic.Int64
}

// Recorder records timelapses into dir/<id>/.
type Recorder struct {
	dir         string
	snapshotURL string
	client      *http.Client
	enc         Encoder
	interval    time.Duration
	now         func() time.Time
	// status reads the printer, to pick the thumbnail; nil: the first frame stays the thumbnail.
	status func(context.Context) (PrinterStatus, error)

	mu   sync.Mutex
	cur  *activeRec
	busy map[string]bool // finalizing: must not be deleted
}

func NewRecorder(dir, snapshotURL string, enc Encoder, interval time.Duration) *Recorder {
	return &Recorder{dir: dir, snapshotURL: snapshotURL, client: &http.Client{Timeout: 15 * time.Second},
		enc: enc, interval: interval, now: time.Now, busy: map[string]bool{}}
}

func (r *Recorder) path(id string, parts ...string) string {
	return filepath.Join(append([]string{r.dir, id}, parts...)...)
}

func (r *Recorder) writeMeta(m Meta) {
	b, _ := json.Marshal(m)
	tmp := r.path(m.ID, ".meta.tmp")
	if err := os.WriteFile(tmp, b, 0o640); err == nil {
		_ = os.Rename(tmp, r.path(m.ID, "meta.json"))
	} else {
		log.Printf("write meta: %v", err)
	}
}

// writeThumb replaces the thumbnail atomically, so it can be served while the recording runs.
func (r *Recorder) writeThumb(id string, frame []byte) error {
	tmp := r.path(id, ".thumb.tmp")
	if err := os.WriteFile(tmp, frame, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, r.path(id, "thumb.jpg"))
}

// Active returns the running recording, if any.
func (r *Recorder) Active() (Meta, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil {
		return Meta{}, false
	}
	m := r.cur.meta
	m.Frames = int(r.cur.frames.Load())
	m.Seconds = float64(m.Frames) / playbackFPS
	return m, true
}

// Start begins a new recording; name may be empty.
func (r *Recorder) Start(name, trigger string) (Meta, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil {
		return Meta{}, ErrRecordBusy
	}
	return r.create(name, trigger, 0)
}

// create starts a new recording; the caller holds r.mu and has checked that none runs.
func (r *Recorder) create(name, trigger string, jobID int) (Meta, error) {
	t := r.now()
	id := t.Format("20060102-150405")
	if err := os.MkdirAll(r.path(id), 0o750); err != nil {
		return Meta{}, err
	}
	if name == "" {
		name = t.Format("2006-01-02 15:04")
	}
	return r.begin(Meta{ID: id, Name: name, Started: t, Trigger: trigger, JobID: jobID})
}

// begin opens the encoder and starts capturing into m, which may already hold frames.
// The caller holds r.mu.
func (r *Recorder) begin(m Meta) (Meta, error) {
	sink, err := r.enc.Open(r.path(m.ID, "video.mp4"))
	if err != nil {
		return Meta{}, fmt.Errorf("start encoder: %w", err)
	}
	m.State, m.Ended = "recording", nil
	ctx, cancel := context.WithCancel(context.Background())
	rec := &activeRec{meta: m, sink: sink, cancel: cancel, done: make(chan struct{})}
	rec.frames.Store(int64(m.Frames))
	r.cur = rec
	r.writeMeta(rec.meta)
	go r.run(ctx, rec)
	return rec.meta, nil
}

// Stop ends the current recording; the returned channel closes once the video is finalized.
func (r *Recorder) Stop() (<-chan struct{}, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil {
		return nil, ErrNotRecording
	}
	r.cur.cancel()
	return r.cur.done, nil
}

func (r *Recorder) run(ctx context.Context, rec *activeRec) {
	defer close(rec.done)
	fails, wroteThumb := 0, isFile(r.path(rec.meta.ID, "thumb.jpg"))
	var picker thumbPicker
	grab := func() bool {
		frame, err := fetchSnapshot(ctx, r.client, r.snapshotURL)
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			picker.accept(PrinterStatus{}) // a gap: the print may be higher by the next frame
			if errors.Is(err, errCameraOffline) {
				return true // the camera stack runs but has no picture: skip the frame, keep recording
			}
			fails++
			return fails < maxSnapFailure
		}
		fails = 0
		if err := rec.sink.Write(frame); err != nil {
			log.Printf("recording %s: encoder: %v", rec.meta.ID, err)
			return false
		}
		// Read the printer after the frame: a low Z then also holds for the earlier picture.
		best := false
		if r.status != nil {
			st, err := r.status(ctx)
			if err != nil {
				st = PrinterStatus{}
			}
			best = picker.accept(st)
		}
		if best || !wroteThumb {
			if err := r.writeThumb(rec.meta.ID, frame); err != nil {
				log.Printf("recording %s: thumbnail: %v", rec.meta.ID, err)
			} else {
				wroteThumb = true
			}
		}
		progress := rec.meta
		progress.Frames = int(rec.frames.Add(1))
		r.writeMeta(progress) // so that a restart keeps the length
		return true
	}
	if grab() {
		t := time.NewTicker(r.interval)
		defer t.Stop()
	loop:
		for {
			select {
			case <-ctx.Done():
				break loop
			case <-t.C:
				if !grab() {
					break loop
				}
			}
		}
	}

	// Release the "recording" slot first so a new recording can start while this one is encoded.
	r.mu.Lock()
	r.cur = nil
	r.busy[rec.meta.ID] = true
	r.mu.Unlock()

	m := rec.meta
	m.Frames = int(rec.frames.Load())
	end := r.now()
	m.Ended, m.State = &end, "processing"
	r.writeMeta(m)
	if err := rec.sink.Close(); err != nil {
		log.Printf("recording %s: finalize: %v", m.ID, err)
	}
	m.State = "done"
	if m.Frames == 0 {
		m.State = "failed"
	}
	r.writeMeta(m)
	r.mu.Lock()
	delete(r.busy, m.ID)
	r.mu.Unlock()
}

func (r *Recorder) read(id string) (Meta, error) {
	b, err := os.ReadFile(r.path(id, "meta.json"))
	if err != nil {
		return Meta{}, err
	}
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return Meta{}, err
	}
	if st, err := os.Stat(r.path(id, "video.mp4")); err == nil {
		m.Bytes = st.Size()
	}
	m.Seconds = float64(m.Frames) / playbackFPS
	return m, nil
}

// List returns all recordings, newest first.
func (r *Recorder) List() []Meta {
	ents, _ := os.ReadDir(r.dir)
	out := []Meta{}
	for _, e := range ents {
		if !e.IsDir() || !idPattern.MatchString(e.Name()) {
			continue
		}
		m, err := r.read(e.Name())
		if err != nil {
			continue
		}
		if a, ok := r.Active(); ok && a.ID == m.ID {
			m = a
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out
}

// Delete removes a finished recording.
func (r *Recorder) Delete(id string) error {
	if !idPattern.MatchString(id) {
		return ErrNotFound
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if (r.cur != nil && r.cur.meta.ID == id) || r.busy[id] {
		return ErrInUse
	}
	if _, err := os.Stat(r.path(id)); err != nil {
		return ErrNotFound
	}
	return os.RemoveAll(r.path(id))
}

// File returns the path of a recording's file ("video.mp4" or "thumb.jpg") if it exists.
// While ffmpeg writes a part file, that is "video.mp4": it has the newest pictures.
func (r *Recorder) File(id, name string) (string, bool) {
	if !idPattern.MatchString(id) || (name != "video.mp4" && name != "thumb.jpg") {
		return "", false
	}
	p := r.path(id, name)
	if part := partPath(p); name == "video.mp4" && isFile(part) {
		return part, true
	}
	return p, isFile(p)
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// Recover finishes recordings that a restart or crash interrupted.
func (r *Recorder) Recover() {
	ents, _ := os.ReadDir(r.dir)
	for _, e := range ents {
		if !e.IsDir() || !idPattern.MatchString(e.Name()) {
			continue
		}
		m, err := r.read(e.Name())
		if err != nil || (m.State != "recording" && m.State != "processing") {
			continue
		}
		video := r.path(m.ID, "video.mp4")
		if m.Ended == nil {
			m.Ended = lastWritten(partPath(video), video) // before Recover removes the part
		}
		if err := r.enc.Recover(video); err != nil {
			log.Printf("recover %s: %v", m.ID, err)
		}
		m.State = "interrupted"
		r.writeMeta(m)
	}
}

// DiskUsage reports the bytes used by recordings and the free bytes on their volume.
func (r *Recorder) DiskUsage() (used, free int64) {
	_ = filepath.WalkDir(r.dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, e := d.Info(); e == nil {
				used += info.Size()
			}
		}
		return nil
	})
	return used, freeBytes(r.dir)
}
