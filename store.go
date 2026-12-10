package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

type persisted struct {
	Auto       bool   `json:"auto"`
	Override   string `json:"override"`
	AutoRecord *bool  `json:"autoRecord,omitempty"` // nil: never chosen, defaults to on
	AutoStream *bool  `json:"autoStream,omitempty"` // nil: never chosen, defaults to off
	// ConnectUpload nil: never chosen, defaults to on.
	ConnectUpload *bool `json:"connectUpload,omitempty"`
}

// loadState returns ok=false when there is no state file yet.
func loadState(path string) (persisted, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return persisted{}, false, nil
	}
	if err != nil {
		return persisted{}, false, err
	}
	var p persisted
	if err := json.Unmarshal(b, &p); err != nil {
		return persisted{}, false, err
	}
	return p, true, nil
}

func saveState(path string, p persisted) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), ".state.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
