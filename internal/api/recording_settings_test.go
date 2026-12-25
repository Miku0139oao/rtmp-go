package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/recordupload"
	"rtmp-relay/internal/recsettings"
)

type fakeRecordingRuntime struct {
	mu       sync.Mutex
	defaults recsettings.Defaults
	uploads  *recordupload.Manager
	applied  []recsettings.Settings
	fail     func(recsettings.Settings) error
}

func (f *fakeRecordingRuntime) Defaults() recsettings.Defaults { return f.defaults }

func (f *fakeRecordingRuntime) CurrentUploads() *recordupload.Manager {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.uploads
}

func (f *fakeRecordingRuntime) Apply(s recsettings.Settings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		if err := f.fail(s); err != nil {
			return err
		}
	}
	f.applied = append(f.applied, s)
	return nil
}

func (f *fakeRecordingRuntime) appliedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applied)
}

func (f *fakeRecordingRuntime) lastApplied() recsettings.Settings {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.applied) == 0 {
		return recsettings.Settings{}
	}
	return f.applied[len(f.applied)-1]
}

func newRecordingSettingsEnv(t *testing.T, defaults recsettings.Settings, configure func(*fakeRecordingRuntime)) (*testEnv, *fakeRecordingRuntime) {
	t.Helper()
	fr := &fakeRecordingRuntime{defaults: recsettings.Defaults{Settings: defaults}}
	if configure != nil {
		configure(fr)
	}
	e := newTestEnvWith(t, func(o *Options) {
		o.RecordingRuntime = fr
	})
	return e, fr
}

func defaultRecordingSettings() recsettings.Settings {
	return recsettings.Settings{
		Enabled: false, MaxTotalGB: 10, Concurrency: 1, MaxAttempts: 5,
		RcloneBin: "rclone", CloudRemote: "gdrive:recs",
	}
}

