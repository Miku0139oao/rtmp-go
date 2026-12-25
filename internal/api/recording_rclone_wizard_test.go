package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/recsettings"
)

func jsonString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

func wizardDefaults(rcloneBin string, enabled bool) recsettings.Settings {
	return recsettings.Settings{
		Enabled: enabled, MaxTotalGB: 10, Concurrency: 1, MaxAttempts: 5,
		RcloneBin: rcloneBin,
	}
}

func TestRcloneWizardPermissionsAndValidation(t *testing.T) {
	e, fr := newRecordingSettingsEnv(t, wizardDefaults("rclone", false), nil)
	validLocal := map[string]any{"provider": "local", "path": filepath.Join(t.TempDir(), "cloud-out")}
	if status, _, _ := e.do("POST", "/api/v1/recordings/settings/rclone-remote/test", e.aliceTok, validLocal); status != 403 {
		t.Fatalf("alice test status = %d, want 403", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.aliceTok, validLocal); status != 403 {
		t.Fatalf("alice configure status = %d, want 403", status)
	}
	bad := []struct {
		body any
		want string
	}{
		{map[string]any{"provider": "nope", "path": "x"}, "unsupported provider"},
		{map[string]any{"provider": "gdrive", "remote_name": "gdrive", "options": map[string]string{}}, "token is required"},
		{map[string]any{"provider": "gdrive", "remote_name": "gdrive", "options": map[string]string{"token": "not-json"}}, "JSON token"},
		{map[string]any{"provider": "local", "path": "relative/dir"}, "absolute"},
		{map[string]any{"provider": "gdrive", "remote_name": "gdrive", "options": map[string]string{"token": `{"a":1}`, "type": "local"}}, "unknown option"},
		{"not an object", "invalid JSON"},
	}
	for i, tc := range bad {
		for _, path := range []string{"/api/v1/recordings/settings/rclone-remote/test", "/api/v1/recordings/settings/rclone-remote"} {
			status, body, _ := e.do("POST", path, e.adminTok, tc.body)
			if status != 400 {
				t.Fatalf("bad[%d] %s status=%d body=%v, want 400", i, path, status, body)
			}
			if msg, _ := body["error"].(string); !strings.Contains(msg, tc.want) {
				t.Fatalf("bad[%d] %s error=%q, want substring %q", i, path, msg, tc.want)
			}
		}
	}
	// Config-based providers need a config path when applying (the test
	// endpoint uses a private temporary config and does not).
	status, body, _ := e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, map[string]any{
		"provider": "s3compat", "remote_name": "s3c", "path": "bucket",
		"options": map[string]string{"access_key_id": "AK", "secret_access_key": "SK", "endpoint": "https://s3.example"},
	})
	if status != 400 || !strings.Contains(str(t, body, "error"), "rclone config path is required") {
		t.Fatalf("missing config path configure status=%d body=%v", status, body)
	}
	// Enabling cloud while recording is disabled is rejected on apply.
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, map[string]any{
		"provider": "local", "path": validLocal["path"], "enable_cloud": true,
	})
	if status != 400 || !strings.Contains(str(t, body, "error"), "requires recording") {
		t.Fatalf("enable_cloud without recording status=%d body=%v", status, body)
	}
	if fr.appliedCount() != 0 {
		t.Fatalf("invalid wizard requests reached Apply: %+v", fr.applied)
	}
}

