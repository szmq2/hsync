package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hsync/server/internal/apierr"
)

// AdminOnlineWindow is how recently a device must have been seen to count as online.
const AdminOnlineWindow = 5 * time.Minute

// AdminPasswordHash returns the stored administrator password hash, or "" when
// no administrator password has been configured yet.
func (s *Store) AdminPasswordHash(ctx context.Context) (string, error) {
	var hash string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM admin_settings WHERE id = 1`).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return hash, err
}

// SetAdminPassword stores a new administrator password hash.
func (s *Store) SetAdminPassword(ctx context.Context, hash string) error {
	if hash == "" {
		return apierr.BadRequest("password hash must not be empty")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO admin_settings (id, password_hash, updated_at) VALUES (1, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET password_hash = excluded.password_hash, updated_at = excluded.updated_at`,
		hash, nowMs())
	return err
}

// Overview is the dashboard summary.
type Overview struct {
	DevicesTotal  int
	DevicesOnline int
	SyncSets      int
	Files         int64
	FileBytes     int64
	TrashCount    int64
	TrashBytes    int64
}

// Overview computes dashboard counters.
func (s *Store) Overview(ctx context.Context) (*Overview, error) {
	var o Overview
	onlineSince := nowMs() - AdminOnlineWindow.Milliseconds()
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE
		   WHEN revoked_at IS NULL AND last_seen_at IS NOT NULL AND last_seen_at >= ? THEN 1 ELSE 0 END), 0)
		 FROM devices`, onlineSince).Scan(&o.DevicesTotal, &o.DevicesOnline); err != nil {
		return nil, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_sets`).Scan(&o.SyncSets); err != nil {
		return nil, err
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(size), 0) FROM files WHERE deleted = 0 AND kind = 'file'`).
		Scan(&o.Files, &o.FileBytes); err != nil {
		return nil, err
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(size), 0) FROM trash WHERE restored_at IS NULL AND purged_at IS NULL`).
		Scan(&o.TrashCount, &o.TrashBytes); err != nil {
		return nil, err
	}
	return &o, nil
}

// SyncSetStats is a sync set with its live file counters.
type SyncSetStats struct {
	SyncSet
	Files int64
	Bytes int64
}

