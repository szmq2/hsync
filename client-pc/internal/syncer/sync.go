package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"hsync/client-pc/internal/api"
	"hsync/client-pc/internal/pathutil"
	"hsync/client-pc/internal/state"
)

var (
	errCursorExpired     = errors.New("cursor expired")
	errVersionNotCurrent = errors.New("version not current")
)

func (s *Syncer) logf(format string, args ...any) {
	s.eng.logf(format, args...)
}

// drainChanges advances the cursor for upload_only sync sets without applying
// remote content.
func (s *Syncer) drainChanges(ctx context.Context, st *state.State) error {
	for {
		resp, err := s.eng.api.Changes(ctx, s.ss.ID, st.Cursor, 500)
		if err != nil {
			if api.IsCode(err, "cursor_expired") {
				st.Cursor = 0
				return nil
			}
			return err
		}
		for _, ch := range resp.Items {
			st.Cursor = ch.Seq
		}
		s.save(st)
		if !resp.HasMore || len(resp.Items) == 0 {
			return nil
		}
	}
}

// initialSync pulls the full manifest, applies it, then catches up on changes
// that happened while the manifest was being read.
func (s *Syncer) initialSync(ctx context.Context, st *state.State) error {
	var remote []api.FileEntry
	cursor := ""
	var snapshot int64
	firstPage := true
	for {
		page, err := s.eng.api.Manifest(ctx, s.ss.ID, cursor, 500, false)
		if err != nil {
			return err
		}
		// Keep the first snapshot so changes made while paging are replayed.
		if firstPage {
			snapshot = page.SnapshotSeq
			firstPage = false
		}
		remote = append(remote, page.Items...)
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		cursor = *page.NextCursor
	}
	sort.SliceStable(remote, func(i, j int) bool {
		di := strings.Count(remote[i].Path, "/")
		dj := strings.Count(remote[j].Path, "/")
		if di != dj {
			return di < dj
		}
		if remote[i].Kind != remote[j].Kind {
			return remote[i].Kind == "dir"
		}
		return remote[i].Path < remote[j].Path
	})

	st.Entries = map[string]*state.Entry{}
	st.Uploads = map[string]*state.UploadProgress{}
	s.logf("[%s] initial manifest: %d entries, snapshot_seq=%d", s.ss.ID, len(remote), snapshot)

	for _, e := range remote {
		if e.Deleted {
			continue
		}
		if err := s.applyRemoteEntry(ctx, st, e); err != nil {
			return err
		}
	}
	st.Initialized = true
	st.Cursor = snapshot
	s.save(st)
	return s.pullChanges(ctx, st)
}

func (s *Syncer) pullChanges(ctx context.Context, st *state.State) error {
	for {
		resp, err := s.eng.api.Changes(ctx, s.ss.ID, st.Cursor, 500)
		if err != nil {
			if api.IsCode(err, "cursor_expired") {
				return errCursorExpired
			}
			return err
		}
		// Detect intra-page moves first so an upsert(new,H)+delete(old,H) pair
		// is applied as one local rename, skipping both download and delete.
		plan := s.pairMovesInPage(st, resp.Items)
		renamed := map[string]bool{}
		for _, ch := range resp.Items {
			if oldPath, ok := plan.byNew[ch.Seq]; ok {
				if err := s.applyLocalMove(ctx, st, ch, oldPath, renamed); err != nil {
					s.save(st)
					return err
				}
				st.Cursor = ch.Seq
				continue
			}
			if oldPath, ok := plan.pairedDelete[ch.Seq]; ok && renamed[oldPath] {
				s.markDeleted(st, ch)
				st.Cursor = ch.Seq
				continue
			}
			if err := s.applyChange(ctx, st, ch); err != nil {
				s.save(st)
				return err
			}
			st.Cursor = ch.Seq
		}
		if len(resp.Items) > 0 {
			s.save(st)
		}
		if !resp.HasMore || len(resp.Items) == 0 {
			return nil
		}
	}
}