func TestRecordingSettingsPermissionsAndValidation(t *testing.T) {
	e, fr := newRecordingSettingsEnv(t, defaultRecordingSettings(), nil)

	if status, _, _ := e.do("GET", "/api/v1/recordings/settings", "", nil); status != 401 {
		t.Fatalf("unauthenticated GET status = %d, want 401", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/recordings/settings", e.aliceTok, nil); status != 403 {
		t.Fatalf("non-admin GET status = %d, want 403", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/recordings/settings", e.aliceTok, map[string]any{"overrides": map[string]any{}}); status != 403 {
		t.Fatalf("non-admin PUT status = %d, want 403", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/recordings/settings/test", e.aliceTok, nil); status != 403 {
		t.Fatalf("non-admin test status = %d, want 403", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/recordings/settings/rclone-config", e.aliceTok, map[string]any{"content": "x"}); status != 403 {
		t.Fatalf("non-admin rclone-config status = %d, want 403", status)
	}

	status, body, _ := e.do("GET", "/api/v1/recordings/settings", e.adminTok, nil)
	if status != 200 {
		t.Fatalf("admin GET status = %d body=%v", status, body)
	}
	settings := body["settings"].(map[string]any)
	if settings["enabled"] != false || settings["cloud_enabled"] != false || settings["rclone_bin"] != "rclone" || settings["cloud_remote"] != "gdrive:recs" || num(t, settings, "max_attempts") != 5 {
		t.Fatalf("admin settings = %v", settings)
	}
	if num(t, settings, "segment_minutes") != 0 || num(t, settings, "segment_size_mb") != 0 {
		t.Fatalf("disabled cloud segments = %v", settings)
	}
	def := body["defaults"].(map[string]any)
	if def["cloud_remote"] != "gdrive:recs" {
		t.Fatalf("defaults = %v", def)
	}
	if ov := body["overrides"].(map[string]any); len(ov) != 0 {
		t.Fatalf("overrides = %v, want empty", ov)
	}
	if _, has := body["updated_at"]; has {
		t.Fatalf("updated_at present before any save: %v", body["updated_at"])
	}
	st := body["status"].(map[string]any)
	if st["rclone_bin"] != "rclone" || st["recording_active"] != false || st["cloud_active"] != false {
		t.Fatalf("status = %v", st)
	}

	badBodies := []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"overrides": map[string]any{"max_size_mb": -1}}, "max_size_mb"},
		{map[string]any{"overrides": map[string]any{"retention_days": 5000}}, "retention_days"},
		{map[string]any{"overrides": map[string]any{"concurrency": 9}}, "concurrency"},
		{map[string]any{"overrides": map[string]any{"max_attempts": 0}}, "max_attempts"},
		{map[string]any{"overrides": map[string]any{"segment_minutes": 2000}}, "segment_minutes"},
		{map[string]any{"overrides": map[string]any{"cloud_enabled": true, "cloud_remote": "gdrive:recs"}}, "requires recording"},
		{map[string]any{"overrides": map[string]any{"enabled": true, "cloud_enabled": true, "cloud_remote": "bad/name:x"}}, "cloud_remote"},
		{map[string]any{"overrides": map[string]any{"enabled": true, "cloud_enabled": true, "cloud_remote": "gdrive:../x"}}, "cloud_remote"},
		{map[string]any{"overrides": map[string]any{"enabled": true, "cloud_enabled": true, "cloud_remote": ""}}, "cloud_remote"},
		{map[string]any{"overrides": map[string]any{"rclone_bin": "-rclone"}}, "rclone_bin"},
		{map[string]any{"overrides": map[string]any{"bwlimit": "-1M"}}, "bwlimit"},
		{map[string]any{"overrides": map[string]any{"unknown_field": 1}}, "invalid JSON"},
		{map[string]any{"wrong": map[string]any{}}, "invalid JSON"},
		{map[string]any{}, "overrides object is required"},
		{map[string]any{"overrides": nil}, "overrides object is required"},
		{map[string]any{"overrides": map[string]any{"rclone_config": "relative.conf"}}, "rclone_config"},
		{map[string]any{"overrides": map[string]any{"rclone_config": "/tmp/rclone.txt"}}, "rclone_config"},
	}
	for i, tc := range badBodies {
		status, body, _ := e.do("PUT", "/api/v1/recordings/settings", e.adminTok, tc.body)
		if status != 400 {
			t.Fatalf("bad body %d status = %d body=%v, want 400", i, status, body)
		}
		if msg, _ := body["error"].(string); !strings.Contains(msg, tc.want) {
			t.Fatalf("bad body %d error = %q, want substring %q", i, msg, tc.want)
		}
	}
	if fr.appliedCount() != 0 {
		t.Fatalf("invalid settings reached Apply: %+v", fr.applied)
	}
}

func TestRecordingSettingsSaveApplyResetAndAudit(t *testing.T) {
	e, fr := newRecordingSettingsEnv(t, defaultRecordingSettings(), nil)
	overrides := map[string]any{
		"enabled":        true,
		"cloud_enabled":  true,
		"cloud_remote":   "gdrive:recs",
		"keep_local":     true,
		"max_attempts":   7,
		"max_size_mb":    256,
		"retention_days": 7,
		"concurrency":    2,
	}
	status, body, _ := e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": overrides})
	if status != 200 {
		t.Fatalf("PUT status = %d body=%v", status, body)
	}
	settings := body["settings"].(map[string]any)
	if settings["enabled"] != true || settings["cloud_enabled"] != true || settings["cloud_remote"] != "gdrive:recs" ||
		settings["keep_local"] != true || num(t, settings, "max_attempts") != 7 || num(t, settings, "max_size_mb") != 256 ||
		num(t, settings, "retention_days") != 7 || num(t, settings, "concurrency") != 2 {
		t.Fatalf("effective settings = %v", settings)
	}
	// Cloud upload enabled without segment overrides applies the 10m/512MiB defaults.
	if num(t, settings, "segment_minutes") != 10 || num(t, settings, "segment_size_mb") != 512 {
		t.Fatalf("cloud segment defaults = %v", settings)
	}
	ov := body["overrides"].(map[string]any)
	if _, has := ov["segment_minutes"]; has {
		t.Fatalf("overrides unexpectedly contains segment_minutes: %v", ov)
	}
	if ov["cloud_remote"] != "gdrive:recs" {
		t.Fatalf("overrides = %v", ov)
	}
	if _, has := body["updated_at"]; !has {
		t.Fatalf("updated_at missing after save")
	}
	if fr.appliedCount() != 1 {
		t.Fatalf("Apply calls = %d, want 1", fr.appliedCount())
	}
	if got := fr.lastApplied(); !got.Enabled || !got.CloudEnabled || got.CloudRemote != "gdrive:recs" || got.SegmentMinutes != 10 || got.SegmentSizeMB != 512 || got.MaxAttempts != 7 {
		t.Fatalf("applied settings = %+v", got)
	}
	stored, found, _, err := e.db.GetRecordingSettingsOverride(context.Background())
	if err != nil || !found || stored.Enabled == nil || !*stored.Enabled || stored.CloudRemote == nil || *stored.CloudRemote != "gdrive:recs" || stored.SegmentMinutes != nil {
		t.Fatalf("stored overrides = %+v found=%v err=%v", stored, found, err)
	}

	entries, total, err := e.db.ListAuditLogs(context.Background(), db.AuditQuery{Action: "recording.settings_update", Limit: 20})
	if err != nil || total < 1 {
		t.Fatalf("audit entries total=%d err=%v", total, err)
	}
	var entry *db.AuditLog
	for i := range entries {
		if entries[i].Result == db.AuditResultSuccess {
			entry = &entries[i]
			break
		}
	}
	if entry == nil {
		t.Fatalf("no successful settings audit entry: %+v", entries)
	}
	if entry.TargetType != "recording" || entry.TargetName != "recording settings" {
		t.Fatalf("audit target = %+v", entry)
	}
	rawDetail := ""
	for k, v := range entry.Detail {
		rawDetail += k + "=" + toString(v) + ";"
	}
	for _, forbidden := range []string{"gdrive:recs", "rclone.conf", "token"} {
		if strings.Contains(strings.ToLower(rawDetail), forbidden) {
			t.Fatalf("audit detail leaked %q: %v", forbidden, entry.Detail)
		}
	}
	if _, has := entry.Detail["fields"]; !has {
		t.Fatalf("audit detail missing fields: %v", entry.Detail)
	}

	// An explicit segment override of 0 disables the cloud rotation default.
	status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{
		"enabled": true, "cloud_enabled": true, "cloud_remote": "gdrive:recs", "segment_minutes": 0,
	}})
	if status != 200 {
		t.Fatalf("PUT explicit zero status = %d body=%v", status, body)
	}
	settings = body["settings"].(map[string]any)
	if num(t, settings, "segment_minutes") != 0 || num(t, settings, "segment_size_mb") != 0 {
		t.Fatalf("explicit zero segments = %v", settings)
	}

	// Reset to environment defaults with an empty overrides object.
	status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{}})
	if status != 200 {
		t.Fatalf("reset status = %d body=%v", status, body)
	}
	settings = body["settings"].(map[string]any)
	if settings["enabled"] != false || settings["cloud_enabled"] != false || settings["keep_local"] != false ||
		num(t, settings, "max_attempts") != 5 || num(t, settings, "max_size_mb") != 0 || num(t, settings, "segment_minutes") != 0 || num(t, settings, "segment_size_mb") != 0 {
		t.Fatalf("reset settings = %v", settings)
	}
	if ov := body["overrides"].(map[string]any); len(ov) != 0 {
		t.Fatalf("reset overrides = %v", ov)
	}
	if stored, found, _, _ := e.db.GetRecordingSettingsOverride(context.Background()); !found || !stored.IsEmpty() {
		t.Fatalf("stored overrides after reset = %+v found=%v", stored, found)
	}
	before := fr.appliedCount()

	// A runtime Apply failure rolls the persisted overrides back.
	fr.mu.Lock()
	fr.fail = func(s recsettings.Settings) error {
		if s.MaxTotalGB == 77 {
			return errors.New("injected apply failure")
		}
		return nil
	}
	fr.mu.Unlock()
	status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{"max_size_mb": 5}})
	if status != 200 {
		t.Fatalf("pre-failure PUT status = %d body=%v", status, body)
	}
	status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{"max_total_gb": 77}})
	if status != 400 || !strings.Contains(str(t, body, "error"), "injected apply failure") {
		t.Fatalf("failing PUT status=%d body=%v", status, body)
	}
	stored, _, _, _ = e.db.GetRecordingSettingsOverride(context.Background())
	if stored.MaxSizeMB == nil || *stored.MaxSizeMB != 5 || stored.MaxTotalGB != nil {
		t.Fatalf("overrides not rolled back after Apply failure: %+v", stored)
	}
	if got := fr.lastApplied(); got.MaxTotalGB != 10 || got.MaxSizeMB != 5 {
		t.Fatalf("runtime not restored after Apply failure: %+v", got)
	}
	_ = before
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	default:
		return ""
	}
}

