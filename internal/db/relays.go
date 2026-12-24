package db

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"
)

// RelayTarget is a shared outbound relay destination owned by a user. It can be
// bound to any number of stream keys through stream_key_relays.
type RelayTarget struct {
	ID           int64  `json:"id"`
	UserID       int64  `json:"user_id"`
	Platform     string `json:"platform"`
	Name         string `json:"name"`
	RTMPURL      string `json:"rtmp_url"`
	StreamSecret string `json:"stream_secret"`
	IsEnabled    bool   `json:"is_enabled"`
	IsOneTime    bool   `json:"is_one_time"`
	// PreferredStreamKeyID is the shared target's candidate stream key: it
	// publishes to the target whenever it is live, even when other bound keys
	// are live too. Nil means automatic (the earliest-started live bound key
	// owns the target).
	PreferredStreamKeyID *int64    `json:"preferred_stream_key_id"`
	CreatedAt            time.Time `json:"created_at"`
	// BindingDisabled is true when a row loaded by ListRelayTargetsByStreamKey
	// comes from a binding whose per-key switch (stream_key_relays.is_enabled)
	// is off. Its zero value means the binding is enabled, so rows loaded by
	// other queries are safe defaults.
	BindingDisabled bool `json:"-"`
}

// RelayBinding is one stream key <-> relay target binding together with its
// persistent per-key switch state (stream_key_relays.is_enabled).
type RelayBinding struct {
	StreamKeyID   int64
	RelayTargetID int64
	IsEnabled     bool
}

const relayCols = `id, user_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time, preferred_stream_key_id, created_at`

// relayColsRT is relayCols qualified with the "rt" alias for joined queries.
const relayColsRT = `rt.id, rt.user_id, rt.platform, rt.name, rt.rtmp_url, rt.stream_secret, rt.is_enabled, rt.is_one_time, rt.preferred_stream_key_id, rt.created_at`

