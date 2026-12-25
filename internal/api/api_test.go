package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/record"
	"rtmp-relay/internal/rtmp"
)

type testEnv struct {
	t      *testing.T
	db     *db.DB
	hub    *rtmp.Hub
	relays *rtmp.RelayManager
	router *Router
	srv    *httptest.Server
	tokens *auth.TokenManager
	client *http.Client

	admin, alice, bob          *db.User
	adminTok, aliceTok, bobTok string
}

func mustCreateUser(t *testing.T, d *db.DB, username, hash, role string) *db.User {
	t.Helper()
	u, err := d.CreateUser(context.Background(), username, hash, role)
	if err != nil {
		t.Fatalf("create user %s: %v", username, err)
	}
	return u
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWith(t, nil)
}

func newTestEnvWith(t *testing.T, mutate func(*Options)) *testEnv {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	hub := rtmp.NewHub()
	relays := rtmp.NewRelayManager(hub, rtmp.RelayManagerOptions{
		BaseBackoff:          60 * time.Millisecond,
		MaxBackoff:           150 * time.Millisecond,
		DialTimeout:          time.Second,
		QueueSize:            32,
		AllowPrivateNetworks: true, // tests relay to a mock server on 127.0.0.1
	})
	tokens := auth.NewTokenManager("api-test-secret", time.Hour)
	alerts := alert.NewManager(database, alert.Options{
		Cooldown:             -1,
		AllowPrivateNetworks: true, // tests deliver webhooks to httptest servers on 127.0.0.1
		Logf:                 t.Logf,
	})
	opts := Options{
		PublicDomain:              "stream.test",
		RTMPEnabled:               true,
		RTMPPort:                  1935,
		RTMPSEnabled:              true,
		RTMPSPort:                 1936,
		RelayAllowPrivateNetworks: true,
		Alerts:                    alerts,
		AlertAllowPrivateNetworks: true,
	}
	if mutate != nil {
		mutate(&opts)
	}
	router := NewRouter(opts, database, hub, relays, tokens)
	srv := httptest.NewServer(router)
	jar, _ := cookiejar.New(nil)
	e := &testEnv{
		t: t, db: database, hub: hub, relays: relays, router: router, srv: srv, tokens: tokens,
		client: &http.Client{Jar: jar, Timeout: 10 * time.Second},
	}
	t.Cleanup(func() {
		srv.Close()
		router.Close()
		relays.StopAll()
		hub.KickAll()
		alerts.Close()
		database.Close()
	})
	hash, err := auth.HashPassword("password123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	e.admin = mustCreateUser(t, database, "admin", hash, db.RoleAdmin)
	e.alice = mustCreateUser(t, database, "alice", hash, db.RoleUser)
	e.bob = mustCreateUser(t, database, "bob", hash, db.RoleUser)
	e.adminTok, _ = tokens.Generate(e.admin)
	e.aliceTok, _ = tokens.Generate(e.alice)
	e.bobTok, _ = tokens.Generate(e.bob)
	return e
}

func (e *testEnv) do(method, path, token string, body any) (int, map[string]any, http.Header) {
	e.t.Helper()
	raw, headers := e.doRaw(method, path, token, body)
	var m map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return headers.status, m, headers.header
}

type rawResp struct {
	status int
	header http.Header
	body   []byte
}

func (e *testEnv) doRaw(method, path, token string, body any) ([]byte, rawResp) {
	e.t.Helper()
	var rdr io.Reader
	if body != nil {
		switch b := body.(type) {
		case string:
			rdr = strings.NewReader(b)
		default:
			data, err := json.Marshal(body)
			if err != nil {
				e.t.Fatalf("marshal body: %v", err)
			}
			rdr = bytes.NewReader(data)
		}
	}
	req, err := http.NewRequest(method, e.srv.URL+path, rdr)
	if err != nil {
		e.t.Fatalf("NewRequest %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return data, rawResp{status: resp.StatusCode, header: resp.Header, body: data}
}

func num(t *testing.T, m map[string]any, key string) float64 {
	t.Helper()
	v, ok := m[key].(float64)
	if !ok {
		t.Fatalf("field %q is not a number in %v", key, m)
	}
	return v
}

func numI(t *testing.T, m map[string]any, key string) int64 {
	t.Helper()
	return int64(num(t, m, key))
}

func str(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	v, ok := m[key].(string)
	if !ok {
		t.Fatalf("field %q is not a string in %v", key, m)
	}
	return v
}

func TestAuthEndpoints(t *testing.T) {
	e := newTestEnv(t)

	if status, _, _ := e.do("GET", "/api/v1/auth/me", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("me without token: status %d, want 401", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/streams", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("streams without token: status %d, want 401", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/auth/login", "", "not-json"); status != http.StatusBadRequest {
		t.Fatalf("login bad JSON: status %d, want 400", status)
	}
	if status, m, _ := e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "alice", "password": "wrong-pass"}); status != http.StatusUnauthorized || m["error"] == "" {
		t.Fatalf("login wrong password: status %d body %v, want 401", status, m)
	}

	// Successful login sets the HttpOnly cookie and returns token + user.
	status, m, hdr := e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "alice", "password": "password123"})
	if status != http.StatusOK {
		t.Fatalf("login alice: status %d body %v", status, m)
	}
	if tok := str(t, m, "token"); tok == "" {
		t.Fatal("login did not return a token")
	}
	user := m["user"].(map[string]any)
	if user["username"] != "alice" || user["role"] != "user" {
		t.Fatalf("login user = %v", user)
	}
	setCookie := hdr.Get("Set-Cookie")
	if !strings.Contains(setCookie, auth.CookieName+"=") || !strings.Contains(strings.ToLower(setCookie), "httponly") {
		t.Fatalf("login Set-Cookie = %q, want HttpOnly %s cookie", setCookie, auth.CookieName)
	}

	// The cookie jar now authenticates /auth/me without an Authorization header.
	status, m, _ = e.do("GET", "/api/v1/auth/me", "", nil)
	if status != http.StatusOK {
		t.Fatalf("me via cookie: status %d body %v", status, m)
	}
	if m["user"].(map[string]any)["username"] != "alice" {
		t.Fatalf("me via cookie user = %v", m["user"])
	}

	// Server info.
	status, m, _ = e.do("GET", "/api/v1/server-info", e.aliceTok, nil)
	if status != http.StatusOK {
		t.Fatalf("server-info: status %d", status)
	}
	if m["public_domain"] != "stream.test" || m["rtmp_enabled"] != true || num(t, m, "rtmp_port") != 1935 || m["rtmps_enabled"] != true || num(t, m, "rtmps_port") != 1936 {
		t.Fatalf("server-info = %v", m)
	}

	// Logout clears the cookie.
	if status, m, _ := e.do("POST", "/api/v1/auth/logout", "", nil); status != http.StatusOK || m["ok"] != true {
		t.Fatalf("logout: status %d body %v", status, m)
	}
	if status, _, _ := e.do("GET", "/api/v1/auth/me", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("me after logout: status %d, want 401", status)
	}

	// Disabled accounts cannot log in.
	hash, _ := auth.HashPassword("password123")
	ghost := mustCreateUser(t, e.db, "ghost", hash, db.RoleUser)
	ghost.IsActive = false
	if _, err := e.db.UpdateUser(context.Background(), ghost); err != nil {
		t.Fatalf("deactivate ghost: %v", err)
	}
	if status, m, _ := e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "ghost", "password": "password123"}); status != http.StatusForbidden || m["error"] == "" {
		t.Fatalf("login disabled account: status %d body %v, want 403", status, m)
	}
}