func TestRecordingSettingsRcloneConfigAndDestinationTest(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "rclone.conf")
	e, _ := newRecordingSettingsEnv(t, defaultRecordingSettings(), nil)

	// Without a configured config path the write endpoint rejects clearly.
	status, body, _ := e.do("POST", "/api/v1/recordings/settings/rclone-config", e.adminTok, map[string]any{"content": "[gdrive]\ntype = drive\n"})
	if status != 400 || !strings.Contains(str(t, body, "error"), "not set") {
		t.Fatalf("write config without path status=%d body=%v", status, body)
	}

	// Save a config path and a missing rclone binary via overrides.
	status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{
		"rclone_config": cfgPath,
		"rclone_bin":    "rclone-definitely-missing-xyz",
	}})
	if status != 200 {
		t.Fatalf("PUT status=%d body=%v", status, body)
	}

	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-config", e.adminTok, map[string]any{"content": "[gdrive]\ntype = drive\n"})
	if status != 200 || body["ok"] != true || body["path"] != cfgPath || num(t, body, "bytes") != float64(len("[gdrive]\ntype = drive\n")) {
		t.Fatalf("write config status=%d body=%v", status, body)
	}
	got, err := os.ReadFile(cfgPath)
	if err != nil || string(got) != "[gdrive]\ntype = drive\n" {
		t.Fatalf("written config = %q err=%v", got, err)
	}
	// Disallowed/empty content and invalid path are 400.
	for _, c := range []string{"", "  \n", "bad\x00content", strings.Repeat("x", (256<<10)+1)} {
		status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-config", e.adminTok, map[string]any{"content": c})
		if status != 400 {
			t.Fatalf("bad config content len=%d status=%d body=%v, want 400", len(c), status, body)
		}
	}
	// rclone_config overrides must be absolute .conf paths.
	for _, badPath := range []string{filepath.Join(dir, "not-a-conf.txt"), "relative/rclone.conf", "/tmp/../etc/x.conf"} {
		status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{
			"rclone_config": badPath, "rclone_bin": "rclone-definitely-missing-xyz",
		}})
		if status != 400 || !strings.Contains(str(t, body, "error"), "rclone_config") {
			t.Fatalf("bad rclone_config %q PUT status=%d body=%v, want 400", badPath, status, body)
		}
	}
	// The previous valid overrides remain in effect after rejected PUTs.
	status, body, _ = e.do("GET", "/api/v1/recordings/settings", e.adminTok, nil)
	if status != 200 || body["settings"].(map[string]any)["rclone_config"] != cfgPath {
		t.Fatalf("settings after rejected PUTs status=%d body=%v", status, body)
	}

	// Status reports config existence and the missing binary.
	status, body, _ = e.do("GET", "/api/v1/recordings/settings", e.adminTok, nil)
	if status != 200 {
		t.Fatalf("GET status=%d body=%v", status, body)
	}
	st := body["status"].(map[string]any)
	if st["rclone_config_exists"] != true || st["rclone_config_writable"] != true || st["rclone_available"] != false || st["rclone_error"] == "" {
		t.Fatalf("status = %v", st)
	}

	// Destination test with the missing binary reports ok=false (HTTP 200).
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/test", e.adminTok, nil)
	if status != 200 || body["ok"] != false || body["error"] == "" {
		t.Fatalf("destination test status=%d body=%v", status, body)
	}
	entries, total, err := e.db.ListAuditLogs(context.Background(), db.AuditQuery{Action: "recording.settings_test", Limit: 20})
	if err != nil || total < 1 {
		t.Fatalf("settings_test audit total=%d err=%v", total, err)
	}
	if entries[0].TargetType != "recording" || entries[0].TargetName != "recording destination" {
		t.Fatalf("settings_test audit = %+v", entries[0])
	}
	if entries[0].Result != db.AuditResultFailure {
		t.Fatalf("failed destination test audit result = %q, want failure", entries[0].Result)
	}
	cfgEntries, cfgTotal, err := e.db.ListAuditLogs(context.Background(), db.AuditQuery{Action: "recording.rclone_config_update", Limit: 20})
	if err != nil || cfgTotal < 1 {
		t.Fatalf("rclone_config_update audit total=%d err=%v", cfgTotal, err)
	}
	var cfgEntry *db.AuditLog
	for i := range cfgEntries {
		if cfgEntries[i].Result == db.AuditResultSuccess && cfgEntries[i].TargetName == "rclone.conf" {
			cfgEntry = &cfgEntries[i]
			break
		}
	}
	if cfgEntry == nil {
		t.Fatalf("no successful rclone_config_update audit entry: %+v", cfgEntries)
	}
	if cfgEntry.TargetType != "recording" {
		t.Fatalf("rclone_config audit target = %+v", cfgEntry)
	}
	if _, has := cfgEntry.Detail["bytes"]; !has {
		t.Fatalf("rclone_config audit missing bytes: %v", cfgEntry.Detail)
	}
	for k, v := range cfgEntry.Detail {
		if k == "content" || strings.Contains(toString(v), "type = drive") {
			t.Fatalf("rclone_config audit leaked content: %v", cfgEntry.Detail)
		}
	}

	// A clear error when cloud_remote is not configured.
	status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{
		"cloud_remote": "", "rclone_bin": "rclone-definitely-missing-xyz",
	}})
	if status != 200 {
		t.Fatalf("clear remote PUT status=%d body=%v", status, body)
	}
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/test", e.adminTok, nil)
	if status != 400 || !strings.Contains(str(t, body, "error"), "cloud remote") {
		t.Fatalf("test without remote status=%d body=%v", status, body)
	}
}

