package db

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	// ErrNotFound is returned when a row does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict is returned on unique constraint violations.
	ErrConflict = errors.New("conflict")
	// ErrLimit is returned when an insert would exceed a per-owner limit.
	ErrLimit = errors.New("limit reached")
)

// DB wraps the pure-Go SQLite database.
type DB struct {
	sql *sql.DB
}

// migrations are applied in order; PRAGMA user_version tracks progress.
var migrations = []string{
	// v1: initial schema
	`
CREATE TABLE IF NOT EXISTS users (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    username      TEXT UNIQUE NOT NULL,
    password_hash TEXT NOT NULL,
    role          TEXT NOT NULL DEFAULT 'user',
    is_active     BOOLEAN NOT NULL DEFAULT 1,
    created_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS stream_keys (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    app_name   TEXT NOT NULL DEFAULT 'live',
    stream_key TEXT UNIQUE NOT NULL,
    title      TEXT NOT NULL DEFAULT '',
    is_enabled BOOLEAN NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS relay_targets (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    stream_key_id INTEGER NOT NULL REFERENCES stream_keys(id) ON DELETE CASCADE,
    platform      TEXT NOT NULL,
    name          TEXT NOT NULL,
    rtmp_url      TEXT NOT NULL,
    stream_secret TEXT NOT NULL,
    is_enabled    BOOLEAN NOT NULL DEFAULT 1,
    created_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_stream_keys_user_id ON stream_keys(user_id);
CREATE INDEX IF NOT EXISTS idx_relay_targets_stream_key_id ON relay_targets(stream_key_id);
`,
	// v2: per-user token version so password resets and logouts can revoke
	// previously issued JWTs.
	`
ALTER TABLE users ADD COLUMN token_version INTEGER NOT NULL DEFAULT 0;
`,
	// v3: WebAuthn passkeys. Credential fields follow the storage layout
	// recommended by go-webauthn so counters and flags can be audited and kept
	// in sync after every assertion. Credential IDs are scoped by relying party.
	`
CREATE TABLE IF NOT EXISTS passkeys (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id            INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    rp_id              TEXT NOT NULL,
    credential_id      BLOB NOT NULL,
    public_key         BLOB NOT NULL,
    attestation_type   TEXT NOT NULL DEFAULT '',
    attestation_format TEXT NOT NULL DEFAULT '',
    attestation_json   BLOB,
    aaguid             BLOB,
    sign_count         INTEGER NOT NULL DEFAULT 0,
    clone_warning      BOOLEAN NOT NULL DEFAULT 0,
    attachment         TEXT NOT NULL DEFAULT '',
    flags              INTEGER NOT NULL DEFAULT 0,
    transports         TEXT NOT NULL DEFAULT '[]',
    extensions_json    BLOB,
    name               TEXT NOT NULL DEFAULT '',
    created_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at       DATETIME
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_passkeys_rp_credential ON passkeys(rp_id, credential_id);
CREATE INDEX IF NOT EXISTS idx_passkeys_user_id ON passkeys(user_id);
`,
	// v4: one-time streams. A one-time relay target's secret is single-use for
	// the current broadcast and is cleared when the source stream ends.
	`
ALTER TABLE relay_targets ADD COLUMN is_one_time BOOLEAN NOT NULL DEFAULT 0;
`,
	// v5: shared relay targets. Relay targets become owner-level resources that
	// can be bound to any number of stream keys through stream_key_relays.
	// Existing targets keep their row id and are bound to their previous stream
	// key, owned by that key's owner.
	`
ALTER TABLE relay_targets RENAME TO relay_targets_old;

CREATE TABLE relay_targets (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    platform      TEXT NOT NULL,
    name          TEXT NOT NULL,
    rtmp_url      TEXT NOT NULL,
    stream_secret TEXT NOT NULL,
    is_enabled    BOOLEAN NOT NULL DEFAULT 1,
    is_one_time   BOOLEAN NOT NULL DEFAULT 0,
    created_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO relay_targets (id, user_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time, created_at)
SELECT rt.id, sk.user_id, rt.platform, rt.name, rt.rtmp_url, rt.stream_secret, rt.is_enabled, rt.is_one_time, rt.created_at
FROM relay_targets_old rt
JOIN stream_keys sk ON sk.id = rt.stream_key_id;

CREATE TABLE stream_key_relays (
    stream_key_id   INTEGER NOT NULL REFERENCES stream_keys(id) ON DELETE CASCADE,
    relay_target_id INTEGER NOT NULL REFERENCES relay_targets(id) ON DELETE CASCADE,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (stream_key_id, relay_target_id)
);

INSERT INTO stream_key_relays (stream_key_id, relay_target_id, created_at)
SELECT rt.stream_key_id, rt.id, rt.created_at
FROM relay_targets_old rt
JOIN relay_targets cur ON cur.id = rt.id
JOIN stream_keys sk ON sk.id = rt.stream_key_id;

-- Preserve the AUTOINCREMENT high-water mark of the old table so ids deleted
-- before the upgrade are never handed out again after the rebuild.
UPDATE sqlite_sequence
SET seq = max(seq, COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'relay_targets_old'), seq))
WHERE name = 'relay_targets';

INSERT INTO sqlite_sequence (name, seq)
SELECT 'relay_targets', seq
FROM sqlite_sequence
WHERE name = 'relay_targets_old'
  AND NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'relay_targets');

DROP TABLE relay_targets_old;

CREATE INDEX IF NOT EXISTS idx_relay_targets_user_id ON relay_targets(user_id);
CREATE INDEX IF NOT EXISTS idx_stream_key_relays_relay_target_id ON stream_key_relays(relay_target_id);
`,
	// v6: outbound alert webhooks (admin-managed). Credentials (url, secret,
	// bot_token) are stored as configured and masked by every API response.
	`
CREATE TABLE IF NOT EXISTS alert_webhooks (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT NOT NULL,
    kind       TEXT NOT NULL,
    url        TEXT NOT NULL DEFAULT '',
    secret     TEXT NOT NULL DEFAULT '',
    bot_token  TEXT NOT NULL DEFAULT '',
    chat_id    TEXT NOT NULL DEFAULT '',
    events     TEXT NOT NULL DEFAULT '[]',
    is_enabled BOOLEAN NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
`,
	// v7: per-stream-key DVR recording toggle. New and existing keys default to
	// recording on; the global RECORD_ENABLED master switch still wins.
	`
ALTER TABLE stream_keys ADD COLUMN record_enabled BOOLEAN NOT NULL DEFAULT 1;
`,
	// v8: admin audit log for configuration write operations. Detail stores only
	// sanitized, non-secret metadata.
	`
CREATE TABLE IF NOT EXISTS audit_logs (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    created_at     DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    actor_id       INTEGER NOT NULL DEFAULT 0,
    actor_username TEXT NOT NULL DEFAULT '',
    actor_role     TEXT NOT NULL DEFAULT '',
    action         TEXT NOT NULL,
    target_type    TEXT NOT NULL DEFAULT '',
    target_id      TEXT NOT NULL DEFAULT '',
    target_name    TEXT NOT NULL DEFAULT '',
    ip             TEXT NOT NULL DEFAULT '',
    result         TEXT NOT NULL,
    status_code    INTEGER NOT NULL DEFAULT 0,
    detail         TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_audit_logs_created_at ON audit_logs(created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_audit_logs_action ON audit_logs(action);
`,
	// v9: candidate stream key for shared relay targets. When several bound
	// stream keys are live at once only the candidate (preferred) key publishes
	// to the target; NULL means automatic (first live key wins). The column is
	// cleared automatically when the key is unbound or deleted.
	`
ALTER TABLE relay_targets ADD COLUMN preferred_stream_key_id INTEGER REFERENCES stream_keys(id) ON DELETE SET NULL;
`,
	// v10: per-key persistent relay switch. is_enabled on a binding is the
	// default whether that stream key relays to the target; the target's own
	// is_enabled stays the global master switch. Live temporary overrides are
	// in-memory only and never stored here.
	`
ALTER TABLE stream_key_relays ADD COLUMN is_enabled BOOLEAN NOT NULL DEFAULT 1;
`,
	// v11: scheduled per-broadcast relay plan overrides. A row overrides the
	// persistent per-key switch for exactly one upcoming broadcast of a stream
	// key; it is consumed when that broadcast starts (the lifecycle deletes the
	// rows after starting the relay session). Rows follow the binding: removing
	// a binding (unbind, key or relay deletion) cascades.
	`
CREATE TABLE stream_key_relay_plans (
    stream_key_id   INTEGER NOT NULL,
    relay_target_id INTEGER NOT NULL,
    is_enabled      BOOLEAN NOT NULL,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (stream_key_id, relay_target_id),
    FOREIGN KEY (stream_key_id, relay_target_id) REFERENCES stream_key_relays(stream_key_id, relay_target_id) ON DELETE CASCADE
);
`,
	// v12: revertible persistent defaults for broadcast setup cancellation. When
	// a broadcast-plan apply changes a persistent per-key switch through
	// remember_default, the previous and new values are recorded here so
	// cancelling the setup (DELETE /stream-keys/{id}/broadcast-plan) can restore
	// the previous default while it is still unchanged. A manual default change,
	// a newer apply that changes the default again, or removing the binding (FK
	// cascade) replaces or removes the record.
	`
CREATE TABLE stream_key_relay_plan_undo (
    stream_key_id   INTEGER NOT NULL,
    relay_target_id INTEGER NOT NULL,
    prev_default    BOOLEAN NOT NULL,
    new_default     BOOLEAN NOT NULL,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (stream_key_id, relay_target_id),
    FOREIGN KEY (stream_key_id, relay_target_id) REFERENCES stream_key_relays(stream_key_id, relay_target_id) ON DELETE CASCADE
);
`,
	// v13: cloud recording upload queue and history. One row exists per
	// finalized local FLV recording (or recording segment) handed to the
	// rclone uploader. Stream key identity (stream_key_id, user_id, username,
	// title, app_name) is snapshotted at finalization so history and in-flight
	// uploads survive stream key or user deletion (no FK cascade) and a key
	// deleted while its final segment is still flushing cannot break the insert.
	// remote_path holds the full rclone destination spec including the generated
	// filename (never credentials); error is a bounded, sanitized tail of rclone
	// stderr/stdout.
	`
CREATE TABLE IF NOT EXISTS recording_uploads (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    stream_key_id    INTEGER NOT NULL DEFAULT 0,
    user_id          INTEGER NOT NULL DEFAULT 0,
    username         TEXT NOT NULL DEFAULT '',
    stream_key_title TEXT NOT NULL DEFAULT '',
    app_name         TEXT NOT NULL DEFAULT '',
    stream_id        INTEGER NOT NULL DEFAULT 0,
    filename         TEXT NOT NULL UNIQUE,
    size_bytes       INTEGER NOT NULL DEFAULT 0,
    started_at       DATETIME NOT NULL,
    ended_at         DATETIME NOT NULL,
    state            TEXT NOT NULL DEFAULT 'pending',
    remote_path      TEXT NOT NULL DEFAULT '',
    error            TEXT NOT NULL DEFAULT '',
    attempts         INTEGER NOT NULL DEFAULT 0,
    uploaded_at      DATETIME,
    local_deleted    BOOLEAN NOT NULL DEFAULT 0,
    keep_local       BOOLEAN NOT NULL DEFAULT 0,
    created_at       DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_recording_uploads_user_id ON recording_uploads(user_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_recording_uploads_state ON recording_uploads(state);
`,
	// v14: WebUI recording/cloud settings overrides. Single row (id = 1) whose
	// data column is a JSON object with nullable override fields; an absent or
	// null field inherits the value computed from the environment.
	`
CREATE TABLE IF NOT EXISTS recording_settings (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    data       TEXT NOT NULL DEFAULT '{}',
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
`,
}