// ListSyncSetsWithStats returns every sync set with live file counters.
func (s *Store) ListSyncSetsWithStats(ctx context.Context) ([]SyncSetStats, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.id, s.name, s.root_path, s.mode, s.delete_confirm_threshold, s.created_at, s.updated_at,
		        COALESCE(SUM(CASE WHEN f.deleted = 0 AND f.kind = 'file' THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN f.deleted = 0 AND f.kind = 'file' THEN f.size ELSE 0 END), 0)
		 FROM sync_sets s
		 LEFT JOIN files f ON f.sync_set_id = s.id
		 GROUP BY s.id
		 ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SyncSetStats{}
	for rows.Next() {
		var item SyncSetStats
		if err := rows.Scan(&item.ID, &item.Name, &item.RootPath, &item.Mode, &item.DeleteConfirmThreshold,
			&item.CreatedAt, &item.UpdatedAt, &item.Files, &item.Bytes); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// SetSyncSetMode updates the synchronization mode of a sync set.
func (s *Store) SetSyncSetMode(ctx context.Context, id, mode string) (*SyncSet, error) {
	switch mode {
	case ModeBidirectional, ModeReadOnly, ModeUploadOnly:
	default:
		return nil, apierr.BadRequest("mode must be bidirectional, read_only or upload_only")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE sync_sets SET mode = ?, updated_at = ? WHERE id = ?`, mode, nowMs(), id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, apierr.NotFound("sync set not found")
	}
	return s.GetSyncSet(ctx, id)
}

// RevokeDeviceByID revokes a device by its id.
func (s *Store) RevokeDeviceByID(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE devices SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, nowMs(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apierr.NotFound("device not found")
	}
	return nil
}

// DeleteDeviceByID permanently removes a revoked device by its id.
func (s *Store) DeleteDeviceByID(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM devices WHERE id = ? AND revoked_at IS NOT NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var revoked sql.NullInt64
		err := s.db.QueryRowContext(ctx, `SELECT revoked_at FROM devices WHERE id = ?`, id).Scan(&revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return apierr.NotFound("device not found")
		}
		if err != nil {
			return err
		}
		return apierr.Conflict("device_not_revoked", "请先吊销该设备再删除", nil)
	}
	return nil
}

// DeviceGrant describes a device's access state for one sync set.
type DeviceGrant struct {
	DeviceID   string
	DeviceName string
	RevokedAt  *int64
	Enabled    bool
	LastSeq    int64
	LocalHint  *string
}

// ListDeviceGrants returns every device with its grant state for a sync set.
func (s *Store) ListDeviceGrants(ctx context.Context, syncSetID string) ([]DeviceGrant, error) {
	if _, err := s.GetSyncSet(ctx, syncSetID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.id, d.name, d.revoked_at, COALESCE(sd.enabled, 0), COALESCE(sd.last_seq, 0), sd.local_hint
		 FROM devices d
		 LEFT JOIN sync_set_devices sd ON sd.device_id = d.id AND sd.sync_set_id = ?
		 ORDER BY d.name`, syncSetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeviceGrant{}
	for rows.Next() {
		var g DeviceGrant
		var revoked sql.NullInt64
		var hint sql.NullString
		var enabled int
		if err := rows.Scan(&g.DeviceID, &g.DeviceName, &revoked, &enabled, &g.LastSeq, &hint); err != nil {
			return nil, err
		}
		g.RevokedAt = int64Ptr(revoked)
		g.LocalHint = stringPtr(hint)
		g.Enabled = enabled != 0
		out = append(out, g)
	}
	return out, rows.Err()
}

// SetSyncSetGrants enables or disables device access to a sync set in bulk.
func (s *Store) SetSyncSetGrants(ctx context.Context, syncSetID string, deviceIDs []string, enabled bool) error {
	if _, err := s.GetSyncSet(ctx, syncSetID); err != nil {
		return err
	}
	if len(deviceIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	value := 0
	if enabled {
		value = 1
	}
	now := nowMs()
	for _, deviceID := range deviceIDs {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM devices WHERE id = ?`, deviceID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return apierr.NotFound("device not found: " + deviceID)
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sync_set_devices (sync_set_id, device_id, enabled, last_seq, updated_at)
			 VALUES (?, ?, ?, 0, ?)
			 ON CONFLICT(sync_set_id, device_id) DO UPDATE SET enabled = excluded.enabled, updated_at = excluded.updated_at`,
			syncSetID, deviceID, value, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RecentChange is a change-log row enriched for the admin UI.
type RecentChange struct {
	Seq         int64
	SyncSetID   string
	SyncSetName string
	Op          string
	Path        string
	Kind        string
	Size        int64
	DeviceID    *string
	DeviceName  *string
	CreatedAt   int64
}

// RecentChanges returns the newest change-log entries across all sync sets.
func (s *Store) RecentChanges(ctx context.Context, limit int) ([]RecentChange, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT c.seq, c.sync_set_id, s.name, c.op, c.path, c.kind, c.size, c.device_id, d.name, c.created_at
		 FROM changes c
		 JOIN sync_sets s ON s.id = c.sync_set_id
		 LEFT JOIN devices d ON d.id = c.device_id
		 ORDER BY c.seq DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RecentChange{}
	for rows.Next() {
		var c RecentChange
		var deviceID, deviceName sql.NullString
		if err := rows.Scan(&c.Seq, &c.SyncSetID, &c.SyncSetName, &c.Op, &c.Path, &c.Kind, &c.Size,
			&deviceID, &deviceName, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.DeviceID = stringPtr(deviceID)
		c.DeviceName = stringPtr(deviceName)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListTrashForAdmin returns trash entries without device-scoped filtering.
func (s *Store) ListTrashForAdmin(ctx context.Context, syncSetID string, limit int) ([]TrashEntry, error) {
	query := `SELECT ` + trashColumns + ` FROM trash WHERE purged_at IS NULL AND restored_at IS NULL`
	args := []any{}
	if syncSetID != "" {
		if _, err := s.GetSyncSet(ctx, syncSetID); err != nil {
			return nil, err
		}
		query += ` AND sync_set_id = ?`
		args = append(args, syncSetID)
	}
	query += ` ORDER BY seq DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrashEntry{}
	for rows.Next() {
		t, err := scanTrash(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}
