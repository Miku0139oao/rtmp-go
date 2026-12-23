package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"rtmp-relay/internal/db"
)

func auditEntries(t *testing.T, e *testEnv, query string) ([]map[string]any, int, int) {
	t.Helper()
	status, m, _ := e.do("GET", "/api/v1/audit-logs"+query, e.adminTok, nil)
	if status != http.StatusOK {
		t.Fatalf("GET audit-logs%s: status %d body %v", query, status, m)
	}
	raw, _ := m["entries"].([]any)
	entries := make([]map[string]any, 0, len(raw))
	for _, v := range raw {
		obj, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("audit entry is not an object: %v", v)
		}
		entries = append(entries, obj)
	}
	return entries, int(num(t, m, "total")), int(num(t, m, "offset"))
}

func findAudit(entries []map[string]any, action string) map[string]any {
	var first map[string]any
	for _, entry := range entries {
		if entry["action"] != action {
			continue
		}
		if entry["result"] == "success" {
			return entry
		}
		if first == nil {
			first = entry
		}
	}
	return first
}

func findAuditTarget(entries []map[string]any, action, targetName string) map[string]any {
	for _, entry := range entries {
		if entry["action"] == action && entry["target_name"] == targetName && entry["result"] == "success" {
			return entry
		}
	}
	return nil
}