func TestUsersAdminAndDeactivationKicksStreams(t *testing.T) {
	e := newTestEnv(t)

	if status, _, _ := e.do("GET", "/api/v1/users", e.aliceTok, nil); status != http.StatusForbidden {
		t.Fatalf("GET /users as user: status %d, want 403", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/users", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("GET /users anonymous: status %d, want 401", status)
	}
	raw, resp := e.doRaw("GET", "/api/v1/users", e.adminTok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("GET /users as admin: status %d", resp.status)
	}
	if strings.Contains(string(raw), "password_hash") || strings.Contains(string(raw), "$2a$") {
		t.Fatalf("users response leaked password hashes: %s", raw)
	}
	var list struct {
		Users []db.User `json:"users"`
	}
	if err := json.Unmarshal(raw, &list); err != nil || len(list.Users) != 3 {
		t.Fatalf("users list = %d users (err %v), want 3", len(list.Users), err)
	}

	// Create validations.
	badCreates := []map[string]any{
		{"username": "ab", "password": "carolpass1", "role": "user"},
		{"username": "bad name", "password": "carolpass1", "role": "user"},
		{"username": "carol", "password": "short", "role": "user"},
		{"username": "carol", "password": "carolpass1", "role": "superuser"},
	}
	for i, body := range badCreates {
		if status, _, _ := e.do("POST", "/api/v1/users", e.adminTok, body); status != http.StatusBadRequest {
			t.Fatalf("bad create #%d: status %d, want 400", i, status)
		}
	}
	status, m, _ := e.do("POST", "/api/v1/users", e.adminTok, map[string]any{"username": "carol", "password": "carolpass1", "role": "user"})
	if status != http.StatusCreated {
		t.Fatalf("create carol: status %d body %v", status, m)
	}
	carolID := int64(num(t, m["user"].(map[string]any), "id"))
	if status, _, _ := e.do("POST", "/api/v1/users", e.adminTok, map[string]any{"username": "carol", "password": "carolpass1"}); status != http.StatusConflict {
		t.Fatalf("duplicate user: status %d, want 409", status)
	}

	// Self-protection.
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(e.admin.ID), e.adminTok, map[string]any{"is_active": false}); status != http.StatusBadRequest {
		t.Fatalf("admin self-deactivate: status %d, want 400", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(e.admin.ID), e.adminTok, map[string]any{"role": "user"}); status != http.StatusBadRequest {
		t.Fatalf("admin self-demote: status %d, want 400", status)
	}
	if status, _, _ := e.do("DELETE", "/api/v1/users/"+itoa(e.admin.ID), e.adminTok, nil); status != http.StatusBadRequest {
		t.Fatalf("admin self-delete: status %d, want 400", status)
	}

	// Password reset changes the login password.
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(carolID), e.adminTok, map[string]any{"password": "newcarolpass"}); status != http.StatusOK {
		t.Fatalf("reset carol password: status %d", status)
	}
	client2 := &http.Client{Timeout: 5 * time.Second}
	login := func(username, password string) int {
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		r, err := client2.Post(e.srv.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("login request: %v", err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if code := login("carol", "carolpass1"); code != http.StatusUnauthorized {
		t.Fatalf("login with old password: status %d, want 401", code)
	}
	if code := login("carol", "newcarolpass"); code != http.StatusOK {
		t.Fatalf("login with new password: status %d, want 200", code)
	}

	// Deactivating bob kicks his live stream and invalidates his token.
	var kicked atomic.Bool
	stream, _ := e.hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "bobkey", StreamKeyID: 99, UserID: e.bob.ID, Username: "bob"}, func() { kicked.Store(true) })
	defer e.hub.Unregister(stream)
	status, m, _ = e.do("PUT", "/api/v1/users/"+itoa(e.bob.ID), e.adminTok, map[string]any{"is_active": false})
	if status != http.StatusOK || m["user"].(map[string]any)["is_active"] != false {
		t.Fatalf("deactivate bob: status %d body %v", status, m)
	}
	if !kicked.Load() {
		t.Fatal("deactivating bob did not kick his live stream")
	}
	if status, _, _ := e.do("GET", "/api/v1/auth/me", e.bobTok, nil); status != http.StatusUnauthorized {
		t.Fatalf("deactivated bob's token: status %d, want 401", status)
	}
	// Reactivate bob: his existing token works again (middleware reloads the user from DB).
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(e.bob.ID), e.adminTok, map[string]any{"is_active": true}); status != http.StatusOK {
		t.Fatalf("reactivate bob: status %d", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/auth/me", e.bobTok, nil); status != http.StatusOK {
		t.Fatalf("reactivated bob's token: status %d, want 200", status)
	}

	// Last-admin guard across admins: create a second admin, demote the first via the second, then the second is protected.
	status, m, _ = e.do("POST", "/api/v1/users", e.adminTok, map[string]any{"username": "dave", "password": "davepass123", "role": "admin"})
	if status != http.StatusCreated {
		t.Fatalf("create admin dave: status %d", status)
	}
	dave := m["user"].(map[string]any)
	daveID := int64(num(t, dave, "id"))
	// dave logs in.
	body, _ := json.Marshal(map[string]string{"username": "dave", "password": "davepass123"})
	resp2, err := client2.Post(e.srv.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("login dave: %v", err)
	}
	var daveLogin map[string]any
	_ = json.NewDecoder(resp2.Body).Decode(&daveLogin)
	resp2.Body.Close()
	daveTok := daveLogin["token"].(string)

	// dave (not self) demotes admin -> allowed because two active admins exist.
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(e.admin.ID), daveTok, map[string]any{"role": "user"}); status != http.StatusOK {
		t.Fatalf("dave demotes admin: status %d, want 200", status)
	}
	// Restore admin role using dave; then dave is self-protected and cannot be demoted/deactivated.
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(e.admin.ID), daveTok, map[string]any{"role": "admin"}); status != http.StatusOK {
		t.Fatalf("dave restores admin: status %d", status)
	}
	// Make dave the only active admin, then verify dave cannot lock himself out by
	// deactivating his own account (self-lockout guard; also would breach last-admin).
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(e.admin.ID), daveTok, map[string]any{"is_active": false}); status != http.StatusOK {
		t.Fatalf("dave deactivates admin: status %d", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(daveID), daveTok, map[string]any{"is_active": false}); status != http.StatusBadRequest {
		t.Fatalf("last admin self-deactivate: status %d, want 400", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(daveID), daveTok, map[string]any{"role": "user"}); status != http.StatusBadRequest {
		t.Fatalf("last admin self-demote: status %d, want 400", status)
	}
	// Deleting another regular user works; deleting oneself is rejected.
	if status, _, _ := e.do("DELETE", "/api/v1/users/"+itoa(daveID), daveTok, nil); status != http.StatusBadRequest {
		t.Fatalf("admin self-delete: status %d, want 400", status)
	}
	if status, _, _ := e.do("DELETE", "/api/v1/users/"+itoa(carolID), daveTok, nil); status != http.StatusOK {
		t.Fatalf("delete carol: status %d, want 200", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/users", e.adminTok, nil); status != http.StatusUnauthorized {
		t.Fatalf("deactivated admin token: status %d, want 401", status)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func createKey(t *testing.T, e *testEnv, token string, body map[string]any) map[string]any {
	t.Helper()
	status, m, _ := e.do("POST", "/api/v1/stream-keys", token, body)
	if status != http.StatusCreated {
		t.Fatalf("create stream key %v: status %d body %v", body, status, m)
	}
	return m["stream_key"].(map[string]any)
}

func TestStreamKeyOwnershipAndRelaySecrets(t *testing.T) {
	e := newTestEnv(t)

	status, m, _ := e.do("POST", "/api/v1/stream-keys", e.aliceTok, map[string]any{})
	if status != http.StatusCreated {
		t.Fatalf("create default key: status %d body %v", status, m)
	}
	k1 := m["stream_key"].(map[string]any)
	if k1["app_name"] != "live" || !strings.HasPrefix(k1["stream_key"].(string), "sk_") || k1["is_live"] != false || k1["username"] != "alice" {
		t.Fatalf("unexpected default stream key: %v", k1)
	}
	k1ID := int64(num(t, k1, "id"))

	k2 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_custom_key", "title": "Main stream"})
	k2ID := int64(num(t, k2, "id"))

	if status, _, _ := e.do("POST", "/api/v1/stream-keys", e.aliceTok, map[string]any{"stream_key": "alice_custom_key"}); status != http.StatusConflict {
		t.Fatalf("duplicate stream key: status %d, want 409", status)
	}
	for i, body := range []map[string]any{
		{"app_name": "bad app"},
		{"stream_key": "ab"},
		{"stream_key": "has/slash"},
	} {
		if status, _, _ := e.do("POST", "/api/v1/stream-keys", e.aliceTok, body); status != http.StatusBadRequest {
			t.Fatalf("invalid stream key #%d: status %d, want 400", i, status)
		}
	}

	// Listing respects ownership.
	status, m, _ = e.do("GET", "/api/v1/stream-keys", e.aliceTok, nil)
	if status != http.StatusOK || len(m["stream_keys"].([]any)) != 2 {
		t.Fatalf("alice stream keys: status %d body %v", status, m)
	}
	status, m, _ = e.do("GET", "/api/v1/stream-keys", e.bobTok, nil)
	if status != http.StatusOK || len(m["stream_keys"].([]any)) != 0 {
		t.Fatalf("bob stream keys: status %d body %v", status, m)
	}
	status, m, _ = e.do("GET", "/api/v1/stream-keys", e.adminTok, nil)
	if status != http.StatusOK || len(m["stream_keys"].([]any)) != 2 {
		t.Fatalf("admin stream keys: status %d body %v", status, m)
	}

	// Bob cannot touch Alice's keys or relays.
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k1ID), e.bobTok, map[string]any{"title": "hacked"}); status != http.StatusNotFound {
		t.Fatalf("bob updates alice key: status %d, want 404", status)
	}
	if status, _, _ := e.do("DELETE", "/api/v1/stream-keys/"+itoa(k1ID), e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob deletes alice key: status %d, want 404", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob lists alice relays: status %d, want 404", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.bobTok, map[string]any{"platform": "custom", "name": "x", "rtmp_url": "rtmp://h/app", "stream_secret": "secret"}); status != http.StatusNotFound {
		t.Fatalf("bob creates relay on alice key: status %d, want 404", status)
	}

	// Create relay: secret is masked to the last 4 characters.
	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "YT Main", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2", "stream_secret": "yt-secret-abcd",
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay: status %d body %v", status, m)
	}
	relay := m["relay"].(map[string]any)
	relayID := int64(num(t, relay, "id"))
	if relay["stream_secret"] != "••••••••abcd" {
		t.Fatalf("relay secret not masked: %v", relay["stream_secret"])
	}
	if relay["state"] != "offline" || relay["is_enabled"] != true {
		t.Fatalf("offline relay state = %v enabled=%v", relay["state"], relay["is_enabled"])
	}
	if _, hasOld := relay["stream_key_id"]; hasOld {
		t.Fatalf("relay view still has stream_key_id: %v", relay)
	}
	if numI(t, relay, "user_id") != e.alice.ID {
		t.Fatalf("relay owner = %v, want alice", relay["user_id"])
	}
	boundIDs := relay["bound_stream_key_ids"].([]any)
	if len(boundIDs) != 1 || int64(boundIDs[0].(float64)) != k1ID {
		t.Fatalf("relay bound_stream_key_ids = %v, want [%d]", boundIDs, k1ID)
	}

	// List is masked; reveal endpoint returns the full secret to owner/admin only.
	_, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, nil)
	relays := m["relays"].([]any)
	if len(relays) != 1 || relays[0].(map[string]any)["stream_secret"] != "••••••••abcd" {
		t.Fatalf("relays list = %v", m)
	}
	status, m, _ = e.do("GET", "/api/v1/relays/"+itoa(relayID)+"/secret", e.aliceTok, nil)
	if status != http.StatusOK || m["stream_secret"] != "yt-secret-abcd" {
		t.Fatalf("reveal secret as owner: status %d body %v", status, m)
	}
	if status, _, _ := e.do("GET", "/api/v1/relays/"+itoa(relayID)+"/secret", e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("reveal secret as bob: status %d, want 404", status)
	}
	if status, m, _ := e.do("GET", "/api/v1/relays/"+itoa(relayID)+"/secret", e.adminTok, nil); status != http.StatusOK || m["stream_secret"] != "yt-secret-abcd" {
		t.Fatalf("reveal secret as admin: status %d body %v", status, m)
	}

	// Invalid relay payloads.
	invalid := []map[string]any{
		{"platform": "tiktok", "name": "x", "rtmp_url": "rtmp://h/app", "stream_secret": "secret"},
		{"platform": "custom", "name": "x", "rtmp_url": "https://h/app", "stream_secret": "secret"},
		{"platform": "custom", "name": "x", "rtmp_url": "rtmp://h", "stream_secret": "secret"},
		{"platform": "custom", "name": "x", "rtmp_url": "rtmp://h/app", "stream_secret": ""},
		{"platform": "custom", "name": "", "rtmp_url": "rtmp://h/app", "stream_secret": "secret"},
	}
	for i, body := range invalid {
		if status, _, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, body); status != http.StatusBadRequest {
			t.Fatalf("invalid relay #%d: status %d, want 400", i, status)
		}
	}
	// rtmps:// and query-style secrets are accepted.
	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "bilibili", "name": "Bilibili", "rtmp_url": "rtmps://live-push.bilivideo.com/live-bvc/", "stream_secret": "?streamname=abc&key=xyz9876",
	})
	if status != http.StatusCreated || m["relay"].(map[string]any)["stream_secret"] != "••••••••9876" {
		t.Fatalf("create rtmps/query-style relay: status %d body %v", status, m)
	}
	relay2ID := int64(num(t, m["relay"].(map[string]any), "id"))

	// Update: omitted secret keeps the existing one; new secret replaces it.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID), e.aliceTok, map[string]any{"name": "YT Renamed"})
	if status != http.StatusOK || m["relay"].(map[string]any)["name"] != "YT Renamed" || m["relay"].(map[string]any)["stream_secret"] != "••••••••abcd" {
		t.Fatalf("update relay name: status %d body %v", status, m)
	}
	_, m, _ = e.do("GET", "/api/v1/relays/"+itoa(relayID)+"/secret", e.aliceTok, nil)
	if m["stream_secret"] != "yt-secret-abcd" {
		t.Fatalf("secret changed by blank update: %v", m["stream_secret"])
	}
	_, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID), e.aliceTok, map[string]any{"stream_secret": "new-secret-wxyz"})
	if m["relay"].(map[string]any)["stream_secret"] != "••••••••wxyz" {
		t.Fatalf("updated secret mask = %v", m["relay"])
	}
	_, m, _ = e.do("GET", "/api/v1/relays/"+itoa(relayID)+"/secret", e.aliceTok, nil)
	if m["stream_secret"] != "new-secret-wxyz" {
		t.Fatalf("secret not updated: %v", m["stream_secret"])
	}
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID), e.aliceTok, map[string]any{"rtmp_url": "ftp://bad/app"}); status != http.StatusBadRequest {
		t.Fatalf("invalid relay update: status %d, want 400", status)
	}

	// Toggle and restart while offline.
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/toggle", e.aliceTok, nil)
	if status != http.StatusOK || m["relay"].(map[string]any)["is_enabled"] != false || m["relay"].(map[string]any)["state"] != "disabled" {
		t.Fatalf("toggle relay off: status %d body %v", status, m)
	}
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/toggle", e.aliceTok, map[string]any{"enabled": true})
	if status != http.StatusOK || m["relay"].(map[string]any)["is_enabled"] != true || m["relay"].(map[string]any)["state"] != "offline" {
		t.Fatalf("toggle relay on: status %d body %v", status, m)
	}
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/restart", e.aliceTok, nil)
	if status != http.StatusOK || m["ok"] != true || m["restarted"] != false {
		t.Fatalf("restart offline relay: status %d body %v", status, m)
	}

	// Admin may manage Alice's relays; Bob may not delete.
	if status, _, _ := e.do("DELETE", "/api/v1/relays/"+itoa(relayID), e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob deletes alice relay: status %d, want 404", status)
	}
	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.adminTok, map[string]any{
		"platform": "twitch", "name": "Admin-added", "rtmp_url": "rtmp://live.twitch.tv/app", "stream_secret": "twitch-secret-0001",
	})
	if status != http.StatusCreated {
		t.Fatalf("admin creates relay on alice key: status %d body %v", status, m)
	}
	adminRelayID := int64(num(t, m["relay"].(map[string]any), "id"))
	if status, _, _ := e.do("DELETE", "/api/v1/relays/"+itoa(adminRelayID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("admin deletes relay: status %d", status)
	}

	// Deleting a stream key removes its relay bindings but keeps the shared
	// relay targets in the owner's library.
	if status, _, _ := e.do("DELETE", "/api/v1/stream-keys/"+itoa(k1ID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("delete stream key: status %d", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/relays/"+itoa(relayID)+"/secret", e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("shared relay after stream key delete: status %d, want 200", status)
	}
	status, m, _ = e.do("GET", "/api/v1/relays", e.aliceTok, nil)
	if status != http.StatusOK {
		t.Fatalf("alice library status = %d", status)
	}
	lib := m["relays"].([]any)
	if len(lib) != 2 {
		t.Fatalf("alice library = %d targets, want 2", len(lib))
	}
	for _, rv := range lib {
		rm := rv.(map[string]any)
		if len(rm["bound_stream_key_ids"].([]any)) != 0 {
			t.Fatalf("target still bound after stream key delete: %v", rm)
		}
	}
	status, m, _ = e.do("GET", "/api/v1/relays", e.bobTok, nil)
	if status != http.StatusOK || len(m["relays"].([]any)) != 0 {
		t.Fatalf("bob library = %v, want empty", m)
	}
	_ = relay2ID
	// k2 still exists; owner-scoped update works.
	status, m, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(k2ID), e.aliceTok, map[string]any{"title": "Renamed", "is_enabled": false})
	if status != http.StatusOK || m["stream_key"].(map[string]any)["title"] != "Renamed" || m["stream_key"].(map[string]any)["is_enabled"] != false {
		t.Fatalf("update k2: status %d body %v", status, m)
	}
	_ = relay2ID
}

// --- mock RTMP platform for live relay tests ---

type mockTarget struct {
	addr   string
	hub    *rtmp.Hub
	starts chan *rtmp.Stream
}

func newMockTarget(t *testing.T) *mockTarget {
	t.Helper()
	hub := rtmp.NewHub()
	srv := rtmp.NewServer(hub)
	srv.Authorize = func(ctx context.Context, app, key string) (*rtmp.PublishCredentials, error) {
		return &rtmp.PublishCredentials{StreamKeyID: 1, UserID: 1, Username: "mock", Allowed: true}, nil
	}
	starts := make(chan *rtmp.Stream, 16)
	srv.OnPublishStart = func(s *rtmp.Stream) { starts <- s }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock target: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		hub.KickAll()
	})
	return &mockTarget{addr: ln.Addr().String(), hub: hub, starts: starts}
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestStreamsHotRelayControlsWebSocketAndFLV(t *testing.T) {
	e := newTestEnv(t)
	mock := newMockTarget(t)

	// Two relays: A enabled, B disabled.
	key := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_live_key", "title": "Alice Live"})
	keyID := int64(num(t, key, "id"))

	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(keyID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Mock A", "rtmp_url": "rtmp://" + mock.addr + "/live", "stream_secret": "mockA", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay A: status %d body %v", status, m)
	}
	relayA := m["relay"].(map[string]any)
	relayAID := int64(num(t, relayA, "id"))

	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(keyID)+"/relays", e.aliceTok, map[string]any{
		"platform": "twitch", "name": "Mock B", "rtmp_url": "rtmp://" + mock.addr + "/live", "stream_secret": "mockB", "is_enabled": false,
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay B: status %d body %v", status, m)
	}
	relayBID := int64(num(t, m["relay"].(map[string]any), "id"))

	// Simulate the ingest server lifecycle: register a live stream and start relays.
	var kicked atomic.Bool
	stream, _ := e.hub.Register(rtmp.PublishInfo{
		StreamKeyID: keyID, UserID: e.alice.ID, Username: "alice",
		App: "live", StreamKey: "alice_live_key", Title: "Alice Live", RemoteAddr: "127.0.0.1:5555",
	}, func() { kicked.Store(true) })
	defer e.hub.Unregister(stream)

	// Publish a little media so codec info and bitrate are populated.
	hubPublish := func(pkt rtmp.Packet) { e.hub.Publish(stream, pkt) }
	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(1920), "height": float64(1080), "videocodecid": float64(7), "audiocodecid": float64(10)})
	hubPublish(rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
	hubPublish(rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}, IsSeqHeader: true})
	hubPublish(rtmp.Packet{TypeID: rtmp.MsgAudio, Payload: []byte{0xAF, 0x00, 0x12, 0x10}, IsSeqHeader: true})
	for i := 0; i < 20; i++ {
		p := []byte{0x27, 0x01, 0x00, 0x00, 0x00}
		p = append(p, bytes.Repeat([]byte{byte(i)}, 500)...)
		hubPublish(rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: uint32(i * 40), Payload: p})
	}

	// Start the relay session exactly like main.OnPublishStart does.
	e.relays.StartStream(stream, func() []rtmp.RelayTargetConfig {
		return []rtmp.RelayTargetConfig{
			{ID: relayAID, StreamKeyID: keyID, Platform: "youtube", Name: "Mock A", RTMPURL: "rtmp://" + mock.addr + "/live", StreamSecret: "mockA", Enabled: true},
			{ID: relayBID, StreamKeyID: keyID, Platform: "twitch", Name: "Mock B", RTMPURL: "rtmp://" + mock.addr + "/live", StreamSecret: "mockB", Enabled: false},
		}
	})
	defer e.relays.StopStream(stream)

	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive relay A publish")
	}

	// GET /streams visibility and merged relay states.
	var aliceStream map[string]any
	waitUntil(t, 3*time.Second, "relay A connected in GET /streams", func() bool {
		status, m, _ := e.do("GET", "/api/v1/streams", e.aliceTok, nil)
		if status != http.StatusOK {
			return false
		}
		list := m["streams"].([]any)
		if len(list) != 1 {
			return false
		}
		aliceStream = list[0].(map[string]any)
		for _, rv := range aliceStream["relays"].([]any) {
			r := rv.(map[string]any)
			if int64(r["id"].(float64)) == relayAID && r["state"] == "connected" {
				return true
			}
		}
		return false
	})
	if aliceStream["title"] != "Alice Live" || aliceStream["username"] != "alice" || aliceStream["video_codec"] != "H.264" || aliceStream["audio_codec"] != "AAC" {
		t.Fatalf("stream view = %v", aliceStream)
	}
	if num(t, aliceStream, "width") != 1920 || num(t, aliceStream, "height") != 1080 {
		t.Fatalf("stream dimensions = %v x %v", aliceStream["width"], aliceStream["height"])
	}
	if len(aliceStream["relays"].([]any)) != 2 {
		t.Fatalf("stream relays = %v", aliceStream["relays"])
	}
	for _, rv := range aliceStream["relays"].([]any) {
		r := rv.(map[string]any)
		if int64(r["id"].(float64)) == relayBID && r["state"] != "disabled" {
			t.Fatalf("disabled relay B state = %v, want disabled", r["state"])
		}
		if !strings.HasPrefix(r["stream_secret"].(string), "••") {
			t.Fatalf("stream relay secret not masked: %v", r["stream_secret"])
		}
	}
	streamID := uint64(num(t, aliceStream, "id"))

	// Bob sees no streams; admin sees Alice's stream.
	_, m, _ = e.do("GET", "/api/v1/streams", e.bobTok, nil)
	if len(m["streams"].([]any)) != 0 {
		t.Fatalf("bob sees streams: %v", m["streams"])
	}
	_, m, _ = e.do("GET", "/api/v1/streams", e.adminTok, nil)
	if len(m["streams"].([]any)) != 1 {
		t.Fatalf("admin streams = %v", m["streams"])
	}

	// --- WebSocket: initial + live stats payload ---
	wsBase := "ws" + strings.TrimPrefix(e.srv.URL, "http")
	if _, resp, err := websocket.DefaultDialer.Dial(wsBase+"/api/v1/ws", nil); err == nil {
		t.Fatal("unauthenticated WebSocket dial succeeded")
	} else if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated WebSocket status = %v, want 401", resp)
	}
	type wsMsg struct {
		Type        string       `json:"type"`
		Timestamp   time.Time    `json:"timestamp"`
		InboundBps  float64      `json:"inbound_bps"`
		OutboundBps float64      `json:"outbound_bps"`
		Streams     []StreamView `json:"streams"`
	}
	readWS := func(conn *websocket.Conn) wsMsg {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		var msg wsMsg
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("ws json: %v (%s)", err, data)
		}
		return msg
	}
	wsAlice, _, err := websocket.DefaultDialer.Dial(wsBase+"/api/v1/ws?token="+e.aliceTok, nil)
	if err != nil {
		t.Fatalf("ws dial alice: %v", err)
	}
	defer wsAlice.Close()
	first := readWS(wsAlice)
	if first.Type != "stats" || first.Timestamp.IsZero() || len(first.Streams) != 1 || first.Streams[0].StreamKey != "alice_live_key" {
		t.Fatalf("ws initial message = %+v", first)
	}
	// Keep publishing while reading ticks; expect positive inbound bitrate and FPS.
	gotStats := false
	for i := 0; i < 4 && !gotStats; i++ {
		p := append([]byte{0x27, 0x01, 0x00, 0x00, 0x00}, bytes.Repeat([]byte{0x7E}, 1000)...)
		hubPublish(rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: uint32(1000 + i*40), Payload: p})
		msg := readWS(wsAlice)
		if msg.Type == "stats" && len(msg.Streams) == 1 {
			s := msg.Streams[0]
			if s.BitrateKbps > 0 && s.FPS > 0 && msg.InboundBps > 0 {
				gotStats = true
			}
			if len(s.Relays) != 2 {
				t.Fatalf("ws stream relays = %d, want 2", len(s.Relays))
			}
		}
	}
	if !gotStats {
		t.Fatal("WebSocket never reported positive inbound bitrate/FPS")
	}
	// Bob's socket is filtered to his own (empty) stream list.
	wsBob, _, err := websocket.DefaultDialer.Dial(wsBase+"/api/v1/ws?token="+e.bobTok, nil)
	if err != nil {
		t.Fatalf("ws dial bob: %v", err)
	}
	defer wsBob.Close()
	bobMsg := readWS(wsBob)
	if len(bobMsg.Streams) != 0 || bobMsg.InboundBps != 0 {
		t.Fatalf("bob ws saw other users' streams: %+v", bobMsg)
	}

	// --- HTTP-FLV route auth and streaming header ---
	flvURL := e.srv.URL + "/live/live/alice_live_key.flv"
	noAuth, err := http.Get(flvURL)
	if err != nil {
		t.Fatalf("flv no-auth GET: %v", err)
	}
	noAuth.Body.Close()
	if noAuth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("flv without auth: status %d, want 401", noAuth.StatusCode)
	}
	badKey, err := http.Get(e.srv.URL + "/live/live/does_not_exist.flv?token=" + e.aliceTok)
	if err != nil {
		t.Fatalf("flv missing stream GET: %v", err)
	}
	badKey.Body.Close()
	if badKey.StatusCode != http.StatusNotFound {
		t.Fatalf("flv missing stream: status %d, want 404", badKey.StatusCode)
	}
	ctx, cancelFLV := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, flvURL+"?token="+e.aliceTok, nil)
	flvResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("flv GET: %v", err)
	}
	if flvResp.StatusCode != http.StatusOK {
		t.Fatalf("flv with token: status %d", flvResp.StatusCode)
	}
	var flvHdr [13]byte
	if _, err := io.ReadFull(flvResp.Body, flvHdr[:]); err != nil {
		t.Fatalf("read FLV header: %v", err)
	}
	if string(flvHdr[:3]) != "FLV" {
		t.Fatalf("FLV magic = %q", flvHdr[:3])
	}
	if ct := flvResp.Header.Get("Content-Type"); ct != "video/x-flv" {
		t.Fatalf("FLV Content-Type = %q", ct)
	}
	waitUntil(t, time.Second, "FLV viewer counted", func() bool {
		_, m, _ := e.do("GET", "/api/v1/streams", e.aliceTok, nil)
		list := m["streams"].([]any)
		return len(list) == 1 && num(t, list[0].(map[string]any), "viewers") >= 1
	})
	cancelFLV()
	flvResp.Body.Close()

	// --- Hot toggle, restart, and kick ---
	// Disable A while live -> worker stops immediately, state becomes disabled.
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(relayAID)+"/toggle", e.aliceTok, map[string]any{"enabled": false})
	if status != http.StatusOK || m["relay"].(map[string]any)["state"] != "disabled" {
		t.Fatalf("hot disable A: status %d body %v", status, m)
	}
	waitUntil(t, 2*time.Second, "worker A removed", func() bool { return len(e.relays.Snapshot(keyID)) == 0 })
	// Re-enable A -> worker reconnects to mock.
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(relayAID)+"/toggle", e.aliceTok, map[string]any{"enabled": true})
	if status != http.StatusOK {
		t.Fatalf("hot enable A: status %d body %v", status, m)
	}
	if st := m["relay"].(map[string]any)["state"]; st != "connecting" && st != "connected" {
		t.Fatalf("re-enabled A state = %v, want connecting/connected", st)
	}
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive re-enabled relay A")
	}
	waitUntil(t, 2*time.Second, "worker A connected again", func() bool {
		snaps := e.relays.Snapshot(keyID)
		return len(snaps) == 1 && snaps[0].TargetID == relayAID && snaps[0].State == rtmp.RelayStateConnected
	})

	// Enable B while live -> second worker appears.
	status, _, _ = e.do("POST", "/api/v1/relays/"+itoa(relayBID)+"/toggle", e.aliceTok, map[string]any{"enabled": true})
	if status != http.StatusOK {
		t.Fatalf("hot enable B: status %d", status)
	}
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive hot-enabled relay B")
	}
	waitUntil(t, 2*time.Second, "two workers connected", func() bool {
		snaps := e.relays.Snapshot(keyID)
		if len(snaps) != 2 {
			return false
		}
		return snaps[0].State == rtmp.RelayStateConnected && snaps[1].State == rtmp.RelayStateConnected
	})

	// Force restart of A -> new publish to mock, restarted=true.
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(relayAID)+"/restart", e.aliceTok, nil)
	if status != http.StatusOK || m["restarted"] != true {
		t.Fatalf("restart A: status %d body %v", status, m)
	}
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive forced-restarted relay A")
	}
	waitUntil(t, 2*time.Second, "worker A reconnected after restart", func() bool {
		for _, s := range e.relays.Snapshot(keyID) {
			if s.TargetID == relayAID && s.State == rtmp.RelayStateConnected {
				return true
			}
		}
		return false
	})

	// Bob cannot kick Alice's stream; Alice can.
	if status, _, _ := e.do("DELETE", "/api/v1/streams/"+uitoa(streamID), e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob kicks alice stream: status %d, want 404", status)
	}
	status, m, _ = e.do("DELETE", "/api/v1/streams/"+uitoa(streamID), e.aliceTok, nil)
	if status != http.StatusOK || m["ok"] != true {
		t.Fatalf("alice kicks stream: status %d body %v", status, m)
	}
	if !kicked.Load() {
		t.Fatal("kick did not invoke the stream's close function")
	}
	if !stream.IntentionalStop() {
		t.Fatal("operator kick was not marked as an intentional stop")
	}
	// Simulate the server cleanup that follows the closed connection.
	e.hub.Unregister(stream)
	e.relays.StopStream(stream)
	_, m, _ = e.do("GET", "/api/v1/streams", e.aliceTok, nil)
	if len(m["streams"].([]any)) != 0 {
		t.Fatalf("streams after kick = %v", m["streams"])
	}
}

