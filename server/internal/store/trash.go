package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"hsync/server/internal/apierr"
)

const trashColumns = `seq, id, sync_set_id, file_id, original_path, version, size, content_hash,
	reason, device_id, storage_path, created_at, expires_at, restored_at, purged_at`

const trashColumnsAliased = `t.seq, t.id, t.sync_set_id, t.file_id, t.original_path, t.version, t.size,
	t.content_hash, t.reason, t.device_id, t.storage_path, t.created_at, t.expires_at, t.restored_at, t.purged_at`

func scanTrash(row interface{ Scan(...any) error }) (*TrashEntry, error) {
	var t TrashEntry
	var fileID, restored, purged sql.NullInt64
	var hash, device sql.NullString
	if err := row.Scan(&t.Seq, &t.ID, &t.SyncSetID, &fileID, &t.OriginalPath, &t.Version, &t.Size,
		&hash, &t.Reason, &device, &t.StoragePath, &t.CreatedAt, &t.ExpiresAt, &restored, &purged); err != nil {
		return nil, err
	}
	t.FileID = int64Ptr(fileID)
	t.ContentHash = stringPtr(hash)
	t.DeviceID = stringPtr(device)
	t.RestoredAt = int64Ptr(restored)
	t.PurgedAt = int64Ptr(purged)
	return &t, nil
}

// moveFileToTrashTx moves a live file into data/trash and records metadata.
func (s *Store) moveFileToTrashTx(ctx context.Context, tx *sql.Tx, ss *SyncSet, entry *FileEntry, reason, deviceID string) (trashID, storage, abs string, err error) {
	if entry.Kind != "file" {
		return "", "", "", nil
	}
	src, err := s.contentPath(ss, entry.Path)
	if err != nil {
		return "", "", "", err
	}
	if _, err := os.Stat(src); err != nil {
		if os.IsNotExist(err) {
			return "", "", "", nil
		}
		return "", "", "", err
	}
	trashID = newUUID()
	dirRel := filepath.ToSlash(filepath.Join("trash", trashID))
	dirAbs := filepath.Join(s.dataDir, filepath.FromSlash(dirRel))
	if err := mkdirAll(dirAbs); err != nil {
		return "", "", "", err
	}
	fileName := filepath.Base(src)
	storage = filepath.ToSlash(filepath.Join(dirRel, fileName))
	abs = filepath.Join(dirAbs, fileName)
	if err := os.Rename(src, abs); err != nil {
		_ = os.Remove(dirAbs)
		return "", "", "", err
	}
	now := nowMs()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO trash (id, sync_set_id, file_id, original_path, version, size, content_hash,
		   reason, device_id, storage_path, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		trashID, ss.ID, entry.FileID, entry.Path, entry.Version, entry.Size,
		nullString(entry.ContentHash), reason, deviceIDOrNil(deviceID), storage, now, s.trashExpiry(now)); err != nil {
		_ = os.Rename(abs, src)
		_ = os.Remove(abs)
		_ = os.Remove(dirAbs)
		return "", "", "", err
	}
	return trashID, storage, abs, nil
}