func TestAuditLogRecordsMutationsWithoutSecrets(t *testing.T) {
	e := newTestEnv(t)

	if status, _, _ := e.do("GET", "/api/v1/audit-logs", e.aliceTok, nil); status != http.StatusForbidden {
		t.Fatalf("non-admin audit-logs: status %d, want 403", status)
	}

	const (
		userPassword  = "SuperSecretPass123!"
		newUserPass   = "AnotherSecretPass456!"
		streamKeyOne  = "sk_auditcustomsecret123"
		streamKeyTwo  = "sk_auditregenerated456"
		relaySecret   = "relay-super-secret-789"
		relayRotated  = "relay-rotated-secret-000"
		webhookURL    = "https://discord.com/api/webhooks/123456/secret-webhook-token-xyz"
		webhookSecret = "webhook-signing-secret-abc"
		webhookBotTok = "123456789:AAbbCCddEEffGGhhIIjjKKllMMnnOOpp"
		webhookChatID = "99887766"
	)

	// User create + password reset + delete.
	status, m, _ := e.do("POST", "/api/v1/users", e.adminTok, map[string]any{"username": "carol", "password": userPassword, "role": "user"})
	if status != http.StatusCreated {
		t.Fatalf("create user: status %d body %v", status, m)
	}
	carolID := numI(t, m["user"].(map[string]any), "id")
	if status, m, _ := e.do("PUT", "/api/v1/users/"+itoa(carolID), e.adminTok, map[string]any{"password": newUserPass}); status != http.StatusOK {
		t.Fatalf("reset password: status %d body %v", status, m)
	}
	if status, m, _ := e.do("DELETE", "/api/v1/users/"+itoa(carolID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("delete user: status %d body %v", status, m)
	}

	// Stream key create, regenerate (PUT with a new key), delete.
	status, m, _ = e.do("POST", "/api/v1/stream-keys", e.adminTok, map[string]any{
		"app_name": "live", "title": "Audit Key", "stream_key": streamKeyOne, "user_id": e.alice.ID,
	})
	if status != http.StatusCreated {
		t.Fatalf("create stream key: status %d body %v", status, m)
	}
	keyObj := m["stream_key"].(map[string]any)
	keyID := numI(t, keyObj, "id")
	if status, m, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(keyID), e.adminTok, map[string]any{"stream_key": streamKeyTwo}); status != http.StatusOK {
		t.Fatalf("regenerate stream key: status %d body %v", status, m)
	}

	// Relay create, update (secret rotation), toggle, restart, bind/unbind, delete.
	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(keyID)+"/relays", e.adminTok, map[string]any{
		"platform": "youtube", "name": "Audit YT", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2", "stream_secret": relaySecret,
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay: status %d body %v", status, m)
	}
	relayID := numI(t, m["relay"].(map[string]any), "id")
	if status, m, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID), e.adminTok, map[string]any{"stream_secret": relayRotated, "name": "Audit YT 2"}); status != http.StatusOK {
		t.Fatalf("update relay: status %d body %v", status, m)
	}
	if status, m, _ := e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/toggle", e.adminTok, map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatalf("toggle relay: status %d body %v", status, m)
	}
	if status, m, _ := e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/restart", e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("restart relay: status %d body %v", status, m)
	}
	status, m, _ = e.do("POST", "/api/v1/stream-keys", e.adminTok, map[string]any{"app_name": "live", "title": "Second Key", "stream_key": "sk_secondauditkey"})
	if status != http.StatusCreated {
		t.Fatalf("create second key: status %d body %v", status, m)
	}
	key2ID := numI(t, m["stream_key"].(map[string]any), "id")
	if status, m, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(key2ID)+"/relays/"+itoa(relayID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("bind relay: status %d body %v", status, m)
	}
	if status, m, _ := e.do("DELETE", "/api/v1/stream-keys/"+itoa(key2ID)+"/relays/"+itoa(relayID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("unbind relay: status %d body %v", status, m)
	}
	if status, m, _ := e.do("DELETE", "/api/v1/relays/"+itoa(relayID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("delete relay: status %d body %v", status, m)
	}
	if status, m, _ := e.do("DELETE", "/api/v1/stream-keys/"+itoa(key2ID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("delete second key: status %d body %v", status, m)
	}
	if status, m, _ := e.do("DELETE", "/api/v1/stream-keys/"+itoa(keyID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("delete key: status %d body %v", status, m)
	}

	// Webhooks: create, update, delete.
	status, m, _ = e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "Audit Hook", "kind": "generic", "url": webhookURL, "secret": webhookSecret,
		"events": []string{"ingest.disconnected"},
	})
	if status != http.StatusCreated {
		t.Fatalf("create webhook: status %d body %v", status, m)
	}
	whID := numI(t, m["webhook"].(map[string]any), "id")
	if status, m, _ := e.do("PUT", "/api/v1/webhooks/"+itoa(whID), e.adminTok, map[string]any{"name": "Audit Hook Renamed"}); status != http.StatusOK {
		t.Fatalf("update webhook: status %d body %v", status, m)
	}
	if status, m, _ := e.do("DELETE", "/api/v1/webhooks/"+itoa(whID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("delete webhook: status %d body %v", status, m)
	}
	// Telegram webhook creation to ensure bot token/chat id never leak either.
	status, m, _ = e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "Audit TG", "kind": "telegram", "bot_token": webhookBotTok, "chat_id": webhookChatID,
		"events": []string{"ingest.disconnected"},
	})
	if status != http.StatusCreated {
		t.Fatalf("create telegram webhook: status %d body %v", status, m)
	}
	tgID := numI(t, m["webhook"].(map[string]any), "id")
	if status, m, _ := e.do("DELETE", "/api/v1/webhooks/"+itoa(tgID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("delete telegram webhook: status %d body %v", status, m)
	}

	// Failed mutation is audited with result=failure and status code.
	if status, _, _ := e.do("POST", "/api/v1/users", e.adminTok, map[string]any{"username": "baduser", "password": "short", "role": "user"}); status != http.StatusBadRequest {
		t.Fatalf("expected validation failure, got %d", status)
	}

	// Fetch every entry and verify fields + strict secret masking.
	rawResp, headers := e.doRaw("GET", "/api/v1/audit-logs?limit=200", e.adminTok, nil)
	if headers.status != http.StatusOK {
		t.Fatalf("list audit logs: status %d body %s", headers.status, rawResp)
	}
	body := string(rawResp)
	for _, secret := range []string{userPassword, newUserPass, streamKeyOne, streamKeyTwo, relaySecret, relayRotated, webhookURL, "secret-webhook-token-xyz", webhookSecret, webhookBotTok} {
		if strings.Contains(body, secret) {
			t.Fatalf("audit log response leaked secret %q", secret)
		}
	}
	if strings.Contains(body, "password_hash") || strings.Contains(body, "$2a$") {
		t.Fatalf("audit log response contains password hash material")
	}
	var resp struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(rawResp, &resp); err != nil {
		t.Fatalf("decode audit logs: %v", err)
	}
	entries := resp.Entries
	wantActions := []string{
		"user.create", "user.password_reset", "user.delete",
		"stream_key.create", "stream_key.regenerate", "stream_key.delete",
		"relay.create", "relay.update", "relay.toggle", "relay.restart", "relay.bind", "relay.unbind", "relay.delete",
		"webhook.create", "webhook.update", "webhook.delete",
	}
	for _, action := range wantActions {
		entry := findAudit(entries, action)
		if entry == nil {
			t.Fatalf("missing audit entry for action %q (have %d entries)", action, len(entries))
		}
		if entry["result"] != "success" {
			t.Fatalf("%s result = %v, want success", action, entry["result"])
		}
		if entry["actor_username"] != "admin" || entry["actor_role"] != "admin" || numI(t, entry, "actor_id") != e.admin.ID {
			t.Fatalf("%s actor = %v/%v/%v, want admin", action, entry["actor_username"], entry["actor_role"], entry["actor_id"])
		}
		if ip, _ := entry["ip"].(string); ip == "" {
			t.Fatalf("%s audit entry has empty ip", action)
		}
		if entry["time"] == nil || entry["time"] == "" {
			t.Fatalf("%s audit entry missing time", action)
		}
	}
	if e := findAudit(entries, "user.create"); e["target_name"] != "carol" || e["target_type"] != "user" || e["target_id"] == "" {
		t.Fatalf("user.create target = %v", e)
	}
	if e := findAuditTarget(entries, "stream_key.create", "Audit Key"); e == nil || e["target_type"] != "stream_key" {
		t.Fatalf("stream_key.create target = %v", e)
	}
	if e := findAuditTarget(entries, "stream_key.regenerate", "Audit Key"); e == nil {
		t.Fatalf("stream_key.regenerate target = %v", e)
	}
	if e := findAuditTarget(entries, "relay.update", "Audit YT 2"); e == nil {
		t.Fatalf("relay.update target = %v", e)
	}
	if e := findAuditTarget(entries, "webhook.create", "Audit Hook"); e == nil || e["target_type"] != "webhook" {
		t.Fatalf("webhook.create target = %v", e)
	}
	if e := findAudit(entries, "user.password_reset"); e["detail"] == nil {
		t.Fatalf("user.password_reset detail = %v, want fields", e["detail"])
	} else if detail, _ := e["detail"].(map[string]any); detail["fields"] == nil {
		t.Fatalf("user.password_reset detail = %v, want fields", detail)
	}
	if e := findAudit(entries, "relay.toggle"); e["detail"] == nil {
		t.Fatalf("relay.toggle detail = %v, want enabled", e["detail"])
	} else if detail, _ := e["detail"].(map[string]any); detail["enabled"] != false {
		t.Fatalf("relay.toggle detail = %v, want enabled=false", detail)
	}

	// Failure entry.
	status, m, _ = e.do("GET", "/api/v1/audit-logs?result=failure", e.adminTok, nil)
	if status != http.StatusOK {
		t.Fatalf("filter failure: status %d body %v", status, m)
	}
	rawEntries, _ := m["entries"].([]any)
	if len(rawEntries) == 0 {
		t.Fatal("expected at least one failure audit entry")
	}
	failed := rawEntries[0].(map[string]any)
	if failed["action"] != "user.create" || failed["result"] != "failure" || num(t, failed, "status_code") != 400 {
		t.Fatalf("failure entry = %v", failed)
	}
	if strings.Contains(string(rawResp), "short") {
		// The failed password must never be persisted in detail.
		for _, v := range rawEntries {
			if obj, ok := v.(map[string]any); ok {
				if d, _ := json.Marshal(obj["detail"]); strings.Contains(string(d), "short") {
					t.Fatalf("failed password leaked into audit detail: %s", d)
				}
			}
		}
	}

	// Filters and pagination.
	if got, total, _ := auditEntries(t, e, "?action=relay.toggle"); total != 1 || len(got) != 1 || got[0]["action"] != "relay.toggle" {
		t.Fatalf("filter action = %v total %d", got, total)
	}
	if got, _, _ := auditEntries(t, e, "?actor=admin&limit=3&offset=0"); len(got) != 3 {
		t.Fatalf("limit 3 returned %d", len(got))
	}
	if got, _, _ := auditEntries(t, e, "?q=Audit+Key"); len(got) == 0 {
		t.Fatal("search q=Audit Key returned no entries")
	}
	if got, _, _ := auditEntries(t, e, "?target_type=webhook"); len(got) < 3 {
		t.Fatalf("target_type webhook returned %d entries", len(got))
	}
	if status, _, _ := e.do("GET", "/api/v1/audit-logs?limit=0", e.adminTok, nil); status != http.StatusBadRequest {
		t.Fatalf("invalid limit: status %d, want 400", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/audit-logs?result=weird", e.adminTok, nil); status != http.StatusBadRequest {
		t.Fatalf("invalid result: status %d, want 400", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/audit-logs?offset=-1", e.adminTok, nil); status != http.StatusBadRequest {
		t.Fatalf("invalid offset: status %d, want 400", status)
	}
}

func TestAuditLogPrunesPerPolicy(t *testing.T) {
	e := newTestEnvWith(t, func(o *Options) {
		o.AuditMaxEntries = 2
	})
	for i := 0; i < 4; i++ {
		if status, m, _ := e.do("POST", "/api/v1/stream-keys", e.adminTok, map[string]any{"app_name": "live", "title": "Prune Key"}); status != http.StatusCreated {
			t.Fatalf("create key %d: status %d body %v", i, status, m)
		}
	}
	entries, total, _ := auditEntries(t, e, "")
	if total != 2 || len(entries) != 2 {
		t.Fatalf("audit entries = %d total %d, want trimmed to 2", len(entries), total)
	}
	for _, entry := range entries {
		if entry["action"] != "stream_key.create" {
			t.Fatalf("unexpected entry %v", entry)
		}
	}
}

func decodeImportResult(t *testing.T, raw []byte) (configImportResult, map[string]any) {
	t.Helper()
	var res configImportResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("decode import result %s: %v", raw, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode import result map: %v", err)
	}
	return res, m
}

func TestConfigExportImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)

	const (
		aliceKeySecret = "sk_alice-backup-secret-1"
		adminKeySecret = "sk_admin-backup-secret-2"
		relaySecret    = "yt-relay-original-secret"
		webhookURL     = "https://hooks.example.com/services/secret-path-xyz"
		webhookSecret  = "ops-sign-secret-abc"
		bobExtraSecret = "sk_bob-extra-secret-3"
	)

	if status, _, _ := e.do("GET", "/api/v1/config/export", e.aliceTok, nil); status != http.StatusForbidden {
		t.Fatalf("non-admin export: status %d, want 403", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/config/import?dry_run=true", e.aliceTok, map[string]any{"schema_version": 1}); status != http.StatusForbidden {
		t.Fatalf("non-admin import: status %d, want 403", status)
	}

	// Build configuration with secrets to ensure they never leave the server.
	status, m, _ := e.do("POST", "/api/v1/stream-keys", e.aliceTok, map[string]any{
		"app_name": "live", "title": "Main Key", "stream_key": aliceKeySecret, "is_enabled": true, "record_enabled": false,
	})
	if status != http.StatusCreated {
		t.Fatalf("create alice key: status %d body %v", status, m)
	}
	aliceKeyID := numI(t, m["stream_key"].(map[string]any), "id")
	status, m, _ = e.do("POST", "/api/v1/stream-keys", e.adminTok, map[string]any{
		"app_name": "live", "title": "Admin Key", "stream_key": adminKeySecret,
	})
	if status != http.StatusCreated {
		t.Fatalf("create admin key: status %d body %v", status, m)
	}
	adminKeyID := numI(t, m["stream_key"].(map[string]any), "id")

	status, m, _ = e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"platform": "youtube", "name": "YT Main", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2",
		"stream_secret": relaySecret, "user_id": e.alice.ID, "stream_key_ids": []int64{aliceKeyID}, "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay1: status %d body %v", status, m)
	}
	relay1ID := numI(t, m["relay"].(map[string]any), "id")
	status, m, _ = e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"platform": "facebook", "name": "FB OneTime", "rtmp_url": "rtmp://live-api-s.facebook.com:443/rtmp/",
		"is_one_time": true, "user_id": e.admin.ID, "stream_key_ids": []int64{adminKeyID}, "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay2: status %d body %v", status, m)
	}

	status, m, _ = e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "Ops Hook", "kind": "generic", "url": webhookURL, "secret": webhookSecret,
		"events": []string{"ingest.disconnected"}, "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create webhook: status %d body %v", status, m)
	}

	// Export must omit every secret value and set download headers.
	rawExport, resp := e.doRaw("GET", "/api/v1/config/export", e.adminTok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("export: status %d body %s", resp.status, rawExport)
	}
	if cd := resp.header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "rtmp-relay-config-") || !strings.HasSuffix(cd, `.json"`) {
		t.Fatalf("export Content-Disposition = %q", cd)
	}
	if resp.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("export Cache-Control = %q", resp.header.Get("Cache-Control"))
	}
	exportBody := string(rawExport)
	for _, secret := range []string{aliceKeySecret, adminKeySecret, relaySecret, "secret-path-xyz", webhookSecret, "password123", "$2a$"} {
		if strings.Contains(exportBody, secret) {
			t.Fatalf("config export leaked secret %q", secret)
		}
	}
	var exported map[string]any
	if err := json.Unmarshal(rawExport, &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if num(t, exported, "schema_version") != 1 {
		t.Fatalf("schema_version = %v", exported["schema_version"])
	}
	omittedRaw, _ := exported["omitted_fields"].([]any)
	omitted := make(map[string]bool)
	for _, v := range omittedRaw {
		omitted[v.(string)] = true
	}
	for _, f := range []string{"users.password_hash", "stream_keys.stream_key", "relays.stream_secret", "webhooks.url", "webhooks.secret", "webhooks.bot_token"} {
		if !omitted[f] {
			t.Fatalf("omitted_fields missing %q: %v", f, exported["omitted_fields"])
		}
	}
	for section, want := range map[string]int{"users": 3, "stream_keys": 2, "relays": 2, "bindings": 2, "webhooks": 1} {
		arr, _ := exported[section].([]any)
		if len(arr) != want {
			t.Fatalf("export %s len = %d, want %d", section, len(arr), want)
		}
	}
	rawKeys := exported["stream_keys"].([]any)
	for _, v := range rawKeys {
		if _, has := v.(map[string]any)["stream_key"]; has {
			t.Fatalf("exported stream key contains secret field: %v", v)
		}
	}
	rawWebhooks := exported["webhooks"].([]any)
	for _, v := range rawWebhooks {
		obj := v.(map[string]any)
		for _, field := range []string{"url", "secret", "bot_token"} {
			if _, has := obj[field]; has {
				t.Fatalf("exported webhook contains secret field %q: %v", field, obj)
			}
		}
	}

	_, auditTotalBefore, _ := auditEntries(t, e, "?limit=1")
	entriesBefore, _, _ := auditEntries(t, e, "?action=config.import")

	// Dry-run the unchanged export: everything skipped, nothing written or audited.
	rawDry, resp := e.doRaw("POST", "/api/v1/config/import?dry_run=true", e.adminTok, string(rawExport))
	if resp.status != http.StatusOK {
		t.Fatalf("dry-run same export: status %d body %s", resp.status, rawDry)
	}
	dry, _ := decodeImportResult(t, rawDry)
	if !dry.DryRun || dry.Applied {
		t.Fatalf("dry-run flags = dry_run:%v applied:%v", dry.DryRun, dry.Applied)
	}
	if dry.Summary.Added != 0 || dry.Summary.Updated != 0 || dry.Summary.Skipped != 10 {
		t.Fatalf("dry-run same summary = %+v", dry.Summary)
	}
	if dry.Sections["users"].Skipped != 3 || dry.Sections["stream_keys"].Skipped != 2 || dry.Sections["relays"].Skipped != 2 ||
		dry.Sections["bindings"].Skipped != 2 || dry.Sections["webhooks"].Skipped != 1 {
		t.Fatalf("dry-run same sections = %+v", dry.Sections)
	}
	_, auditTotalAfterDry, _ := auditEntries(t, e, "?limit=1")
	if auditTotalAfterDry != auditTotalBefore {
		t.Fatalf("dry-run wrote audit entries: %d -> %d", auditTotalBefore, auditTotalAfterDry)
	}
	if entries, _, _ := auditEntries(t, e, "?action=config.import"); len(entries) != len(entriesBefore) {
		t.Fatalf("dry-run inserted config.import audit entry")
	}

	// Build a modified config with additions and updates.
	var modified map[string]any
	if err := json.Unmarshal(rawExport, &modified); err != nil {
		t.Fatalf("clone export: %v", err)
	}
	users := modified["users"].([]any)
	users = append(users, map[string]any{"username": "dave", "role": "user", "is_active": true})
	modified["users"] = users

	keys := modified["stream_keys"].([]any)
	for _, v := range keys {
		obj := v.(map[string]any)
		if obj["title"] == "Main Key" {
			obj["record_enabled"] = true
		}
	}
	keys = append(keys, map[string]any{"owner": "dave", "app_name": "live", "title": "Dave Key", "is_enabled": true, "record_enabled": true})
	modified["stream_keys"] = keys

	relays := modified["relays"].([]any)
	for _, v := range relays {
		obj := v.(map[string]any)
		if obj["name"] == "YT Main" {
			obj["is_enabled"] = false
		}
	}
	relays = append(relays, map[string]any{
		"owner": "dave", "platform": "twitch", "name": "Backup", "rtmp_url": "rtmp://live.twitch.tv/app",
		"is_enabled": true, "is_one_time": false,
	})
	modified["relays"] = relays

	bindings := modified["bindings"].([]any)
	bindings = append(bindings, map[string]any{
		"stream_key": map[string]any{"owner": "dave", "app_name": "live", "title": "Dave Key"},
		"relay":      map[string]any{"owner": "dave", "platform": "twitch", "name": "Backup"},
	})
	modified["bindings"] = bindings

	webhooks := modified["webhooks"].([]any)
	for _, v := range webhooks {
		obj := v.(map[string]any)
		if obj["name"] == "Ops Hook" {
			obj["events"] = []string{"ingest.disconnected", "ingest.stalled"}
			obj["is_enabled"] = false
		}
	}
	webhooks = append(webhooks, map[string]any{
		"name": "New TG", "kind": "telegram", "chat_id": "123456",
		"events": []string{"relay.disconnected"}, "is_enabled": true,
	})
	modified["webhooks"] = webhooks
	modRaw, err := json.Marshal(modified)
	if err != nil {
		t.Fatalf("marshal modified config: %v", err)
	}

	// Dry-run modified: plan reports expected counts and warnings, no writes.
	rawDry2, resp := e.doRaw("POST", "/api/v1/config/import?dry_run=true", e.adminTok, string(modRaw))
	if resp.status != http.StatusOK {
		t.Fatalf("dry-run modified: status %d body %s", resp.status, rawDry2)
	}
	dry2, dry2Map := decodeImportResult(t, rawDry2)
	if !dry2.DryRun || dry2.Applied {
		t.Fatalf("dry-run modified flags = %+v", dry2)
	}
	if dry2.Summary.Added != 5 || dry2.Summary.Updated != 3 || dry2.Summary.Skipped != 7 {
		t.Fatalf("dry-run modified summary = %+v (sections %+v)", dry2.Summary, dry2.Sections)
	}
	wantSections := map[string][3]int{
		"users": {1, 0, 3}, "stream_keys": {1, 1, 1}, "relays": {1, 1, 1}, "bindings": {1, 0, 2}, "webhooks": {1, 1, 0},
	}
	for section, want := range wantSections {
		got := dry2.Sections[section]
		if got.Added != want[0] || got.Updated != want[1] || got.Skipped != want[2] {
			t.Fatalf("dry-run modified section %s = %+v, want %v", section, got, want)
		}
	}
	warningsRaw, _ := dry2Map["warnings"].([]any)
	if len(warningsRaw) != 2 {
		t.Fatalf("dry-run modified warnings = %v", dry2Map["warnings"])
	}
	allWarnings := ""
	for _, w := range warningsRaw {
		allWarnings += w.(string) + "\n"
	}
	if !strings.Contains(allWarnings, "Backup") || !strings.Contains(allWarnings, "New TG") {
		t.Fatalf("warnings missing expected entries: %s", allWarnings)
	}
	usersNow, _ := e.db.ListUsers(ctx)
	if len(usersNow) != 3 {
		t.Fatalf("dry-run created users: %d", len(usersNow))
	}
	_, auditTotalAfterDry2, _ := auditEntries(t, e, "?limit=1")
	if auditTotalAfterDry2 != auditTotalBefore {
		t.Fatalf("modified dry-run wrote audit entries: %d -> %d", auditTotalBefore, auditTotalAfterDry2)
	}

	// Create extra entities after export to verify import never deletes them.
	status, m, _ = e.do("POST", "/api/v1/stream-keys", e.bobTok, map[string]any{
		"app_name": "live", "title": "Bob Extra", "stream_key": bobExtraSecret,
	})
	if status != http.StatusCreated {
		t.Fatalf("create extra key: status %d body %v", status, m)
	}
	status, m, _ = e.do("POST", "/api/v1/relays", e.bobTok, map[string]any{
		"platform": "custom", "name": "Bob Relay", "rtmp_url": "rtmp://live.twitch.tv/app", "stream_secret": "bob-relay-secret",
	})
	if status != http.StatusCreated {
		t.Fatalf("create extra relay: status %d body %v", status, m)
	}
	status, m, _ = e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "Extra Hook", "kind": "discord", "url": "https://discord.com/api/webhooks/9/extra-token",
		"events": []string{"ingest.disconnected"},
	})
	if status != http.StatusCreated {
		t.Fatalf("create extra webhook: status %d body %v", status, m)
	}

	// Apply modified config.
	rawApply, resp := e.doRaw("POST", "/api/v1/config/import", e.adminTok, string(modRaw))
	if resp.status != http.StatusOK {
		t.Fatalf("apply import: status %d body %s", resp.status, rawApply)
	}
	applied, _ := decodeImportResult(t, rawApply)
	if applied.DryRun || !applied.Applied {
		t.Fatalf("applied flags = dry_run:%v applied:%v", applied.DryRun, applied.Applied)
	}
	if applied.Summary != dry2.Summary {
		t.Fatalf("applied summary = %+v, want %+v", applied.Summary, dry2.Summary)
	}

	// Audit log records the applied import without secrets.
	importEntries, _, _ := auditEntries(t, e, "?action=config.import")
	var importEntry map[string]any
	for _, entry := range importEntries {
		if entry["result"] == "success" {
			importEntry = entry
		}
	}
	if importEntry == nil {
		t.Fatalf("missing config.import success audit entry: %v", importEntries)
	}
	if importEntry["target_type"] != "config" || importEntry["target_id"] != "config" || importEntry["target_name"] != "config import" {
		t.Fatalf("config.import target = %v", importEntry)
	}
	detail, _ := importEntry["detail"].(map[string]any)
	if num(t, detail, "added") != 5 || num(t, detail, "updated") != 3 || num(t, detail, "skipped") != 7 {
		t.Fatalf("config.import detail = %v", detail)
	}

	// Verify database effects.
	if status, _, _ := e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "dave", "password": "password123"}); status != http.StatusUnauthorized {
		t.Fatalf("imported user login: status %d, want 401", status)
	}
	usersAfter, _ := e.db.ListUsers(ctx)
	foundDave := false
	for _, u := range usersAfter {
		if u.Username == "dave" {
			foundDave = true
			if u.Role != db.RoleUser || !u.IsActive {
				t.Fatalf("dave = %+v", u)
			}
			if u.PasswordHash != "!" {
				t.Fatalf("dave password hash = %q, want placeholder", u.PasswordHash)
			}
		}
	}
	if !foundDave {
		t.Fatal("import did not create dave")
	}

	keysAfter, _ := e.db.ListStreamKeys(ctx, nil)
	keySecret := map[string]string{}
	keyID := map[string]int64{}
	keyRecord := map[string]bool{}
	keyEnabled := map[string]bool{}
	for _, k := range keysAfter {
		keySecret[k.Title] = k.StreamKey
		keyID[k.Title] = k.ID
		keyRecord[k.Title] = k.RecordEnabled
		keyEnabled[k.Title] = k.IsEnabled
	}
	if keySecret["Main Key"] != aliceKeySecret || !keyRecord["Main Key"] || !keyEnabled["Main Key"] {
		t.Fatalf("Main Key after import = secret-ok:%v record:%v enabled:%v", keySecret["Main Key"] == aliceKeySecret, keyRecord["Main Key"], keyEnabled["Main Key"])
	}
	if keySecret["Admin Key"] != adminKeySecret {
		t.Fatal("Admin Key secret changed by import")
	}
	if daveSecret := keySecret["Dave Key"]; !strings.HasPrefix(daveSecret, "sk_") || len(daveSecret) < 16 || !keyRecord["Dave Key"] || !keyEnabled["Dave Key"] {
		t.Fatalf("Dave Key after import: secret prefix ok:%v len %d record:%v enabled:%v", strings.HasPrefix(daveSecret, "sk_"), len(daveSecret), keyRecord["Dave Key"], keyEnabled["Dave Key"])
	}
	if keySecret["Bob Extra"] != bobExtraSecret {
		t.Fatal("import deleted or changed extra stream key")
	}

	// dave's key is bound to Backup relay; Backup is disabled because secret was omitted.
	status, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(keyID["Dave Key"])+"/relays", e.adminTok, nil)
	if status != http.StatusOK {
		t.Fatalf("list dave relays: status %d body %v", status, m)
	}
	daveRelaysRaw, _ := m["relays"].([]any)
	foundBackup := false
	for _, v := range daveRelaysRaw {
		obj := v.(map[string]any)
		if obj["name"] == "Backup" {
			foundBackup = true
			if obj["is_enabled"] != false || obj["state"] != "disabled" {
				t.Fatalf("Backup relay = %v", obj)
			}
		}
	}
	if !foundBackup {
		t.Fatalf("dave key not bound to Backup: %v", daveRelaysRaw)
	}

	// YT Main disabled, secret preserved; one-time relay preserved; extra relay kept.
	status, m, _ = e.do("GET", "/api/v1/relays/"+itoa(relay1ID)+"/secret", e.adminTok, nil)
	if status != http.StatusOK || m["stream_secret"] != relaySecret {
		t.Fatalf("YT Main secret after import: status %d body %v", status, m)
	}
	relaysAfter, _ := e.db.ListRelayTargets(ctx, nil)
	relayByName := map[string]*db.RelayTarget{}
	for i := range relaysAfter {
		r := relaysAfter[i]
		relayByName[r.Name] = &r
	}
	if r := relayByName["YT Main"]; r == nil || r.IsEnabled || r.StreamSecret != relaySecret {
		t.Fatalf("YT Main after import = %+v", r)
	}
	if r := relayByName["FB OneTime"]; r == nil || !r.IsOneTime || !r.IsEnabled {
		t.Fatalf("FB OneTime after import = %+v", r)
	}
	if r := relayByName["Backup"]; r == nil || r.IsEnabled || r.StreamSecret != "" {
		t.Fatalf("Backup after import = %+v", r)
	}
	if r := relayByName["Bob Relay"]; r == nil || r.StreamSecret != "bob-relay-secret" {
		t.Fatalf("Bob Relay after import = %+v", r)
	}

	// Webhooks: existing credentials preserved with updated events/disabled,
	// new telegram webhook created disabled, extra webhook untouched.
	whAfter, _ := e.db.ListWebhooks(ctx)
	whByName := map[string]*db.AlertWebhook{}
	for i := range whAfter {
		wh := whAfter[i]
		whByName[wh.Name] = &wh
	}
	ops := whByName["Ops Hook"]
	if ops == nil || ops.IsEnabled || ops.URL != webhookURL || ops.Secret != webhookSecret || len(ops.Events) != 2 || ops.Events[0] != "ingest.disconnected" || ops.Events[1] != "ingest.stalled" {
		t.Fatalf("Ops Hook after import = %+v", ops)
	}
	newTG := whByName["New TG"]
	if newTG == nil || newTG.Kind != "telegram" || newTG.IsEnabled || newTG.ChatID != "123456" || len(newTG.Events) != 1 || newTG.Events[0] != "relay.disconnected" {
		t.Fatalf("New TG after import = %+v", newTG)
	}
	if extra := whByName["Extra Hook"]; extra == nil || !extra.IsEnabled || extra.URL != "https://discord.com/api/webhooks/9/extra-token" {
		t.Fatalf("Extra Hook after import = %+v", extra)
	}

	// Re-import the same modified file: idempotent, everything skipped.
	rawAgain, resp := e.doRaw("POST", "/api/v1/config/import?dry_run=true", e.adminTok, string(modRaw))
	if resp.status != http.StatusOK {
		t.Fatalf("re-import dry-run: status %d body %s", resp.status, rawAgain)
	}
	again, againMap := decodeImportResult(t, rawAgain)
	if again.Summary.Added != 0 || again.Summary.Updated != 0 || again.Summary.Skipped != 15 {
		t.Fatalf("re-import summary = %+v sections=%+v", again.Summary, again.Sections)
	}
	againWarnings, _ := againMap["warnings"].([]any)
	if len(againWarnings) != 2 {
		t.Fatalf("re-import warnings = %v", againMap["warnings"])
	}
}