func TestRcloneWizardConfigureS3CompatMergesConfigAndAudits(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "rclone.conf")
	if err := os.WriteFile(cfgPath, []byte("# keep me\n[existing]\ntype = local\n"), 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	e, fr := newRecordingSettingsEnv(t, wizardDefaults("rclone", false), nil)
	// Enable recording first (cloud stays off until the wizard enables it).
	status, body, _ := e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{"enabled": true}})
	if status != 200 {
		t.Fatalf("enable recording status=%d body=%v", status, body)
	}
	req := map[string]any{
		"provider":     "s3compat",
		"remote_name":  "s3c",
		"path":         "bucket/recs",
		"config_path":  cfgPath,
		"enable_cloud": true,
		"options": map[string]string{
			"endpoint": "https://s3.example.com", "access_key_id": "AKIA-TEST", "secret_access_key": "SuperSecretKey123", "region": "eu-west-1",
		},
	}
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, req)
	if status != 200 {
		t.Fatalf("configure status=%d body=%v", status, body)
	}
	settings := body["settings"].(map[string]any)
	if settings["cloud_enabled"] != true || settings["cloud_remote"] != "s3c:bucket/recs" || settings["rclone_config"] != cfgPath || settings["enabled"] != true {
		t.Fatalf("configured settings = %v", settings)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"# keep me\n[existing]\ntype = local\n", "[s3c]\n", "type = s3\n", "provider = Other\n", "endpoint = https://s3.example.com\n", "access_key_id = AKIA-TEST\n", "secret_access_key = SuperSecretKey123\n", "region = eu-west-1\n"} {
		if !strings.Contains(content, want) {
			t.Fatalf("config missing %q:\n%s", want, content)
		}
	}
	// Secrets never appear in API responses.
	bodyJSON := body["settings"].(map[string]any)
	for _, secret := range []string{"SuperSecretKey123", "AKIA-TEST"} {
		if strings.Contains(strings.ToLower(jsonString(t, body)), strings.ToLower(secret)) || strings.Contains(strings.ToLower(jsonString(t, bodyJSON)), strings.ToLower(secret)) {
			t.Fatalf("response leaked %q", secret)
		}
	}
	// Runtime applied the effective settings (cloud enabled).
	if got := fr.lastApplied(); !got.Enabled || !got.CloudEnabled || got.CloudRemote != "s3c:bucket/recs" || got.RcloneConfig != cfgPath {
		t.Fatalf("applied settings = %+v", got)
	}
	// Stored overrides include the wizard-chosen values.
	stored, found, _, err := e.db.GetRecordingSettingsOverride(context.Background())
	if err != nil || !found || stored.CloudRemote == nil || *stored.CloudRemote != "s3c:bucket/recs" || stored.RcloneConfig == nil || *stored.RcloneConfig != cfgPath || stored.CloudEnabled == nil || !*stored.CloudEnabled {
		t.Fatalf("stored overrides = %+v found=%v err=%v", stored, found, err)
	}

	// Re-running the wizard for the same remote replaces the section in place.
	req["options"] = map[string]string{"endpoint": "https://s3-new.example.com", "access_key_id": "AK2", "secret_access_key": "SK2"}
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, req)
	if status != 200 {
		t.Fatalf("reconfigure status=%d body=%v", status, body)
	}
	raw, _ = os.ReadFile(cfgPath)
	content = string(raw)
	if strings.Count(content, "[s3c]") != 1 || !strings.Contains(content, "endpoint = https://s3-new.example.com\n") || strings.Contains(content, "AKIA-TEST") {
		t.Fatalf("reconfigured config not replaced cleanly:\n%s", content)
	}

	// Audit entries: sanitized, no secrets.
	entries, total, err := e.db.ListAuditLogs(context.Background(), db.AuditQuery{Action: "recording.rclone_remote_configure", Limit: 20})
	if err != nil || total < 2 {
		t.Fatalf("audit entries total=%d err=%v", total, err)
	}
	entry := entries[0]
	if entry.Result != db.AuditResultSuccess || entry.TargetType != "recording" || entry.TargetName != "rclone remote" {
		t.Fatalf("audit entry = %+v", entry)
	}
	if entry.Detail["provider"] != "s3compat" || entry.Detail["remote_name"] != "s3c" || entry.Detail["config_updated"] != true {
		t.Fatalf("audit detail = %v", entry.Detail)
	}
	detailJSON := jsonString(t, entry.Detail)
	for _, leak := range []string{"SuperSecretKey", "SK2", "AKIA-TEST", "s3.example", cfgPath} {
		if strings.Contains(detailJSON, leak) {
			t.Fatalf("audit detail leaked %q: %v", leak, entry.Detail)
		}
	}

	// Failed destination tests are recorded as failure even with HTTP 200.
	status, body, _ = e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{"enabled": true, "rclone_bin": "rclone-definitely-missing-xyz"}})
	if status != 200 {
		t.Fatalf("set missing bin status=%d body=%v", status, body)
	}
	localReq := map[string]any{"provider": "local", "path": filepath.Join(t.TempDir(), "out")}
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote/test", e.adminTok, localReq)
	if status != 200 || body["ok"] != false || body["error"] == "" {
		t.Fatalf("test with missing bin status=%d body=%v", status, body)
	}
	testEntries, testTotal, _ := e.db.ListAuditLogs(context.Background(), db.AuditQuery{Action: "recording.rclone_remote_test", Limit: 10})
	if testTotal < 1 || testEntries[0].Result != db.AuditResultFailure || testEntries[0].TargetName != "rclone setup wizard" {
		t.Fatalf("rclone_remote_test audit = total %d entries %+v", testTotal, testEntries)
	}
}

