package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// Docker is the minimal slice of the Docker Engine API this service needs:
// inspect, start and stop of a fixed set of containers.
type Docker struct {
	client *http.Client
	base   string
}

// NewDockerSocket talks to the Engine over a unix socket.
func NewDockerSocket(path string) *Docker {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}
	return &Docker{client: &http.Client{Transport: tr, Timeout: 30 * time.Second}, base: "http://docker"}
}

// NewDockerHTTP talks to an Engine reachable over HTTP (used by tests).
func NewDockerHTTP(base string, c *http.Client) *Docker {
	return &Docker{client: c, base: base}
}

func (d *Docker) Running(ctx context.Context, name string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/containers/"+url.PathEscape(name)+"/json", nil)
	if err != nil {
		return false, err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("inspect %s: %s", name, resp.Status)
	}
	var out struct {
		State struct{ Running bool }
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, err
	}
	return out.State.Running, nil
}

func (d *Docker) post(ctx context.Context, name, action, query string) error {
	u := d.base + "/containers/" + url.PathEscape(name) + "/" + action + query
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	// 204 done, 304 already in that state.
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotModified {
		return fmt.Errorf("%s %s: %s", action, name, resp.Status)
	}
	return nil
}

func (d *Docker) Start(ctx context.Context, name string) error {
	return d.post(ctx, name, "start", "")
}

func (d *Docker) Stop(ctx context.Context, name string) error {
	return d.post(ctx, name, "stop", "?t=5")
}
