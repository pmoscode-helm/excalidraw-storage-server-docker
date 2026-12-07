package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func newTestServer(t *testing.T, maxBytes, maxFileBytes int64) *httptest.Server {
	t.Helper()
	store, err := NewFileStore(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return startServer(t, store, maxBytes, maxFileBytes)
}

func newServerWithStore(t *testing.T, store Store) *httptest.Server {
	t.Helper()
	return startServer(t, store, 1024, 1024)
}

func startServer(t *testing.T, store Store, maxBytes, maxFileBytes int64) *httptest.Server {
	t.Helper()
	srv := &Server{
		store:          store,
		maxBytes:       maxBytes,
		maxFileBytes:   maxFileBytes,
		allowRoomFiles: true,
		allowRooms:     true,
		corsOrigin:     "*",
		log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func decode(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func postScene(t *testing.T, ts *httptest.Server, body []byte) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(ts.URL+"/api/v2/post/", "", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, decode(t, resp)
}

func get(t *testing.T, url string) (int, []byte, http.Header) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body, resp.Header
}

// uploadFile sends a request like the Firebase Storage SDK's uploadBytes.
func uploadFile(t *testing.T, ts *httptest.Server, name string, data []byte) (int, map[string]any) {
	t.Helper()
	const boundary = "1234567890"
	body := "--" + boundary + "\r\n" +
		"Content-Type: application/json; charset=utf-8\r\n\r\n" +
		`{"name":"` + name + `","fullPath":"` + name + `","size":` + "1" + `,"contentType":"application/octet-stream","cacheControl":"public, max-age=31536000"}` +
		"\r\n--" + boundary + "\r\n" +
		"Content-Type: application/octet-stream\r\n\r\n" +
		string(data) +
		"\r\n--" + boundary + "--"

	req, _ := http.NewRequest(http.MethodPost,
		ts.URL+"/v0/b/my-bucket.appspot.com/o?name="+url.QueryEscape(name),
		strings.NewReader(body))
	req.Header.Set("X-Goog-Upload-Protocol", "multipart")
	req.Header.Set("Content-Type", "multipart/related; boundary="+boundary)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, decode(t, resp)
}

// fileURL is built like loadFilesFromFirebase does it.
func fileURL(ts *httptest.Server, name string) string {
	return ts.URL + "/v0/b/my-bucket.appspot.com/o/" + url.PathEscape(name) + "?alt=media"
}

func TestSceneRoundTrip(t *testing.T) {
	ts := newTestServer(t, 1024, 1024)
	payload := []byte{0x00, 0x01, 0xfe, 0xff, 'x'}

	status, out := postScene(t, ts, payload)
	id, _ := out["id"].(string)
	if status != http.StatusOK || !validSceneID(id) {
		t.Fatalf("post: status %d, body %v", status, out)
	}

	status, got, header := get(t, ts.URL+"/api/v2/"+id)
	if status != http.StatusOK || !bytes.Equal(got, payload) {
		t.Fatalf("get: status %d, body %v", status, got)
	}
	if header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("missing CORS header")
	}
}

func TestSceneTooLarge(t *testing.T) {
	ts := newTestServer(t, 4, 1024)
	_, out := postScene(t, ts, []byte("12345"))
	if out["error_class"] != "RequestTooLargeError" {
		t.Fatalf("got %v", out)
	}
}

func TestGetSceneRejectsUnknownAndInvalidIDs(t *testing.T) {
	ts := newTestServer(t, 1024, 1024)
	for _, id := range []string{
		"0123456789abcdef0123456789abcdef", // valid format, not stored
		"..%2F..%2Fetc%2Fpasswd",
		"post",
		"files",
	} {
		if status, _, _ := get(t, ts.URL+"/api/v2/"+id); status != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", id, status)
		}
	}
}

func TestShareLinkFileRoundTrip(t *testing.T) {
	ts := newTestServer(t, 1024, 1024)
	_, out := postScene(t, ts, []byte("scene"))
	name := "files/shareLinks/" + out["id"].(string) + "/0a1b2c3d4e5f60718293a4b5c6d7e8f901234567"
	data := []byte{0x00, '\r', '\n', '-', '-', 0xff}

	status, meta := uploadFile(t, ts, name, data)
	if status != http.StatusOK || meta["name"] != name || meta["size"] != "6" {
		t.Fatalf("upload: status %d, body %v", status, meta)
	}

	status, got, header := get(t, fileURL(ts, name))
	if status != http.StatusOK || !bytes.Equal(got, data) {
		t.Fatalf("get: status %d, body %v", status, got)
	}
	if !strings.Contains(header.Get("Cache-Control"), "immutable") {
		t.Fatalf("Cache-Control %q", header.Get("Cache-Control"))
	}

	// files are never overwritten, but a second upload still succeeds
	if status, _ := uploadFile(t, ts, name, []byte("other")); status != http.StatusOK {
		t.Fatalf("second upload: status %d", status)
	}
	if _, got, _ := get(t, fileURL(ts, name)); !bytes.Equal(got, data) {
		t.Fatalf("file was overwritten: %v", got)
	}
}

func TestRoomFile(t *testing.T) {
	ts := newTestServer(t, 1024, 1024)
	name := "files/rooms/0123456789abcdef0123/someFileId_with-nanoid-chars"
	if status, out := uploadFile(t, ts, name, []byte("img")); status != http.StatusOK {
		t.Fatalf("upload: status %d, body %v", status, out)
	}
	if status, got, _ := get(t, fileURL(ts, name)); status != http.StatusOK || string(got) != "img" {
		t.Fatalf("get: status %d, body %q", status, got)
	}
}

func TestFileUploadIsRestricted(t *testing.T) {
	ts := newTestServer(t, 1024, 1024)
	for _, name := range []string{
		"files/shareLinks/0123456789abcdef0123456789abcdef/abc", // scene doesn't exist
		"files/shareLinks/notascene/abc",
		"migrations/scenes/abc",
		"files/rooms/../../etc/passwd",
		"files/rooms/abc",
	} {
		if status, _ := uploadFile(t, ts, name, []byte("x")); status != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, status)
		}
	}
}

