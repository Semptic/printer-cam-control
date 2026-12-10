package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// errCameraOffline means ustreamer answered with its "NO LIVE VIDEO" placeholder.
var errCameraOffline = errors.New("snapshot: camera offline")

// fetchSnapshot returns one live JPEG frame from ustreamer's /snapshot.
func fetchSnapshot(ctx context.Context, c *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("X-UStreamer-Online") == "false" {
		return nil, errCameraOffline
	}
	frame, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil || resp.StatusCode != http.StatusOK || len(frame) == 0 {
		return nil, fmt.Errorf("snapshot: %s", resp.Status)
	}
	return frame, nil
}