func uitoa(n uint64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestSharedRelayTargetsBindAndUnbind(t *testing.T) {
	e := newTestEnv(t)
	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_key_1", "title": "Key One"})
	k2 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_key_2", "title": "Key Two"})
	kb := createKey(t, e, e.bobTok, map[string]any{"app_name": "live", "stream_key": "bob_key_1", "title": "Bob Key"})
	k1ID, k2ID, kbID := int64(num(t, k1, "id")), int64(num(t, k2, "id")), int64(num(t, kb, "id"))

	// Alice creates a relay on k1; it is owned by Alice and bound to k1 only.
	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Shared YT", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2", "stream_secret": "yt-secret-abcd",
	})
	if status != http.StatusCreated {
		t.Fatalf("create shared relay: status %d body %v", status, m)
	}
	relay := m["relay"].(map[string]any)
	relayID := int64(num(t, relay, "id"))
	if numI(t, relay, "user_id") != e.alice.ID {
		t.Fatalf("relay owner = %v, want alice", relay["user_id"])
	}
	boundIDs := func(relay map[string]any) []int64 {
		t.Helper()
		raw := relay["bound_stream_key_ids"].([]any)
		out := make([]int64, 0, len(raw))
		for _, v := range raw {
			out = append(out, int64(v.(float64)))
		}
		return out
	}
	if ids := boundIDs(relay); len(ids) != 1 || ids[0] != k1ID {
		t.Fatalf("initial bound ids = %v, want [%d]", ids, k1ID)
	}

	// Bind the same shared target to k2; repeating a bind is idempotent.
	status, m, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays/"+itoa(relayID), e.aliceTok, nil)
	if status != http.StatusOK {
		t.Fatalf("bind k2: status %d body %v", status, m)
	}
	if ids := boundIDs(m["relay"].(map[string]any)); len(ids) != 2 || ids[0] != k1ID || ids[1] != k2ID {
		t.Fatalf("bound ids after binding k2 = %v, want [%d %d]", ids, k1ID, k2ID)
	}
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("idempotent bind status = %d, want 200", status)
	}

	// Both keys list the shared target with both bound ids.
	for _, kid := range []int64{k1ID, k2ID} {
		status, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(kid)+"/relays", e.aliceTok, nil)
		if status != http.StatusOK {
			t.Fatalf("list k%d relays status = %d", kid, status)
		}
		list := m["relays"].([]any)
		if len(list) != 1 || int64(num(t, list[0].(map[string]any), "id")) != relayID {
			t.Fatalf("k%d relays = %v", kid, list)
		}
		if ids := boundIDs(list[0].(map[string]any)); len(ids) != 2 {
			t.Fatalf("k%d bound ids = %v", kid, ids)
		}
	}
	// Relay counts on both keys reflect the shared binding.
	_, m, _ = e.do("GET", "/api/v1/stream-keys", e.aliceTok, nil)
	for _, kv := range m["stream_keys"].([]any) {
		km := kv.(map[string]any)
		if num(t, km, "relay_count") != 1 || num(t, km, "enabled_relay_count") != 1 {
			t.Fatalf("key relay counts = %v", km)
		}
	}

	// Bob cannot see Alice's library or bind her target; Alice's key is hidden.
	if status, m, _ := e.do("GET", "/api/v1/relays", e.bobTok, nil); status != http.StatusOK || len(m["relays"].([]any)) != 0 {
		t.Fatalf("bob library = %v, want empty", m)
	}
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(kbID)+"/relays/"+itoa(relayID), e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob binds alice relay to bob key: status %d, want 404", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID), e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob binds relay to alice key: status %d, want 404", status)
	}
	// Bob creates his own relay; Bob cannot bind his relay to Alice's key.
	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(kbID)+"/relays", e.bobTok, map[string]any{
		"platform": "custom", "name": "Bob Relay", "rtmp_url": "rtmp://bob.example/live", "stream_secret": "bob-secret-1234",
	})
	if status != http.StatusCreated {
		t.Fatalf("bob create relay: status %d body %v", status, m)
	}
	bobRelay := m["relay"].(map[string]any)
	bobRelayID := int64(num(t, bobRelay, "id"))
	if numI(t, bobRelay, "user_id") != e.bob.ID {
		t.Fatalf("bob relay owner = %v", bobRelay["user_id"])
	}
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(bobRelayID), e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob binds own relay to alice key: status %d, want 404", status)
	}
	if status, _, _ := e.do("DELETE", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID), e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob unbinds alice key relay: status %d, want 404", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/relays/"+itoa(relayID)+"/secret", e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob reveals alice secret: status %d, want 404", status)
	}
	if status, _, _ := e.do("DELETE", "/api/v1/relays/"+itoa(relayID), e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob deletes alice relay: status %d, want 404", status)
	}

	// Admin sees both targets and can bind Alice's target to their own key.
	status, m, _ = e.do("GET", "/api/v1/relays", e.adminTok, nil)
	if status != http.StatusOK || len(m["relays"].([]any)) != 2 {
		t.Fatalf("admin library = %v", m)
	}
	adminKey := createKey(t, e, e.adminTok, map[string]any{"app_name": "live", "stream_key": "admin_key_1", "title": "Admin Key"})
	adminKeyID := int64(num(t, adminKey, "id"))
	status, m, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(adminKeyID)+"/relays/"+itoa(relayID), e.adminTok, nil)
	if status != http.StatusOK {
		t.Fatalf("admin binds alice relay: status %d body %v", status, m)
	}
	if ids := boundIDs(m["relay"].(map[string]any)); len(ids) != 3 || ids[0] != k1ID || ids[1] != k2ID || ids[2] != adminKeyID {
		t.Fatalf("bound ids after admin bind = %v", ids)
	}
	// A relay created by an admin on Alice's key belongs to Alice's library.
	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.adminTok, map[string]any{
		"platform": "twitch", "name": "Admin-made", "rtmp_url": "rtmp://live.twitch.tv/app", "stream_secret": "twitch-secret-9999",
	})
	if status != http.StatusCreated {
		t.Fatalf("admin creates relay on alice key: status %d body %v", status, m)
	}
	adminMade := m["relay"].(map[string]any)
	adminMadeID := int64(num(t, adminMade, "id"))
	if numI(t, adminMade, "user_id") != e.alice.ID {
		t.Fatalf("admin-made relay owner = %v, want alice", adminMade["user_id"])
	}

	// Editing the shared target updates the view on every bound key.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID), e.aliceTok, map[string]any{"name": "Shared YT Renamed"})
	if status != http.StatusOK || m["relay"].(map[string]any)["name"] != "Shared YT Renamed" {
		t.Fatalf("update shared relay: status %d body %v", status, m)
	}
	_, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays", e.aliceTok, nil)
	if m["relays"].([]any)[0].(map[string]any)["name"] != "Shared YT Renamed" {
		t.Fatalf("k2 relays after shared edit = %v", m["relays"])
	}

	// Unbind from k1 only: k1 keeps its other relay, k2 keeps the shared target.
	status, m, _ = e.do("DELETE", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID), e.aliceTok, nil)
	if status != http.StatusOK || m["ok"] != true {
		t.Fatalf("unbind k1: status %d body %v", status, m)
	}
	if status, _, _ := e.do("DELETE", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusNotFound {
		t.Fatalf("second unbind status = %d, want 404", status)
	}
	_, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, nil)
	if list := m["relays"].([]any); len(list) != 1 || int64(num(t, list[0].(map[string]any), "id")) != adminMadeID {
		t.Fatalf("k1 relays after unbind = %v", list)
	}
	_, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays", e.aliceTok, nil)
	if list := m["relays"].([]any); len(list) != 1 || int64(num(t, list[0].(map[string]any), "id")) != relayID {
		t.Fatalf("k2 relays after unbind = %v", list)
	}
	// Target stays in the library, now bound only to k2 and admin's key.
	_, m, _ = e.do("GET", "/api/v1/relays", e.aliceTok, nil)
	var libRelay map[string]any
	for _, rv := range m["relays"].([]any) {
		rm := rv.(map[string]any)
		if int64(num(t, rm, "id")) == relayID {
			libRelay = rm
		}
	}
	if libRelay == nil {
		t.Fatalf("unbound shared target missing from library: %v", m["relays"])
	}
	if ids := boundIDs(libRelay); len(ids) != 2 || ids[0] != k2ID || ids[1] != adminKeyID {
		t.Fatalf("library bound ids = %v, want [%d %d]", ids, k2ID, adminKeyID)
	}

	// Deleting the shared target removes it from every key and the library.
	if status, _, _ := e.do("DELETE", "/api/v1/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("delete shared relay: status %d", status)
	}
	_, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays", e.aliceTok, nil)
	if len(m["relays"].([]any)) != 0 {
		t.Fatalf("k2 relays after delete = %v", m["relays"])
	}
	_, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(adminKeyID)+"/relays", e.adminTok, nil)
	if len(m["relays"].([]any)) != 0 {
		t.Fatalf("admin key relays after delete = %v", m["relays"])
	}
	if status, _, _ := e.do("DELETE", "/api/v1/relays/"+itoa(adminMadeID), e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob deletes alice relay: status %d, want 404", status)
	}
}

