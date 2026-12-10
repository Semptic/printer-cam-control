package main

import (
	"context"
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

//go:embed web
var webFS embed.FS

// NewHandler serves the page, the JSON API and ustreamer's picture: the live view, compressed to
// liveQuality (0: unchanged), and single snapshots.
func NewHandler(s *Service, streamURL *url.URL, liveQuality int) http.Handler {
	mux := http.NewServeMux()

	index, _ := webFS.ReadFile("web/index.html")
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(index)
	})

	// Static assets that make the page an installable app (PWA).
	for path, ctype := range map[string]string{
		"manifest.webmanifest":  "application/manifest+json",
		"sw.js":                 "text/javascript; charset=utf-8",
		"icon-192.png":          "image/png",
		"icon-512.png":          "image/png",
		"icon-maskable-512.png": "image/png",
		"apple-touch-icon.png":  "image/png",
	} {
		data, err := webFS.ReadFile("web/" + path)
		if err != nil {
			panic(err)
		}
		ctype := ctype
		mux.HandleFunc("GET /"+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", ctype)
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(data)
		})
	}

	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		s.RefreshDetails(r.Context())
		writeJSON(w, http.StatusOK, s.Status())
	})

	mux.HandleFunc("POST /api/camera", guarded(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Action string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || (in.Action != "start" && in.Action != "stop") {
			http.Error(w, `action must be "start" or "stop"`, http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := s.SetCamera(ctx, in.Action == "start"); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, s.Status())
	}))

	mux.HandleFunc("POST /api/auto", guarded(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Enabled *bool }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || in.Enabled == nil {
			http.Error(w, `body must be {"enabled": true|false}`, http.StatusBadRequest)
			return
		}
		if err := s.SetAuto(*in.Enabled); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, s.Status())
	}))

	mux.HandleFunc("POST /api/connectupload", guarded(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Enabled *bool }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || in.Enabled == nil {
			http.Error(w, `body must be {"enabled": true|false}`, http.StatusBadRequest)
			return
		}
		if err := s.SetConnectUpload(*in.Enabled); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, s.Status())
	}))

	registerRecordingRoutes(mux, s)
	registerStreamingRoutes(mux, s)

	proxy := httputil.NewSingleHostReverseProxy(streamURL)
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		http.Error(w, "camera stopped", http.StatusServiceUnavailable)
	}
	mux.Handle("GET /stream", liveStream(newFrameSource(streamURL.JoinPath("stream").String(), liveQuality)))
	mux.Handle("GET /snapshot", proxy)
	return mux
}

// guarded rejects cross-site writes: browsers cannot add this header to a
// cross-origin request without a CORS preflight, which this server never allows.
func guarded(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Requested-With") != "printer-cam-control" {
			http.Error(w, "missing X-Requested-With header", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
