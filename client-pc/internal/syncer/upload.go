package syncer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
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

// uploadTarget is one local file ready to be uploaded.
type uploadTarget struct {
	rel         string
	baseVersion int64
	size        int64
	mtime       int64
	hash        string
}

// uploadJob is a planned upload executed by one worker.
type uploadJob struct {
	target  uploadTarget
	pending *state.UploadProgress
}

type uploadResult struct {
	job   *uploadJob
	entry *api.FileEntry
	err   error
}

func (s *Syncer) prepareUpload(rel string, baseVersion int64) (uploadTarget, error) {
	if err := pathutil.ValidateRelative(rel); err != nil {
		return uploadTarget{}, fmt.Errorf("unsafe path %q: %w", rel, err)
	}
	exists, isDir, size, mtime, err := s.stat(rel)
	if err != nil {
		return uploadTarget{}, err
	}
	if !exists || isDir {
		return uploadTarget{}, fmt.Errorf("%s is not a regular file", rel)
	}
	hash, err := s.hash(rel)
	if err != nil {
		return uploadTarget{}, err
	}
	return uploadTarget{rel: rel, baseVersion: baseVersion, size: size, mtime: mtime, hash: hash}, nil
}

func cloneUploadProgress(p *state.UploadProgress) *state.UploadProgress {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Received = append([]int(nil), p.Received...)
	return &cp
}

// uploadFile uploads one local file using chunked resumable upload. On
// version/path conflicts it returns typed errors handled by the caller.
func (s *Syncer) uploadFile(ctx context.Context, st *state.State, rel string, baseVersion int64) (*api.FileEntry, error) {
	target, err := s.prepareUpload(rel, baseVersion)
	if err != nil {
		return nil, err
	}
	var pending *state.UploadProgress
	if p := st.Uploads[rel]; p != nil &&
		p.Size == target.size && p.Mtime == target.mtime && p.Hash == target.hash &&
		p.BaseVersion == target.baseVersion && p.ChunkSize == s.eng.chunk {
		pending = cloneUploadProgress(p)
	}
	entry, err := s.runUpload(ctx, target, pending,
		func(p *state.UploadProgress) {
			s.stateMu.Lock()
			st.Uploads[rel] = cloneUploadProgress(p)
			saveErr := s.eng.state.Save(st)
			s.stateMu.Unlock()
			if saveErr != nil {
				s.eng.logf("[%s] save state: %v", s.ss.ID, saveErr)
			}
		},
		func() {
			s.stateMu.Lock()
			delete(st.Uploads, rel)
			saveErr := s.eng.state.Save(st)
			s.stateMu.Unlock()
			if saveErr != nil {
				s.eng.logf("[%s] save state: %v", s.ss.ID, saveErr)
			}
		},
	)
	if err != nil {
		return nil, err
	}
	if entry == nil {
		return nil, fmt.Errorf("complete upload returned no file entry")
	}
	s.stateMu.Lock()
	delete(st.Uploads, rel)
	s.setUploaded(st, rel, *entry, target.size, target.mtime, target.hash)
	saveErr := s.eng.state.Save(st)
	s.stateMu.Unlock()
	if saveErr != nil {
		s.eng.logf("[%s] save state: %v", s.ss.ID, saveErr)
	}
	s.eng.hub.CountUpload(s.ss.ID, target.size)
	s.logf("[%s] uploaded %s (v%d, %d bytes)", s.ss.ID, rel, entry.Version, target.size)
	return entry, nil
}

