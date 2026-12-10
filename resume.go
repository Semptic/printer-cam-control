package main

import (
	"os"
	"time"
)

// resumeWindow limits how old a recording may be to be continued: PrusaLink's job IDs can
// start over, so an ID alone does not identify a print for ever.
const resumeWindow = 24 * time.Hour

// StartJob begins the auto recording of a print. If the last auto recording belongs to the same
// job, because a restart or an outage cut it off, it is continued instead.
func (r *Recorder) StartJob(name string, jobID int) (Meta, error) {
	prev, found := r.lastAuto()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil {
		return Meta{}, ErrRecordBusy
	}
	if found && r.sameJob(prev, name, jobID) {
		if r.busy[prev.ID] {
			return Meta{}, ErrInUse // still being finalized: the next poll continues it
		}
		// Without a finished video, a new segment would overwrite what is left in the part file.
		if isFile(r.path(prev.ID, "video.mp4")) {
			return r.begin(prev)
		}
	}
	return r.create(name, "auto", jobID)
}

func (r *Recorder) lastAuto() (Meta, bool) {
	for _, m := range r.List() { // newest first
		if m.Trigger == "auto" {
			return m, true
		}
	}
	return Meta{}, false
}

// sameJob reports whether m is an earlier part of this job that can be continued.
func (r *Recorder) sameJob(m Meta, name string, jobID int) bool {
	if jobID == 0 || m.JobID != jobID || (name != "" && m.Name != name) {
		return false
	}
	return m.State != "failed" && m.Ended != nil && r.now().Sub(*m.Ended) <= resumeWindow
}

// lastWritten is the modification time of the first of the files that exists, or nil.
func lastWritten(paths ...string) *time.Time {
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			t := st.ModTime()
			return &t
		}
	}
	return nil
}