func (s *Syncer) applyChange(ctx context.Context, st *state.State, ch api.Change) error {
	switch ch.Op {
	case "mkdir":
		return s.applyRemoteEntry(ctx, st, api.FileEntry{
			FileID: ch.FileID, SyncSetID: s.ss.ID, Path: ch.Path, Kind: "dir",
			Size: 0, Version: ch.Version, Mtime: ch.Mtime,
		})
	case "upsert", "restore":
		return s.applyRemoteEntry(ctx, st, api.FileEntry{
			FileID: ch.FileID, SyncSetID: s.ss.ID, Path: ch.Path, Kind: ch.Kind,
			Size: ch.Size, ContentHash: ch.ContentHash, Version: ch.Version, Mtime: ch.Mtime,
		})
	case "delete":
		return s.applyRemoteDelete(ctx, st, ch)
	default:
		s.logf("[%s] ignoring unknown change op %q", s.ss.ID, ch.Op)
		return nil
	}
}

func entryFromRemote(e api.FileEntry) *state.Entry {
	return &state.Entry{
		FileID: e.FileID, Kind: e.Kind, Version: e.Version,
		Size: e.Size, Mtime: e.Mtime, Hash: e.Hash(),
	}
}

func (s *Syncer) adoptLocal(st *state.State, e api.FileEntry, size, mtime int64, hash string) {
	st.Entries[e.Path] = &state.Entry{
		FileID: e.FileID, Kind: e.Kind, Version: e.Version,
		Size: e.Size, Mtime: e.Mtime, Hash: e.Hash(),
		LocalSize: size, LocalMtime: mtime, LocalHash: hash, Present: true,
	}
}

// applyRemoteEntry makes the local tree match one remote file or directory.
func (s *Syncer) applyRemoteEntry(ctx context.Context, st *state.State, e api.FileEntry) error {
	if s.ss.Mode == modeUploadOnly {
		return nil
	}
	if err := pathutil.ValidateRelative(e.Path); err != nil {
		s.logf("[%s] rejected unsafe remote path %q: %v", s.ss.ID, e.Path, err)
		return nil
	}
	if e.Deleted || ignored(s.cfg.Ignore, e.Path, e.Kind == "dir") {
		return nil
	}
	stE := st.Entries[e.Path]
	if stE != nil && stE.Version >= e.Version {
		return nil
	}
	exists, isDir, size, mtime, err := s.stat(e.Path)
	if err != nil {
		return err
	}

	if e.Kind == "dir" {
		if exists && !isDir {
			aside := s.asidePath(e.Path)
			if err := s.rename(e.Path, aside); err != nil {
				return err
			}
			s.logf("[%s] remote dir %s replaced local file; moved to %s", s.ss.ID, e.Path, aside)
			exists = false
		}
		if !exists {
			if err := s.ensureDir(e.Path); err != nil {
				return err
			}
		}
		st.Entries[e.Path] = &state.Entry{
			FileID: e.FileID, Kind: "dir", Version: e.Version,
			Size: 0, Mtime: e.Mtime, LocalMtime: mtime, Present: true,
		}
		return nil
	}

	// Remote file.
	if exists && isDir {
		aside := s.asidePath(e.Path)
		if err := s.rename(e.Path, aside); err != nil {
			return err
		}
		s.logf("[%s] remote file %s replaced local dir; moved to %s", s.ss.ID, e.Path, aside)
		exists = false
	}
	if !exists {
		return s.download(ctx, st, e)
	}

	localHash, err := s.hash(e.Path)
	if err != nil {
		return err
	}
	if localHash == e.Hash() {
		s.adoptLocal(st, e, size, mtime, localHash)
		return nil
	}

	localChanged := stE == nil || stE.Deleted || stE.LocalHash == "" || localHash != stE.LocalHash
	if !localChanged || s.ss.Mode == modeReadOnly {
		return s.download(ctx, st, e)
	}

	// Both sides changed: keep the local version as a conflict copy, then take
	// the remote version on the original path.
	if _, err := s.uploadConflictCopy(ctx, st, e.Path); err != nil {
		return err
	}
	if err := s.remove(e.Path); err != nil {
		return err
	}
	return s.download(ctx, st, e)
}