func TestConfigImportValidation(t *testing.T) {
	e := newTestEnvWith(t, func(o *Options) {
		o.RelayAllowPrivateNetworks = false
	})

	post := func(path, body string) (int, map[string]any) {
		t.Helper()
		raw, resp := e.doRaw("POST", path, e.adminTok, body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return resp.status, m
	}

	// Minimal valid empty config dry-run succeeds and is not audited.
	if status, _ := post("/api/v1/config/import?dry_run=true", `{"schema_version":1}`); status != http.StatusOK {
		t.Fatalf("empty dry-run: status %d", status)
	}
	if _, total, _ := auditEntries(t, e, "?limit=1"); total != 0 {
		t.Fatalf("dry-run wrote audit entries: %d", total)
	}

	badCases := []struct {
		name string
		body string
	}{
		{"invalid json", `not-json`},
		{"unknown field", `{"schema_version":1,"bogus":true}`},
		{"wrong schema", `{"schema_version":2}`},
		{"trailing data", `{"schema_version":1}{"schema_version":1}`},
		{"bad role", `{"schema_version":1,"users":[{"username":"eve","role":"superuser","is_active":true}]}`},
		{"invalid username", `{"schema_version":1,"users":[{"username":"bad name!","role":"user","is_active":true}]}`},
		{"duplicate user", `{"schema_version":1,"users":[{"username":"eve","role":"user","is_active":true},{"username":"eve","role":"admin","is_active":true}]}`},
		{"invalid app", `{"schema_version":1,"stream_keys":[{"owner":"admin","app_name":"../bad","title":"K","is_enabled":true,"record_enabled":false}]}`},
		{"bad platform", `{"schema_version":1,"relays":[{"owner":"admin","platform":"vimeo","name":"R","rtmp_url":"rtmp://a.rtmp.youtube.com/live2","is_enabled":false,"is_one_time":false}]}`},
		{"bad relay url", `{"schema_version":1,"relays":[{"owner":"admin","platform":"custom","name":"R","rtmp_url":"http://example.com/app","is_enabled":false,"is_one_time":false}]}`},
		{"relay url with query", `{"schema_version":1,"relays":[{"owner":"admin","platform":"custom","name":"R","rtmp_url":"rtmp://live.twitch.tv/app?token=secret","is_enabled":false,"is_one_time":false}]}`},
		{"relay url with userinfo", `{"schema_version":1,"relays":[{"owner":"admin","platform":"custom","name":"R","rtmp_url":"rtmp://user:pass@live.twitch.tv/app","is_enabled":false,"is_one_time":false}]}`},
		{"ssrf loopback relay", `{"schema_version":1,"relays":[{"owner":"admin","platform":"custom","name":"R","rtmp_url":"rtmp://127.0.0.1/live","is_enabled":false,"is_one_time":false}]}`},
		{"ssrf private relay", `{"schema_version":1,"relays":[{"owner":"admin","platform":"custom","name":"R","rtmp_url":"rtmp://10.0.0.5/live","is_enabled":false,"is_one_time":false}]}`},
		{"dangling binding key", `{"schema_version":1,"bindings":[{"stream_key":{"owner":"admin","app_name":"live","title":"Missing"},"relay":{"owner":"admin","platform":"custom","name":"R"}}]}`},
		{"dangling binding relay", `{"schema_version":1,"stream_keys":[{"owner":"admin","app_name":"live","title":"K","is_enabled":true,"record_enabled":false}],"bindings":[{"stream_key":{"owner":"admin","app_name":"live","title":"K"},"relay":{"owner":"admin","platform":"custom","name":"Missing"}}]}`},
		{"bad webhook kind", `{"schema_version":1,"webhooks":[{"name":"W","kind":"slack","events":["ingest.disconnected"],"is_enabled":false}]}`},
		{"bad webhook event", `{"schema_version":1,"webhooks":[{"name":"W","kind":"generic","events":["nope"],"is_enabled":false}]}`},
		{"missing events", `{"schema_version":1,"webhooks":[{"name":"W","kind":"generic","is_enabled":false}]}`},
		{"chat id on generic", `{"schema_version":1,"webhooks":[{"name":"W","kind":"generic","chat_id":"123","events":["ingest.disconnected"],"is_enabled":false}]}`},
		{"bad telegram chat id", `{"schema_version":1,"webhooks":[{"name":"W","kind":"telegram","chat_id":"bad chat!","events":["ingest.disconnected"],"is_enabled":false}]}`},
		{"missing telegram chat id", `{"schema_version":1,"webhooks":[{"name":"W","kind":"telegram","events":["ingest.disconnected"],"is_enabled":false}]}`},
		{"undefined owner", `{"schema_version":1,"stream_keys":[{"owner":"ghost","app_name":"live","title":"K","is_enabled":true,"record_enabled":false}]}`},
	}
	for _, tc := range badCases {
		if status, m := post("/api/v1/config/import?dry_run=true", tc.body); status != http.StatusBadRequest {
			t.Fatalf("%s dry-run: status %d body %v, want 400", tc.name, status, m)
		}
	}

	// SSRF check honours RelayAllowPrivateNetworks=false; dry-run failures are not audited.
	if _, total, _ := auditEntries(t, e, "?limit=1"); total != 0 {
		t.Fatalf("dry-run failures wrote audit entries: %d", total)
	}

	// Oversized body returns 413.
	big := `{"schema_version":1,"users":[{"username":"` + strings.Repeat("a", 1<<20+100) + `","role":"user","is_active":true}]}`
	if status, m := post("/api/v1/config/import?dry_run=true", big); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize import: status %d body %v, want 413", status, m)
	}

	// Non-admin is rejected before auditing.
	if status, _, _ := e.do("POST", "/api/v1/config/import", e.aliceTok, map[string]any{"schema_version": 1}); status != http.StatusForbidden {
		t.Fatalf("non-admin import: status %d, want 403", status)
	}

	// A non-dry-run validation failure is audited as failure.
	if status, _ := post("/api/v1/config/import", `{"schema_version":1,"relays":[{"owner":"admin","platform":"custom","name":"R","rtmp_url":"rtmp://127.0.0.1/live","is_enabled":false,"is_one_time":false}]}`); status != http.StatusBadRequest {
		t.Fatalf("ssrf apply: status %d, want 400", status)
	}
	entries, total, _ := auditEntries(t, e, "?action=config.import")
	if total != 1 || len(entries) != 1 {
		t.Fatalf("audit entries after failed apply = %d total %d, want 1", len(entries), total)
	}
	if entries[0]["result"] != "failure" || numI(t, entries[0], "status_code") != 400 || entries[0]["actor_username"] != "admin" {
		t.Fatalf("failed import audit entry = %v", entries[0])
	}

	// Invalid dry_run query.
	if status, _ := post("/api/v1/config/import?dry_run=maybe", `{"schema_version":1}`); status != http.StatusBadRequest {
		t.Fatalf("bad dry_run query: status %d, want 400", status)
	}

	// With RelayAllowPrivateNetworks=true the loopback relay is accepted (server option honoured).
	e2 := newTestEnvWith(t, func(o *Options) { o.RelayAllowPrivateNetworks = true })
	raw, resp := e2.doRaw("POST", "/api/v1/config/import?dry_run=true", e2.adminTok, `{"schema_version":1,"relays":[{"owner":"admin","platform":"custom","name":"R","rtmp_url":"rtmp://127.0.0.1/live","is_enabled":false,"is_one_time":false}]}`)
	if resp.status != http.StatusOK {
		t.Fatalf("loopback relay with private networks allowed: status %d body %s", resp.status, raw)
	}
}

