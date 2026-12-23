package alert

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rtmp-relay/internal/db"
)

func newTestDB(t *testing.T) *db.DB {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "alert.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

func mustCreateWebhook(t *testing.T, database *db.DB, w *db.AlertWebhook) *db.AlertWebhook {
	t.Helper()
	created, err := database.CreateWebhook(context.Background(), w)
	if err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}
	return created
}

func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestGenericWebhookPayloadAndSignature(t *testing.T) {
	type received struct {
		header http.Header
		body   []byte
	}
	got := make(chan received, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- received{header: r.Header.Clone(), body: body}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	database := newTestDB(t)
	wh := mustCreateWebhook(t, database, &db.AlertWebhook{
		Name: "Generic", Kind: KindGeneric,
		URL:    srv.URL + "/hooks/very-secret-path-token",
		Secret: "signing-secret-value",
		// subscribe to ingest.disconnected only
		Events:    []string{EventIngestDisconnected},
		IsEnabled: true,
	})
	_ = wh

	mgr := NewManager(database, Options{
		Cooldown:             -1,
		AllowPrivateNetworks: true,
		Timeout:              2 * time.Second,
		Logf:                 t.Logf,
	})
	defer mgr.Close()

	occurred := time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC)
	mgr.Notify(Event{
		Type:       EventIngestDisconnected,
		Severity:   SeverityWarning,
		Title:      "Publisher disconnected: Main",
		Message:    "Publisher went away",
		Data:       map[string]any{"stream_key_id": int64(3), "stream_key_title": "Main"},
		DedupeKey:  "3",
		OccurredAt: occurred,
	})

	var r received
	select {
	case r = <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("webhook was not delivered")
	}
	var payload map[string]any
	if err := json.Unmarshal(r.body, &payload); err != nil {
		t.Fatalf("payload is not JSON: %v (%s)", err, r.body)
	}
	if payload["event"] != EventIngestDisconnected || payload["severity"] != SeverityWarning ||
		payload["title"] != "Publisher disconnected: Main" || payload["message"] != "Publisher went away" ||
		payload["timestamp"] != "2026-12-23T01:02:03Z" {
		t.Fatalf("payload = %v", payload)
	}
	data, _ := payload["data"].(map[string]any)
	if data["stream_key_id"] != float64(3) || data["stream_key_title"] != "Main" {
		t.Fatalf("payload data = %v", data)
	}
	if r.header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("content-type = %q", r.header.Get("Content-Type"))
	}
	if r.header.Get("User-Agent") != "rtmp-relay" || r.header.Get(eventHeader) != EventIngestDisconnected {
		t.Fatalf("headers = %v", r.header)
	}
	mac := hmac.New(sha256.New, []byte("signing-secret-value"))
	_, _ = mac.Write(r.body)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if r.header.Get(signatureHeader) != wantSig {
		t.Fatalf("signature = %q, want %q", r.header.Get(signatureHeader), wantSig)
	}
	bodyText := string(r.body)
	if strings.Contains(bodyText, "very-secret-path-token") || strings.Contains(bodyText, "signing-secret-value") || strings.Contains(bodyText, srv.URL) {
		t.Fatalf("payload leaks webhook URL or secret: %s", bodyText)
	}
	waitFor(t, time.Second, "delivered counter", func() bool { return mgr.Stats().Delivered == 1 })
}

