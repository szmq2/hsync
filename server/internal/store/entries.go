package store

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"

	"hsync/server/internal/apierr"
)

// Mkdir creates (or recreates) a directory entry.
func (s *Store) Mkdir(ctx context.Context, deviceID string, ss *SyncSet, path string, baseVersion int64) (*FileEntry, int64, error) {
	if ss.Mode == ModeReadOnly {
		return nil, 0, apierr.Forbidden("mode_read_only", "sync set is read-only")
	}
	if err := ValidatePath(path); err != nil {
		return nil, 0, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()
	parentsSeq, err := s.ensureParentsTx(ctx, tx, ss, path, deviceID)
	if err != nil {
		return nil, 0, err
	}
	existing, version, err := s.resolveDirTargetTx(ctx, tx, ss, path, baseVersion)
	if err != nil {
		return nil, 0, err
	}
	now := nowMs()
	var entry *FileEntry
	if existing == nil {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO files (sync_set_id, path, kind, size, content_hash, version, mtime, deleted, created_at, updated_at)
			 VALUES (?, ?, 'dir', 0, NULL, ?, ?, 0, ?, ?)`,
			ss.ID, path, version, now, now, now)
		if err != nil {
			return nil, 0, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, 0, err
		}
		entry = &FileEntry{FileID: id, SyncSetID: ss.ID, Path: path, Kind: "dir", Version: version, Mtime: now}
	} else {
		if _, err := tx.ExecContext(ctx,
			`UPDATE files SET kind = 'dir', size = 0, content_hash = NULL, version = ?, mtime = ?, deleted = 0, updated_at = ?
			 WHERE id = ?`, version, now, now, existing.FileID); err != nil {
			return nil, 0, err
		}
		entry = &FileEntry{FileID: existing.FileID, SyncSetID: ss.ID, Path: path, Kind: "dir", Version: version, Mtime: now}
	}
	seq, err := insertChangeTx(ctx, tx, Change{
		SyncSetID: ss.ID, FileID: entry.FileID, Op: "mkdir", Path: path, Kind: "dir",
		Version: version, Mtime: now, DeviceID: &deviceID, CreatedAt: now,
	})
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	committed = true
	target, err := s.contentPath(ss, path)
	if err != nil {
		return nil, 0, err
	}
	if err := mkdirAll(target); err != nil {
		return nil, 0, err
	}
	if parentsSeq > seq {
		seq = parentsSeq
	}
	return entry, seq, nil
}

type fileRestore struct {
	trashAbs string
	original string
}

// DeleteEntries deletes files/directories with per-item version checks.
func (s *Store) DeleteEntries(ctx context.Context, deviceID string, ss *SyncSet, req DeleteRequest) (*DeleteResult, int64, error) {
	if ss.Mode == ModeReadOnly {
		return nil, 0, apierr.Forbidden("mode_read_only", "sync set is read-only")
	}
	if ss.Mode == ModeUploadOnly {
		return nil, 0, apierr.Forbidden("mode_upload_only", "upload-only sync set does not accept deletes")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	result := &DeleteResult{}
	fileMap := map[string]*FileEntry{}
	dirMap := map[string]*FileEntry{}

	for _, item := range req.Items {
		entry, err := s.GetFile(ctx, ss.ID, item.FileID)
		if err != nil {
			var ae *apierr.Error
			if errors.As(err, &ae) && ae.Code == "not_found" {
				result.Errors = append(result.Errors, DeleteError{FileID: item.FileID, Code: "not_found", Message: "file not found"})
				continue
			}
			return nil, 0, err
		}
		if entry.Deleted {
			result.Errors = append(result.Errors, DeleteError{
				FileID: item.FileID, Code: "version_mismatch", Message: "entry is already deleted", Current: entry,
			})
			continue
		}
		if entry.Version != item.BaseVersion {
			result.Errors = append(result.Errors, DeleteError{
				FileID: item.FileID, Code: "version_mismatch", Message: "base_version does not match current version", Current: entry,
			})
			continue
		}
		if entry.Kind == "dir" {
			if !req.Recursive {
				result.Errors = append(result.Errors, DeleteError{
					FileID: item.FileID, Code: "invalid_request", Message: "directory delete requires recursive=true", Current: entry,
				})
				continue
			}
			all, err := s.ListLiveEntries(ctx, ss.ID)
			if err != nil {
				return nil, 0, err
			}
			prefix := entry.Path + "/"
			dirMap[entry.Path] = entry
			for i := range all {
				child := all[i]
				if child.Path == entry.Path {
					continue
				}
				if !strings.HasPrefix(child.Path, prefix) {
					continue
				}
				if child.Kind == "dir" {
					dirMap[child.Path] = &child
				} else {
					fileMap[child.Path] = &child
				}
			}
			continue
		}
		fileMap[entry.Path] = entry
	}

	affected := len(fileMap)
	threshold := ss.DeleteConfirmThreshold
	if threshold > 0 && affected > threshold && !req.Confirm {
		sample := make([]string, 0, 10)
		for path := range fileMap {
			sample = append(sample, path)
			if len(sample) == 10 {
				break
			}
		}
		sort.Strings(sample)
		return nil, 0, apierr.WithDetails(409, "confirmation_required",
			"delete affects more files than the configured threshold", map[string]any{
				"affected_files": affected,
				"threshold":      threshold,
				"sample_paths":   sample,
			})
	}

	if len(fileMap) == 0 && len(dirMap) == 0 {
		seq, err := s.maxSeq(ctx)
		return result, seq, err
	}
	return s.applyDeletes(ctx, ss, fileMap, dirMap, deviceID)
}

// AdminDeletePaths soft-deletes entries by path, ignoring the sync set's mode.
// The admin console uses it so operators can remove content from upload-only
// sync sets without switching modes. Directory paths are deleted recursively.
func (s *Store) AdminDeletePaths(ctx context.Context, syncSetID string, paths []string, recursive bool) (*DeleteResult, int64, error) {
	ss, err := s.GetSyncSet(ctx, syncSetID)
	if err != nil {
		return nil, 0, err
	}
	if len(paths) == 0 {
		return nil, 0, apierr.BadRequest("path 不能为空")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	all, err := s.ListLiveEntries(ctx, ss.ID)
	if err != nil {
		return nil, 0, err
	}
	live := make(map[string]*FileEntry, len(all))
	for i := range all {
		live[all[i].Path] = &all[i]
	}

	fileMap := map[string]*FileEntry{}
	dirMap := map[string]*FileEntry{}
	for _, raw := range paths {
		p := strings.Trim(raw, "/")
		if err := ValidatePath(p); err != nil {
			return nil, 0, err
		}
		entry, ok := live[p]
		if !ok {
			return nil, 0, apierr.NotFound("路径不存在：" + p)
		}
		if entry.Kind != "dir" {
			fileMap[p] = entry
			continue
		}
		if !recursive {
			return nil, 0, apierr.BadRequest("删除目录需要 recursive=true")
		}
		dirMap[p] = entry
		prefix := p + "/"
		for path, child := range live {
			if !strings.HasPrefix(path, prefix) {
				continue
			}
			if child.Kind == "dir" {
				dirMap[path] = child
			} else {
				fileMap[path] = child
			}
		}
	}
	if len(fileMap) == 0 && len(dirMap) == 0 {
		seq, err := s.maxSeq(ctx)
		return &DeleteResult{}, seq, err
	}
	// deviceID 为空表示管理端操作，changes.device_id 与 trash.device_id 记为 NULL。
	return s.applyDeletes(ctx, ss, fileMap, dirMap, "")
}

// applyDeletes marks entries deleted in one transaction. The caller must hold
// writeMu and is responsible for mode/permission checks.
func (s *Store) applyDeletes(ctx context.Context, ss *SyncSet, fileMap, dirMap map[string]*FileEntry, deviceID string) (*DeleteResult, int64, error) {
	result := &DeleteResult{}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	committed := false
	var restores []fileRestore
	defer func() {
		if !committed {
			tx.Rollback()
			for _, r := range restores {
				_ = os.Rename(r.trashAbs, r.original)
			}
		}
	}()

	now := nowMs()
	// 管理端删除没有关联设备：device_id 必须为 NULL（空串会违反外键）。
	var deviceRef *string
	if deviceID != "" {
		deviceRef = &deviceID
	}
	var maxChangeSeq int64
	filePaths := make([]string, 0, len(fileMap))
	for path := range fileMap {
		filePaths = append(filePaths, path)
	}
	sort.Strings(filePaths)
	for _, path := range filePaths {
		entry := fileMap[path]
		_, _, abs, err := s.moveFileToTrashTx(ctx, tx, ss, entry, "delete", deviceID)
		if err != nil {
			return nil, 0, err
		}
		if abs != "" {
			original, _ := s.contentPath(ss, entry.Path)
			restores = append(restores, fileRestore{trashAbs: abs, original: original})
		}
		newVersion := entry.Version + 1
		if _, err := tx.ExecContext(ctx,
			`UPDATE files SET deleted = 1, version = ?, updated_at = ? WHERE id = ?`,
			newVersion, now, entry.FileID); err != nil {
			return nil, 0, err
		}
		seq, err := insertChangeTx(ctx, tx, Change{
			SyncSetID: ss.ID, FileID: entry.FileID, Op: "delete", Path: entry.Path, Kind: entry.Kind,
			Size: entry.Size, ContentHash: entry.ContentHash, Version: newVersion, Mtime: entry.Mtime,
			DeviceID: deviceRef, CreatedAt: now,
		})
		if err != nil {
			return nil, 0, err
		}
		if seq > maxChangeSeq {
			maxChangeSeq = seq
		}
		result.DeletedFiles++
	}

	dirPaths := make([]string, 0, len(dirMap))
	for path := range dirMap {
		dirPaths = append(dirPaths, path)
	}
	sort.Slice(dirPaths, func(i, j int) bool {
		di := strings.Count(dirPaths[i], "/")
		dj := strings.Count(dirPaths[j], "/")
		if di != dj {
			return di > dj
		}
		return dirPaths[i] > dirPaths[j]
	})
	for _, path := range dirPaths {
		entry := dirMap[path]
		newVersion := entry.Version + 1
		if _, err := tx.ExecContext(ctx,
			`UPDATE files SET deleted = 1, version = ?, updated_at = ? WHERE id = ?`,
			newVersion, now, entry.FileID); err != nil {
			return nil, 0, err
		}
		seq, err := insertChangeTx(ctx, tx, Change{
			SyncSetID: ss.ID, FileID: entry.FileID, Op: "delete", Path: entry.Path, Kind: "dir",
			Version: newVersion, Mtime: entry.Mtime, DeviceID: deviceRef, CreatedAt: now,
		})
		if err != nil {
			return nil, 0, err
		}
		if seq > maxChangeSeq {
			maxChangeSeq = seq
		}
		result.DeletedDirs++
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	committed = true
	restores = nil

	for _, path := range dirPaths {
		abs, err := s.contentPath(ss, path)
		if err != nil {
			continue
		}
		_ = os.Remove(abs)
	}
	if maxChangeSeq == 0 {
		maxChangeSeq, _ = s.maxSeq(ctx)
	}
	return result, maxChangeSeq, nil
}