func TestSharedRelayLiveHotSync(t *testing.T) {
	e := newTestEnv(t)
	mock := newMockTarget(t)
	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_hot_1", "title": "Hot 1"})
	k2 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_hot_2", "title": "Hot 2"})
	k1ID, k2ID := int64(num(t, k1, "id")), int64(num(t, k2, "id"))
	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Shared Live", "rtmp_url": "rtmp://" + mock.addr + "/live", "stream_secret": "mockShared", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create shared relay: status %d body %v", status, m)
	}
	relayID := int64(num(t, m["relay"].(map[string]any), "id"))
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("bind k2: status %d", status)
	}

	// Register two simultaneous publishers, one per bound key, and start relay
	// sessions exactly like the ingest lifecycle does.
	stream1, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k1ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_hot_1", Title: "Hot 1", RemoteAddr: "127.0.0.1:5001"}, func() {})
	stream2, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k2ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_hot_2", Title: "Hot 2", RemoteAddr: "127.0.0.1:5002"}, func() {})
	defer func() {
		e.relays.StopStream(stream1)
		e.relays.StopStream(stream2)
		e.hub.Unregister(stream1)
		e.hub.Unregister(stream2)
	}()
	seedMedia := func(s *rtmp.Stream) {
		meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(1280), "height": float64(720), "videocodecid": float64(7), "audiocodecid": float64(10)})
		e.hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
		e.hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}, IsSeqHeader: true})
		e.hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgAudio, Payload: []byte{0xAF, 0x00, 0x12, 0x10}, IsSeqHeader: true})
		e.hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: append([]byte{0x27, 0x01, 0x00, 0x00, 0x00}, bytes.Repeat([]byte{0x11}, 500)...)})
	}
	seedMedia(stream1)
	seedMedia(stream2)
	startSession := func(s *rtmp.Stream, keyID int64) {
		e.relays.StartStream(s, func() []rtmp.RelayTargetConfig {
			return []rtmp.RelayTargetConfig{{
				ID: relayID, StreamKeyID: keyID, Platform: "youtube", Name: "Shared Live",
				RTMPURL: "rtmp://" + mock.addr + "/live", StreamSecret: "mockShared", Enabled: true,
			}}
		})
	}
	startSession(stream1, k1ID)
	startSession(stream2, k2ID)
	// A shared target runs one worker at a time: the earlier live key is
	// elected owner and the other bound live key waits on standby.
	waitUntil(t, 3*time.Second, "k1 elected owner, k2 on standby", func() bool {
		return relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateConnected &&
			relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateStandby
	})

	// Disabling the shared target hot-stops the owner worker and clears the
	// standby marker on the other live key.
	if status, _, _ := e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/toggle", e.aliceTok, map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatalf("toggle off status = %d", status)
	}
	waitUntil(t, 2*time.Second, "workers and standby cleared on both keys", func() bool {
		return len(e.relays.Snapshot(k1ID)) == 0 && len(e.relays.Snapshot(k2ID)) == 0
	})
	// Re-enabling re-elects the earlier live key as owner and puts the other
	// back on standby.
	if status, _, _ := e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/toggle", e.aliceTok, map[string]any{"enabled": true}); status != http.StatusOK {
		t.Fatalf("toggle on status = %d", status)
	}
	waitUntil(t, 3*time.Second, "owner re-elected and other key on standby", func() bool {
		return relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateConnected &&
			relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateStandby
	})
	// Restart applies to the active owner worker of the shared target.
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/restart", e.aliceTok, nil)
	if status != http.StatusOK || m["restarted"] != true {
		t.Fatalf("restart shared relay: status %d body %v", status, m)
	}
	// Unbinding the owner key removes its session and promotes the standby key.
	if status, _, _ := e.do("DELETE", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("unbind k1 status = %d", status)
	}
	waitUntil(t, 3*time.Second, "k1 removed and k2 promoted", func() bool {
		return len(e.relays.Snapshot(k1ID)) == 0 && relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateConnected
	})
	_, m, _ = e.do("GET", "/api/v1/streams", e.aliceTok, nil)
	for _, sv := range m["streams"].([]any) {
		sm := sv.(map[string]any)
		relays := sm["relays"].([]any)
		if int64(num(t, sm, "stream_key_id")) == k1ID && len(relays) != 0 {
			t.Fatalf("k1 live relays after unbind = %v", relays)
		}
		if int64(num(t, sm, "stream_key_id")) == k2ID && len(relays) != 1 {
			t.Fatalf("k2 live relays after k1 unbind = %v", relays)
		}
	}
	// Re-binding to k1 while live adds it back on standby: k2 keeps ownership
	// until it ends.
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("re-bind k1 status = %d", status)
	}
	waitUntil(t, 3*time.Second, "k1 re-added on standby while k2 owns", func() bool {
		return relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateStandby &&
			relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateConnected
	})
	// Deleting the shared target stops workers on both keys.
	if status, _, _ := e.do("DELETE", "/api/v1/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("delete shared relay status = %d", status)
	}
	waitUntil(t, 2*time.Second, "workers stopped after delete", func() bool {
		return len(e.relays.Snapshot(k1ID)) == 0 && len(e.relays.Snapshot(k2ID)) == 0
	})
}

