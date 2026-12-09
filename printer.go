package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// PrusaLink reads the printer state from the PrusaLink v1 API.
type PrusaLink struct {
	base   string
	key    string
	client *http.Client
}

func NewPrusaLink(base, key string) *PrusaLink {
	return &PrusaLink{base: strings.TrimRight(base, "/"), key: key, client: &http.Client{Timeout: 8 * time.Second}}
}

// State returns the printer state in upper case, e.g. IDLE or PRINTING.
func (p *PrusaLink) State(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/api/v1/status", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-Api-Key", p.key)
	resp, err := p.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("prusalink status: %s", resp.Status)
	}
	var out struct {
		Printer struct{ State string } `json:"printer"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.Printer.State == "" {
		return "", fmt.Errorf("prusalink status has no printer.state")
	}
	return strings.ToUpper(out.Printer.State), nil
}
