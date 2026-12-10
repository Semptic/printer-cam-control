package main

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestInstallableAppAssets(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1")
	h := NewHandler(&Service{}, u, 10)

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}

	m := get("/manifest.webmanifest")
	if m.Code != 200 || m.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("manifest: %d %q", m.Code, m.Header().Get("Content-Type"))
	}
	var man struct {
		Display string `json:"display"`
		Icons   []struct {
			Src string `json:"src"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(m.Body.Bytes(), &man); err != nil || man.Display != "standalone" {
		t.Fatalf("manifest content: %v %+v", err, man)
	}
	for _, ic := range man.Icons {
		if r := get(ic.Src); r.Code != 200 || r.Header().Get("Content-Type") != "image/png" || r.Body.Len() == 0 {
			t.Errorf("icon %s: %d", ic.Src, r.Code)
		}
	}
	if r := get("/sw.js"); r.Code != 200 || r.Body.Len() == 0 {
		t.Errorf("sw.js: %d", r.Code)
	}
	if r := get("/apple-touch-icon.png"); r.Code != 200 {
		t.Errorf("apple-touch-icon: %d", r.Code)
	}
}