// Open opens (creating if needed) the SQLite database and applies migrations.
func Open(path string) (*DB, error) {
	if path == "" {
		return nil, errors.New("db: empty path")
	}
	if !strings.HasPrefix(path, "file:") && path != ":memory:" {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("db: create directory: %w", err)
			}
		}
	}
	dsn := path
	if !strings.HasPrefix(dsn, "file:") {
		dsn = "file:" + filepath.ToSlash(dsn)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	dsn += sep + "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"

	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("db: open: %w", err)
	}
	// modernc.org/sqlite is safe with one writer; serialising through a single
	// connection avoids SQLITE_BUSY under bursty API traffic.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetConnMaxLifetime(0)

	if err := sqlDB.Ping(); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	d := &DB{sql: sqlDB}
	if err := d.migrate(); err != nil {
		sqlDB.Close()
		return nil, err
	}
	return d, nil
}

// Close closes the database.
func (d *DB) Close() error { return d.sql.Close() }

func (d *DB) migrate() error {
	var version int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("db: read user_version: %w", err)
	}
	for i := version; i < len(migrations); i++ {
		tx, err := d.sql.Begin()
		if err != nil {
			return fmt.Errorf("db: begin migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("db: migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return fmt.Errorf("db: set user_version %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("db: commit migration %d: %w", i+1, err)
		}
	}
	return nil
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}

func now() time.Time { return time.Now().UTC() }
