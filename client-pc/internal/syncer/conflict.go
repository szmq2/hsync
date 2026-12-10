package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"hsync/client-pc/internal/state"
)

var deviceNameSanitizer = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// conflictCopyPattern matches "<stem> (conflict <device> <stamp>)[-N]<ext>".
var conflictCopyPattern = regexp.MustCompile(`^(.+?) \(conflict [^)]+\)(?:-\d+)?(\.[^./]*)?$`)

// ConflictOriginal returns the source path of a conflict copy, if rel looks
// like one produced by uploadConflictCopy.
func ConflictOriginal(rel string) (string, bool) {
	dir, base := path.Split(rel)
	m := conflictCopyPattern.FindStringSubmatch(base)
	if m == nil {
		return "", false
	}
	return dir + m[1] + m[2], true
}

func nowStamp() string {
	return time.Now().Format("20060102-150405")
}

func (s *Syncer) deviceLabel() string {
	name := deviceNameSanitizer.ReplaceAllString(s.eng.cfg.Device.Name, "_")
	name = strings.Trim(name, "._-")
	if name == "" {
		name = "device"
	}
	if len(name) > 32 {
		name = name[:32]
	}
	return name
}

// conflictPath builds "<stem> (conflict <device> <YYYYMMDD-HHMMSS>)[-N]<ext>".
func (s *Syncer) conflictPath(rel string, attempt int) string {
	dir, base := path.Split(rel)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	suffix := ""
	if attempt > 0 {
		suffix = fmt.Sprintf("-%d", attempt+1)
	}
	return fmt.Sprintf("%s%s (conflict %s %s)%s%s", dir, stem, s.deviceLabel(), nowStamp(), suffix, ext)
}

// uploadConflictCopy copies the local file to a new path and uploads that copy
// with base_version=0.
func (s *Syncer) uploadConflictCopy(ctx context.Context, st *state.State, rel string) (string, error) {
	src := s.abs(rel)
	for attempt := 0; attempt < 100; attempt++ {
		cpRel := s.conflictPath(rel, attempt)
		cpAbs := s.abs(cpRel)
		if _, err := os.Stat(cpAbs); err == nil {
			continue
		}
		if _, ok := st.Entries[cpRel]; ok {
			continue
		}
		if err := copyFile(src, cpAbs); err != nil {
			return "", err
		}
		_, err := s.uploadFile(ctx, st, cpRel, 0)
		var vc *versionConflictError
		var pc *pathConflictError
		if errors.As(err, &vc) || errors.As(err, &pc) {
			_ = os.Remove(cpAbs)
			continue
		}
		if err != nil {
			_ = os.Remove(cpAbs)
			return "", err
		}
		s.logf("[%s] conflict copy created: %s -> %s", s.ss.ID, rel, cpRel)
		s.eng.hub.AddConflict(s.ss.ID, rel, cpRel, time.Now())
		return cpRel, nil
	}
	return "", fmt.Errorf("could not allocate a conflict copy name for %s", rel)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if dir := filepath.Dir(dst); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}
