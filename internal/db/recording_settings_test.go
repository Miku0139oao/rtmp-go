package db

import (
	"context"
	"testing"
	"time"

	"rtmp-relay/internal/recsettings"
)

func TestRecordingSettingsOverrideRoundTrip(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	ov, found, ts, err := d.GetRecordingSettingsOverride(ctx)
	if err != nil || found || !ts.IsZero() || !ov.IsEmpty() {
		t.Fatalf("initial get = ov=%+v found=%v ts=%v err=%v", ov, found, ts, err)
	}
	enabled := true
	maxAttempts := 7
	remote := "gdrive:recs"
	in := recsettings.Overrides{Enabled: &enabled, MaxAttempts: &maxAttempts, CloudRemote: &remote}
	ts, err = d.SaveRecordingSettingsOverride(ctx, in)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	got, found, ts2, err := d.GetRecordingSettingsOverride(ctx)
	if err != nil || !found {
		t.Fatalf("get after save: found=%v err=%v", found, err)
	}
	if got.Enabled == nil || !*got.Enabled || got.MaxAttempts == nil || *got.MaxAttempts != 7 || got.CloudRemote == nil || *got.CloudRemote != "gdrive:recs" {
		t.Fatalf("roundtrip = %+v", got)
	}
	if got.MaxSizeMB != nil {
		t.Fatalf("unset field came back set: %+v", got.MaxSizeMB)
	}
	if ts2.IsZero() || ts2.Before(ts.Add(-time.Second)) {
		t.Fatalf("timestamps ts=%v ts2=%v", ts, ts2)
	}
	// Saving an empty overrides object clears everything.
	if _, err := d.SaveRecordingSettingsOverride(ctx, recsettings.Overrides{}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	got, found, _, err = d.GetRecordingSettingsOverride(ctx)
	if err != nil || !found || !got.IsEmpty() {
		t.Fatalf("after clear: found=%v ov=%+v err=%v", found, got, err)
	}
}

func TestRecordingSettingsOverrideCorruptRowIsTolerated(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	if _, err := d.sql.ExecContext(ctx, `INSERT INTO recording_settings (id, data, updated_at) VALUES (1, 'not-json', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatalf("insert corrupt row: %v", err)
	}
	ov, found, _, err := d.GetRecordingSettingsOverride(ctx)
	if err != nil || !found || !ov.IsEmpty() {
		t.Fatalf("corrupt get = ov=%+v found=%v err=%v", ov, found, err)
	}
	// Saving again repairs the row.
	enabled := true
	if _, err := d.SaveRecordingSettingsOverride(ctx, recsettings.Overrides{Enabled: &enabled}); err != nil {
		t.Fatalf("save after corrupt: %v", err)
	}
	got, found, _, err := d.GetRecordingSettingsOverride(ctx)
	if err != nil || !found || got.Enabled == nil || !*got.Enabled {
		t.Fatalf("after repair = %+v found=%v err=%v", got, found, err)
	}
}
