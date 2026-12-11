package syncer

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"hsync/client-pc/internal/pathutil"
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
	if err := pathutil.ValidateRelative(rel); err != nil {
		return "", fmt.Errorf("unsafe path %q: %w", rel, err)
	}
	for attempt := 0; attempt < 100; attempt++ {
		cpRel := s.conflictPath(rel, attempt)
		if err := pathutil.ValidateRelative(cpRel); err != nil {
			return "", fmt.Errorf("unsafe conflict path %q: %w", cpRel, err)
		}
		if exists, _, _, _, err := s.stat(cpRel); err != nil {
			return "", err
		} else if exists {
			continue
		}
		if _, ok := st.Entries[cpRel]; ok {
			continue
		}
		if err := s.copyFile(rel, cpRel); err != nil {
			return "", err
		}
		_, err := s.uploadFile(ctx, st, cpRel, 0)
		var vc *versionConflictError
		var pc *pathConflictError
		if errors.As(err, &vc) || errors.As(err, &pc) {
			_ = s.remove(cpRel)
			continue
		}
		if err != nil {
			_ = s.remove(cpRel)
			return "", err
		}
		s.logf("[%s] conflict copy created: %s -> %s", s.ss.ID, rel, cpRel)
		s.eng.hub.AddConflict(s.ss.ID, rel, cpRel, time.Now())
		return cpRel, nil
	}
	return "", fmt.Errorf("could not allocate a conflict copy name for %s", rel)
}
