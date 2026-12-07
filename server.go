package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
)

// Server implements the parts of the Excalidraw backends needed on-premise.
//
// Share link scenes, as expected at VITE_APP_BACKEND_V2_GET_URL and
// VITE_APP_BACKEND_V2_POST_URL:
//
//	POST /api/v2/post/  body: encrypted scene  -> {"id": "<id>"}
//	GET  /api/v2/<id>                          -> encrypted scene
//
// Files (images) of share links and collaboration rooms. The app stores them
// with the Firebase Storage SDK and loads them from firebasestorage.googleapis.com,
// so this is the subset of the Firebase Storage REST API the app uses:
//
//	POST /v0/b/<bucket>/o?name=<path>  multipart upload       -> object metadata
//	GET  /v0/b/<bucket>/o/<path>?alt=media                    -> file content
type Server struct {
	store          Store
	maxBytes       int64
	maxFileBytes   int64
	allowRoomFiles bool
	corsOrigin     string
	log            *slog.Logger
}

// filePathPattern matches the object paths the app uses for files:
// files/shareLinks/<scene id>/<file id> and files/rooms/<room id>/<file id>.
var filePathPattern = regexp.MustCompile(`^files/(shareLinks|rooms)/([A-Za-z0-9_-]{1,64})/([A-Za-z0-9_-]{1,64})$`)

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v2/post/{$}", s.handlePostScene)
	mux.HandleFunc("POST /api/v2/post", s.handlePostScene)
	mux.HandleFunc("GET /api/v2/{id}", s.handleGetScene)
	mux.HandleFunc("POST /v0/b/{bucket}/o", s.handleUploadFile)
	mux.HandleFunc("GET /v0/b/{bucket}/o/{object...}", s.handleGetFile)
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
			// The Firebase SDK sends several X-Firebase-* / X-Goog-* headers
			if h := r.Header.Get("Access-Control-Request-Headers"); h != "" {
				w.Header().Set("Access-Control-Allow-Headers", h)
			}
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- share link scenes -------------------------------------------------------

func (s *Server) handlePostScene(w http.ResponseWriter, r *http.Request) {
	id, err := newID()
	if err != nil {
		s.fail(w, "generate id", err)
		return
	}

	body := http.MaxBytesReader(w, r.Body, s.maxBytes)
	if _, err := s.store.Put(id, body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			// The app looks at error_class to show its "too big" message.
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
				"error_class": "RequestTooLargeError",
			})
			return
		}
		if errors.Is(err, ErrStorageFull) {
			// the app shows its generic "could not create shareable link"
			s.log.Warn("storage limit reached, scene rejected")
			writeJSON(w, http.StatusInsufficientStorage, map[string]string{
				"error_class": "StorageFullError",
			})
			return
		}
		s.fail(w, "store scene", err)
		return
	}

	s.log.Info("stored scene", "id", id)
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

func (s *Server) handleGetScene(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSceneID(id) {
		http.NotFound(w, r)
		return
	}
	s.serveBlob(w, r, id, "")
	// a link that is still opened should not expire
	s.store.Touch(id)
}

// --- files (Firebase Storage API subset) -------------------------------------

func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	m := filePathPattern.FindStringSubmatch(name)
	if m == nil {
		firebaseError(w, http.StatusForbidden, "path not allowed")
		return
	}
	kind, parent := m[1], m[2]

	switch kind {
	case "shareLinks":
		// only files of a stored scene: no uploads without a share link
		if !validSceneID(parent) || !s.store.Exists(parent) {
			firebaseError(w, http.StatusForbidden, "unknown share link")
			return
		}
	case "rooms":
		if !s.allowRoomFiles {
			firebaseError(w, http.StatusForbidden, "room files are disabled")
			return
		}
	}

	if r.Header.Get("X-Goog-Upload-Protocol") != "multipart" {
		firebaseError(w, http.StatusBadRequest, "only multipart uploads are supported")
		return
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/related" || params["boundary"] == "" {
		firebaseError(w, http.StatusBadRequest, "expected multipart/related")
		return
	}

	body := http.MaxBytesReader(w, r.Body, s.maxFileBytes)
	mr := multipart.NewReader(body, params["boundary"])

	// part 1: object metadata (JSON), only the content type is kept
	metaPart, err := mr.NextPart()
	if err != nil {
		s.uploadError(w, err)
		return
	}
	var meta struct {
		ContentType string `json:"contentType"`
	}
	if err := json.NewDecoder(io.LimitReader(metaPart, 64<<10)).Decode(&meta); err != nil {
		firebaseError(w, http.StatusBadRequest, "invalid metadata")
		return
	}

	// part 2: the (encrypted) file content
	dataPart, err := mr.NextPart()
	if err != nil {
		s.uploadError(w, err)
		return
	}
	size, err := s.store.Put(name, dataPart)
	if errors.Is(err, ErrExists) {
		// first write wins; the client only needs to know the file is there
		s.log.Info("file already stored", "name", name)
		writeJSON(w, http.StatusOK, objectMetadata(r.PathValue("bucket"), name, meta.ContentType, -1))
		return
	}
	if err != nil {
		s.uploadError(w, err)
		return
	}

	s.log.Info("stored file", "name", name, "size", size)
	writeJSON(w, http.StatusOK, objectMetadata(r.PathValue("bucket"), name, meta.ContentType, size))
}

func (s *Server) handleGetFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("object")
	if r.URL.Query().Get("alt") != "media" {
		firebaseError(w, http.StatusBadRequest, "only alt=media is supported")
		return
	}
	if !filePathPattern.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	// files never change once stored
	s.serveBlob(w, r, name, "public, max-age=31536000, immutable")
}

func (s *Server) uploadError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		firebaseError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	if errors.Is(err, ErrStorageFull) {
		s.log.Warn("storage limit reached, file rejected")
		firebaseError(w, http.StatusInsufficientStorage, "storage limit reached")
		return
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		firebaseError(w, http.StatusBadRequest, "incomplete multipart body")
		return
	}
	s.log.Error("store file", "err", err)
	firebaseError(w, http.StatusInternalServerError, "internal error")
}

func objectMetadata(bucket, name, contentType string, size int64) map[string]string {
	m := map[string]string{
		"bucket": bucket,
		"name":   name,
	}
	if contentType != "" {
		m["contentType"] = contentType
	}
	if size >= 0 {
		m["size"] = strconv.FormatInt(size, 10)
	}
	return m
}

// firebaseError answers in the error format of the Firebase Storage API.
func firebaseError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"code": status, "message": message},
	})
}

// --- helpers -----------------------------------------------------------------

func (s *Server) serveBlob(w http.ResponseWriter, r *http.Request, key, cacheControl string) {
	rc, err := s.store.Get(key)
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
	if cacheControl != "" {
		w.Header().Set("Cache-Control", cacheControl)
	}
	if _, err := io.Copy(w, rc); err != nil {
		s.log.Warn("send blob", "key", key, "err", err)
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