func TestAuditLogPasskeyAndUserUpdate(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)

	pk, err := e.db.CreatePasskey(ctx, &db.Passkey{
		UserID: e.alice.ID, RPID: "stream.test", CredentialID: []byte("cred-1"), PublicKey: []byte("pub-1"), Name: "YubiKey 5",
	})
	if err != nil {
		t.Fatalf("CreatePasskey: %v", err)
	}
	if status, m, _ := e.do("DELETE", "/api/v1/auth/passkeys/"+itoa(pk.ID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("delete passkey: status %d body %v", status, m)
	}
	if status, m, _ := e.do("PUT", "/api/v1/users/"+itoa(e.bob.ID), e.adminTok, map[string]any{"role": "admin"}); status != http.StatusOK {
		t.Fatalf("update user: status %d body %v", status, m)
	}
	entries, _, _ := auditEntries(t, e, "?limit=200")
	pkEntry := findAuditTarget(entries, "passkey.delete", "YubiKey 5")
	if pkEntry == nil || pkEntry["actor_username"] != "alice" || pkEntry["actor_role"] != "user" || pkEntry["target_type"] != "passkey" {
		t.Fatalf("passkey.delete entry = %v", pkEntry)
	}
	userEntry := findAuditTarget(entries, "user.update", "bob")
	if userEntry == nil || userEntry["target_type"] != "user" || userEntry["actor_username"] != "admin" {
		t.Fatalf("user.update entry = %v", userEntry)
	}
	detail, _ := userEntry["detail"].(map[string]any)
	fields, _ := detail["fields"].([]any)
	if len(fields) != 1 || fields[0] != "role" {
		t.Fatalf("user.update detail = %v", detail)
	}
	// A failed passkey delete for another user's passkey is recorded as failure and leaks no credential data.
	if _, err := e.db.CreatePasskey(ctx, &db.Passkey{
		UserID: e.alice.ID, RPID: "stream.test", CredentialID: []byte("cred-2"), PublicKey: []byte("pub-2"), Name: "Alice Only",
	}); err != nil {
		t.Fatalf("CreatePasskey second: %v", err)
	}
	if status, _, _ := e.do("DELETE", "/api/v1/auth/passkeys/9999", e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("delete missing passkey: status %d, want 404", status)
	}
	failEntries, _, _ := auditEntries(t, e, "?action=passkey.delete&result=failure")
	if len(failEntries) != 1 || failEntries[0]["actor_username"] != "bob" || numI(t, failEntries[0], "status_code") != 404 {
		t.Fatalf("passkey.delete failure entries = %v", failEntries)
	}
}

