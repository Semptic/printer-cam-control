package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
)

// registerRecordingRoutes adds the recording API and the video/thumbnail downloads.
func registerRecordingRoutes(mux *http.ServeMux, s *Service) {
	if s.rec == nil {
		return
	}
	rec := s.rec

	mux.HandleFunc("GET /api/recordings", func(w http.ResponseWriter, _ *http.Request) {
		used, free := rec.DiskUsage()
		writeJSON(w, http.StatusOK, map[string]any{"items": rec.List(), "usedBytes": used, "freeBytes": free})
	})

	mux.HandleFunc("POST /api/record", guarded(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Action string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || (in.Action != "start" && in.Action != "stop") {
			http.Error(w, `action must be "start" or "stop"`, http.StatusBadRequest)
			return
		}
		err := s.SetRecording(in.Action == "start")
		switch {
		case errors.Is(err, ErrRecordBusy), errors.Is(err, ErrNotRecording):
			http.Error(w, err.Error(), http.StatusConflict)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadGateway)
		default:
			writeJSON(w, http.StatusOK, s.Status())
		}
	}))

	mux.HandleFunc("POST /api/autorecord", guarded(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Enabled *bool }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || in.Enabled == nil {
			http.Error(w, `body must be {"enabled": true|false}`, http.StatusBadRequest)
			return
		}
		if err := s.SetAutoRecord(*in.Enabled); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, s.Status())
	}))

	mux.HandleFunc("DELETE /api/recordings/{id}", guarded(func(w http.ResponseWriter, r *http.Request) {
		switch err := rec.Delete(r.PathValue("id")); {
		case errors.Is(err, ErrNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, ErrInUse):
			http.Error(w, err.Error(), http.StatusConflict)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))

	serve := func(file, ctype string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			p, ok := rec.File(id, file)
			if !ok {
				http.NotFound(w, r)
				return
			}
			f, err := os.Open(p)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			st, err := f.Stat()
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", ctype)
			if filepath.Base(p) != file {
				w.Header().Set("Cache-Control", "no-store") // still being written
			}
			if r.URL.Query().Get("download") == "1" {
				name := id + ".mp4"
				if m, err := rec.read(id); err == nil && m.Name != "" {
					name = m.Name + "-" + id + ".mp4"
				}
				w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
			}
			w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
			http.ServeContent(w, r, file, st.ModTime(), f) // handles Range requests, so the player can seek
		}
	}
	mux.HandleFunc("GET /recordings/{id}/video.mp4", serve("video.mp4", "video/mp4"))
	mux.HandleFunc("GET /recordings/{id}/thumb.jpg", serve("thumb.jpg", "image/jpeg"))
}
