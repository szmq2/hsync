package syncer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"time"

	"hsync/client-pc/internal/api"
	"hsync/client-pc/internal/pathutil"
	"hsync/client-pc/internal/state"
)

type versionConflictError struct {
	current *api.FileEntry
}

func (e *versionConflictError) Error() string {
	return fmt.Sprintf("version conflict for %s", pathOf(e.current))
}

type pathConflictError struct {
	current *api.FileEntry
}

func (e *pathConflictError) Error() string {
	return fmt.Sprintf("path conflict for %s", pathOf(e.current))
}

func pathOf(e *api.FileEntry) string {
	if e == nil {
		return "<unknown>"
	}
	return e.Path
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// uploadFile uploads one local file using chunked resumable upload. On
// version/path conflicts it returns typed errors handled by the caller.
func (s *Syncer) uploadFile(ctx context.Context, st *state.State, rel string, baseVersion int64) (*api.FileEntry, error) {
	if err := pathutil.ValidateRelative(rel); err != nil {
		return nil, fmt.Errorf("unsafe path %q: %w", rel, err)
	}
	exists, isDir, size, mtime, err := s.stat(rel)
	if err != nil {
		return nil, err
	}
	if !exists || isDir {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	hash, err := s.hash(rel)
	if err != nil {
		return nil, err
	}
	chunkSize := s.eng.chunk
	s.eng.hub.BeginTransfer(s.ss.ID, "upload", rel, size)
	defer s.eng.hub.EndTransfer(s.ss.ID, "upload", rel)

	var pending *state.UploadProgress
	if p := st.Uploads[rel]; p != nil &&
		p.Size == size && p.Mtime == mtime && p.Hash == hash &&
		p.BaseVersion == baseVersion && p.ChunkSize == chunkSize {
		pending = p
	}

	for attempt := 0; attempt < 3; attempt++ {
		var session *api.UploadSession
		if pending != nil {
			cur, getErr := s.eng.api.GetUpload(ctx, pending.UploadID)
			if getErr == nil && cur.Status == "open" {
				session = cur
			} else if getErr == nil && cur.Status == "completed" && cur.File != nil {
				delete(st.Uploads, rel)
				s.setUploaded(st, rel, *cur.File, size, mtime, hash)
				s.eng.hub.CountUpload(s.ss.ID, size)
				return cur.File, nil
			}
		}
		if session == nil {
			pending = &state.UploadProgress{
				UploadID: newUUID(), Path: rel, BaseVersion: baseVersion,
				Size: size, Mtime: mtime, Hash: hash, ChunkSize: chunkSize,
			}
			session, err = s.eng.api.CreateUpload(ctx, s.ss.ID, api.UploadCreateRequest{
				UploadID: pending.UploadID, Path: rel, BaseVersion: baseVersion,
				Size: size, Mtime: mtime, ChunkSize: chunkSize, ContentHash: hash,
			})
			if err != nil {
				return nil, s.mapUploadError(err)
			}
			pending.Received = append([]int(nil), session.ReceivedParts...)
			st.Uploads[rel] = pending
			s.save(st)
		}

		received := map[int]bool{}
		for _, i := range session.ReceivedParts {
			received[i] = true
		}
		if err := s.uploadParts(ctx, st, rel, session, received); err != nil {
			if api.IsCode(err, "upload_expired") || api.IsCode(err, "upload_aborted") {
				delete(st.Uploads, rel)
				pending = nil
				continue
			}
			return nil, s.mapUploadError(err)
		}

		entry, err := s.eng.api.CompleteUpload(ctx, session.UploadID, hash)
		if err != nil {
			mapped := s.mapUploadError(err)
			var vc *versionConflictError
			if errors.As(mapped, &vc) {
				delete(st.Uploads, rel)
				return nil, mapped
			}
			if api.IsCode(err, "upload_expired") || api.IsCode(err, "hash_mismatch") || api.IsCode(err, "upload_incomplete") {
				delete(st.Uploads, rel)
				pending = nil
				if api.IsCode(err, "hash_mismatch") {
					return nil, err
				}
				continue
			}
			return nil, mapped
		}
		if entry == nil {
			return nil, fmt.Errorf("complete upload returned no file entry")
		}
		delete(st.Uploads, rel)
		s.setUploaded(st, rel, *entry, size, mtime, hash)
		s.save(st)
		s.eng.hub.CountUpload(s.ss.ID, size)
		s.logf("[%s] uploaded %s (v%d, %d bytes)", s.ss.ID, rel, entry.Version, size)
		return entry, nil
	}
	return nil, fmt.Errorf("upload %s failed after retries", rel)
}

func (s *Syncer) setUploaded(st *state.State, rel string, e api.FileEntry, size, mtime int64, hash string) {
	st.Entries[rel] = &state.Entry{
		FileID: e.FileID, Kind: e.Kind, Version: e.Version,
		Size: e.Size, Mtime: e.Mtime, Hash: e.Hash(),
		LocalSize: size, LocalMtime: mtime, LocalHash: hash, Present: true,
	}
}

func (s *Syncer) mapUploadError(err error) error {
	if err == nil {
		return nil
	}
	if api.IsCode(err, "version_mismatch") {
		cur, _ := api.CurrentEntry(err)
		return &versionConflictError{current: cur}
	}
	if api.IsCode(err, "path_conflict") {
		cur, _ := api.CurrentEntry(err)
		return &pathConflictError{current: cur}
	}
	return err
}

func (s *Syncer) uploadParts(ctx context.Context, st *state.State, rel string, session *api.UploadSession, received map[int]bool) error {
	if session.Size <= 0 {
		return nil
	}
	f, err := s.root.Open(rel)
	if err != nil {
		return err
	}
	defer f.Close()

	count := int((session.Size + session.ChunkSize - 1) / session.ChunkSize)
	buf := make([]byte, session.ChunkSize)
	partSize := func(i int) int64 {
		offset := int64(i) * session.ChunkSize
		want := session.ChunkSize
		if remain := session.Size - offset; remain < want {
			want = remain
		}
		if want < 0 {
			return 0
		}
		return want
	}
	done := int64(0)
	for i := 0; i < count; i++ {
		if received[i] {
			done += partSize(i)
		}
	}
	s.eng.hub.ProgressTransfer(s.ss.ID, "upload", session.Path, done, session.Size)
	for i := 0; i < count; i++ {
		if received[i] {
			continue
		}
		offset := int64(i) * session.ChunkSize
		want := session.ChunkSize
		if remain := session.Size - offset; remain < want {
			want = remain
		}
		n, readErr := io.ReadFull(io.NewSectionReader(f, offset, want), buf[:want])
		if readErr != nil && readErr != io.ErrUnexpectedEOF {
			return readErr
		}
		data := buf[:n]
		if err := s.eng.api.PutPart(ctx, session.UploadID, i, data, HashBytes(data)); err != nil {
			return err
		}
		received[i] = true
		done += int64(n)
		s.eng.hub.ProgressTransfer(s.ss.ID, "upload", session.Path, done, session.Size)
		if p := st.Uploads[session.Path]; p != nil {
			p.Received = append(p.Received, i)
			s.save(st)
		}
	}
	return nil
}
