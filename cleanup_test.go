package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const day = 24 * time.Hour

func put(t *testing.T, s *FileStore, key, data string) {
	t.Helper()
	if _, err := s.Put(key, strings.NewReader(data)); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

// age sets the modification time of a stored key (or any path below the
// data dir) to d before now.
func age(t *testing.T, s *FileStore, rel string, d time.Duration) {
	t.Helper()
	ts := time.Now().Add(-d)
	if err := os.Chtimes(filepath.Join(s.dir, filepath.FromSlash(rel)), ts, ts); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupDeletesExpiredScenesWithFiles(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 0)
	oldScene := strings.Repeat("a", 32)
	newScene := strings.Repeat("b", 32)
	put(t, s, oldScene, "old")
	put(t, s, "files/shareLinks/"+oldScene+"/img", "12345")
	put(t, s, newScene, "new")
	put(t, s, "files/shareLinks/"+newScene+"/img", "12345")
	age(t, s, oldScene, 31*day)
	age(t, s, "files/shareLinks/"+oldScene, 31*day)

	res, err := s.Cleanup(Retention{Scenes: 30 * day}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.Scenes != 1 || res.ShareLinkFileDirs != 1 || res.Freed != 8 {
		t.Fatalf("result %+v", res)
	}
	if s.Exists(oldScene) || s.Exists("files/shareLinks/"+oldScene+"/img") {
		t.Fatal("expired scene or its files still exist")
	}
	if !s.Exists(newScene) || !s.Exists("files/shareLinks/"+newScene+"/img") {
		t.Fatal("current scene or its files were deleted")
	}
	if s.Used() != 3+5 {
		t.Fatalf("used %d", s.Used())
	}
}

func TestCleanupKeepsEverythingWithoutRetention(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 0)
	scene := strings.Repeat("a", 32)
	put(t, s, scene, "old")
	put(t, s, "files/rooms/room/img", "x")
	age(t, s, scene, 1000*day)
	age(t, s, "files/rooms/room/img", 1000*day)

	res, err := s.Cleanup(Retention{}, time.Now())
	if err != nil || res.Scenes+res.RoomFiles != 0 {
		t.Fatalf("result %+v, err %v", res, err)
	}
	if !s.Exists(scene) || !s.Exists("files/rooms/room/img") {
		t.Fatal("data deleted without retention")
	}
}

func TestTouchPostponesExpiry(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 0)
	scene := strings.Repeat("a", 32)
	put(t, s, scene, "x")
	age(t, s, scene, 31*day)

	s.Touch(scene) // the link was opened
	if res, _ := s.Cleanup(Retention{Scenes: 30 * day}, time.Now()); res.Scenes != 0 {
		t.Fatal("touched scene was deleted")
	}
}

func TestCleanupDeletesExpiredRoomFiles(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 0)
	put(t, s, "files/rooms/old/img", "x")
	put(t, s, "files/rooms/new/img", "x")
	age(t, s, "files/rooms/old/img", 8*day)

	res, err := s.Cleanup(Retention{RoomFiles: 7 * day}, time.Now())
	if err != nil || res.RoomFiles != 1 {
		t.Fatalf("result %+v, err %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "files", "rooms", "old")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("empty room directory was not removed")
	}
	if !s.Exists("files/rooms/new/img") {
		t.Fatal("current room file was deleted")
	}
}

func TestCleanupDeletesOrphanedShareLinkFiles(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 0)
	scene := strings.Repeat("c", 32)
	put(t, s, "files/shareLinks/"+scene+"/img", "x") // scene deleted by hand
	age(t, s, "files/shareLinks/"+scene, 2*time.Hour)

	res, err := s.Cleanup(Retention{}, time.Now())
	if err != nil || res.ShareLinkFileDirs != 1 {
		t.Fatalf("result %+v, err %v", res, err)
	}
}

func TestCleanupDeletesStaleTempFiles(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 0)
	put(t, s, "files/rooms/room/img", "x")
	for _, rel := range []string{".upload-1", "files/rooms/room/.upload-2"} {
		if err := os.WriteFile(filepath.Join(s.dir, filepath.FromSlash(rel)), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		age(t, s, rel, 2*time.Hour)
	}
	res, err := s.Cleanup(Retention{}, time.Now())
	if err != nil || res.TempFiles != 2 {
		t.Fatalf("result %+v, err %v", res, err)
	}
}

