package syncer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// LocalEntry is one scanned local path, relative to the sync root.
type LocalEntry struct {
	Path  string // slash-separated relative path
	IsDir bool
	Size  int64
	Mtime int64
}

// ScanTree walks root and returns all regular files and directories except
// ignored paths. Symlinks and special files are skipped.
func ScanTree(root string, ignore []string) (map[string]LocalEntry, error) {
	out := map[string]LocalEntry{}
	root = filepath.Clean(root)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		mode := info.Mode()
		if mode&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if ignored(ignore, rel, true) {
				return filepath.SkipDir
			}
			out[rel] = LocalEntry{Path: rel, IsDir: true, Mtime: info.ModTime().UnixMilli()}
			return nil
		}
		if !mode.IsRegular() {
			return nil
		}
		if isInternalTemp(rel) || ignored(ignore, rel, false) {
			return nil
		}
		out[rel] = LocalEntry{Path: rel, IsDir: false, Size: info.Size(), Mtime: info.ModTime().UnixMilli()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func ignored(patterns []string, rel string, isDir bool) bool {
	rel = strings.TrimPrefix(path.Clean("/"+rel), "/")
	for _, raw := range patterns {
		p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
		if p == "" {
			continue
		}
		p = strings.TrimPrefix(p, "./")
		candidates := []string{rel}
		if isDir {
			// A pattern like ".git/**" should prune the directory itself.
			candidates = append(candidates, rel+"/x")
		}
		for _, c := range candidates {
			if ok, _ := doublestar.Match(p, c); ok {
				return true
			}
			if !strings.Contains(p, "/") {
				if ok, _ := doublestar.Match(p, path.Base(rel)); ok {
					return true
				}
			}
		}
	}
	return false
}

// isInternalTemp reports whether rel is a resumable-download temp file.
func isInternalTemp(rel string) bool {
	base := path.Base(rel)
	return strings.HasSuffix(base, ".part") && strings.Contains(base, ".hsync-")
}

// HashFile returns the lowercase SHA-256 of a file.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HashBytes returns the lowercase SHA-256 of b.
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func localInfo(abs string) (exists bool, isDir bool, size, mtime int64, err error) {
	info, statErr := os.Stat(abs)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return false, false, 0, 0, nil
		}
		return false, false, 0, 0, statErr
	}
	return true, info.IsDir(), info.Size(), info.ModTime().UnixMilli(), nil
}

// ensureDir creates a directory if needed, returning an error when a file
// occupies the path.
func ensureDir(abs string) error {
	info, err := os.Stat(abs)
	if err == nil {
		if info.IsDir() {
			return nil
		}
		return fmt.Errorf("%s exists and is not a directory", abs)
	}
	if !os.IsNotExist(err) {
		return err
	}
	return os.MkdirAll(abs, 0o755)
}