func TestRcloneWizardConfigureRollsBackConfigOnApplyFailure(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "rclone.conf")
	original := "[keep]\ntype = local\n"
	if err := os.WriteFile(cfgPath, []byte(original), 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	e, fr := newRecordingSettingsEnv(t, wizardDefaults("rclone", true), nil)
	status, body, _ := e.do("PUT", "/api/v1/recordings/settings", e.adminTok, map[string]any{"overrides": map[string]any{"enabled": true, "max_attempts": 42}})
	if status != 200 {
		t.Fatalf("prep PUT status=%d body=%v", status, body)
	}
	fr.mu.Lock()
	fr.fail = func(s recsettings.Settings) error {
		// Only the newly configured candidate fails; the rollback Apply of
		// the previous settings (old empty cloud_remote) succeeds.
		if s.MaxAttempts == 42 && strings.HasPrefix(s.CloudRemote, "s3c:") {
			return errors.New("injected wizard apply failure")
		}
		return nil
	}
	fr.mu.Unlock()
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, map[string]any{
		"provider": "s3compat", "remote_name": "s3c", "path": "bucket", "config_path": cfgPath,
		"options": map[string]string{"endpoint": "https://s3.example", "access_key_id": "AK", "secret_access_key": "SK"},
	})
	if status != 400 || !strings.Contains(str(t, body, "error"), "injected wizard apply failure") {
		t.Fatalf("failing configure status=%d body=%v", status, body)
	}
	raw, _ := os.ReadFile(cfgPath)
	if string(raw) != original {
		t.Fatalf("config not restored after Apply failure:\n%s", raw)
	}
	stored, _, _, _ := e.db.GetRecordingSettingsOverride(context.Background())
	if stored.CloudRemote != nil || stored.RcloneConfig != nil || stored.MaxAttempts == nil || *stored.MaxAttempts != 42 {
		t.Fatalf("overrides not rolled back: %+v", stored)
	}
	if got := fr.lastApplied(); got.MaxAttempts != 42 || got.CloudRemote != "" || got.CloudEnabled {
		t.Fatalf("runtime not restored after Apply failure: %+v", got)
	}

	// An originally empty rclone.conf is restored to empty as well.
	emptyPath := filepath.Join(dir, "empty.conf")
	if err := os.WriteFile(emptyPath, nil, 0o600); err != nil {
		t.Fatalf("seed empty config: %v", err)
	}
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, map[string]any{
		"provider": "s3compat", "remote_name": "s3c", "path": "bucket", "config_path": emptyPath,
		"options": map[string]string{"endpoint": "https://s3.example", "access_key_id": "AK", "secret_access_key": "SK"},
	})
	if status != 400 {
		t.Fatalf("failing configure (empty config) status=%d body=%v", status, body)
	}
	if info, err := os.Stat(emptyPath); err != nil || info.Size() != 0 {
		t.Fatalf("empty rclone.conf not restored to empty: info=%v err=%v", info, err)
	}
}

