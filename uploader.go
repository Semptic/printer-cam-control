package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const connectSnapshotURL = "https://connect.prusa3d.com/c/snapshot"

// UploadResult is the outcome of the latest upload attempt.
type UploadResult struct {
	At    time.Time
	OK    bool
	Error string
}

// Uploader pushes a JPEG snapshot from ustreamer to Prusa Connect.
type Uploader struct {
	snapshotURL string // ustreamer /snapshot
	endpoint    string // Prusa Connect snapshot endpoint
	token       string
	fingerprint string
	client      *http.Client

	mu   sync.Mutex
	last UploadResult
}

func NewUploader(snapshotURL, endpoint, token, fingerprint string) *Uploader {
	return &Uploader{snapshotURL: snapshotURL, endpoint: endpoint, token: token, fingerprint: fingerprint,
		client: &http.Client{Timeout: 30 * time.Second}}
}

// Once fetches one snapshot and uploads it.
func (u *Uploader) Once(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.snapshotURL, nil)
	if err != nil {
		return err
	}
	resp, err := u.client.Do(req)
	if err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	frame, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || len(frame) == 0 {
		return fmt.Errorf("snapshot: %s", resp.Status)
	}
	put, err := http.NewRequestWithContext(ctx, http.MethodPut, u.endpoint, bytes.NewReader(frame))
	if err != nil {
		return err
	}
	put.Header.Set("Token", u.token)
	put.Header.Set("Fingerprint", u.fingerprint)
	put.Header.Set("Content-Type", "image/jpg")
	r2, err := u.client.Do(put)
	if err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	defer r2.Body.Close()
	_, _ = io.Copy(io.Discard, r2.Body)
	if r2.StatusCode/100 != 2 {
		return fmt.Errorf("upload: %s", r2.Status)
	}
	return nil
}

// Run uploads every interval while shouldRun reports true, until ctx ends.
func (u *Uploader) Run(ctx context.Context, interval time.Duration, shouldRun func() bool) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !shouldRun() {
				continue
			}
			err := u.Once(ctx)
			res := UploadResult{At: time.Now(), OK: err == nil}
			if err != nil {
				res.Error = err.Error()
			}
			u.mu.Lock()
			u.last = res
			u.mu.Unlock()
		}
	}
}

func (u *Uploader) Last() UploadResult {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.last
}