func TestDiscordFormat(t *testing.T) {
	type payload struct {
		Username        string `json:"username"`
		Content         string `json:"content"`
		AllowedMentions struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
	}
	got := make(chan payload, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p payload
		_ = json.NewDecoder(r.Body).Decode(&p)
		got <- p
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	database := newTestDB(t)
	mustCreateWebhook(t, database, &db.AlertWebhook{
		Name: "Discord", Kind: KindDiscord, URL: srv.URL + "/api/webhooks/1/token",
		Events: []string{EventRelayRetryExhausted}, IsEnabled: true,
	})
	mgr := NewManager(database, Options{Cooldown: -1, AllowPrivateNetworks: true, Timeout: 2 * time.Second, Logf: t.Logf})
	defer mgr.Close()
	mgr.Notify(Event{
		Type: EventRelayRetryExhausted, Severity: SeverityError,
		Title: "Relay stopped retrying: YouTube", Message: "rtmp: publish rejected: NetStream.Publish.BadName",
		DedupeKey: "1:2",
	})
	select {
	case p := <-got:
		if p.Username != "RTMP Relay" {
			t.Fatalf("username = %q", p.Username)
		}
		if p.Content != "**Relay stopped retrying: YouTube**\nrtmp: publish rejected: NetStream.Publish.BadName" {
			t.Fatalf("content = %q", p.Content)
		}
		if len(p.AllowedMentions.Parse) != 0 {
			t.Fatalf("allowed_mentions.parse = %v, want empty", p.AllowedMentions.Parse)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("discord webhook was not delivered")
	}
}

func TestTelegramFormatAndError(t *testing.T) {
	type tgReq struct {
		ChatID                string `json:"chat_id"`
		Text                  string `json:"text"`
		DisableWebPagePreview bool   `json:"disable_web_page_preview"`
	}
	type call struct {
		path string
		body tgReq
	}
	calls := make(chan call, 2)
	respondOK := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b tgReq
		_ = json.NewDecoder(r.Body).Decode(&b)
		calls <- call{path: r.URL.Path, body: b}
		w.Header().Set("Content-Type", "application/json")
		if respondOK {
			_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
		} else {
			_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: chat not found"}`))
		}
	}))
	defer srv.Close()
	oldBase := telegramAPIBase
	telegramAPIBase = srv.URL
	defer func() { telegramAPIBase = oldBase }()

	database := newTestDB(t)
	created := mustCreateWebhook(t, database, &db.AlertWebhook{
		Name: "Telegram", Kind: KindTelegram, BotToken: "123456:ABCdefGHIjkl-token",
		ChatID: "-100123456", Events: []string{EventTLSReloadFailed}, IsEnabled: true,
	})
	mgr := NewManager(database, Options{Cooldown: -1, AllowPrivateNetworks: true, Timeout: 2 * time.Second, Logf: t.Logf})
	defer mgr.Close()

	if err := mgr.SendTest(context.Background(), *created); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	c := <-calls
	if c.path != "/bot123456:ABCdefGHIjkl-token/sendMessage" {
		t.Fatalf("telegram path = %q", c.path)
	}
	if c.body.ChatID != "-100123456" || !c.body.DisableWebPagePreview {
		t.Fatalf("telegram body = %+v", c.body)
	}
	if !strings.Contains(c.body.Text, "RTMP Relay test notification") {
		t.Fatalf("telegram text = %q", c.body.Text)
	}

	// Telegram-level failure (HTTP 200 with ok=false) must surface as an error
	// without leaking the bot token.
	respondOK = false
	err := mgr.SendTest(context.Background(), *created)
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("SendTest with ok=false error = %v", err)
	}
	if strings.Contains(err.Error(), "ABCdefGHIjkl-token") {
		t.Fatalf("telegram error leaks bot token: %v", err)
	}
}

func TestValidateURLAndSSRFGuard(t *testing.T) {
	cases := []struct {
		url          string
		allowPrivate bool
		wantErr      bool
	}{
		{"https://hooks.example.com/abc", false, false},
		{"http://example.com:8080/hook", false, false},
		{"http://127.0.0.1:9000/hook", false, true},
		{"http://10.0.0.5/hook", false, true},
		{"http://192.168.1.10/hook", false, true},
		{"http://[::1]:9000/hook", false, true},
		{"http://localhost:9000/hook", false, true},
		{"http://foo.localhost/hook", false, true},
		{"http://127.0.0.1:9000/hook", true, false},
		{"ftp://example.com/hook", false, true},
		{"https://", false, true},
		{"", false, true},
		{"https://example.com/a b", false, true},
	}
	for _, tc := range cases {
		err := ValidateURL(tc.url, tc.allowPrivate)
		if (err != nil) != tc.wantErr {
			t.Errorf("ValidateURL(%q, allowPrivate=%v) err=%v, wantErr=%v", tc.url, tc.allowPrivate, err, tc.wantErr)
		}
	}

	// The default outbound client must refuse loopback even when called directly
	// (bypassing save-time validation).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("SSRF guard allowed a request to a loopback webhook server")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	database := newTestDB(t)
	wh := db.AlertWebhook{
		Kind: KindGeneric, URL: srv.URL + "/hook/secret-token", Events: []string{EventTest}, IsEnabled: true,
	}
	var logs []string
	var logMu sync.Mutex
	mgr := NewManager(database, Options{
		Cooldown:             -1,
		AllowPrivateNetworks: false,
		Timeout:              2 * time.Second,
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	})
	defer mgr.Close()
	err := mgr.SendTest(context.Background(), wh)
	if err == nil {
		t.Fatal("SendTest to a loopback URL succeeded without AllowPrivateNetworks")
	}
	if strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "/hook/") {
		t.Fatalf("SSRF error leaks the webhook URL path: %v", err)
	}
}

