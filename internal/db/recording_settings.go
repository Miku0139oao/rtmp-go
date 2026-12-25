package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"rtmp-relay/internal/recsettings"
)

// GetRecordingSettingsOverride returns the WebUI recording/cloud settings
// overrides stored in recording_settings (row id = 1). found is false when no
// overrides have ever been saved.
func (d *DB) GetRecordingSettingsOverride(ctx context.Context) (ov recsettings.Overrides, found bool, updatedAt time.Time, err error) {
	var raw string
	var ts time.Time
	row := d.sql.QueryRowContext(ctx, `SELECT data, updated_at FROM recording_settings WHERE id = 1`)
	if err := row.Scan(&raw, &ts); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return recsettings.Overrides{}, false, time.Time{}, nil
		}
		return recsettings.Overrides{}, false, time.Time{}, err
	}
	if err := json.Unmarshal([]byte(raw), &ov); err != nil {
		// A corrupt or hand-edited row must not brick the settings API: treat
		// it as no overrides so an admin can simply save again to replace it.
		return recsettings.Overrides{}, true, ts.UTC(), nil
	}
	return ov, true, ts.UTC(), nil
}

// SaveRecordingSettingsOverride replaces the stored overrides and returns the
// update timestamp.
func (d *DB) SaveRecordingSettingsOverride(ctx context.Context, ov recsettings.Overrides) (time.Time, error) {
	raw, err := json.Marshal(ov)
	if err != nil {
		return time.Time{}, err
	}
	ts := now()
	if _, err := d.sql.ExecContext(ctx, `INSERT INTO recording_settings (id, data, updated_at) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET data = excluded.data, updated_at = excluded.updated_at`,
		string(raw), ts); err != nil {
		return time.Time{}, err
	}
	return ts.UTC(), nil
}