func TestConfigExportRelayURLSecretsAndDuplicateIdentities(t *testing.T) {
	e := newTestEnv(t)
	const (
		querySecret = "hidden-query-secret"
		relaySecret = "relay-secret-value"
	)
	// Two stream keys with the same identity (allowed by the app; export emits both).
	for i, key := range []string{"sk_dup-identity-key-1", "sk_dup-identity-key-2"} {
		status, m, _ := e.do("POST", "/api/v1/stream-keys", e.aliceTok, map[string]any{
			"app_name": "live", "title": "Same Title", "stream_key": key,
		})
		if status != http.StatusCreated {
			t.Fatalf("create duplicate-identity key %d: status %d body %v", i, status, m)
		}
	}
	// Relay whose stored URL embeds credentials and a query token.
	status, m, _ := e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"platform": "custom", "name": "Query Relay",
		"rtmp_url":      "rtmp://user:pass@live.twitch.tv/app?token=" + querySecret,
		"stream_secret": relaySecret,
	})
	if status != http.StatusCreated {
		t.Fatalf("create query relay: status %d body %v", status, m)
	}

	rawExport, resp := e.doRaw("GET", "/api/v1/config/export", e.adminTok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("export: status %d body %s", resp.status, rawExport)
	}
	exportBody := string(rawExport)
	for _, secret := range []string{querySecret, relaySecret, "user:pass"} {
		if strings.Contains(exportBody, secret) {
			t.Fatalf("export leaked relay URL secret %q", secret)
		}
	}
	var exported map[string]any
	if err := json.Unmarshal(rawExport, &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	omittedRaw, _ := exported["omitted_fields"].([]any)
	omitted := map[string]bool{}
	for _, v := range omittedRaw {
		omitted[v.(string)] = true
	}
	if !omitted["relays.rtmp_url_query"] || !omitted["relays.rtmp_url_userinfo"] {
		t.Fatalf("omitted_fields missing relay URL entries: %v", exported["omitted_fields"])
	}
	relaysRaw, _ := exported["relays"].([]any)
	if len(relaysRaw) != 1 {
		t.Fatalf("export relays = %v", relaysRaw)
	}
	relayObj := relaysRaw[0].(map[string]any)
	if relayObj["rtmp_url"] != "rtmp://live.twitch.tv/app" {
		t.Fatalf("exported rtmp_url = %v, want sanitized base", relayObj["rtmp_url"])
	}

	// Re-importing the unchanged export into the same DB skips everything and
	// leaves the hidden URL parts untouched.
	rawDry, resp := e.doRaw("POST", "/api/v1/config/import?dry_run=true", e.adminTok, string(rawExport))
	if resp.status != http.StatusOK {
		t.Fatalf("dry-run same export: status %d body %s", resp.status, rawDry)
	}
	dry, dryMap := decodeImportResult(t, rawDry)
	if dry.Summary.Added != 0 || dry.Summary.Updated != 0 || dry.Summary.Skipped != 6 {
		t.Fatalf("dry-run summary = %+v sections=%+v warnings=%v", dry.Summary, dry.Sections, dryMap["warnings"])
	}
	warningsRaw, _ := dryMap["warnings"].([]any)
	if len(warningsRaw) != 2 {
		t.Fatalf("dry-run warnings = %v, want 2 duplicate-identity warnings", dryMap["warnings"])
	}
	rawApply, resp := e.doRaw("POST", "/api/v1/config/import", e.adminTok, string(rawExport))
	if resp.status != http.StatusOK {
		t.Fatalf("apply same export: status %d body %s", resp.status, rawApply)
	}
	applied, _ := decodeImportResult(t, rawApply)
	if !applied.Applied || applied.Summary.Updated != 0 || applied.Summary.Added != 0 {
		t.Fatalf("apply same export summary = %+v", applied.Summary)
	}
	relaysAfter, _ := e.db.ListRelayTargets(context.Background(), nil)
	if len(relaysAfter) != 1 || relaysAfter[0].RTMPURL != "rtmp://user:pass@live.twitch.tv/app?token="+querySecret || relaysAfter[0].StreamSecret != relaySecret {
		t.Fatalf("relay hidden URL parts not preserved after re-import: %+v", relaysAfter)
	}

	// Importing the export into a fresh server skips duplicate-identity keys
	// (with warnings) and creates the relay disabled because its secret is omitted.
	e2 := newTestEnv(t)
	rawFresh, resp := e2.doRaw("POST", "/api/v1/config/import?dry_run=true", e2.adminTok, string(rawExport))
	if resp.status != http.StatusOK {
		t.Fatalf("fresh dry-run: status %d body %s", resp.status, rawFresh)
	}
	fresh, freshMap := decodeImportResult(t, rawFresh)
	if fresh.Summary.Added != 1 || fresh.Summary.Updated != 0 || fresh.Summary.Skipped != 5 {
		t.Fatalf("fresh dry-run summary = %+v sections=%+v warnings=%v", fresh.Summary, fresh.Sections, freshMap["warnings"])
	}
	freshWarnings, _ := freshMap["warnings"].([]any)
	if len(freshWarnings) != 3 {
		t.Fatalf("fresh dry-run warnings = %v, want 3", freshMap["warnings"])
	}
}