func scanRelay(s interface{ Scan(...any) error }) (*RelayTarget, error) {
	var r RelayTarget
	var preferred sql.NullInt64
	if err := s.Scan(&r.ID, &r.UserID, &r.Platform, &r.Name, &r.RTMPURL, &r.StreamSecret, &r.IsEnabled, &r.IsOneTime, &preferred, &r.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if preferred.Valid {
		v := preferred.Int64
		r.PreferredStreamKeyID = &v
	}
	r.CreatedAt = r.CreatedAt.UTC()
	return &r, nil
}

// CreateRelayTarget inserts a shared relay target owned by t.UserID.
func (d *DB) CreateRelayTarget(ctx context.Context, t *RelayTarget) (*RelayTarget, error) {
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO relay_targets (user_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.UserID, t.Platform, t.Name, t.RTMPURL, t.StreamSecret, t.IsEnabled, t.IsOneTime, now())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return d.GetRelayTarget(ctx, id)
}

// CreateRelayTargetBound atomically inserts t (owned by t.UserID) and binds it
// to streamKeyID in the same transaction.
func (d *DB) CreateRelayTargetBound(ctx context.Context, t *RelayTarget, streamKeyID int64) (*RelayTarget, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	created := now()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO relay_targets (user_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.UserID, t.Platform, t.Name, t.RTMPURL, t.StreamSecret, t.IsEnabled, t.IsOneTime, created)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO stream_key_relays (stream_key_id, relay_target_id, created_at) VALUES (?, ?, ?)`,
		streamKeyID, id, created); err != nil {
		return nil, err
	}
	// Read the row back inside the transaction so a cancelled or failing
	// read-back cannot leave a committed target that the caller reports as a
	// failure (and therefore never syncs to live stream keys).
	createdTarget, err := scanRelay(tx.QueryRowContext(ctx,
		`SELECT `+relayCols+` FROM relay_targets WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return createdTarget, nil
}

// CreateRelayTargetWithBindings atomically inserts t (owned by t.UserID) and
// binds it to every given stream key.
func (d *DB) CreateRelayTargetWithBindings(ctx context.Context, t *RelayTarget, streamKeyIDs []int64) (*RelayTarget, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	created := now()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO relay_targets (user_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.UserID, t.Platform, t.Name, t.RTMPURL, t.StreamSecret, t.IsEnabled, t.IsOneTime, created)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	for _, keyID := range streamKeyIDs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO stream_key_relays (stream_key_id, relay_target_id, created_at) VALUES (?, ?, ?)`,
			keyID, id, created); err != nil {
			return nil, err
		}
	}
	// Read back inside the transaction: once committed, the caller must not
	// see an error from a post-commit read using the request context, which
	// would skip syncing the new bindings to live stream keys.
	createdTarget, err := scanRelay(tx.QueryRowContext(ctx,
		`SELECT `+relayCols+` FROM relay_targets WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return createdTarget, nil
}

// ReplaceRelayBindings applies binding removals and additions for relayID in a
// single transaction. Both slices are expected to contain only real changes.
func (d *DB) ReplaceRelayBindings(ctx context.Context, relayID int64, addIDs, removeIDs []int64) error {
	if len(addIDs) == 0 && len(removeIDs) == 0 {
		return nil
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, keyID := range removeIDs {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM stream_key_relays WHERE relay_target_id = ? AND stream_key_id = ?`, relayID, keyID); err != nil {
			return err
		}
		// A target's candidate key must stay bound to it.
		if _, err := tx.ExecContext(ctx,
			`UPDATE relay_targets SET preferred_stream_key_id = NULL WHERE id = ? AND preferred_stream_key_id = ?`, relayID, keyID); err != nil {
			return err
		}
	}
	created := now()
	for _, keyID := range addIDs {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO stream_key_relays (stream_key_id, relay_target_id, is_enabled, created_at) VALUES (?, ?, 1, ?)`,
			keyID, relayID, created); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetRelayTarget fetches a relay target by id.
func (d *DB) GetRelayTarget(ctx context.Context, id int64) (*RelayTarget, error) {
	return scanRelay(d.sql.QueryRowContext(ctx, `SELECT `+relayCols+` FROM relay_targets WHERE id = ?`, id))
}

// ListRelayTargets returns relay targets in creation order. When ownerID is
// non-nil only that owner's targets are returned.
func (d *DB) ListRelayTargets(ctx context.Context, ownerID *int64) ([]RelayTarget, error) {
	q := `SELECT ` + relayCols + ` FROM relay_targets`
	args := []any{}
	if ownerID != nil {
		q += ` WHERE user_id = ?`
		args = append(args, *ownerID)
	}
	q += ` ORDER BY id`
	rows, err := d.sql.QueryContext(ctx, q, args...)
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

// ListRelayTargetsVisibleToUser returns the relay targets a user may see: the
// targets they own plus any target bound to at least one of their stream keys
// (for example when an admin shares a target with them). Ordered by id.
func (d *DB) ListRelayTargetsVisibleToUser(ctx context.Context, userID int64) ([]RelayTarget, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT DISTINCT `+relayColsRT+` FROM relay_targets rt
		 LEFT JOIN stream_key_relays skr ON skr.relay_target_id = rt.id
		 LEFT JOIN stream_keys sk ON sk.id = skr.stream_key_id
		 WHERE rt.user_id = ? OR sk.user_id = ?
		 ORDER BY rt.id`, userID, userID)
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

// ListRelayTargetsByStreamKey returns the relay targets bound to a stream key
// in target-id order.
func (d *DB) ListRelayTargetsByStreamKey(ctx context.Context, streamKeyID int64) ([]RelayTarget, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT `+relayColsRT+`, skr.is_enabled FROM relay_targets rt
		 JOIN stream_key_relays skr ON skr.relay_target_id = rt.id
		 WHERE skr.stream_key_id = ?
		 ORDER BY rt.id`, streamKeyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RelayTarget, 0)
	for rows.Next() {
		r, err := scanRelayBindingTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// scanRelayBindingTarget scans a relay row followed by its binding's
// is_enabled flag (see ListRelayTargetsByStreamKey).
func scanRelayBindingTarget(s interface{ Scan(...any) error }) (*RelayTarget, error) {
	var r RelayTarget
	var preferred sql.NullInt64
	var bindingEnabled bool
	if err := s.Scan(&r.ID, &r.UserID, &r.Platform, &r.Name, &r.RTMPURL, &r.StreamSecret, &r.IsEnabled, &r.IsOneTime, &preferred, &r.CreatedAt, &bindingEnabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if preferred.Valid {
		v := preferred.Int64
		r.PreferredStreamKeyID = &v
	}
	r.CreatedAt = r.CreatedAt.UTC()
	r.BindingDisabled = !bindingEnabled
	return &r, nil
}

// UpdateRelayTarget writes all mutable fields of an existing relay target,
// including stream_secret. Bindings and ownership are untouched. API handlers
// should prefer UpdateRelayTargetFields / SetRelayEnabled so a stale secret
// read can never overwrite a one-time cleanup.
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

// UpdateRelayTargetFields writes the editable fields of an existing relay
// target. stream_secret is only written when newSecret is non-empty; otherwise
// the stored secret is left untouched. This keeps a stale read-modify-write
// from resurrecting a one-time secret that ClearOneTimeSecrets just cleared.
// ErrRelaySecretRequired is returned when an update would leave a non-one-time
// relay target without a stream secret, e.g. switching is_one_time off after a
// concurrent one-time cleanup cleared the secret.
var ErrRelaySecretRequired = errors.New("relay stream secret required")

// UpdateRelayTargetFields applies a field-scoped update and returns the fresh
// row. The UPDATE and read-back share one transaction so a request context
// cancelled after the write cannot report failure and skip hot-sync; when the
// final target is not one-time and no new secret is supplied, the UPDATE is
// guarded so a secret cleared concurrently by a one-time cleanup can never
// leave a non-one-time target with an empty secret.
func (d *DB) UpdateRelayTargetFields(ctx context.Context, t *RelayTarget, newSecret string) (*RelayTarget, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var res sql.Result
	requireSecret := !t.IsOneTime && newSecret == ""
	if newSecret != "" {
		res, err = tx.ExecContext(ctx,
			`UPDATE relay_targets SET platform = ?, name = ?, rtmp_url = ?, is_enabled = ?, is_one_time = ?, stream_secret = ? WHERE id = ?`,
			t.Platform, t.Name, t.RTMPURL, t.IsEnabled, t.IsOneTime, newSecret, t.ID)
	} else if requireSecret {
		res, err = tx.ExecContext(ctx,
			`UPDATE relay_targets SET platform = ?, name = ?, rtmp_url = ?, is_enabled = ?, is_one_time = ? WHERE id = ? AND stream_secret <> ''`,
			t.Platform, t.Name, t.RTMPURL, t.IsEnabled, t.IsOneTime, t.ID)
	} else {
		res, err = tx.ExecContext(ctx,
			`UPDATE relay_targets SET platform = ?, name = ?, rtmp_url = ?, is_enabled = ?, is_one_time = ? WHERE id = ?`,
			t.Platform, t.Name, t.RTMPURL, t.IsEnabled, t.IsOneTime, t.ID)
	}
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if !requireSecret {
			return nil, ErrNotFound
		}
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM relay_targets WHERE id = ?`, t.ID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		return nil, ErrRelaySecretRequired
	}
	updated, err := scanRelay(tx.QueryRowContext(ctx,
		`SELECT `+relayCols+` FROM relay_targets WHERE id = ?`, t.ID))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

// UpdateRelayTargetConfig writes the configuration fields of an existing
// target (rtmp_url, is_enabled, is_one_time) without touching stream_secret,
// so config import can update targets whose secret was omitted and is
// currently empty. The UPDATE and read-back share one transaction.
func (d *DB) UpdateRelayTargetConfig(ctx context.Context, t *RelayTarget) (*RelayTarget, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`UPDATE relay_targets SET rtmp_url = ?, is_enabled = ?, is_one_time = ? WHERE id = ?`,
		t.RTMPURL, t.IsEnabled, t.IsOneTime, t.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	updated, err := scanRelay(tx.QueryRowContext(ctx,
		`SELECT `+relayCols+` FROM relay_targets WHERE id = ?`, t.ID))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

// SetRelayEnabled toggles is_enabled without touching any other column, so a
// target-level toggle cannot overwrite a concurrently cleared secret. The
// UPDATE and read-back share one transaction so cancellation after the write
// cannot report failure and skip hot-sync.
func (d *DB) SetRelayEnabled(ctx context.Context, id int64, enabled bool) (*RelayTarget, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE relay_targets SET is_enabled = ? WHERE id = ?`, enabled, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	updated, err := scanRelay(tx.QueryRowContext(ctx,
		`SELECT `+relayCols+` FROM relay_targets WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

// DeleteRelayTarget removes a relay target; its stream key bindings cascade.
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

// BindRelayToStreamKey binds relayID to streamKeyID with the per-key switch
// enabled. Re-binding an existing pair is a no-op (not an error) and keeps the
// existing switch state.
func (d *DB) BindRelayToStreamKey(ctx context.Context, streamKeyID, relayID int64) error {
	return d.BindRelayToStreamKeyEnabled(ctx, streamKeyID, relayID, true)
}

// BindRelayToStreamKeyEnabled binds relayID to streamKeyID with an explicit
// per-key switch state. Re-binding an existing pair is a no-op.
func (d *DB) BindRelayToStreamKeyEnabled(ctx context.Context, streamKeyID, relayID int64, enabled bool) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT OR IGNORE INTO stream_key_relays (stream_key_id, relay_target_id, is_enabled, created_at) VALUES (?, ?, ?, ?)`,
		streamKeyID, relayID, enabled, now())
	return err
}

// SetRelayBindingEnabled flips the persistent per-key switch of an existing
// binding. It returns ErrNotFound when the pair is not bound. A scheduled
// next-broadcast override that now equals the new default is redundant and is
// removed in the same transaction. When the stored value actually changes, a
// revertible-default record of an earlier broadcast-plan apply is dropped too,
// because a manual change owns the default from then on; an idempotent PUT that
// writes the value already stored leaves the record intact.
func (d *DB) SetRelayBindingEnabled(ctx context.Context, relayID, streamKeyID int64, enabled bool) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var cur bool
	err = tx.QueryRowContext(ctx,
		`SELECT is_enabled FROM stream_key_relays WHERE relay_target_id = ? AND stream_key_id = ?`,
		relayID, streamKeyID).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	changed := cur != enabled
	if changed {
		if _, err := tx.ExecContext(ctx,
			`UPDATE stream_key_relays SET is_enabled = ? WHERE relay_target_id = ? AND stream_key_id = ?`,
			enabled, relayID, streamKeyID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM stream_key_relay_plans WHERE relay_target_id = ? AND stream_key_id = ? AND is_enabled = ?`,
		relayID, streamKeyID, enabled); err != nil {
		return err
	}
	if changed {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM stream_key_relay_plan_undo WHERE stream_key_id = ? AND relay_target_id = ?`,
			streamKeyID, relayID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListRelayPlanOverrides returns the scheduled next-broadcast overrides of
// streamKeyID (relay target id -> forced switch state). It returns an empty
// map when nothing is scheduled.
func (d *DB) ListRelayPlanOverrides(ctx context.Context, streamKeyID int64) (map[int64]bool, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT relay_target_id, is_enabled FROM stream_key_relay_plans WHERE stream_key_id = ?`, streamKeyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]bool)
	for rows.Next() {
		var relayID int64
		var enabled bool
		if err := rows.Scan(&relayID, &enabled); err != nil {
			return nil, err
		}
		out[relayID] = enabled
	}
	return out, rows.Err()
}

// ClearRelayPlanOverrides deletes every scheduled next-broadcast override of
// streamKeyID. The ingest lifecycle calls it once a broadcast has consumed the
// plan so it applies to exactly one broadcast.
func (d *DB) ClearRelayPlanOverrides(ctx context.Context, streamKeyID int64) error {
	_, err := d.sql.ExecContext(ctx,
		`DELETE FROM stream_key_relay_plans WHERE stream_key_id = ?`, streamKeyID)
	return err
}

// GetRelayPlanOverride returns the scheduled next-broadcast override of one
// binding and whether one exists. Config import uses it to snapshot plan rows
// before SetRelayBindingEnabled normalizes them so a rollback can restore them.
func (d *DB) GetRelayPlanOverride(ctx context.Context, streamKeyID, relayID int64) (enabled bool, exists bool, err error) {
	err = d.sql.QueryRowContext(ctx,
		`SELECT is_enabled FROM stream_key_relay_plans WHERE stream_key_id = ? AND relay_target_id = ?`,
		streamKeyID, relayID).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return enabled, true, nil
}

// RestoreRelayPlanOverride writes a scheduled override row back (upsert) for a
// binding. Config import rollback uses it to restore a redundant plan row that
// SetRelayBindingEnabled removed while the import was being applied.
func (d *DB) RestoreRelayPlanOverride(ctx context.Context, streamKeyID, relayID int64, enabled bool) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO stream_key_relay_plans (stream_key_id, relay_target_id, is_enabled, created_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(stream_key_id, relay_target_id) DO UPDATE SET is_enabled = excluded.is_enabled`,
		streamKeyID, relayID, enabled, now())
	return err
}

// RelayPlanUndoRecord is a persisted revertible-default record: the persistent
// default was PrevDefault before a broadcast-plan apply set it to NewDefault.
type RelayPlanUndoRecord struct {
	PrevDefault bool
	NewDefault  bool
}

// GetRelayPlanUndo returns the revertible-default record of one binding and
// whether one exists. Config import uses it to snapshot the record before
// SetRelayBindingEnabled consumes it so a rollback can restore it.
func (d *DB) GetRelayPlanUndo(ctx context.Context, streamKeyID, relayID int64) (RelayPlanUndoRecord, bool, error) {
	var rec RelayPlanUndoRecord
	err := d.sql.QueryRowContext(ctx,
		`SELECT prev_default, new_default FROM stream_key_relay_plan_undo WHERE stream_key_id = ? AND relay_target_id = ?`,
		streamKeyID, relayID).Scan(&rec.PrevDefault, &rec.NewDefault)
	if errors.Is(err, sql.ErrNoRows) {
		return RelayPlanUndoRecord{}, false, nil
	}
	if err != nil {
		return RelayPlanUndoRecord{}, false, err
	}
	return rec, true, nil
}

// RestoreRelayPlanUndo writes a revertible-default record back (upsert) for a
// binding. Config import rollback uses it to restore a record that
// SetRelayBindingEnabled dropped while the import was being applied.
func (d *DB) RestoreRelayPlanUndo(ctx context.Context, streamKeyID, relayID int64, rec RelayPlanUndoRecord) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO stream_key_relay_plan_undo (stream_key_id, relay_target_id, prev_default, new_default, created_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(stream_key_id, relay_target_id) DO UPDATE SET
		   prev_default = excluded.prev_default,
		   new_default = excluded.new_default`,
		streamKeyID, relayID, rec.PrevDefault, rec.NewDefault, now())
	return err
}

// RelayPlanEntry is one requested per-target choice of the broadcast wizard.
type RelayPlanEntry struct {
	RelayID         int64
	Enabled         bool
	RememberDefault bool
}

// AppliedRelayPlanEntry reports the normalized outcome for one RelayPlanEntry.
type AppliedRelayPlanEntry struct {
	RelayID        int64
	Enabled        bool
	Default        bool // persistent per-key switch after applying
	DefaultChanged bool
	// Override is the temporary override that remains in effect for the
	// current (live) or next (offline) broadcast: nil means follow the default.
	Override *bool
}

// ApplyRelayPlan atomically applies a broadcast plan for streamKeyID. For each
// entry the persistent per-key switch is first updated when RememberDefault is
// set; the requested Enabled value then becomes a temporary override only when
// it differs from the resulting default. The return value reports the
// normalized outcome for both modes. Live apply does not store rows in
// stream_key_relay_plans (the caller applies the returned overrides to the
// live relay session and hot-syncs), while persistent switches updated by
// RememberDefault are committed and redundant plan rows are removed in both
// modes; offline apply stores the resulting overrides in
// stream_key_relay_plans for exactly one upcoming broadcast. Entries not
// listed are left untouched. It returns ErrNotFound when an entry is not bound
// to the key.
func (d *DB) ApplyRelayPlan(ctx context.Context, streamKeyID int64, entries []RelayPlanEntry, live bool) ([]AppliedRelayPlanEntry, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	out := make([]AppliedRelayPlanEntry, 0, len(entries))
	for _, e := range entries {
		var cur bool
		err := tx.QueryRowContext(ctx,
			`SELECT is_enabled FROM stream_key_relays WHERE stream_key_id = ? AND relay_target_id = ?`,
			streamKeyID, e.RelayID).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		newDefault := cur
		if e.RememberDefault {
			newDefault = e.Enabled
			if _, err := tx.ExecContext(ctx,
				`UPDATE stream_key_relays SET is_enabled = ? WHERE stream_key_id = ? AND relay_target_id = ?`,
				newDefault, streamKeyID, e.RelayID); err != nil {
				return nil, err
			}
			if newDefault != cur {
				// Record the default change so cancelling the broadcast setup can
				// restore the previous default while it is still unchanged. A later
				// apply that changes the default again overwrites the record (the
				// new prev_default is the value just read); an apply that leaves the
				// default untouched keeps an existing record.
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO stream_key_relay_plan_undo (stream_key_id, relay_target_id, prev_default, new_default, created_at)
					 VALUES (?, ?, ?, ?, ?)
					 ON CONFLICT(stream_key_id, relay_target_id) DO UPDATE SET
					   prev_default = excluded.prev_default,
					   new_default = excluded.new_default,
					   created_at = excluded.created_at`,
					streamKeyID, e.RelayID, cur, newDefault, now()); err != nil {
					return nil, err
				}
			}
		}
		var override *bool
		if e.Enabled != newDefault {
			v := e.Enabled
			override = &v
		}
		if live || override == nil {
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM stream_key_relay_plans WHERE stream_key_id = ? AND relay_target_id = ?`,
				streamKeyID, e.RelayID); err != nil {
				return nil, err
			}
		} else {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO stream_key_relay_plans (stream_key_id, relay_target_id, is_enabled, created_at)
				 VALUES (?, ?, ?, ?)
				 ON CONFLICT(stream_key_id, relay_target_id) DO UPDATE SET is_enabled = excluded.is_enabled`,
				streamKeyID, e.RelayID, *override, now()); err != nil {
				return nil, err
			}
		}
		out = append(out, AppliedRelayPlanEntry{
			RelayID:        e.RelayID,
			Enabled:        e.Enabled,
			Default:        newDefault,
			DefaultChanged: newDefault != cur,
			Override:       override,
		})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// RelayPlanCancelResult reports what cancelling a stream key's broadcast setup
// changed.
type RelayPlanCancelResult struct {
	// OverridesCleared is the number of scheduled next-broadcast override rows
	// removed.
	OverridesCleared int
	// DefaultsRestored is the number of persistent per-key switches restored to
	// the value recorded before an earlier remember_default apply.
	DefaultsRestored int
}

// CancelRelayPlan atomically removes every scheduled next-broadcast override
// (stream_key_relay_plans) of streamKeyID and restores persistent per-key
// defaults recorded by earlier broadcast-plan applies with remember_default
// when their current value still equals the value the apply set. A default
// changed afterwards (manually or by another apply) is never overwritten. All
// revertible-default records of the key are consumed. Live overrides are
// in-memory and cleared by the caller (RelayManager).
func (d *DB) CancelRelayPlan(ctx context.Context, streamKeyID int64) (RelayPlanCancelResult, error) {
	var out RelayPlanCancelResult
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`DELETE FROM stream_key_relay_plans WHERE stream_key_id = ?`, streamKeyID)
	if err != nil {
		return out, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		out.OverridesCleared = int(n)
	}
	type undoRow struct {
		relayID int64
		prev    bool
		next    bool
		cur     bool
	}
	rows, err := tx.QueryContext(ctx, `
SELECT u.relay_target_id, u.prev_default, u.new_default, skr.is_enabled
FROM stream_key_relay_plan_undo u
JOIN stream_key_relays skr ON skr.stream_key_id = u.stream_key_id AND skr.relay_target_id = u.relay_target_id
WHERE u.stream_key_id = ?`, streamKeyID)
	if err != nil {
		return out, err
	}
	var undo []undoRow
	for rows.Next() {
		var r undoRow
		if err := rows.Scan(&r.relayID, &r.prev, &r.next, &r.cur); err != nil {
			rows.Close()
			return out, err
		}
		undo = append(undo, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()
	for _, u := range undo {
		if u.cur != u.next {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE stream_key_relays SET is_enabled = ? WHERE stream_key_id = ? AND relay_target_id = ?`,
			u.prev, streamKeyID, u.relayID); err != nil {
			return out, err
		}
		out.DefaultsRestored++
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM stream_key_relay_plan_undo WHERE stream_key_id = ?`, streamKeyID); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	return out, nil
}

// RelayPlanCounts summarizes the broadcast setup state of one stream key.
type RelayPlanCounts struct {
	// PendingOverrides is the number of scheduled next-broadcast overrides.
	PendingOverrides int
	// RevertibleDefaults is the number of persistent defaults that cancelling
	// the setup would restore right now.
	RevertibleDefaults int
}

// ListRelayPlanCounts returns the broadcast setup counts of every stream key
// that has at least one scheduled override or revertible default. Keys without
// an entry have zero counts.
func (d *DB) ListRelayPlanCounts(ctx context.Context) (map[int64]RelayPlanCounts, error) {
	out := make(map[int64]RelayPlanCounts)
	rows, err := d.sql.QueryContext(ctx,
		`SELECT stream_key_id, COUNT(*) FROM stream_key_relay_plans GROUP BY stream_key_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var keyID int64
		var n int
		if err := rows.Scan(&keyID, &n); err != nil {
			rows.Close()
			return nil, err
		}
		c := out[keyID]
		c.PendingOverrides = n
		out[keyID] = c
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	rows, err = d.sql.QueryContext(ctx, `
SELECT u.stream_key_id, COUNT(*)
FROM stream_key_relay_plan_undo u
JOIN stream_key_relays skr ON skr.stream_key_id = u.stream_key_id AND skr.relay_target_id = u.relay_target_id
WHERE skr.is_enabled = u.new_default
GROUP BY u.stream_key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var keyID int64
		var n int
		if err := rows.Scan(&keyID, &n); err != nil {
			return nil, err
		}
		c := out[keyID]
		c.RevertibleDefaults = n
		out[keyID] = c
	}
	return out, rows.Err()
}

// GetRelayPlanCounts returns the broadcast setup counts of one stream key,
// using the same predicates as ListRelayPlanCounts.
func (d *DB) GetRelayPlanCounts(ctx context.Context, streamKeyID int64) (RelayPlanCounts, error) {
	var out RelayPlanCounts
	if err := d.sql.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM stream_key_relay_plans WHERE stream_key_id = ?`, streamKeyID).
		Scan(&out.PendingOverrides); err != nil {
		return out, err
	}
	if err := d.sql.QueryRowContext(ctx, `
SELECT COUNT(*)
FROM stream_key_relay_plan_undo u
JOIN stream_key_relays skr ON skr.stream_key_id = u.stream_key_id AND skr.relay_target_id = u.relay_target_id
WHERE u.stream_key_id = ? AND skr.is_enabled = u.new_default`, streamKeyID).
		Scan(&out.RevertibleDefaults); err != nil {
		return out, err
	}
	return out, nil
}

// ListRelayPlanUndo returns the persistent per-key switches a broadcast-setup
// cancel would restore right now (relay target id -> value to restore), using
// the same revertibility predicate as ListRelayPlanCounts: undo rows whose
// binding still holds the new_default recorded by the remember_default apply.
// Live overrides are in-memory and not included.
func (d *DB) ListRelayPlanUndo(ctx context.Context, streamKeyID int64) (map[int64]bool, error) {
	rows, err := d.sql.QueryContext(ctx, `
SELECT u.relay_target_id, u.prev_default
FROM stream_key_relay_plan_undo u
JOIN stream_key_relays skr ON skr.stream_key_id = u.stream_key_id AND skr.relay_target_id = u.relay_target_id
WHERE u.stream_key_id = ? AND skr.is_enabled = u.new_default`, streamKeyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]bool)
	for rows.Next() {
		var relayID int64
		var prev bool
		if err := rows.Scan(&relayID, &prev); err != nil {
			return nil, err
		}
		out[relayID] = prev
	}
	return out, rows.Err()
}

// ListRelayBindingStates returns every binding grouped by relay target id
// (each list sorted by stream key id), including each binding's persistent
// per-key switch state. Targets without bindings are absent.
func (d *DB) ListRelayBindingStates(ctx context.Context) (map[int64][]RelayBinding, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT relay_target_id, stream_key_id, is_enabled FROM stream_key_relays ORDER BY relay_target_id, stream_key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64][]RelayBinding)
	for rows.Next() {
		var b RelayBinding
		if err := rows.Scan(&b.RelayTargetID, &b.StreamKeyID, &b.IsEnabled); err != nil {
			return nil, err
		}
		out[b.RelayTargetID] = append(out[b.RelayTargetID], b)
	}
	return out, rows.Err()
}

// ListRelayBindingsByRelay returns every binding of relayID sorted by stream
// key id, including its persistent per-key switch state.
func (d *DB) ListRelayBindingsByRelay(ctx context.Context, relayID int64) ([]RelayBinding, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT relay_target_id, stream_key_id, is_enabled FROM stream_key_relays WHERE relay_target_id = ? ORDER BY stream_key_id`, relayID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RelayBinding, 0)
	for rows.Next() {
		var b RelayBinding
		if err := rows.Scan(&b.RelayTargetID, &b.StreamKeyID, &b.IsEnabled); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// UnbindRelayFromStreamKey removes the binding between streamKeyID and
// relayID. The relay target itself is kept. Returns ErrNotFound when the pair
// was not bound. When the unbound key was the target's candidate key the
// candidate is cleared in the same transaction.
func (d *DB) UnbindRelayFromStreamKey(ctx context.Context, streamKeyID, relayID int64) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`DELETE FROM stream_key_relays WHERE stream_key_id = ? AND relay_target_id = ?`, streamKeyID, relayID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE relay_targets SET preferred_stream_key_id = NULL WHERE id = ? AND preferred_stream_key_id = ?`, relayID, streamKeyID); err != nil {
		return err
	}
	return tx.Commit()
}

// SetRelayPreferredStreamKey sets the shared target's candidate stream key, or
// clears it when keyID is nil (automatic election). The caller must verify
// that keyID is bound to the relay; the foreign key rejects unknown keys. The
// UPDATE and read-back share one transaction so a cancelled read cannot report
// failure after the write and skip hot-sync.
func (d *DB) SetRelayPreferredStreamKey(ctx context.Context, relayID int64, keyID *int64) (*RelayTarget, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var arg any
	if keyID != nil {
		arg = *keyID
	}
	res, err := tx.ExecContext(ctx, `UPDATE relay_targets SET preferred_stream_key_id = ? WHERE id = ?`, arg, relayID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	updated, err := scanRelay(tx.QueryRowContext(ctx, `SELECT `+relayCols+` FROM relay_targets WHERE id = ?`, relayID))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

// ListStreamKeyIDsByRelayTarget returns the ids of all stream keys bound to a
// relay target, sorted ascending.
func (d *DB) ListStreamKeyIDsByRelayTarget(ctx context.Context, relayID int64) ([]int64, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT stream_key_id FROM stream_key_relays WHERE relay_target_id = ? ORDER BY stream_key_id`, relayID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ListRelayBindings returns every stream key binding grouped by relay target
// id (each list sorted ascending). Targets without bindings are absent.
func (d *DB) ListRelayBindings(ctx context.Context) (map[int64][]int64, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT relay_target_id, stream_key_id FROM stream_key_relays ORDER BY relay_target_id, stream_key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64][]int64)
	for rows.Next() {
		var relayID, keyID int64
		if err := rows.Scan(&relayID, &keyID); err != nil {
			return nil, err
		}
		out[relayID] = append(out[relayID], keyID)
	}
	return out, rows.Err()
}

// ListStreamKeyIDsAffectedByUserDelete returns every stream key whose relay
// configuration can change when userID is deleted: the user's own stream keys
// plus every stream key (of any owner) bound to one of the user's relay
// targets. Sorted ascending.
func (d *DB) ListStreamKeyIDsAffectedByUserDelete(ctx context.Context, userID int64) ([]int64, error) {
	rows, err := d.sql.QueryContext(ctx, `
		SELECT stream_key_id FROM stream_key_relays skr
		JOIN relay_targets rt ON rt.id = skr.relay_target_id
		WHERE rt.user_id = ?
		UNION
		SELECT id FROM stream_keys WHERE user_id = ?
		ORDER BY 1`, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ClearOneTimeSecrets clears the stored secret of one-time relay targets used
// by a broadcast of streamKeyID when that broadcast ends. Candidates are every
// target currently bound to the key plus every target that already had a
// secret when the broadcast started (startSecrets maps those target IDs to
// that secret), so a shared target unbound during the broadcast is still
// consumed. Targets bound to any key listed in keepLiveKeyIDs (other stream
// keys that are still live) are skipped: a shared one-time secret stays in
// place until the last live broadcast using it ends.
//
//   - had a secret at start, unchanged: cleared (it was used for this broadcast)
//   - had a secret at start, rotated during the broadcast: kept (entered for the next one)
//   - had no secret at start, given one during the broadcast: cleared (joined this broadcast)
//
// Returns the number of targets whose secret was cleared.
func (d *DB) ClearOneTimeSecrets(ctx context.Context, streamKeyID int64, startSecrets map[int64]string, keepLiveKeyIDs []int64) (int, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// Targets that must not be cleared because another bound stream key is
	// still live and may be actively relaying with this secret.
	keep := make(map[int64]struct{})
	if len(keepLiveKeyIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(keepLiveKeyIDs)), ",")
		args := make([]any, len(keepLiveKeyIDs))
		for i, id := range keepLiveKeyIDs {
			args[i] = id
		}
		krows, err := tx.QueryContext(ctx,
			`SELECT DISTINCT relay_target_id FROM stream_key_relays WHERE stream_key_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return 0, err
		}
		for krows.Next() {
			var id int64
			if err := krows.Scan(&id); err != nil {
				krows.Close()
				return 0, err
			}
			keep[id] = struct{}{}
		}
		if err := krows.Err(); err != nil {
			krows.Close()
			return 0, err
		}
		krows.Close()
	}

	rows, err := tx.QueryContext(ctx,
		`SELECT relay_target_id FROM stream_key_relays WHERE stream_key_id = ?`, streamKeyID)
	if err != nil {
		return 0, err
	}
	candidates := make(map[int64]struct{}, len(startSecrets)+4)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		candidates[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	for id := range startSecrets {
		candidates[id] = struct{}{}
	}
	ids := make([]int64, 0, len(candidates))
	for id := range candidates {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	cleared := 0
	for _, id := range ids {
		if _, skip := keep[id]; skip {
			continue
		}
		var isOneTime bool
		var secret string
		err := tx.QueryRowContext(ctx, `SELECT is_one_time, stream_secret FROM relay_targets WHERE id = ?`, id).Scan(&isOneTime, &secret)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if !isOneTime || secret == "" {
			continue
		}
		if prev, had := startSecrets[id]; had && prev != secret {
			// Rotated during the broadcast: keep the new secret for the next one.
			continue
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE relay_targets SET stream_secret = '' WHERE id = ? AND stream_secret = ?`, id, secret)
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
