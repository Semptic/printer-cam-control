package main

import (
	"encoding/json"
	"errors"
	"net/http"
)

// registerStreamingRoutes adds the YouTube live stream API.
func registerStreamingRoutes(mux *http.ServeMux, s *Service) {
	mux.HandleFunc("POST /api/youtube", guarded(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Action string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || (in.Action != "start" && in.Action != "stop") {
			http.Error(w, `action must be "start" or "stop"`, http.StatusBadRequest)
			return
		}
		err := s.SetStreaming(in.Action == "start")
		switch {
		case errors.Is(err, ErrStreamBusy), errors.Is(err, ErrNotStreaming):
			http.Error(w, err.Error(), http.StatusConflict)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadGateway)
		default:
			writeJSON(w, http.StatusOK, s.Status())
		}
	}))

	mux.HandleFunc("POST /api/autoyoutube", guarded(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Enabled *bool }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || in.Enabled == nil {
			http.Error(w, `body must be {"enabled": true|false}`, http.StatusBadRequest)
			return
		}
		if err := s.SetAutoStream(*in.Enabled); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, s.Status())
	}))
}