func TestAuthCSRFAndTokenHardening(t *testing.T) {
	e := newTestEnv(t)
	hash, _ := auth.HashPassword("carolpass1")

	// Query-string tokens are rejected on ordinary REST routes.
	if status, _, _ := e.do("GET", "/api/v1/streams?token="+e.aliceTok, "", nil); status != http.StatusUnauthorized {
		t.Fatalf("query token on REST route: status %d, want 401", status)
	}

	// Login rejects cross-site form posts and non-JSON content types.
	rawLogin := func(headers map[string]string, body string) int {
		req, err := http.NewRequest("POST", e.srv.URL+"/api/v1/auth/login", strings.NewReader(body))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("login request: %v", err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	const goodLogin = `{"username":"alice","password":"password123"}`
	csrfCases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"text/plain form", map[string]string{"Content-Type": "text/plain"}, http.StatusForbidden},
		{"missing content type", map[string]string{}, http.StatusForbidden},
		{"cross origin", map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example"}, http.StatusForbidden},
		{"cross referer", map[string]string{"Content-Type": "application/json", "Referer": "https://evil.example/page"}, http.StatusForbidden},
		{"cross site fetch", map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same origin json", map[string]string{"Content-Type": "application/json", "Origin": e.srv.URL, "Sec-Fetch-Site": "same-origin"}, http.StatusOK},
	}
	for _, tc := range csrfCases {
		if code := rawLogin(tc.headers, goodLogin); code != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, code, tc.want)
		}
	}

	// Logout revokes previously issued tokens.
	if status, _, _ := e.do("POST", "/api/v1/auth/logout", e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("logout: status %d, want 200", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/auth/me", e.aliceTok, nil); status != http.StatusUnauthorized {
		t.Fatalf("token after logout: status %d, want 401", status)
	}

	// Password reset revokes tokens issued before the reset.
	carol := mustCreateUser(t, e.db, "carol", hash, db.RoleUser)
	carolTok, _ := e.tokens.Generate(carol)
	if status, _, _ := e.do("GET", "/api/v1/auth/me", carolTok, nil); status != http.StatusOK {
		t.Fatalf("carol token before reset: status %d, want 200", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/users/"+itoa(carol.ID), e.adminTok, map[string]any{"password": "carolnewpass"}); status != http.StatusOK {
		t.Fatalf("reset carol password: status %d, want 200", status)
	}
	if status, _, _ := e.do("GET", "/api/v1/auth/me", carolTok, nil); status != http.StatusUnauthorized {
		t.Fatalf("carol token after password reset: status %d, want 401", status)
	}
}

func TestLoginRateLimit(t *testing.T) {
	e := newTestEnv(t)
	login := func(username, password string) (int, http.Header) {
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		resp, err := http.Post(e.srv.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("login request: %v", err)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header
	}
	for i := 0; i < loginMaxFailures; i++ {
		if code, _ := login("alice", "wrong-password"); code != http.StatusUnauthorized {
			t.Fatalf("failed login #%d: status %d, want 401", i+1, code)
		}
	}
	// Even the correct password is rejected while the lockout is active.
	code, hdr := login("alice", "password123")
	if code != http.StatusTooManyRequests {
		t.Fatalf("login during lockout: status %d, want 429", code)
	}
	if hdr.Get("Retry-After") == "" {
		t.Fatal("429 response missing Retry-After header")
	}
	// The client IP is locked as well, so another username is blocked too.
	if code, _ := login("bob", "password123"); code != http.StatusTooManyRequests {
		t.Fatalf("other user from locked IP: status %d, want 429", code)
	}
}

func TestAPIErrorsAndStrictJSON(t *testing.T) {
	e := newTestEnv(t)

	raw, resp := e.doRaw("GET", "/api/v1/does-not-exist", "", nil)
	var body map[string]string
	if resp.status != http.StatusNotFound || !strings.HasPrefix(resp.header.Get("Content-Type"), "application/json") ||
		json.Unmarshal(raw, &body) != nil || body["error"] == "" {
		t.Fatalf("unknown API route: status %d ct %q body %q", resp.status, resp.header.Get("Content-Type"), raw)
	}
	raw, resp = e.doRaw("GET", "/api/anything", "", nil)
	body = nil
	if resp.status != http.StatusNotFound || json.Unmarshal(raw, &body) != nil || body["error"] == "" {
		t.Fatalf("/api prefix not JSON 404: status %d body %q", resp.status, raw)
	}
	raw, resp = e.doRaw("DELETE", "/api/v1/auth/login", "", nil)
	body = nil
	if resp.status != http.StatusMethodNotAllowed || json.Unmarshal(raw, &body) != nil || body["error"] == "" {
		t.Fatalf("wrong method: status %d body %q", resp.status, raw)
	}
	if resp.header.Get("Allow") == "" {
		t.Fatal("405 response missing Allow header")
	}

	// Unknown JSON fields and trailing data are rejected.
	if status, _, _ := e.do("POST", "/api/v1/stream-keys", e.aliceTok, map[string]any{"app_name": "live", "bogus": true}); status != http.StatusBadRequest {
		t.Fatalf("unknown JSON field: status %d, want 400", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/stream-keys", e.aliceTok, `{"app_name":"live"}{"app_name":"two"}`); status != http.StatusBadRequest {
		t.Fatalf("trailing JSON data: status %d, want 400", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/stream-keys", e.aliceTok, map[string]any{"app_name": "live", "title": "ok"}); status != http.StatusCreated {
		t.Fatalf("valid create stream key: status %d, want 201", status)
	}
}

func TestRelayTargetValidationRejectsPrivateHosts(t *testing.T) {
	e := newTestEnv(t)
	// A strict router (the production default) refuses private relay targets.
	strict := NewRouter(Options{PublicDomain: "stream.test", RTMPEnabled: true, RTMPPort: 1935}, e.db, e.hub, e.relays, e.tokens)
	defer strict.Close()
	srv := httptest.NewServer(strict)
	defer srv.Close()

	post := func(path, token string, payload any) (int, map[string]any) {
		data, _ := json.Marshal(payload)
		req, err := http.NewRequest("POST", srv.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}

	key := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "title": "ssrf"})
	path := "/api/v1/stream-keys/" + itoa(int64(num(t, key, "id"))) + "/relays"
	blocked := []string{
		"rtmp://127.0.0.1/live/app",
		"rtmp://localhost/live/app",
		"rtmp://10.0.0.8/live/app",
		"rtmp://192.168.1.20/live/app",
		"rtmp://169.254.169.254/latest/meta-data",
		"rtmp://[::1]/live/app",
	}
	for i, u := range blocked {
		code, m := post(path, e.aliceTok, map[string]any{"platform": "custom", "name": "x", "rtmp_url": u, "stream_secret": "secret"})
		if code != http.StatusBadRequest {
			t.Errorf("private relay target #%d (%s): status %d body %v, want 400", i, u, code, m)
		}
	}
	code, m := post(path, e.aliceTok, map[string]any{"platform": "youtube", "name": "YT", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2", "stream_secret": "abcd-1234"})
	if code != http.StatusCreated {
		t.Fatalf("public relay target: status %d body %v, want 201", code, m)
	}
}

func TestFacebookPlatformAndOneTimeRelayAPI(t *testing.T) {
	e := newTestEnv(t)
	key := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_fb_key", "title": "FB"})
	keyID := int64(num(t, key, "id"))
	relaysPath := "/api/v1/stream-keys/" + itoa(keyID) + "/relays"

	// Unknown platform error lists facebook among the accepted values.
	status, m, _ := e.do("POST", relaysPath, e.aliceTok, map[string]any{
		"platform": "tiktok", "name": "x", "rtmp_url": "rtmp://h/app", "stream_secret": "secret",
	})
	if status != http.StatusBadRequest || !strings.Contains(m["error"].(string), "facebook") {
		t.Fatalf("unknown platform error: status %d body %v", status, m)
	}

	// The Facebook preset is accepted with its RTMPS ingest URL.
	status, m, _ = e.do("POST", relaysPath, e.aliceTok, map[string]any{
		"platform": "facebook", "name": "Facebook Live",
		"rtmp_url": "rtmps://live-api-s.facebook.com:443/rtmp/", "stream_secret": "FB-secret-1234",
	})
	if status != http.StatusCreated {
		t.Fatalf("create facebook relay: status %d body %v", status, m)
	}
	fb := m["relay"].(map[string]any)
	if fb["platform"] != "facebook" || fb["is_one_time"] != false || fb["state"] != "offline" || fb["stream_secret"] != "••••••••1234" {
		t.Fatalf("facebook relay view = %v", fb)
	}

	// Non-one-time relays still require a secret.
	status, _, _ = e.do("POST", relaysPath, e.aliceTok, map[string]any{
		"platform": "facebook", "name": "FB", "rtmp_url": "rtmps://live-api-s.facebook.com:443/rtmp/", "stream_secret": "",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("non-one-time empty secret: status %d, want 400", status)
	}

	// A one-time relay can be created with an empty secret and waits for its key.
	status, m, _ = e.do("POST", relaysPath, e.aliceTok, map[string]any{
		"platform": "facebook", "name": "FB One-time", "rtmp_url": "rtmps://live-api-s.facebook.com:443/rtmp/",
		"stream_secret": "", "is_one_time": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create one-time relay: status %d body %v", status, m)
	}
	ot := m["relay"].(map[string]any)
	otID := int64(num(t, ot, "id"))
	if ot["is_one_time"] != true || ot["stream_secret"] != "" || ot["state"] != "awaiting_secret" {
		t.Fatalf("one-time relay view = %v", ot)
	}
	status, m, _ = e.do("GET", "/api/v1/relays/"+itoa(otID)+"/secret", e.aliceTok, nil)
	if status != http.StatusOK || m["stream_secret"] != "" {
		t.Fatalf("reveal empty secret: status %d body %v", status, m)
	}
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(otID)+"/restart", e.aliceTok, nil)
	if status != http.StatusOK || m["restarted"] != false {
		t.Fatalf("restart awaiting relay: status %d body %v", status, m)
	}

	// While live, an enabled one-time target without a secret reports
	// awaiting_secret (no worker is started for it).
	stream, err := e.hub.Register(rtmp.PublishInfo{
		StreamKeyID: keyID, UserID: e.alice.ID, Username: "alice",
		App: key["app_name"].(string), StreamKey: key["stream_key"].(string), Title: "FB", RemoteAddr: "127.0.0.1:5555",
	}, func() {})
	if err != nil {
		t.Fatalf("hub.Register: %v", err)
	}
	e.relays.StartStream(stream, func() []rtmp.RelayTargetConfig {
		return []rtmp.RelayTargetConfig{{
			ID: otID, StreamKeyID: keyID, Platform: "facebook", Name: "FB One-time",
			RTMPURL: "rtmps://live-api-s.facebook.com:443/rtmp/", StreamSecret: "", Enabled: true,
		}}
	})
	var liveRelay map[string]any
	waitUntil(t, 3*time.Second, "awaiting_secret live relay in GET /streams", func() bool {
		st, body, _ := e.do("GET", "/api/v1/streams", e.aliceTok, nil)
		if st != http.StatusOK {
			return false
		}
		for _, item := range body["streams"].([]any) {
			for _, r := range item.(map[string]any)["relays"].([]any) {
				rm := r.(map[string]any)
				if int64(num(t, rm, "id")) == otID {
					liveRelay = rm
					return rm["state"] == "awaiting_secret"
				}
			}
		}
		return false
	})
	if liveRelay["is_one_time"] != true || liveRelay["stream_secret"] != "" {
		t.Fatalf("live awaiting relay = %v", liveRelay)
	}
	e.relays.StopStream(stream)
	e.hub.Unregister(stream)

	// Setting the key for this broadcast moves the relay out of awaiting_secret.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(otID), e.aliceTok, map[string]any{"stream_secret": "FB-ONE-5678"})
	if status != http.StatusOK {
		t.Fatalf("set one-time secret: status %d body %v", status, m)
	}
	ot = m["relay"].(map[string]any)
	if ot["stream_secret"] != "••••••••5678" || ot["state"] != "offline" || ot["is_one_time"] != true {
		t.Fatalf("one-time relay after secret = %v", ot)
	}
	// Editing other fields keeps the stored secret.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(otID), e.aliceTok, map[string]any{"name": "FB Renamed"})
	if status != http.StatusOK || m["relay"].(map[string]any)["stream_secret"] != "••••••••5678" {
		t.Fatalf("rename one-time relay: status %d body %v", status, m)
	}

	// A one-time target without a secret cannot be switched to persistent mode
	// unless a secret is supplied at the same time.
	status, m, _ = e.do("POST", relaysPath, e.aliceTok, map[string]any{
		"platform": "youtube", "name": "YT One-time", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2",
		"stream_secret": "", "is_one_time": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create empty one-time youtube: status %d body %v", status, m)
	}
	ytID := int64(num(t, m["relay"].(map[string]any), "id"))
	status, _, _ = e.do("PUT", "/api/v1/relays/"+itoa(ytID), e.aliceTok, map[string]any{"is_one_time": false})
	if status != http.StatusBadRequest {
		t.Fatalf("switch empty one-time to persistent: status %d, want 400", status)
	}
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(ytID), e.aliceTok, map[string]any{"is_one_time": false, "stream_secret": "persist-9999"})
	if status != http.StatusOK || m["relay"].(map[string]any)["is_one_time"] != false || m["relay"].(map[string]any)["stream_secret"] != "••••••••9999" {
		t.Fatalf("switch with secret: status %d body %v", status, m)
	}

	// List exposes is_one_time and the masked/empty secret per relay.
	status, m, _ = e.do("GET", relaysPath, e.aliceTok, nil)
	if status != http.StatusOK {
		t.Fatalf("list relays: status %d", status)
	}
	list := m["relays"].([]any)
	if len(list) != 3 {
		t.Fatalf("relays count = %d, want 3", len(list))
	}
	gotFB := list[0].(map[string]any)
	gotOT := list[1].(map[string]any)
	gotYT := list[2].(map[string]any)
	if gotFB["is_one_time"] != false || gotFB["stream_secret"] != "••••••••1234" {
		t.Fatalf("listed facebook relay = %v", gotFB)
	}
	if gotOT["is_one_time"] != true || gotOT["name"] != "FB Renamed" || gotOT["stream_secret"] != "••••••••5678" {
		t.Fatalf("listed one-time relay = %v", gotOT)
	}
	if gotYT["is_one_time"] != false || gotYT["stream_secret"] != "••••••••9999" {
		t.Fatalf("listed youtube relay = %v", gotYT)
	}
}

func TestServerInfoReportsLiveRTMPSState(t *testing.T) {
	e := newTestEnv(t)
	var active atomic.Bool
	rt := NewRouter(Options{
		PublicDomain: "stream.test", RTMPEnabled: false, RTMPPort: 1935,
		RTMPSEnabled: false, RTMPSPort: 1936, RTMPSActive: active.Load,
	}, e.db, e.hub, e.relays, e.tokens)
	defer rt.Close()
	srv := httptest.NewServer(rt)
	defer srv.Close()

	get := func() map[string]any {
		t.Helper()
		req, err := http.NewRequest("GET", srv.URL+"/api/v1/server-info", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+e.aliceTok)
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("GET server-info: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("server-info status %d", resp.StatusCode)
		}
		var m map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
			t.Fatalf("decode server-info: %v", err)
		}
		return m
	}
	m := get()
	if m["rtmp_enabled"] != false || m["rtmps_enabled"] != false {
		t.Fatalf("server-info before RTMPS active = %v", m)
	}
	if _, ok := m["rtmps_public_host"]; ok {
		t.Fatalf("server-info should omit rtmps_public_host when unset: %v", m)
	}
	if _, ok := m["rtmps_public_port"]; ok {
		t.Fatalf("server-info should omit rtmps_public_port when unset: %v", m)
	}
	active.Store(true)
	if m := get(); m["rtmps_enabled"] != true || m["rtmp_enabled"] != false {
		t.Fatalf("server-info after RTMPS active = %v", m)
	}
}

func TestServerInfoAdvertisesPublicRTMPSAddress(t *testing.T) {
	e := newTestEnv(t)
	rt := NewRouter(Options{
		PublicDomain: "stream.test", RTMPEnabled: false, RTMPPort: 1935,
		RTMPSEnabled: true, RTMPSPort: 1936,
		RTMPSPublicHost: "rtmp.stream.test", RTMPSPublicPort: 443,
	}, e.db, e.hub, e.relays, e.tokens)
	defer rt.Close()
	srv := httptest.NewServer(rt)
	defer srv.Close()

	req, err := http.NewRequest("GET", srv.URL+"/api/v1/server-info", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+e.aliceTok)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET server-info: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("server-info status %d", resp.StatusCode)
	}
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatalf("decode server-info: %v", err)
	}
	if m["rtmps_public_host"] != "rtmp.stream.test" || num(t, m, "rtmps_public_port") != 443 {
		t.Fatalf("server-info public RTMPS override = %v", m)
	}
	if m["rtmps_enabled"] != true || num(t, m, "rtmps_port") != 1936 || m["public_domain"] != "stream.test" {
		t.Fatalf("server-info base fields changed: %v", m)
	}
}

func TestRelayUpdateAndTogglePreserveClearedOneTimeSecret(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	key := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_ot_key", "title": "One-time"})
	keyID := int64(num(t, key, "id"))
	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(keyID)+"/relays", e.aliceTok, map[string]any{
		"platform": "facebook", "name": "FB One-time",
		"rtmp_url": "rtmps://live-api-s.facebook.com:443/rtmp/", "stream_secret": "ot-secret", "is_one_time": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create one-time relay: status %d body %v", status, m)
	}
	relayID := int64(num(t, m["relay"].(map[string]any), "id"))

	// Simulate the end-of-broadcast cleanup clearing the consumed secret.
	cleared, err := e.db.ClearOneTimeSecrets(ctx, keyID, map[int64]string{relayID: "ot-secret"}, nil)
	if err != nil || cleared != 1 {
		t.Fatalf("ClearOneTimeSecrets = %d err=%v, want 1", cleared, err)
	}

	// Renaming and toggling must not write the stale secret back.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID), e.aliceTok, map[string]any{"name": "FB Renamed"})
	if status != http.StatusOK || m["relay"].(map[string]any)["state"] != rtmp.RelayStateAwaitingSecret {
		t.Fatalf("rename one-time relay: status %d body %v", status, m)
	}
	got, err := e.db.GetRelayTarget(ctx, relayID)
	if err != nil || got.Name != "FB Renamed" || got.StreamSecret != "" {
		t.Fatalf("after rename target = %+v err=%v, want empty secret", got, err)
	}
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/toggle", e.aliceTok, map[string]any{"enabled": false})
	if status != http.StatusOK {
		t.Fatalf("toggle off: status %d body %v", status, m)
	}
	status, m, _ = e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/toggle", e.aliceTok, map[string]any{"enabled": true})
	if status != http.StatusOK {
		t.Fatalf("toggle on: status %d body %v", status, m)
	}
	got, err = e.db.GetRelayTarget(ctx, relayID)
	if err != nil || got.StreamSecret != "" {
		t.Fatalf("after toggle target = %+v err=%v, want empty secret", got, err)
	}

	// An explicit new secret is still written, and a later toggle keeps it.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID), e.aliceTok, map[string]any{"stream_secret": "ot-next"})
	if status != http.StatusOK {
		t.Fatalf("set new secret: status %d body %v", status, m)
	}
	if status, _, _ := e.do("POST", "/api/v1/relays/"+itoa(relayID)+"/toggle", e.aliceTok, map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatalf("toggle after rotate status = %d", status)
	}
	got, err = e.db.GetRelayTarget(ctx, relayID)
	if err != nil || got.StreamSecret != "ot-next" {
		t.Fatalf("after rotate+toggle target = %+v err=%v, want secret ot-next", got, err)
	}
}

func TestLiveRelayViewPrefersRuntimeAfterSecretCleared(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	key := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_runtime_key", "title": "Runtime"})
	keyID := int64(num(t, key, "id"))
	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(keyID)+"/relays", e.aliceTok, map[string]any{
		"platform": "custom", "name": "Shared OT",
		"rtmp_url": "rtmp://127.0.0.1:1/live", "stream_secret": "rt-secret", "is_one_time": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay: status %d body %v", status, m)
	}
	relayID := int64(num(t, m["relay"].(map[string]any), "id"))
	stream, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: keyID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_runtime_key", Title: "Runtime", RemoteAddr: "127.0.0.1:5566"}, func() {})
	defer func() {
		e.relays.StopStream(stream)
		e.hub.Unregister(stream)
	}()
	e.relays.StartStream(stream, func() []rtmp.RelayTargetConfig {
		return []rtmp.RelayTargetConfig{{
			ID: relayID, StreamKeyID: keyID, Platform: "custom", Name: "Shared OT",
			RTMPURL: "rtmp://127.0.0.1:1/live", StreamSecret: "rt-secret", Enabled: true,
		}}
	})
	waitUntil(t, 3*time.Second, "relay worker started", func() bool {
		return len(e.relays.Snapshot(keyID)) == 1
	})
	// The secret is cleared in the DB while a worker still exists (e.g. another
	// bound broadcast ended, or cleanup raced); the views must report the
	// running worker instead of awaiting_secret.
	if cleared, err := e.db.ClearOneTimeSecrets(ctx, keyID, map[int64]string{relayID: "rt-secret"}, nil); err != nil || cleared != 1 {
		t.Fatalf("ClearOneTimeSecrets = %d err=%v, want 1", cleared, err)
	}
	_, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(keyID)+"/relays", e.aliceTok, nil)
	rel := m["relays"].([]any)[0].(map[string]any)
	if st := rel["state"]; st == rtmp.RelayStateAwaitingSecret || st == rtmp.RelayStateOffline || st == rtmp.RelayStateDisabled {
		t.Fatalf("per-key relay state with live worker = %v", st)
	}
	_, m, _ = e.do("GET", "/api/v1/relays", e.aliceTok, nil)
	rel = m["relays"].([]any)[0].(map[string]any)
	if st := rel["state"]; st == rtmp.RelayStateAwaitingSecret || st == rtmp.RelayStateOffline || st == rtmp.RelayStateDisabled {
		t.Fatalf("library relay state with live worker = %v", st)
	}
}

func TestDeleteUserStopsSharedRelayOnOtherUsersLiveKey(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	aliceKey := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_shared_owner", "title": "Alice Key"})
	aliceKeyID := int64(num(t, aliceKey, "id"))
	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(aliceKeyID)+"/relays", e.aliceTok, map[string]any{
		"platform": "custom", "name": "Alice Relay",
		"rtmp_url": "rtmp://127.0.0.1:1/live", "stream_secret": "alice-secret",
	})
	if status != http.StatusCreated {
		t.Fatalf("create alice relay: status %d body %v", status, m)
	}
	relayID := int64(num(t, m["relay"].(map[string]any), "id"))
	adminKey := createKey(t, e, e.adminTok, map[string]any{"app_name": "live", "stream_key": "admin_bound_key", "title": "Admin Key"})
	adminKeyID := int64(num(t, adminKey, "id"))
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(adminKeyID)+"/relays/"+itoa(relayID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("bind alice relay to admin key: status %d", status)
	}

	stream, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: adminKeyID, UserID: e.admin.ID, Username: "admin", App: "live", StreamKey: "admin_bound_key", Title: "Admin Key", RemoteAddr: "127.0.0.1:5577"}, func() {})
	defer func() {
		e.relays.StopStream(stream)
		e.hub.Unregister(stream)
	}()
	e.relays.StartStream(stream, func() []rtmp.RelayTargetConfig {
		return []rtmp.RelayTargetConfig{{
			ID: relayID, StreamKeyID: adminKeyID, Platform: "custom", Name: "Alice Relay",
			RTMPURL: "rtmp://127.0.0.1:1/live", StreamSecret: "alice-secret", Enabled: true,
		}}
	})
	waitUntil(t, 3*time.Second, "worker started on admin key", func() bool {
		return len(e.relays.Snapshot(adminKeyID)) == 1
	})

	// Deleting Alice cascades her relay target and the binding to the admin's
	// key; the live worker on the admin's key must be stopped too.
	status, m, _ = e.do("DELETE", "/api/v1/users/"+itoa(e.alice.ID), e.adminTok, nil)
	if status != http.StatusOK {
		t.Fatalf("delete alice: status %d body %v", status, m)
	}
	waitUntil(t, 2*time.Second, "worker removed from admin key", func() bool {
		return len(e.relays.Snapshot(adminKeyID)) == 0
	})
	if _, err := e.db.GetRelayTarget(ctx, relayID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("alice relay survived user delete: %v", err)
	}
	_, m, _ = e.do("GET", "/api/v1/stream-keys/"+itoa(adminKeyID)+"/relays", e.adminTok, nil)
	if len(m["relays"].([]any)) != 0 {
		t.Fatalf("admin key relays after delete = %v", m["relays"])
	}
}

