package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

func webhookFrom(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	w, ok := m["webhook"].(map[string]any)
	if !ok {
		t.Fatalf("response has no webhook object: %v", m)
	}
	return w
}

func eventsOf(t *testing.T, wh map[string]any) []string {
	t.Helper()
	raw, ok := wh["events"].([]any)
	if !ok {
		t.Fatalf("events is not an array: %v", wh["events"])
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		out = append(out, v.(string))
	}
	return out
}

func TestWebhookCRUDAndMasking(t *testing.T) {
	e := newTestEnv(t)

	// Non-admins are rejected.
	if status, _, _ := e.do("GET", "/api/v1/webhooks", e.aliceTok, nil); status != http.StatusForbidden {
		t.Fatalf("GET webhooks as user: status %d, want 403", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/webhooks", e.aliceTok, map[string]any{"name": "x", "kind": "generic", "url": "https://hooks.example.com/x"}); status != http.StatusForbidden {
		t.Fatalf("POST webhooks as user: status %d, want 403", status)
	}

	// Create a generic webhook with a signing secret.
	genericURL := "https://hooks.example.com/notify/secret-token-123"
	rawBody, rawHeaders := e.doRaw("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "Ops Generic", "kind": "generic", "url": genericURL, "secret": "sign-secret-xyz",
		"events": []string{"relay.retry_exhausted", "ingest.disconnected"},
	})
	status := rawHeaders.status
	if status != http.StatusCreated {
		t.Fatalf("create generic webhook: status %d body %s", status, rawHeaders.body)
	}
	if strings.Contains(string(rawBody), "secret-token-123") || strings.Contains(string(rawBody), "sign-secret-xyz") {
		t.Fatalf("create response leaks webhook credentials: %s", rawBody)
	}
	var m map[string]any
	_ = json.Unmarshal(rawBody, &m)
	gen := webhookFrom(t, m)
	genID := numI(t, gen, "id")
	if got := str(t, gen, "url"); got != "https://hooks.example.com/••••••••" {
		t.Fatalf("masked url = %q", got)
	}
	if has, _ := gen["has_secret"].(bool); !has {
		t.Fatalf("has_secret = %v, want true", gen["has_secret"])
	}
	if sec := str(t, gen, "secret"); sec == "" || strings.Contains(sec, "sign-secret") {
		t.Fatalf("secret not masked: %q", sec)
	}
	if got := eventsOf(t, gen); len(got) != 2 || got[0] != "ingest.disconnected" || got[1] != "relay.retry_exhausted" {
		t.Fatalf("events = %v, want canonical order", got)
	}
	if enabled, _ := gen["is_enabled"].(bool); !enabled {
		t.Fatalf("is_enabled default = false, want true")
	}

	// Discord: events default to all.
	status, m, _ = e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "Discord", "kind": "discord", "url": "https://discord.com/api/webhooks/1/token-abc",
	})
	if status != http.StatusCreated {
		t.Fatalf("create discord webhook: status %d body %v", status, m)
	}
	disc := webhookFrom(t, m)
	discID := numI(t, disc, "id")
	if got := eventsOf(t, disc); len(got) != len(alert.AllEvents) {
		t.Fatalf("default events = %v, want all %d events", got, len(alert.AllEvents))
	}

	// Telegram: bot token is masked, chat id is returned as-is, url is empty.
	status, m, _ = e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "Telegram", "kind": "telegram", "bot_token": "123456:ABCdefGHIjklmnop", "chat_id": "-100123456",
		"events": []string{"tls.reload_failed"}, "is_enabled": false,
	})
	if status != http.StatusCreated {
		t.Fatalf("create telegram webhook: status %d body %v", status, m)
	}
	tg := webhookFrom(t, m)
	tgID := numI(t, tg, "id")
	if tok := str(t, tg, "bot_token"); strings.Contains(tok, "ABCdefGHI") || !strings.HasSuffix(tok, "mnop") {
		t.Fatalf("bot_token not masked: %q", tok)
	}
	if str(t, tg, "chat_id") != "-100123456" || str(t, tg, "url") != "" {
		t.Fatalf("telegram view = %v", tg)
	}
	if enabled, _ := tg["is_enabled"].(bool); enabled {
		t.Fatal("is_enabled = true, want false")
	}

	// Validation.
	badCreates := []map[string]any{
		{"name": "", "kind": "generic", "url": "https://hooks.example.com/x"},
		{"name": "x", "kind": "nope", "url": "https://hooks.example.com/x"},
		{"name": "x", "kind": "generic"},
		{"name": "x", "kind": "generic", "url": "ftp://hooks.example.com/x"},
		{"name": "x", "kind": "generic", "url": "https://hooks.example.com/x", "events": []string{"bogus.event"}},
		{"name": "x", "kind": "discord", "url": "https://discord.com/api/webhooks/1/t", "secret": "nope"},
		{"name": "x", "kind": "generic", "url": "https://hooks.example.com/x", "bot_token": "123456:ABCdefGHIjkl"},
		{"name": "x", "kind": "telegram", "bot_token": "short", "chat_id": "123"},
		{"name": "x", "kind": "telegram", "bot_token": "123456:ABCdefGHIjkl", "chat_id": "has space"},
		{"name": "x", "kind": "telegram", "bot_token": "123456:ABCdefGHIjkl", "chat_id": "123", "url": "https://example.com/"},
	}
	for i, body := range badCreates {
		if status, m, _ := e.do("POST", "/api/v1/webhooks", e.adminTok, body); status != http.StatusBadRequest {
			t.Errorf("bad create #%d: status %d body %v, want 400", i, status, m)
		}
	}

	// Update generic: blank url/secret keep stored values; name and events change.
	status, m, _ = e.do("PUT", fmt.Sprintf("/api/v1/webhooks/%d", genID), e.adminTok, map[string]any{
		"name": "Ops Renamed", "url": "", "secret": "", "events": []string{},
	})
	if status != http.StatusOK {
		t.Fatalf("update generic: status %d body %v", status, m)
	}
	upd := webhookFrom(t, m)
	if str(t, upd, "name") != "Ops Renamed" || str(t, upd, "url") != "https://hooks.example.com/••••••••" {
		t.Fatalf("update kept url/name wrong: %v", upd)
	}
	if has, _ := upd["has_secret"].(bool); !has {
		t.Fatal("blank secret on update cleared the stored secret")
	}
	if got := eventsOf(t, upd); len(got) != 0 {
		t.Fatalf("events after clearing = %v, want []", got)
	}

	// New url is applied and masked.
	status, m, _ = e.do("PUT", fmt.Sprintf("/api/v1/webhooks/%d", genID), e.adminTok, map[string]any{
		"url": "https://hooks2.example.com/new-path-token",
	})
	if status != http.StatusOK {
		t.Fatalf("update url: status %d body %v", status, m)
	}
	upd = webhookFrom(t, m)
	if str(t, upd, "url") != "https://hooks2.example.com/••••••••" {
		t.Fatalf("updated url = %q", str(t, upd, "url"))
	}

	// clear_secret removes the signing secret.
	status, m, _ = e.do("PUT", fmt.Sprintf("/api/v1/webhooks/%d", genID), e.adminTok, map[string]any{"clear_secret": true})
	if status != http.StatusOK {
		t.Fatalf("clear secret: status %d body %v", status, m)
	}
	upd = webhookFrom(t, m)
	if has, _ := upd["has_secret"].(bool); has || str(t, upd, "secret") != "" {
		t.Fatalf("secret after clear_secret = %v", upd)
	}

	// Update telegram: blank bot_token keeps it, chat_id can change.
	status, m, _ = e.do("PUT", fmt.Sprintf("/api/v1/webhooks/%d", tgID), e.adminTok, map[string]any{
		"name": "TG2", "chat_id": "-100999",
	})
	if status != http.StatusOK {
		t.Fatalf("update telegram: status %d body %v", status, m)
	}
	updTG := webhookFrom(t, m)
	if strings.Contains(str(t, updTG, "bot_token"), "ABCdefGHI") || !strings.HasSuffix(str(t, updTG, "bot_token"), "mnop") || str(t, updTG, "chat_id") != "-100999" {
		t.Fatalf("telegram update = %v", updTG)
	}
	status, m, _ = e.do("PUT", fmt.Sprintf("/api/v1/webhooks/%d", tgID), e.adminTok, map[string]any{"bot_token": "999:ZZZZtokenZZZZ"})
	if status != http.StatusOK {
		t.Fatalf("update telegram token: status %d body %v", status, m)
	}
	if tok := str(t, webhookFrom(t, m), "bot_token"); !strings.HasSuffix(tok, "ZZZZ") || strings.Contains(tok, "ZZZZtoken") {
		t.Fatalf("updated bot_token mask = %q", tok)
	}

	// Invalid updates.
	badUpdates := []struct {
		id   int64
		body map[string]any
	}{
		{genID, map[string]any{"kind": "discord"}},
		{genID, map[string]any{"events": []string{"nope"}}},
		{genID, map[string]any{"url": "ftp://hooks.example.com/x"}},
		{discID, map[string]any{"secret": "only-for-generic"}},
		{tgID, map[string]any{"segment": "x"}}, // unknown field
		{tgID, map[string]any{"clear_secret": true}},
	}
	for i, tc := range badUpdates {
		if status, m, _ := e.do("PUT", fmt.Sprintf("/api/v1/webhooks/%d", tc.id), e.adminTok, tc.body); status != http.StatusBadRequest {
			t.Errorf("bad update #%d: status %d body %v, want 400", i, status, m)
		}
	}
	if status, _, _ := e.do("PUT", "/api/v1/webhooks/999999", e.adminTok, map[string]any{"name": "x"}); status != http.StatusNotFound {
		t.Fatalf("update unknown webhook: status %d, want 404", status)
	}

	// List: ascending id order, masked.
	listBody, listResp := e.doRaw("GET", "/api/v1/webhooks", e.adminTok, nil)
	if listResp.status != http.StatusOK {
		t.Fatalf("list webhooks: status %d body %s", listResp.status, listBody)
	}
	if strings.Contains(string(listBody), "secret-token-123") || strings.Contains(string(listBody), "new-path-token") ||
		strings.Contains(string(listBody), "ABCdefGHI") || strings.Contains(string(listBody), "sign-secret") {
		t.Fatalf("list response leaks webhook credentials: %s", listBody)
	}
	_ = json.Unmarshal(listBody, &m)
	list, _ := m["webhooks"].([]any)
	if len(list) != 3 {
		t.Fatalf("list length = %d, want 3", len(list))
	}
	if numI(t, list[0].(map[string]any), "id") != genID || numI(t, list[1].(map[string]any), "id") != discID || numI(t, list[2].(map[string]any), "id") != tgID {
		t.Fatalf("list order is not ascending id: %v", list)
	}

	// Delete.
	if status, m, _ := e.do("DELETE", fmt.Sprintf("/api/v1/webhooks/%d", discID), e.adminTok, nil); status != http.StatusOK || m["ok"] != true {
		t.Fatalf("delete webhook: status %d body %v", status, m)
	}
	if status, _, _ := e.do("DELETE", fmt.Sprintf("/api/v1/webhooks/%d", discID), e.adminTok, nil); status != http.StatusNotFound {
		t.Fatalf("delete missing webhook: status %d, want 404", status)
	}
}

