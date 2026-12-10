package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"hsync/server/internal/apierr"
)

const syncSetColumns = `id, name, root_path, mode, delete_confirm_threshold, created_at, updated_at`

func scanSyncSet(row interface{ Scan(...any) error }) (*SyncSet, error) {
	var ss SyncSet
	if err := row.Scan(&ss.ID, &ss.Name, &ss.RootPath, &ss.Mode, &ss.DeleteConfirmThreshold, &ss.CreatedAt, &ss.UpdatedAt); err != nil {
		return nil, err
	}
	return &ss, nil
}

// CreateSyncSet creates a sync set and its physical root directory.
func (s *Store) CreateSyncSet(ctx context.Context, id, name, root, mode string, deleteThreshold int) (*SyncSet, error) {
	if err := ValidateSyncSetID(id); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("sync set name must not be empty")
	}
	normalizedRoot, err := NormalizeRootPath(root)
	if err != nil {
		return nil, err
	}
	root = normalizedRoot
	switch mode {
	case ModeBidirectional, ModeReadOnly, ModeUploadOnly:
	default:
		return nil, fmt.Errorf("invalid mode %q", mode)
	}
	if deleteThreshold < 0 {
		return nil, fmt.Errorf("delete threshold must be >= 0")
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.checkRootConflict(ctx, root); err != nil {
		return nil, err
	}

	now := nowMs()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sync_sets (id, name, root_path, mode, delete_confirm_threshold, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, name, root, mode, deleteThreshold, now, now); err != nil {
		return nil, fmt.Errorf("create sync set: %w", err)
	}
	rootDir, err := joinUnder(filepath.Join(s.dataDir, "files"), root)
	if err != nil {
		return nil, err
	}
	if err := mkdirAll(rootDir); err != nil {
		return nil, err
	}
	return &SyncSet{
		ID:                     id,
		Name:                   name,
		RootPath:               root,
		Mode:                   mode,
		DeleteConfirmThreshold: deleteThreshold,
		CreatedAt:              now,
		UpdatedAt:              now,
	}, nil
}

// GetSyncSet returns a sync set without checking device access.
func (s *Store) GetSyncSet(ctx context.Context, id string) (*SyncSet, error) {
	ss, err := scanSyncSet(s.db.QueryRowContext(ctx,
		`SELECT `+syncSetColumns+` FROM sync_sets WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apierr.NotFound("sync set not found")
	}
	return ss, err
}

// GetSyncSetForDevice returns a sync set only if the device is granted access.
func (s *Store) GetSyncSetForDevice(ctx context.Context, deviceID, id string) (*SyncSet, error) {
	ss, err := scanSyncSet(s.db.QueryRowContext(ctx,
		`SELECT s.id, s.name, s.root_path, s.mode, s.delete_confirm_threshold, s.created_at, s.updated_at
		 FROM sync_sets s
		 JOIN sync_set_devices d ON d.sync_set_id = s.id
		 WHERE s.id = ? AND d.device_id = ? AND d.enabled = 1`, id, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apierr.Forbidden("forbidden", "device is not granted access to this sync set")
	}
	return ss, err
}

// ListSyncSetsForDevice returns sync sets granted to a device.
func (s *Store) ListSyncSetsForDevice(ctx context.Context, deviceID string) ([]SyncSet, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.id, s.name, s.root_path, s.mode, s.delete_confirm_threshold, s.created_at, s.updated_at
		 FROM sync_sets s
		 JOIN sync_set_devices d ON d.sync_set_id = s.id
		 WHERE d.device_id = ? AND d.enabled = 1
		 ORDER BY s.id`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SyncSet
	for rows.Next() {
		ss, err := scanSyncSet(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *ss)
	}
	return out, rows.Err()
}

// ListAllSyncSets returns every sync set (admin use).
func (s *Store) ListAllSyncSets(ctx context.Context) ([]SyncSet, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+syncSetColumns+` FROM sync_sets ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SyncSet
	for rows.Next() {
		ss, err := scanSyncSet(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *ss)
	}
	return out, rows.Err()
}

// GrantSyncSet grants a device access to a sync set.
func (s *Store) GrantSyncSet(ctx context.Context, syncSetID, deviceID, localHint string) error {
	if _, err := s.GetSyncSet(ctx, syncSetID); err != nil {
		return err
	}
	now := nowMs()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sync_set_devices (sync_set_id, device_id, enabled, last_seq, local_hint, updated_at)
		 VALUES (?, ?, 1, 0, ?, ?)
		 ON CONFLICT(sync_set_id, device_id) DO UPDATE SET
		   enabled = 1,
		   local_hint = excluded.local_hint,
		   updated_at = excluded.updated_at`,
		syncSetID, deviceID, localHint, now)
	if err != nil {
		return fmt.Errorf("grant sync set: %w", err)
	}
	return nil
}

// RevokeSyncSet disables a device's access to a sync set.
func (s *Store) RevokeSyncSet(ctx context.Context, syncSetID, deviceID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sync_set_devices SET enabled = 0, updated_at = ?
		 WHERE sync_set_id = ? AND device_id = ?`, nowMs(), syncSetID, deviceID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return apierr.NotFound("grant not found")
	}
	return nil
}

// checkRootConflict rejects a root that equals or contains/overlaps an
// existing sync set root.
func (s *Store) checkRootConflict(ctx context.Context, root string) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id, root_path FROM sync_sets ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, existing string
		if err := rows.Scan(&id, &existing); err != nil {
			return err
		}
		if normalized, err := NormalizeRootPath(existing); err == nil {
			existing = normalized
		}
		if rootsOverlap(root, existing) {
			return apierr.Conflict("root_conflict",
				fmt.Sprintf("sync set root %q overlaps existing sync set %q", displayRoot(root), id),
				map[string]any{
					"conflicting_sync_set_id": id,
					"conflicting_root":        displayRoot(existing),
				})
		}
	}
	return rows.Err()
}

func rootsOverlap(a, b string) bool {
	if a == "" || b == "" {
		return true // the whole data/files tree overlaps everything
	}
	if runtime.GOOS == "windows" {
		a, b = strings.ToLower(a), strings.ToLower(b)
	}
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func displayRoot(root string) string {
	if root == "" {
		return "(data/files root)"
	}
	return root
}

// ReportCursor records the highest applied change sequence for a device.
func (s *Store) ReportCursor(ctx context.Context, deviceID, syncSetID string, lastSeq int64) error {
	if lastSeq < 0 {
		return apierr.BadRequest("last_seq must be >= 0")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sync_set_devices SET last_seq = MAX(last_seq, ?), updated_at = ?
		 WHERE sync_set_id = ? AND device_id = ? AND enabled = 1`,
		lastSeq, nowMs(), syncSetID, deviceID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return apierr.Forbidden("forbidden", "device is not granted access to this sync set")
	}
	return nil
}