func TestStandaloneRelayCreateAndBatchBindings(t *testing.T) {
	e := newTestEnv(t)
	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_b1", "title": "Alice One"})
	k2 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_b2", "title": "Alice Two"})
	kb1 := createKey(t, e, e.bobTok, map[string]any{"app_name": "live", "stream_key": "bob_b1", "title": "Bob One"})
	kb2 := createKey(t, e, e.bobTok, map[string]any{"app_name": "live", "stream_key": "bob_b2", "title": "Bob Two"})
	k1ID, k2ID := int64(num(t, k1, "id")), int64(num(t, k2, "id"))
	kb1ID, kb2ID := int64(num(t, kb1, "id")), int64(num(t, kb2, "id"))

	boundIDs := func(relay map[string]any) []int64 {
		t.Helper()
		raw := relay["bound_stream_key_ids"].([]any)
		out := make([]int64, 0, len(raw))
		for _, v := range raw {
			out = append(out, int64(v.(float64)))
		}
		return out
	}

	// Alice creates a standalone target bound to k1.
	status, m, _ := e.do("POST", "/api/v1/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Standalone YT",
		"rtmp_url": "rtmp://a.rtmp.youtube.com/live2", "stream_secret": "yt-secret-abcd",
		"stream_key_ids": []int64{k1ID},
	})
	if status != http.StatusCreated {
		t.Fatalf("create standalone relay: status %d body %v", status, m)
	}
	relay := m["relay"].(map[string]any)
	relayID := int64(num(t, relay, "id"))
	if numI(t, relay, "user_id") != e.alice.ID {
		t.Fatalf("standalone relay owner = %v, want alice", relay["user_id"])
	}
	if ids := boundIDs(relay); len(ids) != 1 || ids[0] != k1ID {
		t.Fatalf("standalone relay bound ids = %v, want [%d]", ids, k1ID)
	}

	// Validation: unknown/foreign key, non-admin user_id, missing stream_key_ids on batch.
	if status, m, _ := e.do("POST", "/api/v1/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Bad Key", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2",
		"stream_secret": "abcd", "stream_key_ids": []int64{kb1ID},
	}); status != http.StatusNotFound {
		t.Fatalf("create with foreign key: status %d body %v, want 404", status, m)
	}
	if status, m, _ := e.do("POST", "/api/v1/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Bad Owner", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2",
		"stream_secret": "abcd", "user_id": e.bob.ID,
	}); status != http.StatusForbidden {
		t.Fatalf("non-admin user_id: status %d body %v, want 403", status, m)
	}
	if status, m, _ := e.do("POST", "/api/v1/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Bad Secret", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2",
	}); status != http.StatusBadRequest {
		t.Fatalf("missing secret non-one-time: status %d body %v, want 400", status, m)
	}

	// Admin creates a standalone unbound target owned by Bob, and one with no keys.
	status, m, _ = e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"platform": "custom", "name": "Bob Target", "rtmp_url": "rtmp://example.com/live",
		"stream_secret": "bob-secret", "user_id": e.bob.ID, "stream_key_ids": []int64{kb1ID},
	})
	if status != http.StatusCreated {
		t.Fatalf("admin create for bob: status %d body %v", status, m)
	}
	bobRelay := m["relay"].(map[string]any)
	bobRelayID := int64(num(t, bobRelay, "id"))
	if numI(t, bobRelay, "user_id") != e.bob.ID {
		t.Fatalf("admin-created owner = %v, want bob", bobRelay["user_id"])
	}
	status, m, _ = e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"platform": "custom", "name": "Unbound", "rtmp_url": "rtmp://example.com/live", "stream_secret": "s123",
	})
	if status != http.StatusCreated || len(boundIDs(m["relay"].(map[string]any))) != 0 {
		t.Fatalf("admin unbound create: status %d body %v", status, m)
	}
	unboundID := int64(num(t, m["relay"].(map[string]any), "id"))

	// Owner batch-updates keys.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.aliceTok, map[string]any{"stream_key_ids": []int64{k1ID, k2ID}})
	if status != http.StatusOK {
		t.Fatalf("batch bind k1,k2: status %d body %v", status, m)
	}
	if ids := boundIDs(m["relay"].(map[string]any)); len(ids) != 2 || ids[0] != k1ID || ids[1] != k2ID {
		t.Fatalf("bound after batch = %v, want [%d %d]", ids, k1ID, k2ID)
	}
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.aliceTok, map[string]any{"stream_key_ids": []int64{k2ID}})
	if status != http.StatusOK {
		t.Fatalf("batch bind k2 only: status %d body %v", status, m)
	}
	if ids := boundIDs(m["relay"].(map[string]any)); len(ids) != 1 || ids[0] != k2ID {
		t.Fatalf("bound after removing k1 = %v, want [%d]", ids, k2ID)
	}
	if status, m, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.aliceTok, map[string]any{"stream_key_ids": []int64{kb1ID}}); status != http.StatusNotFound {
		t.Fatalf("owner batch with foreign key: status %d body %v, want 404", status, m)
	}
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.aliceTok, map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("batch missing stream_key_ids: status %d, want 400", status)
	}

	// Admin binds Alice's target to Bob's key; Bob now sees it in GET /relays.
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(kb1ID)+"/relays/"+itoa(relayID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("admin bind to bob key: status %d", status)
	}
	_, m, _ = e.do("GET", "/api/v1/relays", e.bobTok, nil)
	var seenForeign map[string]any
	for _, rv := range m["relays"].([]any) {
		rm := rv.(map[string]any)
		if int64(num(t, rm, "id")) == relayID {
			seenForeign = rm
		}
	}
	if seenForeign == nil || numI(t, seenForeign, "user_id") != e.alice.ID {
		t.Fatalf("bob library missing foreign bound target: %v", m["relays"])
	}
	if ids := boundIDs(seenForeign); len(ids) != 2 || ids[0] != k2ID || ids[1] != kb1ID {
		t.Fatalf("foreign bound ids = %v, want [%d %d]", ids, k2ID, kb1ID)
	}

	// Bob (non-owner) cannot add keys, even his own, but can remove his own binding.
	if status, m, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.bobTok, map[string]any{"stream_key_ids": []int64{kb1ID, kb2ID}}); status != http.StatusForbidden {
		t.Fatalf("non-owner add key: status %d body %v, want 403", status, m)
	}
	if status, m, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.bobTok, map[string]any{"stream_key_ids": []int64{kb2ID}}); status != http.StatusForbidden {
		t.Fatalf("non-owner swap to unbound key: status %d body %v, want 403", status, m)
	}
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.bobTok, map[string]any{"stream_key_ids": []int64{}})
	if status != http.StatusOK {
		t.Fatalf("non-owner remove own binding: status %d body %v", status, m)
	}
	if ids := boundIDs(m["relay"].(map[string]any)); len(ids) != 1 || ids[0] != k2ID {
		t.Fatalf("bound after bob removal = %v, want [%d]", ids, k2ID)
	}
	_, m, _ = e.do("GET", "/api/v1/relays", e.bobTok, nil)
	for _, rv := range m["relays"].([]any) {
		if int64(num(t, rv.(map[string]any), "id")) == relayID {
			t.Fatalf("foreign target still visible after bob unbound own key: %v", m["relays"])
		}
	}
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.bobTok, map[string]any{"stream_key_ids": []int64{}}); status != http.StatusNotFound {
		t.Fatalf("batch on invisible foreign target: status %d, want 404", status)
	}

	// Admin re-binds kb1; Alice (non-admin owner) keeps admin's binding when
	// selecting her own keys; admin can then clear everything.
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(kb1ID)+"/relays/"+itoa(relayID), e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("admin re-bind kb1: status %d", status)
	}
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.aliceTok, map[string]any{"stream_key_ids": []int64{k1ID}})
	if status != http.StatusOK {
		t.Fatalf("owner select own keys: status %d body %v", status, m)
	}
	if ids := boundIDs(m["relay"].(map[string]any)); len(ids) != 2 || ids[0] != k1ID || ids[1] != kb1ID {
		t.Fatalf("owner-preserved bound ids = %v, want [%d %d]", ids, k1ID, kb1ID)
	}
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.adminTok, map[string]any{"stream_key_ids": []int64{}})
	if status != http.StatusOK {
		t.Fatalf("admin clear bindings: status %d body %v", status, m)
	}
	if ids := boundIDs(m["relay"].(map[string]any)); len(ids) != 0 {
		t.Fatalf("bound after admin clear = %v, want []", ids)
	}

	// Bob's own target can be batch-managed by Bob.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(bobRelayID)+"/stream-keys", e.bobTok, map[string]any{"stream_key_ids": []int64{kb1ID, kb2ID}})
	if status != http.StatusOK {
		t.Fatalf("bob bind own target: status %d body %v", status, m)
	}
	if ids := boundIDs(m["relay"].(map[string]any)); len(ids) != 2 || ids[0] != kb1ID || ids[1] != kb2ID {
		t.Fatalf("bob target bound ids = %v", ids)
	}
	// Bob cannot touch Alice's target by id when it is not visible at all.
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(unboundID)+"/stream-keys", e.bobTok, map[string]any{"stream_key_ids": []int64{}}); status != http.StatusNotFound {
		t.Fatalf("batch on admin target as bob: status %d, want 404", status)
	}
}

