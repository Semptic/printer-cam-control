package main

import (
	"context"
	"sync"
	"time"
)

// detailsMaxAge is how old the printer values on the page may get before they are read again.
const detailsMaxAge = 5 * time.Second

// PrinterDetails are the printer's live values as the page shows them.
type PrinterDetails struct {
	Telemetry
	Job     *JobProgress `json:"job,omitempty"`
	JobName string       `json:"jobName,omitempty"`
}

// detailCache keeps the latest values, so that open pages do not multiply the requests to the printer.
type detailCache struct {
	mu    sync.Mutex
	at    time.Time // when the latest read began
	value *PrinterDetails
	jobID int // the job that name belongs to
	name  string
}

func (c *detailCache) get() *PrinterDetails {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.value
}

// RefreshDetails reads the printer if the cached values are old. It is called while someone looks at
// the page; the lock is not held during the requests, so a slow printer blocks only one of them.
func (s *Service) RefreshDetails(ctx context.Context) {
	if s.printer == nil {
		return
	}
	c := &s.details
	c.mu.Lock()
	if s.now().Sub(c.at) < detailsMaxAge {
		c.mu.Unlock()
		return
	}
	c.at = s.now()
	jobID, name := c.jobID, c.name
	c.mu.Unlock()

	var value *PrinterDetails
	if st, err := s.printer.Status(ctx); err == nil && st.State != StateOffline {
		value = &PrinterDetails{Telemetry: st.Telemetry, Job: st.Job}
		if st.Job != nil {
			if st.Job.ID != jobID || name == "" {
				jobID, name = st.Job.ID, s.printer.JobName(ctx)
			}
			value.JobName = name
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.value, c.jobID, c.name = value, jobID, name
}