func TestCooldownSuppressesRepeats(t *testing.T) {
	now := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	mgr := &Manager{opts: Options{Cooldown: 60 * time.Second}, now: clock, cooldowns: make(map[string]time.Time)}

	ev := Event{Type: EventRelayDisconnected, DedupeKey: "1:2"}
	if !mgr.allow(1, ev) {
		t.Fatal("first occurrence was suppressed")
	}
	if mgr.allow(1, ev) {
		t.Fatal("repeat within cooldown was not suppressed")
	}
	if !mgr.allow(2, ev) {
		t.Fatal("same event for a different webhook was suppressed")
	}
	if !mgr.allow(1, Event{Type: EventRelayDisconnected, DedupeKey: "1:3"}) {
		t.Fatal("same event for a different target was suppressed")
	}
	if !mgr.allow(1, Event{Type: EventIngestStalled, DedupeKey: "1:2"}) {
		t.Fatal("different event type was suppressed")
	}
	mu.Lock()
	now = now.Add(61 * time.Second)
	mu.Unlock()
	if !mgr.allow(1, ev) {
		t.Fatal("event after the cooldown window was suppressed")
	}

	// Cooldown disabled (negative option normalised to 0).
	disabled := &Manager{opts: Options{Cooldown: 0}, now: clock, cooldowns: make(map[string]time.Time)}
	if !disabled.allow(1, ev) || !disabled.allow(1, ev) {
		t.Fatal("cooldown disabled should allow every occurrence")
	}
}

func TestCooldownEndToEnd(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	database := newTestDB(t)
	mustCreateWebhook(t, database, &db.AlertWebhook{
		Name: "Hook", Kind: KindGeneric, URL: srv.URL + "/x", Events: []string{EventIngestStalled}, IsEnabled: true,
	})
	mgr := NewManager(database, Options{
		Cooldown:             60 * time.Second,
		AllowPrivateNetworks: true,
		Timeout:              2 * time.Second,
		Logf:                 t.Logf,
	})
	defer mgr.Close()
	for i := 0; i < 4; i++ {
		mgr.Notify(Event{Type: EventIngestStalled, Title: "stalled", Message: "no packets", DedupeKey: "7"})
	}
	// Follow up with a distinct dedupe key; when it arrives the earlier repeats
	// have been processed and suppressed.
	mgr.Notify(Event{Type: EventIngestStalled, Title: "stalled", Message: "no packets", DedupeKey: "8"})
	waitFor(t, 3*time.Second, "two delivered notifications", func() bool { return mgr.Stats().Delivered == 2 })
	mu.Lock()
	gotHits := hits
	mu.Unlock()
	if gotHits != 2 {
		t.Fatalf("webhook hits = %d, want 2 (repeats suppressed)", gotHits)
	}
	if suppressed := mgr.Stats().Suppressed; suppressed != 3 {
		t.Fatalf("suppressed = %d, want 3", suppressed)
	}
}