func TestWebhookSSRFValidationRespectsSetting(t *testing.T) {
	e := newTestEnvWith(t, func(o *Options) { o.AlertAllowPrivateNetworks = false })
	for _, u := range []string{"http://127.0.0.1:9000/hook", "http://localhost:9000/hook", "http://192.168.1.5/hook"} {
		status, m, _ := e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{"name": "private", "kind": "generic", "url": u})
		if status != http.StatusBadRequest {
			t.Errorf("create webhook for private url %q: status %d body %v, want 400", u, status, m)
		}
	}
	if status, m, _ := e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{"name": "public", "kind": "generic", "url": "https://hooks.example.com/public"}); status != http.StatusCreated {
		t.Fatalf("create webhook for public url: status %d body %v", status, m)
	}
}

func TestWebhookLimit(t *testing.T) {
	e := newTestEnv(t)
	for i := 0; i < maxWebhooks; i++ {
		status, m, _ := e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
			"name": fmt.Sprintf("hook %d", i), "kind": "generic", "url": fmt.Sprintf("https://hooks.example.com/hook-%d", i),
		})
		if status != http.StatusCreated {
			t.Fatalf("create hook %d: status %d body %v", i, status, m)
		}
	}
	status, m, _ := e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "one too many", "kind": "generic", "url": "https://hooks.example.com/overflow",
	})
	if status != http.StatusBadRequest || !strings.Contains(str(t, m, "error"), "maximum") {
		t.Fatalf("create over limit: status %d body %v, want 400 maximum", status, m)
	}
}