func (s *Syncer) applyRemoteDelete(ctx context.Context, st *state.State, ch api.Change) error {
	if s.ss.Mode == modeUploadOnly {
		return nil
	}
	if err := pathutil.ValidateRelative(ch.Path); err != nil {
		s.logf("[%s] rejected unsafe remote delete path %q: %v", s.ss.ID, ch.Path, err)
		return nil
	}
	if ignored(s.cfg.Ignore, ch.Path, ch.Kind == "dir") {
		return nil
	}
	stE := st.Entries[ch.Path]
	if stE == nil {
		// Unknown locally: never delete user data based on a tombstone.
		return nil
	}
	if stE.Version >= ch.Version {
		return nil
	}
	exists, isDir, _, _, err := s.stat(ch.Path)
	if err != nil {
		return err
	}
	if exists {
		if isDir {
			// Children are deleted by their own change entries first.
			_ = s.remove(ch.Path)
		} else {
			hash, hashErr := s.hash(ch.Path)
			if hashErr == nil && stE.Kind == "file" && hash != stE.LocalHash && s.ss.Mode == modeBidirectional {
				if _, err := s.uploadConflictCopy(ctx, st, ch.Path); err != nil {
					return err
				}
			}
			if err := s.remove(ch.Path); err != nil {
				return err
			}
			s.removeEmptyParents(ch.Path)
		}
	}
	st.Entries[ch.Path] = &state.Entry{
		FileID: ch.FileID, Kind: ch.Kind, Version: ch.Version,
		Size: ch.Size, Mtime: ch.Mtime, Deleted: true, Present: false,
	}
	return nil
}

// pushLocal scans the local tree and propagates additions, edits and deletes.
func (s *Syncer) pushLocal(ctx context.Context, st *state.State) error {
	if s.ss.Mode == modeReadOnly {
		return s.restoreReadOnly(ctx, st)
	}
	local, err := ScanTree(s.cfg.LocalRoot, s.cfg.Ignore)
	if err != nil {
		return err
	}

	var dirs []string
	for rel, le := range local {
		if le.IsDir {
			dirs = append(dirs, rel)
		}
	}
	sort.Slice(dirs, func(i, j int) bool {
		di, dj := strings.Count(dirs[i], "/"), strings.Count(dirs[j], "/")
		if di != dj {
			return di < dj
		}
		return dirs[i] < dirs[j]
	})
	for _, rel := range dirs {
		stE := st.Entries[rel]
		if stE != nil && !stE.Deleted {
			continue
		}
		if err := s.mkdir(ctx, st, rel); err != nil {
			return err
		}
	}

	var files []string
	for rel, le := range local {
		if !le.IsDir {
			files = append(files, rel)
		}
	}
	sort.Strings(files)
	var jobs []*uploadJob
	for _, rel := range files {
		job, err := s.planLocalFile(ctx, st, local[rel])
		if err != nil {
			return err
		}
		if job != nil {
			jobs = append(jobs, job)
		}
	}
	if err := s.uploadJobs(ctx, st, jobs); err != nil {
		return err
	}

	for rel, stE := range st.Entries {
		if err := pathutil.ValidateRelative(rel); err != nil {
			s.logf("[%s] rejected unsafe state path %q: %v", s.ss.ID, rel, err)
			continue
		}
		if stE.Deleted || !stE.Present {
			continue
		}
		if _, ok := local[rel]; ok {
			continue
		}
		if ignored(s.cfg.Ignore, rel, stE.Kind == "dir") {
			continue
		}
		// A partial download may be in progress; resume it instead of
		// treating the missing file as a local delete.
		if exists, _, _, _, err := s.stat(state.DownloadTempName(rel, stE.FileID, stE.Version)); err == nil && exists {
			if err := s.download(ctx, st, fileEntryOf(stE, s.ss.ID, rel)); err != nil {
				return err
			}
			continue
		}
		if err := s.propagateLocalDelete(ctx, st, rel, stE); err != nil {
			return err
		}
	}
	return nil
}

