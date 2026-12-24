package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// BroadcastPlanSummary counts the temporary relay switches and revertible
// persistent defaults of a stream key's broadcast setup (the state created by
// the broadcast plan endpoint). PendingOverrides and RevertibleDefaults are
// read from the database; LiveOverrides is filled by the API layer from the
// live relay session.
type BroadcastPlanSummary struct {
	PendingOverrides   int `json:"pending_overrides"`
	LiveOverrides      int `json:"live_overrides"`
	RevertibleDefaults int `json:"revertible_defaults"`
}

// StreamKey is an ingest credential owned by a user.
type StreamKey struct {
	ID                int64                `json:"id"`
	UserID            int64                `json:"user_id"`
	Username          string               `json:"username"`
	AppName           string               `json:"app_name"`
	StreamKey         string               `json:"stream_key"`
	Title             string               `json:"title"`
	IsEnabled         bool                 `json:"is_enabled"`
	RecordEnabled     bool                 `json:"record_enabled"`
	CreatedAt         time.Time            `json:"created_at"`
	IsLive            bool                 `json:"is_live"`
	RelayCount        int                  `json:"relay_count"`
	EnabledRelayCount int                  `json:"enabled_relay_count"`
	BroadcastPlan     BroadcastPlanSummary `json:"broadcast_plan"`
}

// PublishAuth is the joined row used to authorise an RTMP publish.
type PublishAuth struct {
	StreamKeyID int64
	UserID      int64
	Username    string
	AppName     string
	StreamKey   string
	Title       string
	KeyEnabled  bool
	UserActive  bool
	UserRole    string
}

const streamKeySelect = `
SELECT sk.id, sk.user_id, u.username, sk.app_name, sk.stream_key, sk.title, sk.is_enabled, sk.record_enabled, sk.created_at,
       (SELECT COUNT(*) FROM stream_key_relays skr WHERE skr.stream_key_id = sk.id),
       (SELECT COUNT(*) FROM stream_key_relays skr JOIN relay_targets rt ON rt.id = skr.relay_target_id WHERE skr.stream_key_id = sk.id AND skr.is_enabled = 1 AND rt.is_enabled = 1)
FROM stream_keys sk
JOIN users u ON u.id = sk.user_id`

func scanStreamKey(s interface{ Scan(...any) error }) (*StreamKey, error) {
	var k StreamKey
	if err := s.Scan(&k.ID, &k.UserID, &k.Username, &k.AppName, &k.StreamKey, &k.Title, &k.IsEnabled, &k.RecordEnabled, &k.CreatedAt, &k.RelayCount, &k.EnabledRelayCount); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	k.CreatedAt = k.CreatedAt.UTC()
	return &k, nil
}

// CreateStreamKey inserts a new stream key.
func (d *DB) CreateStreamKey(ctx context.Context, userID int64, appName, key, title string, enabled, recordEnabled bool) (*StreamKey, error) {
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO stream_keys (user_id, app_name, stream_key, title, is_enabled, record_enabled, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		userID, appName, key, title, enabled, recordEnabled, now())
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return d.GetStreamKey(ctx, id)
}

// GetStreamKey fetches a stream key (with owner username and relay counts).
func (d *DB) GetStreamKey(ctx context.Context, id int64) (*StreamKey, error) {
	return scanStreamKey(d.sql.QueryRowContext(ctx, streamKeySelect+` WHERE sk.id = ?`, id))
}

// ListStreamKeys lists stream keys, optionally restricted to one owner.
func (d *DB) ListStreamKeys(ctx context.Context, userID *int64) ([]StreamKey, error) {
	q := streamKeySelect
	args := []any{}
	if userID != nil {
		q += ` WHERE sk.user_id = ?`
		args = append(args, *userID)
	}
	q += ` ORDER BY sk.id DESC`
	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := make([]StreamKey, 0)
	for rows.Next() {
		k, err := scanStreamKey(rows)
		if err != nil {
			return nil, err
		}
		keys = append(keys, *k)
	}
	return keys, rows.Err()
}

// UpdateStreamKey writes all mutable fields of an existing stream key.
func (d *DB) UpdateStreamKey(ctx context.Context, k *StreamKey) (*StreamKey, error) {
	res, err := d.sql.ExecContext(ctx,
		`UPDATE stream_keys SET app_name = ?, stream_key = ?, title = ?, is_enabled = ?, record_enabled = ? WHERE id = ?`,
		k.AppName, k.StreamKey, k.Title, k.IsEnabled, k.RecordEnabled, k.ID)
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return d.GetStreamKey(ctx, k.ID)
}

// DeleteStreamKey removes a stream key; its relay bindings cascade while the
// shared relay targets themselves are kept.
func (d *DB) DeleteStreamKey(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM stream_keys WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// LookupPublish resolves app + stream key to row data for publish authentication.
// It returns ErrNotFound when no such key exists (regardless of enabled state).
func (d *DB) LookupPublish(ctx context.Context, app, key string) (*PublishAuth, error) {
	var p PublishAuth
	err := d.sql.QueryRowContext(ctx, `
SELECT sk.id, u.id, u.username, sk.app_name, sk.stream_key, sk.title, sk.is_enabled, u.is_active, u.role
FROM stream_keys sk
JOIN users u ON u.id = sk.user_id
WHERE sk.app_name = ? AND sk.stream_key = ?`, app, key).
		Scan(&p.StreamKeyID, &p.UserID, &p.Username, &p.AppName, &p.StreamKey, &p.Title, &p.KeyEnabled, &p.UserActive, &p.UserRole)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &p, nil
}

// NormalizeApp strips leading/trailing slashes.
func NormalizeApp(app string) string {
	return strings.Trim(strings.TrimSpace(app), "/")
}
