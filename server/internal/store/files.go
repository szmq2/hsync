package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"

	"hsync/server/internal/apierr"
)

const fileColumns = `id, sync_set_id, path, kind, size, content_hash, version, mtime, deleted, created_at, updated_at`

func scanFile(row interface{ Scan(...any) error }) (*FileEntry, error) {
	var f FileEntry
	var hash sql.NullString
	var deleted int
	if err := row.Scan(&f.FileID, &f.SyncSetID, &f.Path, &f.Kind, &f.Size, &hash,
		&f.Version, &f.Mtime, &deleted, &f.CreatedAt, &f.UpdatedAt); err != nil {
		return nil, err
	}
	f.ContentHash = stringPtr(hash)
	f.Deleted = deleted != 0
	return &f, nil
}

// GetFile returns a file entry by id inside a sync set.
func (s *Store) GetFile(ctx context.Context, syncSetID string, fileID int64) (*FileEntry, error) {
	f, err := scanFile(s.db.QueryRowContext(ctx,
		`SELECT `+fileColumns+` FROM files WHERE sync_set_id = ? AND id = ?`, syncSetID, fileID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apierr.NotFound("file not found")
	}
	return f, err
}

func getFileTx(ctx context.Context, tx *sql.Tx, syncSetID string, fileID int64) (*FileEntry, error) {
	f, err := scanFile(tx.QueryRowContext(ctx,
		`SELECT `+fileColumns+` FROM files WHERE sync_set_id = ? AND id = ?`, syncSetID, fileID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apierr.NotFound("file not found")
	}
	return f, err
}

func getFileByPathTx(ctx context.Context, tx *sql.Tx, syncSetID, path string) (*FileEntry, error) {
	f, err := scanFile(tx.QueryRowContext(ctx,
		`SELECT `+fileColumns+` FROM files WHERE sync_set_id = ? AND path = ?`, syncSetID, path))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return f, err
}

// Manifest returns one page of the full manifest ordered by file_id.
func (s *Store) Manifest(ctx context.Context, syncSetID string, afterFileID int64, limit int, includeDeleted bool) (items []FileEntry, nextAfter int64, snapshot int64, err error) {
	snapshot, err = s.maxSeq(ctx)
	if err != nil {
		return nil, 0, 0, err
	}
	query := `SELECT ` + fileColumns + ` FROM files WHERE sync_set_id = ? AND id > ?`
	if !includeDeleted {
		query += ` AND deleted = 0`
	}
	query += ` ORDER BY id LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, syncSetID, afterFileID, limit+1)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, 0, 0, err
		}
		items = append(items, *f)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, err
	}
	if len(items) > limit {
		items = items[:limit]
		nextAfter = items[len(items)-1].FileID
	}
	return items, nextAfter, snapshot, nil
}

// Changes returns one page of changes after sinceSeq.
func (s *Store) Changes(ctx context.Context, syncSetID string, sinceSeq int64, limit int) (items []Change, hasMore bool, err error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT seq, sync_set_id, file_id, op, path, kind, size, content_hash, version, mtime, device_id, created_at
		 FROM changes WHERE sync_set_id = ? AND seq > ? ORDER BY seq LIMIT ?`,
		syncSetID, sinceSeq, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var c Change
		var hash, device sql.NullString
		if err := rows.Scan(&c.Seq, &c.SyncSetID, &c.FileID, &c.Op, &c.Path, &c.Kind, &c.Size,
			&hash, &c.Version, &c.Mtime, &device, &c.CreatedAt); err != nil {
			return nil, false, err
		}
		c.ContentHash = stringPtr(hash)
		c.DeviceID = stringPtr(device)
		items = append(items, c)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(items) > limit {
		items = items[:limit]
		hasMore = true
	}
	return items, hasMore, nil
}

// ListLiveEntries returns all non-deleted entries in a sync set.
func (s *Store) ListLiveEntries(ctx context.Context, syncSetID string) ([]FileEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+fileColumns+` FROM files WHERE sync_set_id = ? AND deleted = 0`, syncSetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileEntry
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *f)
	}
	return out, rows.Err()
}

