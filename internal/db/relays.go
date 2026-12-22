package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RelayTarget is an outbound relay destination for a stream key.
type RelayTarget struct {
	ID           int64     `json:"id"`
	StreamKeyID  int64     `json:"stream_key_id"`
	Platform     string    `json:"platform"`
	Name         string    `json:"name"`
	RTMPURL      string    `json:"rtmp_url"`
	StreamSecret string    `json:"stream_secret"`
	IsEnabled    bool      `json:"is_enabled"`
	CreatedAt    time.Time `json:"created_at"`
}

const relayCols = `id, stream_key_id, platform, name, rtmp_url, stream_secret, is_enabled, created_at`

func scanRelay(s interface{ Scan(...any) error }) (*RelayTarget, error) {
	var r RelayTarget
	if err := s.Scan(&r.ID, &r.StreamKeyID, &r.Platform, &r.Name, &r.RTMPURL, &r.StreamSecret, &r.IsEnabled, &r.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.CreatedAt = r.CreatedAt.UTC()
	return &r, nil
}

// CreateRelayTarget inserts a relay target.
func (d *DB) CreateRelayTarget(ctx context.Context, t *RelayTarget) (*RelayTarget, error) {
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO relay_targets (stream_key_id, platform, name, rtmp_url, stream_secret, is_enabled, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t.StreamKeyID, t.Platform, t.Name, t.RTMPURL, t.StreamSecret, t.IsEnabled, now())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return d.GetRelayTarget(ctx, id)
}

// GetRelayTarget fetches a relay target by id.
func (d *DB) GetRelayTarget(ctx context.Context, id int64) (*RelayTarget, error) {
	return scanRelay(d.sql.QueryRowContext(ctx, `SELECT `+relayCols+` FROM relay_targets WHERE id = ?`, id))
}

// ListRelayTargetsByStreamKey returns all relay targets of a stream key in creation order.
func (d *DB) ListRelayTargetsByStreamKey(ctx context.Context, streamKeyID int64) ([]RelayTarget, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT `+relayCols+` FROM relay_targets WHERE stream_key_id = ? ORDER BY id`, streamKeyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RelayTarget, 0)
	for rows.Next() {
		r, err := scanRelay(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// UpdateRelayTarget writes all mutable fields of an existing relay target.
func (d *DB) UpdateRelayTarget(ctx context.Context, t *RelayTarget) (*RelayTarget, error) {
	res, err := d.sql.ExecContext(ctx,
		`UPDATE relay_targets SET platform = ?, name = ?, rtmp_url = ?, stream_secret = ?, is_enabled = ? WHERE id = ?`,
		t.Platform, t.Name, t.RTMPURL, t.StreamSecret, t.IsEnabled, t.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return d.GetRelayTarget(ctx, t.ID)
}

// DeleteRelayTarget removes a relay target.
func (d *DB) DeleteRelayTarget(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM relay_targets WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