func TestWebhookTestEndpoint(t *testing.T) {
	e := newTestEnv(t)

	// A reachable receiver (the test env allows private webhook targets).
	type delivered struct {
		event string
		body  map[string]any
	}
	hits := make(chan delivered, 4)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		hits <- delivered{event: r.Header.Get("X-RTMP-Relay-Event"), body: m}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	status, m, _ := e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "Receiver", "kind": "generic", "url": receiver.URL + "/hook/secret-path-token",
		"events": []string{"ingest.disconnected"}, "is_enabled": false, // test must ignore enabled=false
	})
	if status != http.StatusCreated {
		t.Fatalf("create webhook: status %d body %v", status, m)
	}
	id := numI(t, webhookFrom(t, m), "id")

	if status, _, _ := e.do("POST", fmt.Sprintf("/api/v1/webhooks/%d/test", id), e.aliceTok, nil); status != http.StatusForbidden {
		t.Fatalf("test as non-admin: status %d, want 403", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/webhooks/999999/test", e.adminTok, nil); status != http.StatusNotFound {
		t.Fatalf("test unknown webhook: status %d, want 404", status)
	}
	status, m, _ = e.do("POST", fmt.Sprintf("/api/v1/webhooks/%d/test", id), e.adminTok, nil)
	if status != http.StatusOK || m["ok"] != true {
		t.Fatalf("test webhook: status %d body %v, want 200 ok", status, m)
	}
	select {
	case got := <-hits:
		if got.event != alert.EventTest || got.body["event"] != alert.EventTest {
			t.Fatalf("test delivery = %+v", got)
		}
		raw, _ := json.Marshal(got.body)
		if strings.Contains(string(raw), "secret-path-token") || strings.Contains(string(raw), receiver.URL) {
			t.Fatalf("test payload leaks webhook URL: %s", raw)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("test notification was not received")
	}

	// Failure path: a closed port yields 502 with a sanitized error.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	deadAddr := ln.Addr().String()
	ln.Close()
	status, m, _ = e.do("POST", "/api/v1/webhooks", e.adminTok, map[string]any{
		"name": "Dead", "kind": "generic", "url": "http://" + deadAddr + "/hook/dead-secret-token",
	})
	if status != http.StatusCreated {
		t.Fatalf("create dead webhook: status %d body %v", status, m)
	}
	deadID := numI(t, webhookFrom(t, m), "id")
	status, m, _ = e.do("POST", fmt.Sprintf("/api/v1/webhooks/%d/test", deadID), e.adminTok, nil)
	if status != http.StatusBadGateway {
		t.Fatalf("test dead webhook: status %d body %v, want 502", status, m)
	}
	errMsg := str(t, m, "error")
	if !strings.Contains(errMsg, "test notification failed") {
		t.Fatalf("error = %q", errMsg)
	}
	if strings.Contains(errMsg, "dead-secret-token") || strings.Contains(errMsg, "/hook/") {
		t.Fatalf("error leaks the webhook URL path: %q", errMsg)
	}
}

func TestRelayViewIncludesErrorClassificationFields(t *testing.T) {
	rt := &Router{}
	target := db.RelayTarget{ID: 4, IsEnabled: true}
	v := rt.makeRelayView(target, relayViewOpts{
		keyID:    1,
		bindings: []db.RelayBinding{{StreamKeyID: 1, RelayTargetID: 4, IsEnabled: true}},
		runtime: &rtmp.RelayRuntime{
			State:          rtmp.RelayStateError,
			LastError:      "rtmp: publish rejected: NetStream.Publish.BadName (Invalid stream key)",
			ErrorClass:     rtmp.RelayErrorClassPermanent,
			RetryExhausted: true,
			ReconnectCount: 3,
		},
		live: true,
	})
	if v.State != rtmp.RelayStateError || v.LastErrorClass != rtmp.RelayErrorClassPermanent || !v.RetryExhausted || v.ReconnectCount != 3 {
		t.Fatalf("relay view = %+v", v)
	}

	// The API list exposes the new fields (defaults on a live-less target).
	e := newTestEnv(t)
	status, m, _ := e.do("POST", "/api/v1/stream-keys", e.adminTok, map[string]any{"app_name": "live", "stream_key": "wh_relay_key", "title": "WH Key"})
	if status != http.StatusCreated {
		t.Fatalf("create stream key: status %d body %v", status, m)
	}
	keyID := numI(t, m["stream_key"].(map[string]any), "id")
	status, m, _ = e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"platform": "youtube", "name": "YT", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2",
		"stream_secret": "yt-secret", "stream_key_ids": []int64{keyID},
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay: status %d body %v", status, m)
	}
	status, m, _ = e.do("GET", "/api/v1/relays", e.adminTok, nil)
	if status != http.StatusOK {
		t.Fatalf("list relays: status %d body %v", status, m)
	}
	relays, _ := m["relays"].([]any)
	relay := relays[0].(map[string]any)
	if cls, ok := relay["last_error_class"]; !ok || cls != "" {
		t.Fatalf("last_error_class = %v (present=%v), want empty string", cls, ok)
	}
	if ex, ok := relay["retry_exhausted"]; !ok || ex != false {
		t.Fatalf("retry_exhausted = %v (present=%v), want false", ex, ok)
	}
}