type recordingOneTimeTracker struct {
	mu    sync.Mutex
	calls []oneTimeCall
}

type oneTimeCall struct {
	keyID   int64
	relayID int64
	secret  string
}

func (r *recordingOneTimeTracker) TrackLiveOneTimeSecret(keyID, relayID int64, secret string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, oneTimeCall{keyID: keyID, relayID: relayID, secret: secret})
}

func (r *recordingOneTimeTracker) snapshot() []oneTimeCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]oneTimeCall(nil), r.calls...)
}

func TestLiveOneTimeTrackerNotifiedForMidBroadcastBindings(t *testing.T) {
	tracker := &recordingOneTimeTracker{}
	e := newTestEnvWith(t, func(o *Options) { o.LiveOneTimeTracker = tracker })
	k1 := createKey(t, e, e.adminTok, map[string]any{"app_name": "live", "stream_key": "track_key_1", "title": "Track K1"})
	k2 := createKey(t, e, e.adminTok, map[string]any{"app_name": "live", "stream_key": "track_key_2", "title": "Track K2"})
	k1ID := int64(num(t, k1, "id"))
	k2ID := int64(num(t, k2, "id"))

	// Standalone one-time target created with a secret bound to k1.
	status, m, _ := e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"platform": "facebook", "name": "FB Track",
		"rtmp_url": "rtmps://live-api-s.facebook.com:443/rtmp/", "stream_secret": "ot-track-secret",
		"is_one_time": true, "stream_key_ids": []int64{k1ID},
	})
	if status != http.StatusCreated {
		t.Fatalf("create one-time target: status %d body %v", status, m)
	}
	relayID := int64(num(t, m["relay"].(map[string]any), "id"))
	calls := tracker.snapshot()
	if len(calls) != 1 || calls[0].keyID != k1ID || calls[0].relayID != relayID || calls[0].secret != "ot-track-secret" {
		t.Fatalf("tracker calls after create = %+v, want one call for k1", calls)
	}

	// Batch-binding the target to k2 tracks the added key; re-applying the
	// same set adds nothing and is not recorded again.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.adminTok, map[string]any{"stream_key_ids": []int64{k1ID, k2ID}})
	if status != http.StatusOK {
		t.Fatalf("batch bind k2: status %d body %v", status, m)
	}
	calls = tracker.snapshot()
	if len(calls) != 2 || calls[1].keyID != k2ID || calls[1].relayID != relayID || calls[1].secret != "ot-track-secret" {
		t.Fatalf("tracker calls after batch bind = %+v, want k2 added", calls)
	}
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys", e.adminTok, map[string]any{"stream_key_ids": []int64{k1ID, k2ID}})
	if status != http.StatusOK {
		t.Fatalf("batch re-apply: status %d body %v", status, m)
	}
	if calls = tracker.snapshot(); len(calls) != 2 {
		t.Fatalf("tracker calls after no-op batch = %+v, want still 2", calls)
	}

	// Rotating the secret mid-broadcast notifies live bound keys, but the
	// lifecycle keeps the first snapshot entry so the next broadcast needs it.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID), e.adminTok, map[string]any{"stream_secret": "ot-track-rotated"})
	if status != http.StatusOK {
		t.Fatalf("rotate secret: status %d body %v", status, m)
	}
	calls = tracker.snapshot()
	if len(calls) != 4 {
		t.Fatalf("tracker calls after secret rotation = %+v, want 2 more for k1/k2", calls)
	}
	for _, c := range calls[2:] {
		if c.relayID != relayID || c.secret != "ot-track-rotated" || (c.keyID != k1ID && c.keyID != k2ID) {
			t.Fatalf("unexpected rotation tracker call %+v", c)
		}
	}

	// Non-one-time targets never notify the tracker.
	status, m, _ = e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"platform": "youtube", "name": "YT Track",
		"rtmp_url": "rtmp://a.rtmp.youtube.com/live2", "stream_secret": "yt-track-secret",
		"stream_key_ids": []int64{k1ID},
	})
	if status != http.StatusCreated {
		t.Fatalf("create regular target: status %d body %v", status, m)
	}
	if calls = tracker.snapshot(); len(calls) != 4 {
		t.Fatalf("tracker calls after regular target = %+v, want still 4", calls)
	}
}

