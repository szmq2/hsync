package syncer

import (
	"context"
	"path"
	"time"

	"hsync/client-pc/internal/api"
	"hsync/client-pc/internal/pathutil"
	"hsync/client-pc/internal/state"
)

// movePlan records file moves detected within one page of changes so they can
// be applied as a local rename instead of a download followed by a delete.
type movePlan struct {
	byNew        map[int64]string // seq of the upsert/restore -> local old path to rename from
	pairedDelete map[int64]string // seq of the delete -> local old path (only skipped if rename succeeded)
}

type pendingNew struct {
	seq  int64
	path string
}

type pendingDel struct {
	seq  int64
	path string
}

// pairMovesInPage scans one page for (upsert new, H) + (delete old, H) pairs
// where the local file at old still has hash H and new is absent locally.
// Only same-page pairs are detected; misses fall back to the normal
// download/delete path, which is always correct.
func (s *Syncer) pairMovesInPage(st *state.State, items []api.Change) movePlan {
	plan := movePlan{byNew: map[int64]string{}, pairedDelete: map[int64]string{}}
	if s.ss.Mode == modeUploadOnly {
		return plan
	}
	pendingNews := map[string][]pendingNew{}
	pendingDels := map[string][]pendingDel{}

	for _, ch := range items {
		if ch.Kind != "file" || ch.ContentHash == nil {
			continue
		}
		h := ch.Hash()
		if h == "" {
			continue
		}
		switch ch.Op {
		case "upsert", "restore":
			if ignored(s.cfg.Ignore, ch.Path, false) {
				continue
			}
			if d := s.consumeDel(pendingDels, h, ch.Path); d != nil {
				plan.byNew[ch.Seq] = d.path
				plan.pairedDelete[d.seq] = d.path
				continue
			}
			pendingNews[h] = append(pendingNews[h], pendingNew{seq: ch.Seq, path: ch.Path})
		case "delete":
			if ignored(s.cfg.Ignore, ch.Path, false) {
				continue
			}
			// Verify the local source still has the expected content before
			// treating it as a move candidate.
			if !s.localFileHashEquals(ch.Path, h) {
				continue
			}
			if seq := s.consumeNews(pendingNews, h); seq != 0 {
				plan.byNew[seq] = ch.Path
				plan.pairedDelete[ch.Seq] = ch.Path
				continue
			}
			pendingDels[h] = append(pendingDels[h], pendingDel{seq: ch.Seq, path: ch.Path})
		}
	}
	return plan
}

// consumeDel returns the earliest pending delete with hash h whose target
// (newPath) is absent locally, removing it from the queue.
func (s *Syncer) consumeDel(pending map[string][]pendingDel, h, newPath string) *pendingDel {
	list := pending[h]
	for i, d := range list {
		if s.localAbsent(newPath) {
			pending[h] = append(list[:i], list[i+1:]...)
			return &d
		}
	}
	return nil
}

// consumeNews returns the seq of the earliest pending upsert with hash h.
func (s *Syncer) consumeNews(pending map[string][]pendingNew, h string) int64 {
	list := pending[h]
	if len(list) == 0 {
		return 0
	}
	seq := list[0].seq
	pending[h] = list[1:]
	return seq
}

func (s *Syncer) localFileHashEquals(rel, h string) bool {
	exists, isDir, _, _, err := s.stat(rel)
	if err != nil || !exists || isDir {
		return false
	}
	got, err := s.hash(rel)
	if err != nil {
		return false
	}
	return got == h
}

func (s *Syncer) localAbsent(rel string) bool {
	exists, _, _, _, err := s.stat(rel)
	return err == nil && !exists
}

func (s *Syncer) changeFileEntry(ch api.Change) api.FileEntry {
	return api.FileEntry{
		FileID: ch.FileID, SyncSetID: s.ss.ID, Path: ch.Path, Kind: ch.Kind,
		Size: ch.Size, ContentHash: ch.ContentHash, Version: ch.Version, Mtime: ch.Mtime,
	}
}

// applyLocalMove renames the verified local source to the new path instead of
// downloading. On any mismatch it falls back to the normal remote-apply path.
// renamed records old paths that were actually moved so the paired delete can
// skip filesystem deletion.
func (s *Syncer) applyLocalMove(ctx context.Context, st *state.State, ch api.Change, oldPath string, renamed map[string]bool) error {
	if err := pathutil.ValidateRelative(ch.Path); err != nil {
		return nil
	}
	if ignored(s.cfg.Ignore, ch.Path, false) {
		return nil
	}
	if stE := st.Entries[ch.Path]; stE != nil && stE.Version >= ch.Version {
		return nil
	}
	e := s.changeFileEntry(ch)

	// Re-verify source content immediately before renaming.
	h, err := s.hash(oldPath)
	if err != nil || h != ch.Hash() {
		return s.applyRemoteEntry(ctx, st, e)
	}
	exists, isDir, _, _, err := s.stat(ch.Path)
	if err != nil {
		return err
	}
	if exists {
		// Target appeared between pairing and applying. If it already holds
		// the same content, adopt it; otherwise fall back to download.
		if !isDir {
			if h2, _ := s.hash(ch.Path); h2 == h {
				_, _, size, mtime, _ := s.stat(ch.Path)
				s.adoptLocal(st, e, size, mtime, h2)
				return nil
			}
		}
		return s.applyRemoteEntry(ctx, st, e)
	}
	if dir := path.Dir(ch.Path); dir != "." {
		if err := s.ensureDir(dir); err != nil {
			return err
		}
	}
	if err := s.rename(oldPath, ch.Path); err != nil {
		return s.applyRemoteEntry(ctx, st, e)
	}
	mtime := time.UnixMilli(ch.Mtime)
	_ = s.root.Chtimes(ch.Path, mtime, mtime)
	_, _, size, localMtime, _ := s.stat(ch.Path)
	s.adoptLocal(st, e, size, localMtime, h)

	// The source file no longer exists locally. Mark it absent so pushLocal
	// does not emit a spurious delete; the remote delete change records the
	// tombstone (already applied or upcoming).
	if old := st.Entries[oldPath]; old != nil {
		old.Present = false
	}
	renamed[oldPath] = true
	s.logf("[%s] moved %s -> %s (v%d, %d bytes) without download", s.ss.ID, oldPath, ch.Path, ch.Version, size)
	return nil
}

// markDeleted records a tombstone without touching the filesystem, used when
// the local file was already renamed away by a paired move.
func (s *Syncer) markDeleted(st *state.State, ch api.Change) {
	if stE := st.Entries[ch.Path]; stE != nil && stE.Version >= ch.Version {
		return
	}
	st.Entries[ch.Path] = &state.Entry{
		FileID: ch.FileID, Kind: ch.Kind, Version: ch.Version,
		Size: ch.Size, Mtime: ch.Mtime, Deleted: true, Present: false,
	}
}
