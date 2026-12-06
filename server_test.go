package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newTestServer(t *testing.T, maxBytes int64) *httptest.Server {
	t.Helper()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{
		store:      store,
		maxBytes:   maxBytes,
		corsOrigin: "*",
		log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func post(t *testing.T, url string, body []byte) (int, map[string]string) {
	t.Helper()
	resp, err := http.Post(url, "", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

func TestRoundTrip(t *testing.T) {
	ts := newTestServer(t, 1024)
	payload := []byte{0x00, 0x01, 0xfe, 0xff, 'x'}

	status, out := post(t, ts.URL+"/api/v2/post/", payload)
	if status != http.StatusOK || !validID(out["id"]) {
		t.Fatalf("post: status %d, body %v", status, out)
	}

	resp, err := http.Get(ts.URL + "/api/v2/" + out["id"])
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
		t.Fatalf("get: status %d, body %v", resp.StatusCode, got)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("missing CORS header")
	}
}

func TestTooLarge(t *testing.T) {
	ts := newTestServer(t, 4)
	_, out := post(t, ts.URL+"/api/v2/post/", []byte("12345"))
	if out["error_class"] != "RequestTooLargeError" {
		t.Fatalf("got %v", out)
	}
}

func TestGetRejectsUnknownAndInvalidIDs(t *testing.T) {
	ts := newTestServer(t, 1024)
	for _, id := range []string{
		"0123456789abcdef0123456789abcdef", // valid format, not stored
		"..%2F..%2Fetc%2Fpasswd",
		"post",
	} {
		resp, err := http.Get(ts.URL + "/api/v2/" + id)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", id, resp.StatusCode)
		}
	}
}