func TestStreamViewReconnectingGraceState(t *testing.T) {
	e := newTestEnv(t)
	e.hub.SetGracePeriod(5 * time.Second)
	stream, _ := e.hub.Register(rtmp.PublishInfo{
		StreamKeyID: 1, UserID: e.admin.ID, Username: "admin", App: "live", StreamKey: "grace_key", Title: "Grace",
	}, func() {})
	t.Cleanup(func() {
		stream.MarkIntentionalStop()
		e.hub.KickStreamKey(1)
	})

	first := func() map[string]any {
		t.Helper()
		status, m, _ := e.do("GET", "/api/v1/streams", e.adminTok, nil)
		if status != http.StatusOK {
			t.Fatalf("GET streams: status %d body %v", status, m)
		}
		list, _ := m["streams"].([]any)
		if len(list) != 1 {
			t.Fatalf("streams = %v, want 1", m["streams"])
		}
		return list[0].(map[string]any)
	}

	live := first()
	if live["state"] != "live" {
		t.Fatalf("live state = %v, want live", live["state"])
	}
	if _, ok := live["grace_until"]; ok {
		t.Fatalf("live stream has grace_until: %v", live["grace_until"])
	}

	if !e.hub.BeginGrace(stream) {
		t.Fatal("BeginGrace returned false")
	}
	reconnecting := first()
	if reconnecting["state"] != "reconnecting" {
		t.Fatalf("grace state = %v, want reconnecting", reconnecting["state"])
	}
	raw, _ := reconnecting["grace_until"].(string)
	until, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || !until.After(time.Now().Add(-time.Second)) {
		t.Fatalf("grace_until = %q err=%v, want a future RFC3339 timestamp", raw, err)
	}

	// A reconnect resumes the same stream and the view returns to live.
	resumed, replaced := e.hub.Register(stream.Info(), func() {})
	if resumed != stream || replaced != nil {
		t.Fatalf("Register during grace = (%p, %p), want resumed", resumed, replaced)
	}
	back := first()
	if back["state"] != "live" {
		t.Fatalf("state after resume = %v, want live", back["state"])
	}
	if _, ok := back["grace_until"]; ok {
		t.Fatalf("resumed stream still has grace_until: %v", back["grace_until"])
	}
}

type graceRecordingTracker struct {
	mu        sync.Mutex
	router    *Router
	finalized []*rtmp.Stream
	lockHeld  bool
}

func (g *graceRecordingTracker) TrackLiveOneTimeSecret(keyID, relayID int64, secret string) {}

func (g *graceRecordingTracker) FinalizeKickedStream(s *rtmp.Stream) {
	locked := make(chan struct{})
	g.mu.Lock()
	rt := g.router
	g.finalized = append(g.finalized, s)
	g.mu.Unlock()
	go func() {
		unlock := rt.lockStreamKey(s.Info().StreamKeyID)
		close(locked)
		unlock()
	}()
	held := true
	select {
	case <-locked:
		held = false
	case <-time.After(100 * time.Millisecond):
	}
	g.mu.Lock()
	g.lockHeld = held
	g.mu.Unlock()
}

func TestKickGraceStreamFinalizesUnderKeyLock(t *testing.T) {
	tracker := &graceRecordingTracker{}
	e := newTestEnvWith(t, func(o *Options) { o.LiveOneTimeTracker = tracker })
	tracker.mu.Lock()
	tracker.router = e.router
	tracker.mu.Unlock()
	e.hub.SetGracePeriod(5 * time.Second)
	stream, _ := e.hub.Register(rtmp.PublishInfo{
		StreamKeyID: 42, UserID: e.admin.ID, Username: "admin", App: "live", StreamKey: "grace_kick", Title: "GK",
	}, func() {})
	if !e.hub.BeginGrace(stream) {
		t.Fatal("BeginGrace returned false")
	}
	sid := strconv.FormatUint(stream.ID, 10)
	status, m, _ := e.do("DELETE", "/api/v1/streams/"+sid, e.adminTok, nil)
	if status != http.StatusOK {
		t.Fatalf("DELETE stream: status %d body %v", status, m)
	}
	tracker.mu.Lock()
	finalized := append([]*rtmp.Stream(nil), tracker.finalized...)
	held := tracker.lockHeld
	tracker.mu.Unlock()
	if len(finalized) != 1 || finalized[0] != stream {
		t.Fatalf("finalized streams = %v, want the kicked grace stream", finalized)
	}
	if !held {
		t.Fatal("grace finalizer ran without holding the stream key lock")
	}
	if e.hub.Get("live", "grace_kick") != nil || stream.State() != rtmp.StreamStateEnded {
		t.Fatalf("kicked grace stream: inHub=%v state=%s", e.hub.Get("live", "grace_kick") != nil, stream.State())
	}
	// A reconnect after the kick registers a fresh stream that is never resumed
	// into the finalized one.
	fresh, replaced := e.hub.Register(stream.Info(), func() {})
	if fresh == stream || replaced != nil {
		t.Fatalf("Register after kick = (%p, %p), want a fresh stream", fresh, replaced)
	}
	e.hub.Unregister(fresh)
}

func TestRecordingStatusAndPerKeyToggle(t *testing.T) {
	e := newTestEnvWith(t, func(o *Options) { o.LiveOneTimeTracker = &recordingOneTimeTracker{} })
	dir := t.TempDir()
	rec := record.NewManager(e.hub, record.Options{Enabled: true, Dir: dir})
	e.router.recorder = rec
	t.Cleanup(func() { rec.Close() })

	status, m, _ := e.do("POST", "/api/v1/stream-keys", e.adminTok, map[string]any{"app_name": "live", "title": "Rec Key"})
	if status != http.StatusCreated {
		t.Fatalf("create stream key: status %d body %v", status, m)
	}
	keyObj := m["stream_key"].(map[string]any)
	keyID := int64(num(t, keyObj, "id"))
	if keyObj["record_enabled"] != true {
		t.Fatalf("new stream key record_enabled = %v, want true (default)", keyObj["record_enabled"])
	}
	secret := keyObj["stream_key"].(string)

	stream, _ := e.hub.Register(rtmp.PublishInfo{
		StreamKeyID: keyID, UserID: e.admin.ID, Username: "admin", App: "live", StreamKey: secret, Title: "Rec Key",
	}, func() {})
	t.Cleanup(func() { e.hub.Unregister(stream) })
	rec.Start(stream)
	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(640)})
	e.hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
	e.hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 100, Payload: []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11}, IsKeyFrame: true})

	streamRecording := func() map[string]any {
		t.Helper()
		status, m, _ := e.do("GET", "/api/v1/streams", e.adminTok, nil)
		if status != http.StatusOK {
			t.Fatalf("GET streams: status %d body %v", status, m)
		}
		list, _ := m["streams"].([]any)
		if len(list) != 1 {
			t.Fatalf("streams = %v, want 1", m["streams"])
		}
		view := list[0].(map[string]any)
		obj, _ := view["recording"].(map[string]any)
		return obj
	}
	deadline := time.Now().Add(2 * time.Second)
	var recObj map[string]any
	for {
		recObj = streamRecording()
		if recObj != nil && recObj["state"] == "recording" {
			// The filename is assigned by the writer goroutine once the file
			// is open; wait for both fields before asserting on the filename.
			if fn, _ := recObj["filename"].(string); fn != "" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("stream recording view = %v, want state recording", recObj)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fn, _ := recObj["filename"].(string); fn == "" || strings.Contains(fn, secret) {
		t.Fatalf("recording filename = %q, must be set and must not contain the stream key", fn)
	}

	status, info, _ := e.do("GET", "/api/v1/server-info", e.adminTok, nil)
	if status != http.StatusOK || info["record_enabled"] != true {
		t.Fatalf("server-info record_enabled = %v (status %d), want true", info["record_enabled"], status)
	}

	keyPath := "/api/v1/stream-keys/" + strconv.FormatInt(keyID, 10)
	// Turning recording off for the key finalizes the live recording at once.
	status, m, _ = e.do("PUT", keyPath, e.adminTok, map[string]any{"record_enabled": false})
	if status != http.StatusOK || m["stream_key"].(map[string]any)["record_enabled"] != false {
		t.Fatalf("disable recording: status %d body %v", status, m)
	}
	if obj := streamRecording(); obj != nil {
		t.Fatalf("recording still reported after per-key disable: %v", obj)
	}
	// Turning it back on restarts recording for the live stream.
	status, m, _ = e.do("PUT", keyPath, e.adminTok, map[string]any{"record_enabled": true})
	if status != http.StatusOK || m["stream_key"].(map[string]any)["record_enabled"] != true {
		t.Fatalf("enable recording: status %d body %v", status, m)
	}
	if _, ok := rec.Status(stream.ID); !ok {
		t.Fatal("recording did not restart after per-key enable on the live stream")
	}
	// The previous file was already created before the toggle; the new
	// recording creates its file asynchronously on its writer goroutine.
	deadline = time.Now().Add(2 * time.Second)
	for {
		entries, err := os.ReadDir(dir)
		if err == nil && len(entries) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("recordings after off/on toggle = %d (err %v), want 2 files", len(entries), err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestServerInfoRecordDisabledWithoutRecorder(t *testing.T) {
	e := newTestEnvWith(t, nil)
	status, info, _ := e.do("GET", "/api/v1/server-info", e.adminTok, nil)
	if status != http.StatusOK {
		t.Fatalf("server-info: status %d body %v", status, info)
	}
	if info["record_enabled"] != false {
		t.Fatalf("server-info record_enabled = %v, want false when no recorder is configured", info["record_enabled"])
	}
}

func TestStreamKeyRecordEnabledCreateUpdate(t *testing.T) {
	e := newTestEnvWith(t, nil)
	status, m, _ := e.do("POST", "/api/v1/stream-keys", e.adminTok, map[string]any{
		"app_name": "live", "title": "No Rec", "record_enabled": false,
	})
	if status != http.StatusCreated {
		t.Fatalf("create stream key: status %d body %v", status, m)
	}
	keyObj := m["stream_key"].(map[string]any)
	if keyObj["record_enabled"] != false {
		t.Fatalf("created record_enabled = %v, want false", keyObj["record_enabled"])
	}
	keyPath := "/api/v1/stream-keys/" + strconv.FormatInt(int64(num(t, keyObj, "id")), 10)

	// Updating an unrelated field must preserve record_enabled=false.
	status, m, _ = e.do("PUT", keyPath, e.adminTok, map[string]any{"title": "Renamed"})
	if status != http.StatusOK {
		t.Fatalf("update title: status %d body %v", status, m)
	}
	keyObj = m["stream_key"].(map[string]any)
	if keyObj["title"] != "Renamed" || keyObj["record_enabled"] != false {
		t.Fatalf("after title update = %v, want title Renamed and record_enabled false", keyObj)
	}

	status, m, _ = e.do("PUT", keyPath, e.adminTok, map[string]any{"record_enabled": true})
	if status != http.StatusOK || m["stream_key"].(map[string]any)["record_enabled"] != true {
		t.Fatalf("enable recording: status %d body %v", status, m)
	}

	// Creating without the field still defaults to recording enabled.
	status, m, _ = e.do("POST", "/api/v1/stream-keys", e.adminTok, map[string]any{"app_name": "live", "title": "Default"})
	if status != http.StatusCreated || m["stream_key"].(map[string]any)["record_enabled"] != true {
		t.Fatalf("default create: status %d body %v, want record_enabled true", status, m)
	}
}