func (s *Store) getTrash(ctx context.Context, id string) (*TrashEntry, error) {
	t, err := scanTrash(s.db.QueryRowContext(ctx,
		`SELECT `+trashColumns+` FROM trash WHERE id = ? AND purged_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apierr.NotFound("trash entry not found")
	}
	return t, err
}

// ListTrash returns trash entries accessible to a device, newest first.
func (s *Store) ListTrash(ctx context.Context, deviceID, syncSetID string, beforeSeq int64, limit int) ([]TrashEntry, bool, error) {
	if syncSetID != "" {
		if _, err := s.GetSyncSetForDevice(ctx, deviceID, syncSetID); err != nil {
			return nil, false, err
		}
	}
	query := `SELECT ` + trashColumnsAliased + `
		FROM trash t
		JOIN sync_set_devices d ON d.sync_set_id = t.sync_set_id AND d.device_id = ? AND d.enabled = 1
		WHERE t.purged_at IS NULL`
	args := []any{deviceID}
	if syncSetID != "" {
		query += ` AND t.sync_set_id = ?`
		args = append(args, syncSetID)
	}
	if beforeSeq > 0 {
		query += ` AND t.seq < ?`
		args = append(args, beforeSeq)
	}
	query += ` ORDER BY t.seq DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []TrashEntry
	for rows.Next() {
		t, err := scanTrash(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, nil
}

// RestoreTrash moves a trashed file back into its sync set as a new version.
func (s *Store) RestoreTrash(ctx context.Context, deviceID, trashID, destPath string) (*FileEntry, int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	t, err := s.getTrash(ctx, trashID)
	if err != nil {
		return nil, 0, err
	}
	ss, err := s.GetSyncSetForDevice(ctx, deviceID, t.SyncSetID)
	if err != nil {
		return nil, 0, err
	}
	if ss.Mode == ModeReadOnly {
		return nil, 0, apierr.Forbidden("mode_read_only", "sync set is read-only")
	}
	return s.restoreTrashLocked(ctx, ss, t, destPath, &deviceID)
}

// RestoreTrashAsAdmin restores a trash entry from the admin console. It skips
// device-scope checks and records the change without a device id.
func (s *Store) RestoreTrashAsAdmin(ctx context.Context, trashID, destPath string) (*FileEntry, int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	t, err := s.getTrash(ctx, trashID)
	if err != nil {
		return nil, 0, err
	}
	ss, err := s.GetSyncSet(ctx, t.SyncSetID)
	if err != nil {
		return nil, 0, err
	}
	return s.restoreTrashLocked(ctx, ss, t, destPath, nil)
}

func (s *Store) restoreTrashLocked(ctx context.Context, ss *SyncSet, t *TrashEntry, destPath string, device *string) (*FileEntry, int64, error) {
	if t.RestoredAt != nil {
		return nil, 0, apierr.Conflict("path_conflict", "trash entry has already been restored", nil)
	}
	if destPath == "" {
		destPath = t.OriginalPath
	}
	if err := ValidatePath(destPath); err != nil {
		return nil, 0, err
	}
	target, err := s.contentPath(ss, destPath)
	if err != nil {
		return nil, 0, err
	}
	storageAbs, err := s.trashStoragePath(t.StoragePath)
	if err != nil {
		return nil, 0, err
	}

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

	existing, err := getFileByPathTx(ctx, tx, ss.ID, destPath)
	if err != nil {
		return nil, 0, err
	}
	if existing != nil && !existing.Deleted {
		return nil, 0, pathConflict(existing)
	}
	var version int64
	if existing == nil {
		version = 1
	} else {
		version = existing.Version + 1
	}
	deviceID := ""
	if device != nil {
		deviceID = *device
	}
	parentsSeq, err := s.ensureParentsTx(ctx, tx, ss, destPath, deviceID)
	if err != nil {
		return nil, 0, err
	}
	if existing == nil || existing.Deleted {
		_ = os.Remove(target)
	}
	if err := os.Rename(storageAbs, target); err != nil {
		return nil, 0, err
	}
	restored := true
	rollbackFS := func() {
		if restored {
			_ = os.Rename(target, storageAbs)
		}
	}
	now := nowMs()
	var entry *FileEntry
	if existing == nil {
		entry, err = s.insertFileTx(ctx, tx, ss, destPath, t.Size, valueOrEmpty(t.ContentHash), version, now)
	} else {
		err = s.updateFileContentTx(ctx, tx, existing.FileID, t.Size, valueOrEmpty(t.ContentHash), version, now)
		if err == nil {
			hash := valueOrEmpty(t.ContentHash)
			entry = &FileEntry{
				FileID: existing.FileID, SyncSetID: ss.ID, Path: destPath, Kind: "file",
				Size: t.Size, ContentHash: &hash, Version: version, Mtime: now,
				CreatedAt: existing.CreatedAt, UpdatedAt: now,
			}
		}
	}
	if err != nil {
		rollbackFS()
		return nil, 0, err
	}
	restored = true
	changeSeq, err := insertChangeTx(ctx, tx, Change{
		SyncSetID: ss.ID, FileID: entry.FileID, Op: "restore", Path: destPath, Kind: "file",
		Size: entry.Size, ContentHash: entry.ContentHash, Version: entry.Version, Mtime: now,
		DeviceID: device, CreatedAt: now,
	})
	if err != nil {
		rollbackFS()
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE trash SET restored_at = ? WHERE id = ?`, now, t.ID); err != nil {
		rollbackFS()
		return nil, 0, err
	}
	if err := tx.Commit(); err != nil {
		rollbackFS()
		return nil, 0, err
	}
	committed = true
	_ = os.Remove(filepath.Dir(storageAbs))
	if parentsSeq > changeSeq {
		changeSeq = parentsSeq
	}
	return entry, changeSeq, nil
}

func valueOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// PurgeTrash permanently deletes one trash entry.
func (s *Store) PurgeTrash(ctx context.Context, deviceID, trashID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	t, err := s.getTrash(ctx, trashID)
	if err != nil {
		return err
	}
	if _, err := s.GetSyncSetForDevice(ctx, deviceID, t.SyncSetID); err != nil {
		return err
	}
	return s.purgeTrashLocked(ctx, t)
}

// PurgeTrashAsAdmin permanently deletes a trash entry from the admin console.
func (s *Store) PurgeTrashAsAdmin(ctx context.Context, trashID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	t, err := s.getTrash(ctx, trashID)
	if err != nil {
		return err
	}
	return s.purgeTrashLocked(ctx, t)
}

func (s *Store) purgeTrashLocked(ctx context.Context, t *TrashEntry) error {
	if t.RestoredAt == nil {
		if abs, err := s.trashStoragePath(t.StoragePath); err == nil {
			_ = os.Remove(abs)
			_ = os.Remove(filepath.Dir(abs))
		}
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM trash WHERE id = ?`, t.ID)
	return err
}

// CleanTrash removes expired entries and enforces the size cap.
func (s *Store) CleanTrash(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	now := nowMs()

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, storage_path FROM trash
		 WHERE restored_at IS NULL AND purged_at IS NULL AND expires_at <= ?`, now)
	if err != nil {
		return err
	}
	type row struct{ id, storage string }
	var expired []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.storage); err != nil {
			rows.Close()
			return err
		}
		expired = append(expired, r)
	}
	rows.Close()
	for _, r := range expired {
		s.removeTrashStorage(r.storage)
		if _, err := s.db.ExecContext(ctx, `DELETE FROM trash WHERE id = ?`, r.id); err != nil {
			return err
		}
	}

	maxBytes := s.opts.Trash.MaxBytes
	if maxBytes <= 0 {
		return nil
	}
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(size), 0) FROM trash WHERE restored_at IS NULL AND purged_at IS NULL`).Scan(&total); err != nil {
		return err
	}
	if total <= maxBytes {
		return nil
	}
	rows, err = s.db.QueryContext(ctx,
		`SELECT id, storage_path, size FROM trash
		 WHERE restored_at IS NULL AND purged_at IS NULL
		 ORDER BY created_at, seq`)
	if err != nil {
		return err
	}
	type sizedRow struct {
		id, storage string
		size        int64
	}
	var oldest []sizedRow
	for rows.Next() {
		var r sizedRow
		if err := rows.Scan(&r.id, &r.storage, &r.size); err != nil {
			rows.Close()
			return err
		}
		oldest = append(oldest, r)
	}
	rows.Close()
	for _, r := range oldest {
		if total <= maxBytes {
			break
		}
		s.removeTrashStorage(r.storage)
		if _, err := s.db.ExecContext(ctx, `DELETE FROM trash WHERE id = ?`, r.id); err != nil {
			return err
		}
		total -= r.size
	}
	return nil
}

func (s *Store) removeTrashStorage(storage string) {
	abs, err := s.trashStoragePath(storage)
	if err != nil {
		return
	}
	_ = os.Remove(abs)
	_ = os.Remove(filepath.Dir(abs))
}
