package syncer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"time"
)

// stat looks up a path relative to the sync root.
func (s *Syncer) stat(rel string) (exists bool, isDir bool, size, mtime int64, err error) {
	info, statErr := s.root.Stat(rel)
	if statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return false, false, 0, 0, nil
		}
		return false, false, 0, 0, statErr
	}
	return true, info.IsDir(), info.Size(), info.ModTime().UnixMilli(), nil
}

// hash returns the SHA-256 of a file relative to the sync root.
func (s *Syncer) hash(rel string) (string, error) {
	f, err := s.root.Open(rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return hashReader(f)
}

func hashReader(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ensureDir creates a directory relative to the sync root.
func (s *Syncer) ensureDir(rel string) error {
	if rel == "" || rel == "." {
		return nil
	}
	info, err := s.root.Stat(rel)
	if err == nil {
		if info.IsDir() {
			return nil
		}
		return fmt.Errorf("%s exists and is not a directory", rel)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return s.root.MkdirAll(rel, 0o755)
}

// remove deletes a path relative to the sync root.
func (s *Syncer) remove(rel string) error {
	err := s.root.Remove(rel)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Syncer) rename(oldRel, newRel string) error {
	return s.root.Rename(oldRel, newRel)
}

// removeEmptyParents deletes empty ancestor directories up to the root.
func (s *Syncer) removeEmptyParents(rel string) {
	dir := path.Dir(rel)
	for dir != "." && dir != "/" && dir != "" {
		f, err := s.root.Open(dir)
		if err != nil {
			return
		}
		entries, readErr := f.ReadDir(1)
		_ = f.Close()
		if readErr != nil || len(entries) > 0 {
			return
		}
		if s.root.Remove(dir) != nil {
			return
		}
		dir = path.Dir(dir)
	}
}

// copyFile copies src to dst relative to the sync root, preserving mtime.
func (s *Syncer) copyFile(src, dst string) error {
	in, err := s.root.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if dir := path.Dir(dst); dir != "." {
		if err := s.root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	out, err := s.root.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = s.root.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = s.root.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = s.root.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}

func mtimeOf(ms int64) time.Time {
	return time.UnixMilli(ms)
}