func TestRecordingSettingsResolveAdjustedEnvCombinations(t *testing.T) {
	// Environment enables cloud upload while recording is disabled: base
	// defaults are not valid as-is, but the settings API must stay usable and
	// never fail open.
	defaults := recsettings.Settings{
		Enabled: false, MaxTotalGB: 10, Concurrency: 1, MaxAttempts: 5,
		RcloneBin: "rclone", CloudEnabled: true, CloudRemote: "gdrive:recs", SegmentMinutes: 10, SegmentSizeMB: 512,
	}
	e, fr := newRecordingSettingsEnv(t, defaults, nil)
	// Simulate env segment values being baked by Config.Load (10/512) while
	// RecordingDefaults leaves them raw; here defaults carries raw 0/0.
	defaults.SegmentMinutes = 0
	defaults.SegmentSizeMB = 0
	fr.defaults = recsettings.Defaults{Settings: defaults}

	status, body, _ := e.do("GET", "/api/v1/recordings/settings", e.adminTok, nil)
	if status != 200 {
		t.Fatalf("GET status=%d body=%v", status, body)
	}
	if body["adjusted"] != true {
		t.Fatalf("adjusted = %v, want true", body["adjusted"])
	}
	settings := body["settings"].(map[string]any)
	if settings["cloud_enabled"] != false || settings["enabled"] != false {
		t.Fatalf("adjusted settings = %v, want cloud inert while recording disabled", settings)
	}
	if num(t, settings, "segment_minutes") != 0 || num(t, settings, "segment_size_mb") != 0 {
		t.Fatalf("cloud segment defaults applied while cloud is inert: %v", settings)
	}
	if def := body["defaults"].(map[string]any); def["cloud_enabled"] != false {
		t.Fatalf("defaults not sanitized: %v", def)
	}

	// Resetting to env defaults succeeds despite the env combination.
	status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{}})
	if status != 200 {
		t.Fatalf("PUT reset status=%d body=%v", status, body)
	}
	if body["adjusted"] != true {
		t.Fatalf("reset adjusted = %v, want true", body["adjusted"])
	}
	if fr.lastApplied().CloudEnabled || fr.lastApplied().Enabled {
		t.Fatalf("reset applied = %+v", fr.lastApplied())
	}

	// Enabling only recording makes the inherited env cloud config valid.
	status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{"enabled": true}})
	if status != 200 {
		t.Fatalf("PUT enable status=%d body=%v", status, body)
	}
	settings = body["settings"].(map[string]any)
	if settings["enabled"] != true || settings["cloud_enabled"] != true || settings["cloud_remote"] != "gdrive:recs" {
		t.Fatalf("enabled settings = %v", settings)
	}
	if num(t, settings, "segment_minutes") != 10 || num(t, settings, "segment_size_mb") != 512 {
		t.Fatalf("cloud segment defaults after enable = %v", settings)
	}
	if _, has := body["adjusted"]; has {
		t.Fatalf("unexpected adjusted flag on valid save: %v", body["adjusted"])
	}
	if got := fr.lastApplied(); !got.Enabled || !got.CloudEnabled || got.SegmentMinutes != 10 || got.SegmentSizeMB != 512 {
		t.Fatalf("applied after enable = %+v", got)
	}
}

