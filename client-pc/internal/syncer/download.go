package syncer

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"hsync/client-pc/internal/api"
	"hsync/client-pc/internal/state"
)

// progressWriter reports cumulative bytes roughly every 250ms.
type progressWriter struct {
	w      io.Writer
	done   int64
	total  int64
	last   time.Time
	report func(done int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.done += int64(n)
	if p.report != nil && time.Since(p.last) >= 250*time.Millisecond {
		p.last = time.Now()
		p.report(p.done)
	}
	return n, err
}

// download fetches one file version with Range resume, verifies the hash and
// atomically installs it.
func (s *Syncer) download(ctx context.Context, st *state.State, e api.FileEntry) error {
	if e.Kind != "file" {
		return fmt.Errorf("cannot download non-file %s", e.Path)
	}
	abs := s.abs(e.Path)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	s.eng.hub.BeginTransfer(s.ss.ID, "download", e.Path, e.Size)
	defer s.eng.hub.EndTransfer(s.ss.ID, "download", e.Path)
	tmp := state.DownloadTempPath(abs, e.FileID, e.Version)
	etag := fmt.Sprintf(`"f%d-v%d-%s"`, e.FileID, e.Version, e.Hash())

	for attempt := 0; attempt < 3; attempt++ {
		offset := int64(0)
		if info, err := os.Stat(tmp); err == nil {
			if info.Size() <= e.Size {
				offset = info.Size()
			} else {
				_ = os.Remove(tmp)
			}
		}
		if offset == e.Size && e.Size > 0 {
			if h, err := HashFile(tmp); err == nil && h == e.Hash() {
				return s.installDownloaded(st, e, tmp)
			}
			offset = 0
			_ = os.Remove(tmp)
		}

		flags := os.O_CREATE | os.O_WRONLY
		if offset > 0 {
			flags |= os.O_APPEND
		} else {
			flags |= os.O_TRUNC
		}
		f, err := os.OpenFile(tmp, flags, 0o600)
		if err != nil {
			return err
		}
		pw := &progressWriter{w: f, done: offset, total: e.Size, last: time.Now(), report: func(done int64) {
			s.eng.hub.ProgressTransfer(s.ss.ID, "download", e.Path, done, e.Size)
		}}
		res, err := s.eng.api.Download(ctx, s.ss.ID, e.FileID, e.Version, offset, etag, pw)
		closeErr := f.Close()
		if err != nil {
			_ = os.Remove(tmp)
			if api.IsCode(err, "version_not_current") {
				return errVersionNotCurrent
			}
			if api.IsCode(err, "range_not_satisfiable") {
				continue
			}
			return err
		}
		if closeErr != nil {
			_ = os.Remove(tmp)
			return closeErr
		}
		if res.Status == 200 && offset > 0 {
			// Server ignored Range; the temp file now contains duplicated data.
			_ = os.Remove(tmp)
			continue
		}
		h, err := HashFile(tmp)
		if err != nil {
			return err
		}
		if h != e.Hash() {
			_ = os.Remove(tmp)
			if attempt < 2 {
				continue
			}
			return fmt.Errorf("download %s: hash mismatch (got %s, want %s)", e.Path, h, e.Hash())
		}
		return s.installDownloaded(st, e, tmp)
	}
	return fmt.Errorf("download %s failed after retries", e.Path)
}

func (s *Syncer) installDownloaded(st *state.State, e api.FileEntry, tmp string) error {
	abs := s.abs(e.Path)
	if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmp, abs); err != nil {
		return err
	}
	mtime := time.UnixMilli(e.Mtime)
	_ = os.Chtimes(abs, mtime, mtime)
	size := e.Size
	localMtime := e.Mtime
	if info, err := os.Stat(abs); err == nil {
		size = info.Size()
		localMtime = info.ModTime().UnixMilli()
	}
	s.adoptLocal(st, e, size, localMtime, e.Hash())
	s.eng.hub.CountDownload(s.ss.ID, size)
	s.logf("[%s] downloaded %s (v%d, %d bytes)", s.ss.ID, e.Path, e.Version, size)
	return nil
}