func TestRcloneWizardInheritedConfigPathStaysInherited(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "env-rclone.conf")
	def := wizardDefaults("rclone", true)
	def.RcloneConfig = cfgPath
	e, fr := newRecordingSettingsEnv(t, def, nil)
	// config_path omitted: the env-provided path is used and no override is stored.
	status, body, _ := e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, map[string]any{
		"provider": "s3compat", "remote_name": "s3c", "path": "bucket",
		"options": map[string]string{"endpoint": "https://s3.example", "access_key_id": "AK", "secret_access_key": "SK"},
	})
	if status != 200 {
		t.Fatalf("configure status=%d body=%v", status, body)
	}
	if body["settings"].(map[string]any)["rclone_config"] != cfgPath {
		t.Fatalf("settings rclone_config = %v", body["settings"])
	}
	stored, _, _, _ := e.db.GetRecordingSettingsOverride(context.Background())
	if stored.RcloneConfig != nil {
		t.Fatalf("env config path was persisted as an override: %+v", stored)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("config not written to inherited path: %v", err)
	}
	if got := fr.lastApplied(); got.RcloneConfig != cfgPath || !strings.HasPrefix(got.CloudRemote, "s3c:") {
		t.Fatalf("applied = %+v", got)
	}
	// An explicitly supplied config_path does become an override.
	newPath := filepath.Join(dir, "explicit.conf")
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, map[string]any{
		"provider": "s3compat", "remote_name": "s3c", "path": "bucket", "config_path": newPath,
		"options": map[string]string{"endpoint": "https://s3.example", "access_key_id": "AK", "secret_access_key": "SK"},
	})
	if status != 200 {
		t.Fatalf("configure explicit path status=%d body=%v", status, body)
	}
	stored, _, _, _ = e.db.GetRecordingSettingsOverride(context.Background())
	if stored.RcloneConfig == nil || *stored.RcloneConfig != newPath {
		t.Fatalf("explicit config path override not stored: %+v", stored)
	}
}

func TestRcloneWizardLocalAndWebDAVRealRclone(t *testing.T) {
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone binary not installed")
	}
	e, fr := newRecordingSettingsEnv(t, wizardDefaults(bin, true), nil)
	// Local provider: test creates the destination directory, configure sets
	// cloud_remote to the directory and enables cloud upload.
	dest := filepath.Join(t.TempDir(), "wizard-cloud")
	localReq := map[string]any{"provider": "local", "path": dest}
	status, body, _ := e.do("POST", "/api/v1/recordings/settings/rclone-remote/test", e.adminTok, localReq)
	if status != 200 || body["ok"] != true {
		t.Fatalf("local test status=%d body=%v", status, body)
	}
	if st, err := os.Stat(dest); err != nil || !st.IsDir() {
		t.Fatalf("destination dir not created: %v", err)
	}
	localReq["enable_cloud"] = true
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, localReq)
	if status != 200 {
		t.Fatalf("local configure status=%d body=%v", status, body)
	}
	settings := body["settings"].(map[string]any)
	if settings["cloud_enabled"] != true || settings["cloud_remote"] != dest || settings["rclone_config"] != "" {
		t.Fatalf("local configured settings = %v", settings)
	}
	if got := fr.lastApplied(); !got.CloudEnabled || got.CloudRemote != dest {
		t.Fatalf("local applied = %+v", got)
	}
	// enable_cloud:false explicitly disables cloud upload (tri-state).
	localReq["enable_cloud"] = false
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, localReq)
	if status != 200 {
		t.Fatalf("local configure disable status=%d body=%v", status, body)
	}
	if body["settings"].(map[string]any)["cloud_enabled"] != false {
		t.Fatalf("enable_cloud:false did not disable cloud: %v", body["settings"])
	}
	if got := fr.lastApplied(); got.CloudEnabled || got.CloudRemote != dest {
		t.Fatalf("disable applied = %+v", got)
	}

	// WebDAV: password is obscured through the rclone binary, never stored plain.
	cfgPath := filepath.Join(t.TempDir(), "rclone.conf")
	webdavReq := map[string]any{
		"provider": "webdav", "remote_name": "nextcloud", "path": "Recordings", "config_path": cfgPath,
		"options": map[string]string{"url": "https://cloud.example/remote.php/dav", "vendor": "nextcloud", "user": "me", "pass": "hunter2"},
	}
	status, body, _ = e.do("POST", "/api/v1/recordings/settings/rclone-remote", e.adminTok, webdavReq)
	if status != 200 {
		t.Fatalf("webdav configure status=%d body=%v", status, body)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	content := string(raw)
	if strings.Contains(content, "hunter2") || !strings.Contains(content, "type = webdav\n") || !strings.Contains(content, "pass = ") {
		t.Fatalf("webdav config unexpected:\n%s", content)
	}
	// The stored obscured password is reversible by rclone itself.
	var pass string
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "pass = ") {
			pass = strings.TrimPrefix(line, "pass = ")
		}
	}
	rev, err := exec.Command(bin, "reveal", pass).Output()
	if err != nil || strings.TrimSpace(string(rev)) != "hunter2" {
		t.Fatalf("reveal = %q err=%v", rev, err)
	}
	if strings.Contains(jsonString(t, body), "hunter2") {
		t.Fatalf("response leaked webdav password")
	}
}