func (s *Syncer) mkdir(ctx context.Context, st *state.State, rel string) error {
	entry, err := s.eng.api.Mkdir(ctx, s.ss.ID, rel, 0)
	if err != nil {
		if api.IsCode(err, "path_conflict") {
			current, ok := api.CurrentEntry(err)
			if ok && current.Kind == "dir" {
				_, _, _, mtime, _ := s.stat(rel)
				st.Entries[rel] = &state.Entry{
					FileID: current.FileID, Kind: "dir", Version: current.Version,
					Mtime: current.Mtime, LocalMtime: mtime, Present: true,
				}
				return nil
			}
			if ok && current.Kind == "file" {
				// Local directory collides with a remote file.
				aside := s.asidePath(rel)
				if err := s.rename(rel, aside); err != nil {
					return err
				}
				s.logf("[%s] remote file %s replaced local dir; moved to %s", s.ss.ID, rel, aside)
				return s.download(ctx, st, *current)
			}
		}
		return err
	}
	_, _, _, mtime, _ := s.stat(rel)
	st.Entries[rel] = &state.Entry{
		FileID: entry.FileID, Kind: "dir", Version: entry.Version,
		Mtime: entry.Mtime, LocalMtime: mtime, Present: true,
	}
	return nil
}

// planLocalFile handles non-upload cases immediately and returns an upload job
// when the local file must be pushed. Planning stays serial so conflict copies
// and downloads keep their existing behavior.
func (s *Syncer) planLocalFile(ctx context.Context, st *state.State, le LocalEntry) (*uploadJob, error) {
	rel := le.Path
	stE := st.Entries[rel]

	if stE != nil && !stE.Deleted && stE.Kind == "dir" {
		// Local file replaced a remote directory: keep it as a conflict copy,
		// restore the local directory.
		if _, err := s.uploadConflictCopy(ctx, st, rel); err != nil {
			return nil, err
		}
		if err := s.remove(rel); err != nil {
			return nil, err
		}
		if err := s.ensureDir(rel); err != nil {
			return nil, err
		}
		st.Entries[rel] = &state.Entry{
			FileID: stE.FileID, Kind: "dir", Version: stE.Version,
			Mtime: stE.Mtime, LocalMtime: le.Mtime, Present: true,
		}
		return nil, nil
	}

	if stE != nil && !stE.Deleted && stE.Present && stE.Kind == "file" &&
		le.Size == stE.LocalSize && le.Mtime == stE.LocalMtime {
		return nil, nil
	}

	hash, err := s.hash(rel)
	if err != nil {
		return nil, err
	}
	if stE != nil && !stE.Deleted && stE.Kind == "file" && hash == stE.LocalHash {
		stE.LocalSize = le.Size
		stE.LocalMtime = le.Mtime
		stE.Present = true
		return nil, nil
	}

	base := int64(0)
	if stE != nil && !stE.Deleted && stE.Kind == "file" {
		base = stE.Version
	}
	target := uploadTarget{
		rel: rel, baseVersion: base, size: le.Size, mtime: le.Mtime, hash: hash,
	}
	var pending *state.UploadProgress
	if p := st.Uploads[rel]; p != nil &&
		p.Size == target.size && p.Mtime == target.mtime && p.Hash == target.hash &&
		p.BaseVersion == target.baseVersion && p.ChunkSize == s.eng.chunk {
		pending = p
	}
	return &uploadJob{target: target, pending: pending}, nil
}

