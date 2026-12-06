package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
)

// Server implements the share link API the Excalidraw app expects at
// VITE_APP_BACKEND_V2_GET_URL and VITE_APP_BACKEND_V2_POST_URL:
//
//	POST /api/v2/post/  body: encrypted scene  -> {"id": "<id>"}
//	GET  /api/v2/<id>                          -> encrypted scene
type Server struct {
	store      Store
	maxBytes   int64
	corsOrigin string
	log        *slog.Logger
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v2/post/{$}", s.handlePost)
	mux.HandleFunc("POST /api/v2/post", s.handlePost)
	mux.HandleFunc("GET /api/v2/{id}", s.handleGet)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	return s.cors(mux)
}

func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.corsOrigin != "" {
			w.Header().Set("Access-Control-Allow-Origin", s.corsOrigin)
			w.Header().Set("Vary", "Origin")
		}
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handlePost(w http.ResponseWriter, r *http.Request) {
	id, err := newID()
	if err != nil {
		s.fail(w, "generate id", err)
		return
	}

	body := http.MaxBytesReader(w, r.Body, s.maxBytes)
	if err := s.store.Put(id, body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			// The app looks at error_class to show its "too big" message.
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
				"error_class": "RequestTooLargeError",
			})
			return
		}
		s.fail(w, "store blob", err)
		return
	}

	s.log.Info("stored scene", "id", id)
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	rc, err := s.store.Get(r.PathValue("id"))
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "load blob", err)
		return
	}
	defer rc.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	if _, err := io.Copy(w, rc); err != nil {
		s.log.Warn("send blob", "err", err)
	}
}

func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	s.log.Error(what, "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{
		"error_class": "InternalError",
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