func TestFileTooLarge(t *testing.T) {
	ts := newTestServer(t, 1024, 400)
	name := "files/rooms/room/file"
	status, out := uploadFile(t, ts, name, bytes.Repeat([]byte("x"), 500))
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, body %v", status, out)
	}
	if status, _, _ := get(t, fileURL(ts, name)); status != http.StatusNotFound {
		t.Fatalf("partial file stored: status %d", status)
	}
}

func TestGetFileRequiresAltMedia(t *testing.T) {
	ts := newTestServer(t, 1024, 1024)
	status, _, _ := get(t, ts.URL+"/v0/b/bucket/o/"+url.PathEscape("files/rooms/a/b"))
	if status != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", status)
	}
}

func TestPreflightAllowsRequestedHeaders(t *testing.T) {
	ts := newTestServer(t, 1024, 1024)
	req, _ := http.NewRequest(http.MethodOptions, ts.URL+"/v0/b/bucket/o?name=x", nil)
	req.Header.Set("Origin", "https://excalidraw.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type,x-firebase-storage-version,x-goog-upload-protocol")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Headers"); !strings.Contains(got, "x-goog-upload-protocol") {
		t.Fatalf("Access-Control-Allow-Headers %q", got)
	}
}

// putRoom saves a room scene; header is "If-Match" or "If-None-Match".
func putRoom(t *testing.T, ts *httptest.Server, id string, body []byte, header, value string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v2/rooms/"+id, bytes.NewReader(body))
	if header != "" {
		req.Header.Set(header, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("ETag")
}

func TestRoomRoundTrip(t *testing.T) {
	ts := newTestServer(t, 1024, 1024)
	const room = "0123456789abcdef0123"

	if status, _, _ := get(t, ts.URL+"/api/v2/rooms/"+room); status != http.StatusNotFound {
		t.Fatalf("unknown room: status %d", status)
	}
	if status, _ := putRoom(t, ts, room, []byte("v1"), "", ""); status != http.StatusPreconditionRequired {
		t.Fatalf("put without precondition: status %d", status)
	}

	status, etag1 := putRoom(t, ts, room, []byte("v1"), "If-None-Match", "*")
	if status != http.StatusNoContent || etag1 == "" {
		t.Fatalf("create: status %d, etag %q", status, etag1)
	}
	// someone else created the room in the meantime
	if status, _ := putRoom(t, ts, room, []byte("other"), "If-None-Match", "*"); status != http.StatusPreconditionFailed {
		t.Fatalf("second create: status %d", status)
	}

	status, got, header := get(t, ts.URL+"/api/v2/rooms/"+room)
	if status != http.StatusOK || string(got) != "v1" || header.Get("ETag") != etag1 {
		t.Fatalf("get: status %d, body %q, etag %q", status, got, header.Get("ETag"))
	}
	if header.Get("Cache-Control") != "no-store" || header.Get("Access-Control-Expose-Headers") != "ETag" {
		t.Fatalf("headers %v", header)
	}

	status, etag2 := putRoom(t, ts, room, []byte("v2"), "If-Match", etag1)
	if status != http.StatusNoContent || etag2 == etag1 {
		t.Fatalf("update: status %d, etag %q", status, etag2)
	}
	// a save based on the old version must be refused
	if status, _ := putRoom(t, ts, room, []byte("lost"), "If-Match", etag1); status != http.StatusPreconditionFailed {
		t.Fatalf("stale update: status %d", status)
	}
	if _, got, _ := get(t, ts.URL+"/api/v2/rooms/"+room); string(got) != "v2" {
		t.Fatalf("body %q", got)
	}
}

func TestRoomTooLarge(t *testing.T) {
	ts := newTestServer(t, 4, 1024)
	const room = "0123456789abcdef0123"
	if status, _ := putRoom(t, ts, room, []byte("12345"), "If-None-Match", "*"); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d", status)
	}
	if status, _, _ := get(t, ts.URL+"/api/v2/rooms/"+room); status != http.StatusNotFound {
		t.Fatalf("partial room stored: status %d", status)
	}
}

func TestRoomInvalidID(t *testing.T) {
	ts := newTestServer(t, 1024, 1024)
	for _, id := range []string{"..", "a.b", strings.Repeat("a", 65)} {
		if status, _ := putRoom(t, ts, id, []byte("x"), "If-None-Match", "*"); status != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", id, status)
		}
	}
}

func TestRoomsDisabled(t *testing.T) {
	store, _ := NewFileStore(t.TempDir(), 0)
	srv := &Server{store: store, maxBytes: 1024, maxFileBytes: 1024,
		log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	if status, _ := putRoom(t, ts, "room", []byte("x"), "If-None-Match", "*"); status != http.StatusForbidden {
		t.Fatalf("put: status %d", status)
	}
	if status, _, _ := get(t, ts.URL+"/api/v2/rooms/room"); status != http.StatusNotFound {
		t.Fatalf("get: status %d", status)
	}
}