func (s *Syncer) resolveUploadConflict(ctx context.Context, st *state.State, rel string, current *api.FileEntry) error {
	localHash, err := s.hash(rel)
	if err != nil {
		return err
	}
	if current != nil && !current.Deleted && current.Kind == "file" && current.Hash() == localHash {
		_, _, size, mtime, _ := s.stat(rel)
		s.adoptLocal(st, *current, size, mtime, localHash)
		s.logf("[%s] conflict resolved: remote already has %s", s.ss.ID, rel)
		return nil
	}
	if current != nil && current.Deleted {
		// Local edit vs remote delete: upload the edit as a conflict copy.
		if _, err := s.uploadConflictCopy(ctx, st, rel); err != nil {
			return err
		}
		if err := s.remove(rel); err != nil {
			return err
		}
		st.Entries[rel] = &state.Entry{
			FileID: current.FileID, Kind: current.Kind, Version: current.Version,
			Size: current.Size, Mtime: current.Mtime, Deleted: true, Present: false,
		}
		return nil
	}
	if current == nil {
		delete(st.Entries, rel)
		_, err := s.uploadFile(ctx, st, rel, 0)
		return err
	}
	if _, err := s.uploadConflictCopy(ctx, st, rel); err != nil {
		return err
	}
	if current.Kind == "dir" {
		if err := s.remove(rel); err != nil {
			return err
		}
		if err := s.ensureDir(rel); err != nil {
			return err
		}
		st.Entries[rel] = &state.Entry{
			FileID: current.FileID, Kind: "dir", Version: current.Version,
			Mtime: current.Mtime, Present: true,
		}
		return nil
	}
	if err := s.remove(rel); err != nil {
		return err
	}
	return s.download(ctx, st, *current)
}

func (s *Syncer) resolvePathConflict(ctx context.Context, st *state.State, rel string, current *api.FileEntry) error {
	if current == nil {
		delete(st.Entries, rel)
		_, err := s.uploadFile(ctx, st, rel, 0)
		return err
	}
	if current.Kind == "dir" {
		if _, err := s.uploadConflictCopy(ctx, st, rel); err != nil {
			return err
		}
		if err := s.remove(rel); err != nil {
			return err
		}
		if err := s.ensureDir(rel); err != nil {
			return err
		}
		st.Entries[rel] = &state.Entry{
			FileID: current.FileID, Kind: "dir", Version: current.Version,
			Mtime: current.Mtime, Present: true,
		}
		return nil
	}
	if h, err := s.hash(rel); err == nil && h == current.Hash() {
		_, _, size, mtime, _ := s.stat(rel)
		s.adoptLocal(st, *current, size, mtime, h)
		return nil
	}
	if _, err := s.uploadConflictCopy(ctx, st, rel); err != nil {
		return err
	}
	if err := s.remove(rel); err != nil {
		return err
	}
	return s.download(ctx, st, *current)
}

func (s *Syncer) propagateLocalDelete(ctx context.Context, st *state.State, rel string, stE *state.Entry) error {
	if err := pathutil.ValidateRelative(rel); err != nil {
		s.logf("[%s] rejected unsafe delete path %q: %v", s.ss.ID, rel, err)
		return nil
	}
	if s.ss.Mode == modeUploadOnly {
		stE.Present = false
		return nil
	}
	req := api.DeleteRequest{
		Items:     []api.DeleteItem{{FileID: stE.FileID, BaseVersion: stE.Version}},
		Recursive: stE.Kind == "dir",
	}
	resp, err := s.eng.api.DeleteEntries(ctx, s.ss.ID, req)
	if err != nil {
		if api.IsCode(err, "confirmation_required") {
			if !s.eng.cfg.Client.AutoConfirmDelete {
				s.logConfirmation(err)
				return nil
			}
			req.Confirm = true
			resp, err = s.eng.api.DeleteEntries(ctx, s.ss.ID, req)
			if err != nil {
				return err
			}
		} else {
			return err
		}
	}
	for _, de := range resp.Errors {
		if de.Code == "not_found" {
			st.Entries[rel] = &state.Entry{
				FileID: stE.FileID, Kind: stE.Kind, Version: stE.Version,
				Deleted: true, Present: false,
			}
			continue
		}
		if de.Code == "version_mismatch" && de.Current != nil && de.Current.Deleted {
			st.Entries[rel] = &state.Entry{
				FileID: de.Current.FileID, Kind: de.Current.Kind, Version: de.Current.Version,
				Deleted: true, Present: false,
			}
			continue
		}
		if de.Current != nil && !de.Current.Deleted {
			// Remote edit wins over the local delete.
			if err := s.applyRemoteEntry(ctx, st, *de.Current); err != nil {
				return err
			}
			continue
		}
		s.logf("[%s] delete %s failed: %s: %s", s.ss.ID, rel, de.Code, de.Message)
	}
	if resp.DeletedFiles+resp.DeletedDirs > 0 {
		st.Entries[rel] = &state.Entry{
			FileID: stE.FileID, Kind: stE.Kind, Version: stE.Version + 1,
			Deleted: true, Present: false,
		}
		if stE.Kind == "dir" {
			prefix := rel + "/"
			for p := range st.Entries {
				if strings.HasPrefix(p, prefix) {
					delete(st.Entries, p)
				}
			}
		}
		s.logf("[%s] deleted %s on server", s.ss.ID, rel)
	}
	return nil
}

