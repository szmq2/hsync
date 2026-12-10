package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"hsync/server/internal/apierr"
)

const (
	MinChunkSize     int64 = 1 << 20
	DefaultChunkSize int64 = 4 << 20
	MaxChunkSize     int64 = 8 << 20
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	hashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

const uploadColumns = `id, sync_set_id, device_id, path, base_version, size, mtime, chunk_size,
	content_hash, status, temp_dir, result_file_id, result_version, created_at, updated_at, expires_at`

func scanUpload(row interface{ Scan(...any) error }) (*Upload, error) {
	var u Upload
	var resultFile, resultVersion sql.NullInt64
	if err := row.Scan(&u.ID, &u.SyncSetID, &u.DeviceID, &u.Path, &u.BaseVersion, &u.Size,
		&u.Mtime, &u.ChunkSize, &u.ContentHash, &u.Status, &u.TempDir,
		&resultFile, &resultVersion, &u.CreatedAt, &u.UpdatedAt, &u.ExpiresAt); err != nil {
		return nil, err
	}
	u.ResultFileID = int64Ptr(resultFile)
	u.ResultVersion = int64Ptr(resultVersion)
	return &u, nil
}

func expectedPartCount(size, chunkSize int64) int64 {
	if size <= 0 {
		return 0
	}
	return (size + chunkSize - 1) / chunkSize
}

func partSize(size, chunkSize int64, index int64) int64 {
	offset := index * chunkSize
	if offset >= size {
		return 0
	}
	remaining := size - offset
	if remaining > chunkSize {
		return chunkSize
	}
	return remaining
}

func validateUploadRequest(req UploadRequest) error {
	if !uuidPattern.MatchString(req.UploadID) {
		return apierr.BadRequest("upload_id must be a UUID")
	}
	if err := ValidatePath(req.Path); err != nil {
		return err
	}
	if req.Size < 0 {
		return apierr.BadRequest("size must be >= 0")
	}
	if req.BaseVersion < 0 {
		return apierr.BadRequest("base_version must be >= 0")
	}
	if req.ChunkSize < MinChunkSize || req.ChunkSize > MaxChunkSize || req.ChunkSize&(req.ChunkSize-1) != 0 {
		return apierr.Unprocessable("invalid_chunk_size", "chunk_size must be a power of two between 1 MiB and 8 MiB", nil)
	}
	if !hashPattern.MatchString(req.ContentHash) {
		return apierr.BadRequest("content_hash must be 64 lowercase hex characters")
	}
	return nil
}

// CreateUpload creates or returns an upload session.
func (s *Store) CreateUpload(ctx context.Context, deviceID string, ss *SyncSet, req UploadRequest) (*Upload, error) {
	if ss.Mode == ModeReadOnly {
		return nil, apierr.Forbidden("mode_read_only", "sync set is read-only")
	}
	if err := validateUploadRequest(req); err != nil {
		return nil, err
	}

	if existing, err := s.getUpload(ctx, req.UploadID); err == nil {
		if existing.DeviceID != deviceID || existing.SyncSetID != ss.ID ||
			existing.Path != req.Path || existing.BaseVersion != req.BaseVersion ||
			existing.Size != req.Size || existing.Mtime != req.Mtime ||
			existing.ChunkSize != req.ChunkSize || existing.ContentHash != req.ContentHash {
			return nil, apierr.Conflict("upload_id_conflict", "upload_id already exists with different parameters", nil)
		}
		switch existing.Status {
		case "open":
			return s.loadReceivedParts(ctx, existing)
		case "completed":
			return s.loadReceivedParts(ctx, existing)
		case "aborted":
			return nil, apierr.Conflict("upload_aborted", "upload session was aborted", nil)
		case "expired":
			return nil, apierr.Conflict("upload_expired", "upload session expired", nil)
		}
		return nil, apierr.Conflict("upload_id_conflict", "upload session is not usable", nil)
	} else if !isNotFound(err) {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, _, err := s.resolveFileTargetTx(ctx, tx, ss, req.Path, req.BaseVersion); err != nil {
		return nil, err
	}
	now := nowMs()
	tempDir := filepath.ToSlash(filepath.Join("tmp", "uploads", req.UploadID))
	if err := mkdirAll(filepath.Join(s.dataDir, tempDir)); err != nil {
		return nil, err
	}
	expires := now + s.opts.UploadExpiry.Milliseconds()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO uploads (id, sync_set_id, device_id, path, base_version, size, mtime, chunk_size,
		   content_hash, status, temp_dir, created_at, updated_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, ?, ?, ?)`,
		req.UploadID, ss.ID, deviceID, req.Path, req.BaseVersion, req.Size, req.Mtime,
		req.ChunkSize, req.ContentHash, tempDir, now, now, expires); err != nil {
		return nil, fmt.Errorf("create upload: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &Upload{
		ID: req.UploadID, SyncSetID: ss.ID, DeviceID: deviceID, Path: req.Path,
		BaseVersion: req.BaseVersion, Size: req.Size, Mtime: req.Mtime, ChunkSize: req.ChunkSize,
		ContentHash: req.ContentHash, Status: "open", TempDir: tempDir,
		CreatedAt: now, UpdatedAt: now, ExpiresAt: expires,
	}, nil
}

func isNotFound(err error) bool {
	var ae *apierr.Error
	return errors.As(err, &ae) && ae.Code == "not_found"
}

func (s *Store) getUpload(ctx context.Context, uploadID string) (*Upload, error) {
	u, err := scanUpload(s.db.QueryRowContext(ctx,
		`SELECT `+uploadColumns+` FROM uploads WHERE id = ?`, uploadID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apierr.NotFound("upload not found")
	}
	return u, err
}

func (s *Store) loadReceivedParts(ctx context.Context, u *Upload) (*Upload, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT part_index FROM upload_parts WHERE upload_id = ? ORDER BY part_index`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	u.ReceivedParts = nil
	for rows.Next() {
		var idx int
		if err := rows.Scan(&idx); err != nil {
			return nil, err
		}
		u.ReceivedParts = append(u.ReceivedParts, idx)
	}
	return u, rows.Err()
}

// UploadForDevice returns an upload session owned by the device.
func (s *Store) UploadForDevice(ctx context.Context, deviceID, uploadID string) (*Upload, error) {
	u, err := s.getUpload(ctx, uploadID)
	if err != nil {
		return nil, err
	}
	if u.DeviceID != deviceID {
		return nil, apierr.NotFound("upload not found")
	}
	if _, err := s.GetSyncSetForDevice(ctx, deviceID, u.SyncSetID); err != nil {
		return nil, err
	}
	return s.loadReceivedParts(ctx, u)
}

// PutUploadPart stores one verified chunk.
func (s *Store) PutUploadPart(ctx context.Context, deviceID, uploadID string, index int, data []byte, declaredHash string) error {
	u, err := s.UploadForDevice(ctx, deviceID, uploadID)
	if err != nil {
		return err
	}
	switch u.Status {
	case "open":
	case "aborted":
		return apierr.Conflict("upload_aborted", "upload session was aborted", nil)
	case "expired":
		return apierr.Conflict("upload_expired", "upload session expired", nil)
	default:
		return apierr.Conflict("upload_id_conflict", "upload session is already completed", nil)
	}
	if nowMs() > u.ExpiresAt {
		return apierr.Conflict("upload_expired", "upload session expired", nil)
	}
	count := expectedPartCount(u.Size, u.ChunkSize)
	if int64(index) < 0 || int64(index) >= count {
		return apierr.BadRequest("part_index out of range")
	}
	wantSize := partSize(u.Size, u.ChunkSize, int64(index))
	if int64(len(data)) != wantSize {
		return apierr.BadRequest(fmt.Sprintf("part size mismatch: got %d, want %d", len(data), wantSize))
	}
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	declared := strings.ToLower(strings.TrimSpace(declaredHash))
	if actual != declared {
		return apierr.Unprocessable("hash_mismatch", "chunk SHA-256 does not match", map[string]any{
			"part_index": index, "expected": declared, "actual": actual,
		})
	}
	tempDir := filepath.Join(s.dataDir, filepath.FromSlash(u.TempDir))
	if err := mkdirAll(tempDir); err != nil {
		return err
	}
	partPath := filepath.Join(tempDir, fmt.Sprintf("%06d.part", index))
	tmpPath := partPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, partPath); err != nil {
		os.Remove(tmpPath)
		return err
	}
	now := nowMs()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO upload_parts (upload_id, part_index, offset, size, sha256, received_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(upload_id, part_index) DO UPDATE SET
		   offset = excluded.offset, size = excluded.size, sha256 = excluded.sha256, received_at = excluded.received_at`,
		u.ID, index, int64(index)*u.ChunkSize, wantSize, actual, now); err != nil {
		return err
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE uploads SET updated_at = ? WHERE id = ?`, now, u.ID)
	return nil
}

// CompleteUpload verifies chunks, finalizes the file, and versions it.
func (s *Store) CompleteUpload(ctx context.Context, deviceID, uploadID, suppliedHash string) (*FileEntry, int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	u, err := s.UploadForDevice(ctx, deviceID, uploadID)
	if err != nil {
		return nil, 0, err
	}
	switch u.Status {
	case "completed":
		if u.ResultFileID == nil {
			return nil, 0, apierr.New(500, "internal", "completed upload has no result")
		}
		entry, err := s.GetFile(ctx, u.SyncSetID, *u.ResultFileID)
		return entry, 0, err
	case "aborted":
		return nil, 0, apierr.Conflict("upload_aborted", "upload session was aborted", nil)
	case "expired":
		return nil, 0, apierr.Conflict("upload_expired", "upload session expired", nil)
	}
	if nowMs() > u.ExpiresAt {
		return nil, 0, apierr.Conflict("upload_expired", "upload session expired", nil)
	}
	ss, err := s.GetSyncSet(ctx, u.SyncSetID)
	if err != nil {
		return nil, 0, err
	}
	if suppliedHash != "" && suppliedHash != u.ContentHash {
		return nil, 0, apierr.Unprocessable("hash_mismatch", "content_hash does not match upload session", nil)
	}

	missing, err := s.verifyParts(ctx, u)
	if err != nil {
		return nil, 0, err
	}
	if len(missing) > 0 {
		return nil, 0, apierr.WithDetails(409, "upload_incomplete", "upload has missing parts",
			map[string]any{"missing_parts": missing})
	}

	tempDir := filepath.Join(s.dataDir, filepath.FromSlash(u.TempDir))
	assembled := filepath.Join(tempDir, "assembled.tmp")
	actualHash, err := assembleParts(assembled, u, tempDir)
	if err != nil {
		return nil, 0, err
	}
	if actualHash != u.ContentHash {
		os.Remove(assembled)
		return nil, 0, apierr.Unprocessable("hash_mismatch", "whole-file SHA-256 does not match", map[string]any{
			"expected": u.ContentHash, "actual": actualHash,
		})
	}

	target, err := s.contentPath(ss, u.Path)
	if err != nil {
		return nil, 0, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		os.Remove(assembled)
		return nil, 0, err
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	existing, newVersion, err := s.resolveFileTargetTx(ctx, tx, ss, u.Path, u.BaseVersion)
	if err != nil {
		os.Remove(assembled)
		return nil, 0, err
	}
	parentsSeq, err := s.ensureParentsTx(ctx, tx, ss, u.Path, deviceID)
	if err != nil {
		os.Remove(assembled)
		return nil, 0, err
	}

	var oldTrashAbs string
	var oldMoved bool
	if existing != nil && !existing.Deleted {
		_, _, abs, err := s.moveFileToTrashTx(ctx, tx, ss, existing, "overwrite", deviceID)
		if err != nil {
			os.Remove(assembled)
			return nil, 0, err
		}
		if abs != "" {
			oldTrashAbs = abs
			oldMoved = true
		}
	}

	installed := false
	if existing == nil || existing.Deleted {
		_ = os.Remove(target)
	}
	if err := os.Rename(assembled, target); err != nil {
		if oldMoved {
			_ = os.Rename(oldTrashAbs, target)
		}
		return nil, 0, err
	}
	installed = true

	rollbackFS := func() {
		if installed {
			_ = os.Remove(target)
		}
		if oldMoved {
			_ = os.Rename(oldTrashAbs, target)
		}
		_ = os.Remove(assembled)
	}

	var entry *FileEntry
	if existing == nil {
		entry, err = s.insertFileTx(ctx, tx, ss, u.Path, u.Size, u.ContentHash, newVersion, u.Mtime)
	} else {
		err = s.updateFileContentTx(ctx, tx, existing.FileID, u.Size, u.ContentHash, newVersion, u.Mtime)
		if err == nil {
			copiedHash := u.ContentHash
			entry = &FileEntry{
				FileID: existing.FileID, SyncSetID: ss.ID, Path: u.Path, Kind: "file",
				Size: u.Size, ContentHash: &copiedHash, Version: newVersion, Mtime: u.Mtime,
				CreatedAt: existing.CreatedAt, UpdatedAt: nowMs(),
			}
		}
	}
	if err != nil {
		rollbackFS()
		return nil, 0, err
	}
	now := nowMs()
	changeSeq, err := insertChangeTx(ctx, tx, Change{
		SyncSetID: ss.ID, FileID: entry.FileID, Op: "upsert", Path: entry.Path, Kind: "file",
		Size: entry.Size, ContentHash: entry.ContentHash, Version: entry.Version, Mtime: entry.Mtime,
		DeviceID: &deviceID, CreatedAt: now,
	})
	if err != nil {
		rollbackFS()
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE uploads SET status = 'completed', result_file_id = ?, result_version = ?, updated_at = ?
		 WHERE id = ?`, entry.FileID, entry.Version, now, u.ID); err != nil {
		rollbackFS()
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM upload_parts WHERE upload_id = ?`, u.ID); err != nil {
		rollbackFS()
		return nil, 0, err
	}
	if err := tx.Commit(); err != nil {
		rollbackFS()
		return nil, 0, err
	}
	committed = true
	_ = os.RemoveAll(tempDir)
	if parentsSeq > changeSeq {
		changeSeq = parentsSeq
	}
	return entry, changeSeq, nil
}

func (s *Store) verifyParts(ctx context.Context, u *Upload) ([]int, error) {
	count := expectedPartCount(u.Size, u.ChunkSize)
	rows, err := s.db.QueryContext(ctx,
		`SELECT part_index, size, sha256 FROM upload_parts WHERE upload_id = ?`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stored := map[int]int64{}
	storedHash := map[int]string{}
	for rows.Next() {
		var idx int
		var size int64
		var hash string
		if err := rows.Scan(&idx, &size, &hash); err != nil {
			return nil, err
		}
		stored[idx] = size
		storedHash[idx] = hash
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	tempDir := filepath.Join(s.dataDir, filepath.FromSlash(u.TempDir))
	var missing []int
	for i := int64(0); i < count; i++ {
		want := partSize(u.Size, u.ChunkSize, i)
		gotSize, ok := stored[int(i)]
		if !ok || gotSize != want || storedHash[int(i)] == "" {
			missing = append(missing, int(i))
			continue
		}
		info, err := os.Stat(filepath.Join(tempDir, fmt.Sprintf("%06d.part", i)))
		if err != nil || info.Size() != want {
			missing = append(missing, int(i))
		}
	}
	return missing, nil
}

func assembleParts(dest string, u *Upload, tempDir string) (string, error) {
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	w := io.MultiWriter(f, h)
	count := expectedPartCount(u.Size, u.ChunkSize)
	for i := int64(0); i < count; i++ {
		partPath := filepath.Join(tempDir, fmt.Sprintf("%06d.part", i))
		src, err := os.Open(partPath)
		if err != nil {
			return "", err
		}
		_, copyErr := io.Copy(w, src)
		closeErr := src.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// CancelUpload aborts an open upload session and removes its temporary files.
func (s *Store) CancelUpload(ctx context.Context, deviceID, uploadID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	u, err := s.UploadForDevice(ctx, deviceID, uploadID)
	if err != nil {
		return err
	}
	switch u.Status {
	case "completed":
		return apierr.Conflict("upload_id_conflict", "completed upload cannot be cancelled", nil)
	case "aborted", "expired":
		return nil
	}
	now := nowMs()
	if _, err := s.db.ExecContext(ctx,
		`UPDATE uploads SET status = 'aborted', updated_at = ? WHERE id = ?`, now, u.ID); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM upload_parts WHERE upload_id = ?`, u.ID); err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Join(s.dataDir, filepath.FromSlash(u.TempDir)))
	return nil
}

// CleanupUploads expires stale sessions and removes their temporary files.
func (s *Store) CleanupUploads(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	now := nowMs()
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, temp_dir FROM uploads WHERE status = 'open' AND expires_at <= ?`, now)
	if err != nil {
		return err
	}
	type expiredUpload struct{ id, tempDir string }
	var expired []expiredUpload
	for rows.Next() {
		var e expiredUpload
		if err := rows.Scan(&e.id, &e.tempDir); err != nil {
			rows.Close()
			return err
		}
		expired = append(expired, e)
	}
	rows.Close()
	for _, e := range expired {
		_, _ = s.db.ExecContext(ctx, `UPDATE uploads SET status = 'expired', updated_at = ? WHERE id = ?`, now, e.id)
		_, _ = s.db.ExecContext(ctx, `DELETE FROM upload_parts WHERE upload_id = ?`, e.id)
		_ = os.RemoveAll(filepath.Join(s.dataDir, filepath.FromSlash(e.tempDir)))
	}
	return nil
}

// TrashExpiry returns the expiry timestamp for a newly trashed file.
func (s *Store) trashExpiry(now int64) int64 {
	days := s.opts.Trash.RetentionDays
	if days <= 0 {
		return math.MaxInt64
	}
	return now + int64(days)*24*60*60*1000
}