func insertChangeTx(ctx context.Context, tx *sql.Tx, c Change) (int64, error) {
	res, err := tx.ExecContext(ctx,
		`INSERT INTO changes (sync_set_id, file_id, op, path, kind, size, content_hash, version, mtime, device_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.SyncSetID, c.FileID, c.Op, c.Path, c.Kind, c.Size, nullString(c.ContentHash),
		c.Version, c.Mtime, nullString(c.DeviceID), c.CreatedAt)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ensureParentsTx creates missing parent directories, emitting mkdir changes.
// It returns the highest seq inserted (0 if none).
func (s *Store) ensureParentsTx(ctx context.Context, tx *sql.Tx, ss *SyncSet, path, deviceID string) (int64, error) {
	root, err := s.syncSetRoot(ss)
	if err != nil {
		return 0, err
	}
	if err := mkdirAll(root); err != nil {
		return 0, err
	}
	var devicePtr *string
	if deviceID != "" {
		devicePtr = &deviceID
	}
	segments := strings.Split(path, "/")
	var maxSeq int64
	now := nowMs()
	for i := 1; i < len(segments); i++ {
		parent := strings.Join(segments[:i], "/")
		existing, err := getFileByPathTx(ctx, tx, ss.ID, parent)
		if err != nil {
			return 0, err
		}
		if existing != nil && !existing.Deleted {
			if existing.Kind == "file" {
				return 0, apierr.Conflict("path_conflict", "a parent path is a file", map[string]any{"current": existing})
			}
			// Existing live directory: nothing to do, but ensure it exists on disk.
			if err := mkdirAll(filepath.Join(root, filepath.FromSlash(parent))); err != nil {
				return 0, err
			}
			continue
		}
		version := int64(1)
		if existing != nil {
			version = existing.Version + 1
			if _, err := tx.ExecContext(ctx,
				`UPDATE files SET kind = 'dir', size = 0, content_hash = NULL, version = ?, mtime = ?, deleted = 0, updated_at = ?
				 WHERE id = ?`, version, now, now, existing.FileID); err != nil {
				return 0, err
			}
		} else {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO files (sync_set_id, path, kind, size, content_hash, version, mtime, deleted, created_at, updated_at)
				 VALUES (?, ?, 'dir', 0, NULL, ?, ?, 0, ?, ?)`,
				ss.ID, parent, version, now, now, now)
			if err != nil {
				return 0, err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return 0, err
			}
			existing = &FileEntry{FileID: id, SyncSetID: ss.ID, Path: parent, Kind: "dir", Version: version, Mtime: now}
		}
		if err := mkdirAll(filepath.Join(root, filepath.FromSlash(parent))); err != nil {
			return 0, err
		}
		seq, err := insertChangeTx(ctx, tx, Change{
			SyncSetID: ss.ID,
			FileID:    existing.FileID,
			Op:        "mkdir",
			Path:      parent,
			Kind:      "dir",
			Size:      0,
			Version:   version,
			Mtime:     now,
			DeviceID:  devicePtr,
			CreatedAt: now,
		})
		if err != nil {
			return 0, err
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	return maxSeq, nil
}

func versionMismatch(current *FileEntry) *apierr.Error {
	return apierr.Conflict("version_mismatch", "base_version does not match current version", map[string]any{"current": current})
}

func pathConflict(current *FileEntry) *apierr.Error {
	return apierr.Conflict("path_conflict", "path conflicts with an existing entry", map[string]any{"current": current})
}

// resolveFileTargetTx validates optimistic concurrency for a file upload.
func (s *Store) resolveFileTargetTx(ctx context.Context, tx *sql.Tx, ss *SyncSet, path string, baseVersion int64) (*FileEntry, int64, error) {
	existing, err := getFileByPathTx(ctx, tx, ss.ID, path)
	if err != nil {
		return nil, 0, err
	}
	if existing == nil {
		if baseVersion != 0 {
			return nil, 0, versionMismatch(nil)
		}
		return nil, 1, nil
	}
	if existing.Deleted {
		if baseVersion != 0 {
			return nil, 0, versionMismatch(existing)
		}
		return existing, existing.Version + 1, nil
	}
	if existing.Kind == "dir" {
		return nil, 0, pathConflict(existing)
	}
	if ss.Mode == ModeUploadOnly {
		return existing, existing.Version + 1, nil
	}
	if baseVersion == 0 || baseVersion != existing.Version {
		return nil, 0, versionMismatch(existing)
	}
	return existing, existing.Version + 1, nil
}

// resolveDirTargetTx validates optimistic concurrency for mkdir.
func (s *Store) resolveDirTargetTx(ctx context.Context, tx *sql.Tx, ss *SyncSet, path string, baseVersion int64) (*FileEntry, int64, error) {
	existing, err := getFileByPathTx(ctx, tx, ss.ID, path)
	if err != nil {
		return nil, 0, err
	}
	if existing == nil {
		if baseVersion != 0 {
			return nil, 0, versionMismatch(nil)
		}
		return nil, 1, nil
	}
	if existing.Deleted {
		if baseVersion != 0 {
			return nil, 0, versionMismatch(existing)
		}
		return existing, existing.Version + 1, nil
	}
	if existing.Kind == "file" {
		return nil, 0, pathConflict(existing)
	}
	return nil, 0, pathConflict(existing)
}

func (s *Store) insertFileTx(ctx context.Context, tx *sql.Tx, ss *SyncSet, path string, size int64, hash string, version, mtime int64) (*FileEntry, error) {
	now := nowMs()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO files (sync_set_id, path, kind, size, content_hash, version, mtime, deleted, created_at, updated_at)
		 VALUES (?, ?, 'file', ?, ?, ?, ?, 0, ?, ?)`,
		ss.ID, path, size, hash, version, mtime, now, now)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &FileEntry{
		FileID: id, SyncSetID: ss.ID, Path: path, Kind: "file", Size: size,
		ContentHash: &hash, Version: version, Mtime: mtime, CreatedAt: now, UpdatedAt: now,
	}, nil
}

func (s *Store) updateFileContentTx(ctx context.Context, tx *sql.Tx, id int64, size int64, hash string, version, mtime int64) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE files SET kind = 'file', size = ?, content_hash = ?, version = ?, mtime = ?, deleted = 0, updated_at = ?
		 WHERE id = ?`, size, hash, version, mtime, nowMs(), id)
	return err
}