// runUpload performs the retryable upload protocol without touching the shared
// state map. Persistence is delegated to the callbacks, which lets callers run
// several files concurrently while keeping state writes serialized.
func (s *Syncer) runUpload(ctx context.Context, target uploadTarget, pending *state.UploadProgress, persist func(*state.UploadProgress), clear func()) (*api.FileEntry, error) {
	s.eng.hub.BeginTransfer(s.ss.ID, "upload", target.rel, target.size)
	defer s.eng.hub.EndTransfer(s.ss.ID, "upload", target.rel)

	for attempt := 0; attempt < 3; attempt++ {
		var session *api.UploadSession
		if pending != nil {
			cur, getErr := s.eng.api.GetUpload(ctx, pending.UploadID)
			if getErr == nil && cur.Status == "open" {
				session = cur
			} else if getErr == nil && cur.Status == "completed" && cur.File != nil {
				clear()
				return cur.File, nil
			}
		}
		if session == nil {
			pending = &state.UploadProgress{
				UploadID: newUUID(), Path: target.rel, BaseVersion: target.baseVersion,
				Size: target.size, Mtime: target.mtime, Hash: target.hash, ChunkSize: s.eng.chunk,
			}
			created, err := s.eng.api.CreateUpload(ctx, s.ss.ID, api.UploadCreateRequest{
				UploadID: pending.UploadID, Path: target.rel, BaseVersion: target.baseVersion,
				Size: target.size, Mtime: target.mtime, ChunkSize: s.eng.chunk, ContentHash: target.hash,
			})
			if err != nil {
				return nil, s.mapUploadError(err)
			}
			session = created
			pending.Received = append([]int(nil), session.ReceivedParts...)
			persist(pending)
		}

		received := map[int]bool{}
		for _, i := range session.ReceivedParts {
			received[i] = true
		}
		if err := s.uploadParts(ctx, session, received, func(i int) {
			pending.Received = append(pending.Received, i)
			persist(pending)
		}); err != nil {
			if api.IsCode(err, "upload_expired") || api.IsCode(err, "upload_aborted") {
				clear()
				pending = nil
				continue
			}
			return nil, s.mapUploadError(err)
		}

		entry, err := s.eng.api.CompleteUpload(ctx, session.UploadID, target.hash)
		if err != nil {
			mapped := s.mapUploadError(err)
			var vc *versionConflictError
			if errors.As(mapped, &vc) {
				clear()
				return nil, mapped
			}
			if api.IsCode(err, "upload_expired") || api.IsCode(err, "hash_mismatch") || api.IsCode(err, "upload_incomplete") {
				clear()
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
		clear()
		return entry, nil
	}
	return nil, fmt.Errorf("upload %s failed after retries", target.rel)
}

// uploadJobs uploads planned files with at most the configured number of
// concurrent workers. State entries are committed only after all workers stop,
// while resumable upload progress is persisted under stateMu.
func (s *Syncer) uploadJobs(ctx context.Context, st *state.State, jobs []*uploadJob) error {
	if len(jobs) == 0 {
		return nil
	}
	workers := s.eng.workers
	if workers < 1 {
		workers = 1
	}
	s.eng.hub.SetPendingUploads(s.ss.ID, len(jobs))
	defer s.eng.hub.SetPendingUploads(s.ss.ID, 0)

	ch := make(chan *uploadJob, len(jobs))
	for _, job := range jobs {
		ch <- job
	}
	close(ch)

	results := make(chan uploadResult, len(jobs))
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range ch {
				results <- s.runUploadJob(ctx, st, job)
				s.eng.hub.DecPendingUpload(s.ss.ID)
			}
		}()
	}
	wg.Wait()
	close(results)

	var conflicts []uploadResult
	var firstErr error
	for res := range results {
		if res.err == nil {
			s.stateMu.Lock()
			delete(st.Uploads, res.job.target.rel)
			s.setUploaded(st, res.job.target.rel, *res.entry, res.job.target.size, res.job.target.mtime, res.job.target.hash)
			saveErr := s.eng.state.Save(st)
			s.stateMu.Unlock()
			if saveErr != nil {
				s.eng.logf("[%s] save state: %v", s.ss.ID, saveErr)
			}
			s.eng.hub.CountUpload(s.ss.ID, res.job.target.size)
			s.logf("[%s] uploaded %s (v%d, %d bytes)", s.ss.ID, res.job.target.rel, res.entry.Version, res.job.target.size)
			continue
		}
		var vc *versionConflictError
		var pc *pathConflictError
		if errors.As(res.err, &vc) || errors.As(res.err, &pc) {
			conflicts = append(conflicts, res)
			continue
		}
		if firstErr == nil {
			firstErr = res.err
		}
	}

	for _, res := range conflicts {
		rel := res.job.target.rel
		var err error
		var vc *versionConflictError
		var pc *pathConflictError
		if errors.As(res.err, &vc) {
			err = s.resolveUploadConflict(ctx, st, rel, vc.current)
		} else if errors.As(res.err, &pc) {
			err = s.resolvePathConflict(ctx, st, rel, pc.current)
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Syncer) runUploadJob(ctx context.Context, st *state.State, job *uploadJob) uploadResult {
	rel := job.target.rel
	persist := func(p *state.UploadProgress) {
		s.stateMu.Lock()
		st.Uploads[rel] = cloneUploadProgress(p)
		saveErr := s.eng.state.Save(st)
		s.stateMu.Unlock()
		if saveErr != nil {
			s.eng.logf("[%s] save state: %v", s.ss.ID, saveErr)
		}
	}
	clear := func() {
		s.stateMu.Lock()
		delete(st.Uploads, rel)
		saveErr := s.eng.state.Save(st)
		s.stateMu.Unlock()
		if saveErr != nil {
			s.eng.logf("[%s] save state: %v", s.ss.ID, saveErr)
		}
	}
	entry, err := s.runUpload(ctx, job.target, cloneUploadProgress(job.pending), persist, clear)
	if err != nil {
		return uploadResult{job: job, err: err}
	}
	if entry == nil {
		return uploadResult{job: job, err: fmt.Errorf("complete upload returned no file entry")}
	}
	return uploadResult{job: job, entry: entry}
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

func (s *Syncer) uploadParts(ctx context.Context, session *api.UploadSession, received map[int]bool, onPart func(int)) error {
	if session.Size <= 0 {
		return nil
	}
	f, err := s.root.Open(session.Path)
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
		onPart(i)
	}
	return nil
}
