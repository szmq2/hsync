package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"hsync/server/internal/apierr"
)

const deviceColumns = `id, name, created_at, last_seen_at, revoked_at`

func scanDevice(row interface{ Scan(...any) error }) (*Device, error) {
	var d Device
	var lastSeen, revoked sql.NullInt64
	if err := row.Scan(&d.ID, &d.Name, &d.CreatedAt, &lastSeen, &revoked); err != nil {
		return nil, err
	}
	d.LastSeenAt = int64Ptr(lastSeen)
	d.RevokedAt = int64Ptr(revoked)
	return &d, nil
}

// CreateDevice registers a device and returns its one-time plaintext token.
func (s *Store) CreateDevice(ctx context.Context, name string) (*Device, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", fmt.Errorf("device name must not be empty")
	}
	if len(name) > 128 {
		return nil, "", fmt.Errorf("device name is too long")
	}
	token, hash, err := GenerateToken()
	if err != nil {
		return nil, "", err
	}
	id := newUUID()
	now := nowMs()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO devices (id, name, token_hash, created_at) VALUES (?, ?, ?, ?)`,
		id, name, hash, now); err != nil {
		return nil, "", fmt.Errorf("create device: %w", err)
	}
	return &Device{ID: id, Name: name, CreatedAt: now}, token, nil
}

// GetDeviceByToken authenticates a bearer token.
func (s *Store) GetDeviceByToken(ctx context.Context, token string) (*Device, error) {
	if token == "" {
		return nil, apierr.Unauthorized("unauthorized", "missing bearer token")
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM devices WHERE token_hash = ?`, HashToken(token))
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apierr.Unauthorized("unauthorized", "invalid token")
	}
	if err != nil {
		return nil, err
	}
	if d.RevokedAt != nil {
		return nil, apierr.Unauthorized("device_revoked", "device has been revoked")
	}
	return d, nil
}

// GetDeviceByName looks up a device for admin commands.
func (s *Store) GetDeviceByName(ctx context.Context, name string) (*Device, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM devices WHERE name = ?`, name)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apierr.NotFound("device not found")
	}
	return d, err
}

// ListDevices returns all registered devices.
func (s *Store) ListDevices(ctx context.Context) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deviceColumns+` FROM devices ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// RevokeDevice revokes a device by name.
func (s *Store) RevokeDevice(ctx context.Context, name string) error {
	now := nowMs()
	res, err := s.db.ExecContext(ctx,
		`UPDATE devices SET revoked_at = COALESCE(revoked_at, ?) WHERE name = ?`, now, name)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return apierr.NotFound("device not found")
	}
	return nil
}

// DeleteDevice permanently removes a revoked device. Its sync set grants and
// in-flight uploads are deleted by foreign-key cascades; change/trash history
// keeps its rows with device_id set to NULL.
func (s *Store) DeleteDevice(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("device name must not be empty")
	}
	d, err := s.GetDeviceByName(ctx, name)
	if err != nil {
		return err
	}
	if d.RevokedAt == nil {
		return fmt.Errorf("device %q is not revoked; run device revoke first", name)
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM devices WHERE id = ? AND revoked_at IS NOT NULL`, d.ID)
	if err != nil {
		return fmt.Errorf("delete device: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return apierr.NotFound("device not found")
	}
	return nil
}

// TouchDevice updates last_seen_at at most once every five minutes.
func (s *Store) TouchDevice(ctx context.Context, id string) {
	now := nowMs()
	_, _ = s.db.ExecContext(ctx,
		`UPDATE devices SET last_seen_at = ? WHERE id = ? AND (last_seen_at IS NULL OR last_seen_at < ?)`,
		now, id, now-5*60*1000)
}
