package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Retention configures which blobs Cleanup deletes. A zero duration keeps
// the blobs forever.
type Retention struct {
	// Scenes are deleted, together with their files, when they were not
	// stored or loaded for this long.
	Scenes time.Duration
	// Room files are deleted this long after their upload, unless the scene
	// of their room is still stored.
	RoomFiles time.Duration
	// Room scenes are deleted, together with their files, when they were not
	// saved or loaded for this long.
	Rooms time.Duration
}

// CleanupResult counts what one Cleanup run deleted.
type CleanupResult struct {
	Scenes, ShareLinkFileDirs, Rooms, RoomFiles, TempFiles int
	Freed, Used                                            int64
}

// tempFileMaxAge: temporary upload files older than this are left over from
// a crash or a lost connection.
const tempFileMaxAge = time.Hour

// Cleanup deletes expired scenes (with their files), share link files whose
// scene is gone, expired rooms (with their files), expired room files of
// rooms without a stored scene and stale temporary files. It also recounts
// the storage usage.
func (s *FileStore) Cleanup(ret Retention, now time.Time) (CleanupResult, error) {
	var res CleanupResult
	var errs []error

	// 1. scenes in the top level directory, and stale temp files there
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return res, err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // deleted in the meantime
		}
		p := filepath.Join(s.dir, e.Name())
		switch {
		case isTempFile(e.Name()) && now.Sub(info.ModTime()) > tempFileMaxAge:
			if s.remove(p, info.Size(), &res, &errs) {
				res.TempFiles++
			}
		case validSceneID(e.Name()) && ret.Scenes > 0 && now.Sub(info.ModTime()) > ret.Scenes:
			if s.remove(p, info.Size(), &res, &errs) {
				res.Scenes++
			}
		}
	}

	// 2. share link files: delete the files of every scene that is gone
	shareDir := filepath.Join(s.dir, "files", "shareLinks")
	dirs, err := os.ReadDir(shareDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	for _, d := range dirs {
		if !d.IsDir() || s.Exists(d.Name()) {
			continue
		}
		p := filepath.Join(shareDir, d.Name())
		info, err := d.Info()
		// a young directory may belong to an upload that is still running
		if err != nil || now.Sub(info.ModTime()) < tempFileMaxAge {
			continue
		}
		size := dirSize(p)
		if err := os.RemoveAll(p); err != nil {
			errs = append(errs, err)
			continue
		}
		res.ShareLinkFileDirs++
		res.Freed += size
	}

	// 3. room scenes, with their files
	roomDir := filepath.Join(s.dir, "files", "rooms")
	if ret.Rooms > 0 {
		rooms, err := os.ReadDir(filepath.Join(s.dir, "rooms"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		for _, e := range rooms {
			if !e.Type().IsRegular() || isTempFile(e.Name()) {
				continue
			}
			// hold the Replace lock, so a room saved right now is not deleted
			s.replaceMu.Lock()
			p := filepath.Join(s.dir, "rooms", e.Name())
			info, err := os.Stat(p)
			removed := err == nil && now.Sub(info.ModTime()) > ret.Rooms &&
				s.remove(p, info.Size(), &res, &errs)
			s.replaceMu.Unlock()
			if !removed {
				continue
			}
			res.Rooms++
			files := filepath.Join(roomDir, e.Name())
			size := dirSize(files)
			if err := os.RemoveAll(files); err != nil {
				errs = append(errs, err)
				continue
			}
			res.Freed += size
		}
	}

	// 4. room files by age, and stale temp files in all subdirectories
	// (the rooms directory included)
	for _, top := range []string{"files", "rooms"} {
		err = filepath.WalkDir(filepath.Join(s.dir, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			age := now.Sub(info.ModTime())
			switch {
			case isTempFile(d.Name()) && age > tempFileMaxAge:
				if s.remove(p, info.Size(), &res, &errs) {
					res.TempFiles++
				}
			case ret.RoomFiles > 0 && age > ret.RoomFiles && strings.HasPrefix(p, roomDir+string(filepath.Separator)) &&
				!s.Exists("rooms/"+filepath.Base(filepath.Dir(p))):
				// files of a room whose scene is still stored are kept with it
				if s.remove(p, info.Size(), &res, &errs) {
					res.RoomFiles++
				}
			}
			return nil
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	removeEmptyDirs(roomDir)

	// 5. recount, so the limit check stays accurate
	if used, err := s.usage(); err == nil {
		s.used.Store(used)
		res.Used = used
	} else {
		errs = append(errs, err)
	}
	return res, errors.Join(errs...)
}

func (s *FileStore) remove(p string, size int64, res *CleanupResult, errs *[]error) bool {
	if err := os.Remove(p); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			*errs = append(*errs, err)
		}
		return false
	}
	res.Freed += size
	return true
}

// usage sums up the size of all files below the data directory.
func (s *FileStore) usage() (int64, error) {
	var total int64
	err := filepath.WalkDir(s.dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // deleted while walking
			}
			return err
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total, err
}

func isTempFile(name string) bool {
	return strings.HasPrefix(name, ".upload-")
}

func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// removeEmptyDirs deletes the empty subdirectories (one level) of dir.
func removeEmptyDirs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			_ = os.Remove(filepath.Join(dir, e.Name())) // fails if not empty
		}
	}
}