func TestRecordingSettingsNormalizesOverridesAndBoundary(t *testing.T) {
	e, fr := newRecordingSettingsEnv(t, defaultRecordingSettings(), nil)
	// Missing overrides are rejected even with an empty JSON object.
	if status, _, _ := e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{}); status != 400 {
		t.Fatalf("PUT {} status = %d, want 400", status)
	}
	// Whitespace is trimmed before validation, persistence and echo.
	status, body, _ := e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{
		"cloud_remote": "  gdrive:recs  ", "rclone_bin": "  rclone  ", "bwlimit": " 10M ",
	}})
	if status != 200 {
		t.Fatalf("PUT status=%d body=%v", status, body)
	}
	ov := body["overrides"].(map[string]any)
	if ov["cloud_remote"] != "gdrive:recs" || ov["rclone_bin"] != "rclone" || ov["bwlimit"] != "10M" {
		t.Fatalf("normalized overrides = %v", ov)
	}
	stored, _, _, _ := e.db.GetRecordingSettingsOverride(context.Background())
	if stored.CloudRemote == nil || *stored.CloudRemote != "gdrive:recs" || stored.BWLimit == nil || *stored.BWLimit != "10M" {
		t.Fatalf("stored overrides not normalized: %+v", stored)
	}
	if fr.appliedCount() != 1 {
		t.Fatalf("Apply calls = %d, want 1", fr.appliedCount())
	}
	// Cross-origin mutations are rejected (same-site sibling origin).
	req, _ := http.NewRequest("PUT", e.srv.URL+"/api/v1/recordings/settings", strings.NewReader(`{"overrides":{}}`))
	req.Header.Set("Authorization", "Bearer "+e.adminTok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("cross-origin request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("cross-origin PUT status = %d, want 403", resp.StatusCode)
	}
}