func (s *Syncer) logConfirmation(err error) {
	ae, ok := err.(*api.Error)
	if !ok {
		s.logf("[%s] delete requires confirmation", s.ss.ID)
		return
	}
	var d struct {
		Affected  int      `json:"affected_files"`
		Threshold int      `json:"threshold"`
		Samples   []string `json:"sample_paths"`
	}
	_ = json.Unmarshal(ae.Details, &d)
	sample := d.Samples
	if len(sample) > 5 {
		sample = sample[:5]
	}
	s.logf("[%s] delete skipped: %d files affected (threshold %d), e.g. %v; set client.auto_confirm_delete=true to allow",
		s.ss.ID, d.Affected, d.Threshold, sample)
}

// restoreReadOnly mirrors the server tree, overwriting local edits/deletes.
func (s *Syncer) restoreReadOnly(ctx context.Context, st *state.State) error {
	for rel, e := range st.Entries {
		if err := pathutil.ValidateRelative(rel); err != nil {
			s.logf("[%s] rejected unsafe state path %q: %v", s.ss.ID, rel, err)
			continue
		}
		if e.Deleted || ignored(s.cfg.Ignore, rel, e.Kind == "dir") {
			continue
		}
		exists, isDir, size, mtime, err := s.stat(rel)
		if err != nil {
			return err
		}
		if e.Kind == "dir" {
			if exists && !isDir {
				aside := s.asidePath(rel)
				if err := s.rename(rel, aside); err != nil {
					return err
				}
				s.logf("[%s] read-only: moved local file %s to %s", s.ss.ID, rel, aside)
				exists = false
			}
			if !exists {
				if err := s.ensureDir(rel); err != nil {
					return err
				}
			}
			continue
		}
		if exists && isDir {
			aside := s.asidePath(rel)
			if err := s.rename(rel, aside); err != nil {
				return err
			}
			s.logf("[%s] read-only: moved local dir %s to %s", s.ss.ID, rel, aside)
			exists = false
		}
		if !exists {
			if err := s.download(ctx, st, fileEntryOf(e, s.ss.ID, rel)); err != nil {
				return err
			}
			continue
		}
		if size == e.LocalSize && mtime == e.LocalMtime {
			continue
		}
		h, err := s.hash(rel)
		if err != nil {
			return err
		}
		if h != e.Hash {
			if err := s.download(ctx, st, fileEntryOf(e, s.ss.ID, rel)); err != nil {
				return err
			}
		} else {
			e.LocalSize, e.LocalMtime, e.LocalHash, e.Present = size, mtime, h, true
		}
	}
	return nil
}

func fileEntryOf(e *state.Entry, syncSetID, rel string) api.FileEntry {
	var hash *string
	if e.Hash != "" {
		h := e.Hash
		hash = &h
	}
	return api.FileEntry{
		FileID: e.FileID, SyncSetID: syncSetID, Path: rel, Kind: e.Kind,
		Size: e.Size, ContentHash: hash, Version: e.Version, Mtime: e.Mtime,
	}
}

// asidePath returns a free local path used to preserve colliding content.
func (s *Syncer) asidePath(rel string) string {
	dir, base := path.Split(rel)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	ts := nowStamp()
	for i := 0; i < 100; i++ {
		suffix := ""
		if i > 0 {
			suffix = fmt.Sprintf("-%d", i+1)
		}
		candidate := dir + stem + ".hsync-local-" + ts + suffix + ext
		if pathutil.ValidateRelative(candidate) != nil {
			continue
		}
		if exists, _, _, _, err := s.stat(candidate); err == nil && !exists {
			return candidate
		}
	}
	return dir + stem + ".hsync-local-" + ts + ext
}
