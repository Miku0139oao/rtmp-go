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
	IsOneTime    bool      `json:"is_one_time"`
	CreatedAt    time.Time `json:"created_at"`
}

const relayCols = `id, stream_key_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time, created_at`

func scanRelay(s interface{ Scan(...any) error }) (*RelayTarget, error) {
	var r RelayTarget
	if err := s.Scan(&r.ID, &r.StreamKeyID, &r.Platform, &r.Name, &r.RTMPURL, &r.StreamSecret, &r.IsEnabled, &r.IsOneTime, &r.CreatedAt); err != nil {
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
		`INSERT INTO relay_targets (stream_key_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.StreamKeyID, t.Platform, t.Name, t.RTMPURL, t.StreamSecret, t.IsEnabled, t.IsOneTime, now())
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
		`UPDATE relay_targets SET platform = ?, name = ?, rtmp_url = ?, stream_secret = ?, is_enabled = ?, is_one_time = ? WHERE id = ?`,
		t.Platform, t.Name, t.RTMPURL, t.StreamSecret, t.IsEnabled, t.IsOneTime, t.ID)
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

// ClearOneTimeSecrets clears the stored secret of one-time relay targets of a
// stream key when a broadcast ends. startSecrets maps the target IDs that
// already had a secret when the broadcast started to that secret.
//
//   - had a secret at start, unchanged: cleared (it was used for this broadcast)
//   - had a secret at start, rotated during the broadcast: kept (entered for the next one)
//   - had no secret at start, given one during the broadcast: cleared (joined this broadcast)
//
// Returns the number of targets whose secret was cleared.
func (d *DB) ClearOneTimeSecrets(ctx context.Context, streamKeyID int64, startSecrets map[int64]string) (int, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx,
		`SELECT id, stream_secret FROM relay_targets WHERE stream_key_id = ? AND is_one_time = 1 AND stream_secret <> ''`,
		streamKeyID)
	if err != nil {
		return 0, err
	}
	type pendingClear struct {
		id     int64
		secret string
	}
	var pending []pendingClear
	for rows.Next() {
		var p pendingClear
		if err := rows.Scan(&p.id, &p.secret); err != nil {
			rows.Close()
			return 0, err
		}
		if prev, had := startSecrets[p.id]; had && prev != p.secret {
			// Rotated during the broadcast: keep the new secret for the next one.
			continue
		}
		pending = append(pending, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	cleared := 0
	for _, p := range pending {
		res, err := tx.ExecContext(ctx,
			`UPDATE relay_targets SET stream_secret = '' WHERE id = ? AND stream_secret = ?`, p.id, p.secret)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			cleared++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return cleared, nil
}