func TestStorageLimit(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewFileStore(dir, 10)
	put(t, s, strings.Repeat("a", 32), "0123456789") // reaches the limit

	if _, err := s.Put(strings.Repeat("b", 32), strings.NewReader("x")); !errors.Is(err, ErrStorageFull) {
		t.Fatalf("err %v, want ErrStorageFull", err)
	}

	// the usage of existing data is counted at start
	s2, _ := NewFileStore(dir, 10)
	if s2.Used() != 10 {
		t.Fatalf("used %d after restart", s2.Used())
	}
}

func TestStorageLimitResponses(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 3)
	srv := newServerWithStore(t, s)

	status, out := postScene(t, srv, []byte("abc")) // fills the storage
	if status != 200 {
		t.Fatalf("first scene: %d %v", status, out)
	}
	if status, out := postScene(t, srv, []byte("abc")); status != 507 || out["error_class"] != "StorageFullError" {
		t.Fatalf("second scene: %d %v", status, out)
	}
	if status, _ := uploadFile(t, srv, "files/rooms/room/img", []byte("x")); status != 507 {
		t.Fatalf("file: %d", status)
	}
}

func TestReplaceAllowsOnlyOneConcurrentWriter(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 0)
	etag, err := s.Replace("rooms/r", strings.NewReader("v1"), "")
	if err != nil {
		t.Fatal(err)
	}

	const writers = 20
	results := make(chan error, writers)
	for i := 0; i < writers; i++ {
		go func() {
			_, err := s.Replace("rooms/r", strings.NewReader("v2"), etag)
			results <- err
		}()
	}
	ok := 0
	for i := 0; i < writers; i++ {
		switch err := <-results; {
		case err == nil:
			ok++
		case !errors.Is(err, ErrConflict):
			t.Fatal(err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d writers succeeded, want 1", ok)
	}
	if s.Used() != 2 {
		t.Fatalf("used %d", s.Used())
	}
}

func TestReplaceStorageLimit(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 4)
	etag, err := s.Replace("rooms/r", strings.NewReader("1234"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Replace("rooms/r", strings.NewReader("12345"), etag); !errors.Is(err, ErrStorageFull) {
		t.Fatalf("growing: err %v, want ErrStorageFull", err)
	}
	// shrinking is allowed at the limit
	if _, err := s.Replace("rooms/r", strings.NewReader("12"), etag); err != nil {
		t.Fatalf("shrinking: %v", err)
	}
	if s.Used() != 2 {
		t.Fatalf("used %d", s.Used())
	}
}

func TestCleanupDeletesExpiredRoomsWithFiles(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 0)
	for _, room := range []string{"old", "new"} {
		if _, err := s.Replace("rooms/"+room, strings.NewReader("scene"), ""); err != nil {
			t.Fatal(err)
		}
		put(t, s, "files/rooms/"+room+"/img", "x")
	}
	age(t, s, "rooms/old", 31*day)

	res, err := s.Cleanup(Retention{Rooms: 30 * day}, time.Now())
	if err != nil || res.Rooms != 1 || res.Freed != 6 {
		t.Fatalf("result %+v, err %v", res, err)
	}
	if s.Exists("rooms/old") || s.Exists("files/rooms/old/img") {
		t.Fatal("expired room or its files still exist")
	}
	if !s.Exists("rooms/new") || !s.Exists("files/rooms/new/img") {
		t.Fatal("current room or its files were deleted")
	}
}

func TestCleanupKeepsFilesOfStoredRooms(t *testing.T) {
	s, _ := NewFileStore(t.TempDir(), 0)
	if _, err := s.Replace("rooms/kept", strings.NewReader("scene"), ""); err != nil {
		t.Fatal(err)
	}
	put(t, s, "files/rooms/kept/img", "x")
	age(t, s, "files/rooms/kept/img", 8*day)

	res, err := s.Cleanup(Retention{RoomFiles: 7 * day}, time.Now())
	if err != nil || res.RoomFiles != 0 {
		t.Fatalf("result %+v, err %v", res, err)
	}
	if !s.Exists("files/rooms/kept/img") {
		t.Fatal("file of a stored room was deleted")
	}
}