func TestQueueFullDropsWithoutBlocking(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	defer close(release)

	database := newTestDB(t)
	mustCreateWebhook(t, database, &db.AlertWebhook{
		Name: "Slow", Kind: KindGeneric, URL: srv.URL + "/slow", Events: []string{EventIngestStalled}, IsEnabled: true,
	})
	mgr := NewManager(database, Options{
		QueueSize:            1,
		Cooldown:             -1,
		AllowPrivateNetworks: true,
		Timeout:              2 * time.Second,
		Logf:                 func(string, ...any) {},
	})
	defer mgr.Close()

	// First event: the worker picks it up and blocks in the HTTP request.
	mgr.Notify(Event{Type: EventIngestStalled, Title: "first", DedupeKey: "1"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker never started the first delivery")
	}
	// Queue capacity is 1: one more event is buffered, the rest must be dropped
	// immediately without blocking the caller.
	begin := time.Now()
	for i := 0; i < 50; i++ {
		mgr.Notify(Event{Type: EventIngestStalled, Title: "burst", DedupeKey: "burst"})
	}
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("Notify blocked for %s on a full queue", elapsed)
	}
	stats := mgr.Stats()
	if stats.Dropped != 49 {
		t.Fatalf("dropped = %d, want 49 (1 in-flight, 1 queued, 49 dropped)", stats.Dropped)
	}
}

func TestDeliveryTimeoutAndNoSecretLeakInLogs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	database := newTestDB(t)
	mustCreateWebhook(t, database, &db.AlertWebhook{
		Name: "Slow", Kind: KindDiscord, URL: srv.URL + "/api/webhooks/123/very-secret-token",
		Events: []string{EventRelayDisconnected}, IsEnabled: true,
	})
	var mu sync.Mutex
	var logs []string
	mgr := NewManager(database, Options{
		Cooldown:             -1,
		Timeout:              50 * time.Millisecond,
		AllowPrivateNetworks: true,
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	})
	defer mgr.Close()
	mgr.Notify(Event{Type: EventRelayDisconnected, Title: "Relay disconnected", Message: "connection closed", DedupeKey: "1:1"})
	waitFor(t, 3*time.Second, "failed delivery", func() bool { return mgr.Stats().Failed == 1 })

	mu.Lock()
	defer mu.Unlock()
	if len(logs) == 0 {
		t.Fatal("expected a delivery failure log line")
	}
	for _, line := range logs {
		if strings.Contains(line, "very-secret-token") || strings.Contains(line, "/api/webhooks/") {
			t.Fatalf("log line leaks the webhook URL path/token: %q", line)
		}
	}
}

func TestSendTestIgnoresFiltersAndSkipsUnsubscribed(t *testing.T) {
	hits := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Event string `json:"event"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		hits <- p.Event
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	database := newTestDB(t)
	disabled := mustCreateWebhook(t, database, &db.AlertWebhook{
		Name: "Disabled No Events", Kind: KindGeneric, URL: srv.URL + "/disabled",
		Events: []string{EventRelayDisconnected}, IsEnabled: false,
	})
	mgr := NewManager(database, Options{Cooldown: -1, AllowPrivateNetworks: true, Timeout: 2 * time.Second, Logf: t.Logf})
	defer mgr.Close()

	// Disabled webhooks are skipped for normal events.
	mgr.Notify(Event{Type: EventRelayDisconnected, Title: "t", DedupeKey: "1"})
	// SendTest bypasses the enabled flag and the subscription list.
	if err := mgr.SendTest(context.Background(), *disabled); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	select {
	case ev := <-hits:
		if ev != EventTest {
			t.Fatalf("received %q, want webhook.test", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("test notification was not delivered")
	}

	// Subscribe the webhook to one event: an unsubscribed event is never sent.
	disabled.IsEnabled = true
	disabled.Events = []string{EventIngestStalled}
	if _, err := database.UpdateWebhook(context.Background(), disabled); err != nil {
		t.Fatalf("UpdateWebhook: %v", err)
	}
	mgr.Notify(Event{Type: EventRelayDisconnected, Title: "unsubscribed", DedupeKey: "2"})
	mgr.Notify(Event{Type: EventIngestStalled, Title: "subscribed", DedupeKey: "3"})
	select {
	case ev := <-hits:
		if ev != EventIngestStalled {
			t.Fatalf("received %q, want ingest.stalled only", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("subscribed notification was not delivered")
	}
	select {
	case ev := <-hits:
		t.Fatalf("unexpected extra delivery: %q", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestNewManagerCooldownDefaults(t *testing.T) {
	database := newTestDB(t)
	zero := NewManager(database, Options{Cooldown: 0, Logf: func(string, ...any) {}})
	defer zero.Close()
	if zero.opts.Cooldown != defaultCooldown {
		t.Fatalf("Cooldown 0 = %s, want default %s", zero.opts.Cooldown, defaultCooldown)
	}
	disabled := NewManager(database, Options{Cooldown: -1, Logf: func(string, ...any) {}})
	defer disabled.Close()
	if disabled.opts.Cooldown != 0 {
		t.Fatalf("negative Cooldown = %s, want 0 (disabled)", disabled.opts.Cooldown)
	}
}

func TestRedirectPolicySameOriginOnlyAndNoReferer(t *testing.T) {
	// Same-origin redirect: followed, but Go's automatic Referer must be stripped.
	var gotReferer, gotBody string
	same := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "/final", http.StatusTemporaryRedirect)
		case "/final":
			b, _ := io.ReadAll(r.Body)
			gotReferer = r.Header.Get("Referer")
			gotBody = string(b)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer same.Close()

	// Cross-origin redirect: refused; the other server must never see a request.
	otherHit := make(chan string, 1)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHit <- r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer other.Close()
	cross := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/landing", http.StatusTemporaryRedirect)
	}))
	defer cross.Close()

	client := NewHTTPClient(true, 2*time.Second)
	mgr := &Manager{client: client, opts: Options{Timeout: 2 * time.Second}, logf: func(string, ...any) {}}

	// Same-origin redirect succeeds without leaking the URL as Referer.
	okWH := db.AlertWebhook{Kind: KindGeneric, URL: same.URL + "/start?token=SECRETPATH", Secret: "sig"}
	if err := mgr.SendTest(context.Background(), okWH); err != nil {
		t.Fatalf("same-origin redirect SendTest: %v", err)
	}
	if gotReferer != "" {
		t.Fatalf("redirect sent Referer %q, want none", gotReferer)
	}
	if !strings.Contains(gotBody, EventTest) {
		t.Fatalf("redirect target body = %q", gotBody)
	}

	// Cross-origin redirect is refused and the token/body never reach the other host.
	badWH := db.AlertWebhook{Kind: KindGeneric, URL: cross.URL + "/hook/URLSECRETTOKEN", Secret: "sig"}
	err := mgr.SendTest(context.Background(), badWH)
	if err == nil {
		t.Fatal("cross-origin redirect unexpectedly succeeded")
	}
	if strings.Contains(err.Error(), "URLSECRETTOKEN") || strings.Contains(err.Error(), "/hook/") {
		t.Fatalf("cross-origin redirect error leaks webhook URL: %v", err)
	}
	select {
	case p := <-otherHit:
		t.Fatalf("cross-origin redirect delivered a request to %q", p)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestManagerCloseCancelsInFlightAndDropsQueue(t *testing.T) {
	hit := make(chan string, 4)
	block := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(block) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit <- r.URL.Path
		select {
		case <-block:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	defer release()

	database := newTestDB(t)
	for i, path := range []string{"/first", "/second"} {
		mustCreateWebhook(t, database, &db.AlertWebhook{
			Name: fmt.Sprintf("Hook %d", i), Kind: KindGeneric, URL: srv.URL + path,
			Events: []string{EventIngestStalled}, IsEnabled: true,
		})
	}
	mgr := NewManager(database, Options{
		QueueSize:            4,
		Cooldown:             -1,
		AllowPrivateNetworks: true,
		Timeout:              5 * time.Second,
		Logf:                 func(string, ...any) {},
	})
	// First event blocks in the first webhook request; the rest sit in the queue.
	mgr.Notify(Event{Type: EventIngestStalled, Title: "first", DedupeKey: "1"})
	select {
	case p := <-hit:
		if p != "/first" {
			t.Fatalf("first request went to %q", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker never started the first delivery")
	}
	for i := 0; i < 3; i++ {
		mgr.Notify(Event{Type: EventIngestStalled, Title: "queued", DedupeKey: "q"})
	}

	begin := time.Now()
	mgr.Close()
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("Close took %s with an in-flight request and full queue", elapsed)
	}
	// The in-flight request was canceled; the second webhook and the queued
	// events must not be dispatched after Close.
	select {
	case p := <-hit:
		t.Fatalf("request %q was dispatched after Close began", p)
	case <-time.After(150 * time.Millisecond):
	}
}
