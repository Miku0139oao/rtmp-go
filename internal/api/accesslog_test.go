package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type accessLogResp struct {
	Entries []AccessEntry  `json:"entries"`
	Summary latencySummary `json:"summary"`
}

func TestAccessLogRingAndPercentiles(t *testing.T) {
	base := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := base
	l := newAccessLog(3, 5*time.Minute, 10)
	l.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	// Ring keeps only the newest max entries, returned newest first.
	for i := 1; i <= 5; i++ {
		l.record(AccessEntry{Method: "GET", Path: "/api/v1/x", Kind: "api", Status: 200, DurationMs: float64(i)})
	}
	recent := l.recent(10, "")
	if len(recent) != 3 {
		t.Fatalf("recent len = %d, want 3", len(recent))
	}
	if recent[0].DurationMs != 5 || recent[1].DurationMs != 4 || recent[2].DurationMs != 3 {
		t.Fatalf("recent order = %v", []float64{recent[0].DurationMs, recent[1].DurationMs, recent[2].DurationMs})
	}
	if recent[0].ID <= recent[1].ID || recent[1].ID <= recent[2].ID {
		t.Fatalf("ids not strictly decreasing: %d %d %d", recent[0].ID, recent[1].ID, recent[2].ID)
	}
	if recent[0].Time != base {
		t.Fatalf("time = %v, want %v", recent[0].Time, base)
	}
	// Filter by kind and clamp the limit.
	l.record(AccessEntry{Method: "GET", Path: "/live/a/••••••••wxyz.flv", Kind: "flv", Status: 200, DurationMs: 60000})
	if got := l.recent(10, "flv"); len(got) != 1 || got[0].Kind != "flv" {
		t.Fatalf("kind filter = %+v", got)
	}
	if got := l.recent(1, ""); len(got) != 1 || got[0].Kind != "flv" {
		t.Fatalf("limit=1 = %+v", got)
	}

	// Fresh log for percentile math: 10 API samples (1..10ms) with one 4xx and
	// one 5xx. Non-API kinds must be ignored.
	l = newAccessLog(50, 5*time.Minute, 10)
	l.now = func() time.Time { return now }
	statuses := []int{200, 200, 404, 200, 500, 200, 200, 200, 200, 200}
	for i := 1; i <= 10; i++ {
		l.record(AccessEntry{Kind: "api", Status: statuses[i-1], DurationMs: float64(i)})
	}
	l.record(AccessEntry{Kind: "flv", Status: 200, DurationMs: 90000})
	l.record(AccessEntry{Kind: "ws", Status: 101, DurationMs: 90000})
	sum := l.summary()
	if sum.WindowSeconds != 300 || sum.Requests != 10 {
		t.Fatalf("summary header = %+v", sum)
	}
	if sum.Errors4xx != 1 || sum.Errors5xx != 1 {
		t.Fatalf("summary errors = %+v", sum)
	}
	// Nearest-rank: p50 -> 5th value = 5, p95/p99 -> 10th value = 10.
	if sum.P50Ms != 5 || sum.P95Ms != 10 || sum.P99Ms != 10 || sum.AvgMs != 5.5 || sum.MaxMs != 10 {
		t.Fatalf("summary percentiles = %+v", sum)
	}

	// Samples older than the window disappear.
	now = base.Add(5*time.Minute + time.Second)
	sum = l.summary()
	if sum.Requests != 0 || sum.P50Ms != 0 || sum.P95Ms != 0 || sum.P99Ms != 0 || sum.MaxMs != 0 {
		t.Fatalf("expired summary = %+v", sum)
	}
	if got := l.recent(50, ""); len(got) != 12 {
		t.Fatalf("entries should survive latency expiry, got %d", len(got))
	}
}

func TestAccessLogSampleCapBoundaryAndConcurrency(t *testing.T) {
	base := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := base
	l := newAccessLog(50, 5*time.Minute, 5)
	l.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	// More samples than maxLatencySamples: the oldest are evicted, keeping the
	// newest 5 (durations 4..8 -> avg 6, max 8, p50 rank 3 -> 6).
	for i := 1; i <= 8; i++ {
		l.record(AccessEntry{Kind: "api", Status: 200, DurationMs: float64(i)})
	}
	sum := l.summary()
	if sum.Requests != 5 || sum.AvgMs != 6 || sum.MaxMs != 8 || sum.P50Ms != 6 {
		t.Fatalf("sample cap summary = %+v", sum)
	}

	// A sample exactly at the window boundary is still inside the window; one
	// nanosecond past it is not.
	l = newAccessLog(10, 5*time.Minute, 10)
	l.now = func() time.Time { return now }
	now = base
	l.record(AccessEntry{Kind: "api", Status: 200, DurationMs: 2})
	now = base.Add(5 * time.Minute)
	if got := l.summary(); got.Requests != 1 || got.P50Ms != 2 {
		t.Fatalf("boundary sample dropped early: %+v", got)
	}
	now = base.Add(5*time.Minute + time.Nanosecond)
	if got := l.summary(); got.Requests != 0 {
		t.Fatalf("boundary sample retained too long: %+v", got)
	}

	// Concurrent record/recent/summary must be race-free (run with -race).
	l = newAccessLog(64, 5*time.Minute, 128)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				l.record(AccessEntry{Kind: "api", Status: 200, DurationMs: float64(i)})
				if g%2 == 0 {
					_ = l.recent(10, "")
				} else {
					_ = l.summary()
				}
			}
		}(g)
	}
	wg.Wait()
	if got := l.recent(500, ""); len(got) != 64 {
		t.Fatalf("concurrent ring size = %d, want 64", len(got))
	}
	if got := l.summary(); got.Requests != 128 {
		t.Fatalf("concurrent latency samples = %d, want 128", got.Requests)
	}
}

func TestPercentileEdgeCases(t *testing.T) {
	if got := percentile(nil, 50); got != 0 {
		t.Fatalf("percentile(nil) = %v", got)
	}
	if got := percentile([]float64{4}, 95); got != 4 {
		t.Fatalf("single sample p95 = %v", got)
	}
	sorted := []float64{1, 2, 3, 4}
	if got := percentile(sorted, 50); got != 2 {
		t.Fatalf("p50 = %v, want 2", got)
	}
	if got := percentile(sorted, 95); got != 4 {
		t.Fatalf("p95 = %v, want 4", got)
	}
}

func TestSanitizeAccessPathAndQuery(t *testing.T) {
	pathCases := []struct{ in, want string }{
		{"/live/91live/sk_14ac77d837ecdce131933c22.flv", "/live/91live/••••••••3c22.flv"},
		{"/live/live/alice_live_key.flv", "/live/live/••••••••_key.flv"},
		{"/live/app/abcd.flv", "/live/app/••••••••.flv"},
		{"/live/app/sk_abcdef.flv", "/live/app/••••••••cdef.flv"},
		// Malformed and non-canonical /live/ paths must never fail open.
		{"/live/onlyapp", "/live/••••••••yapp"},
		{"/live/", "/live"},
		{"/live/sk_live_secret.flv", "/live/••••••••.flv"},
		{"//live/live/sk_14ac77d837ecdce131933c22.flv", "/live/live/••••••••3c22.flv"},
		{"/live//live/sk_14ac77d837ecdce131933c22.flv", "/live/live/••••••••3c22.flv"},
		{"/foo/../live/live/sk_14ac77d837ecdce131933c22.flv", "/live/live/••••••••3c22.flv"},
		{"/./live/app/sk_abcdef.flv", "/live/app/••••••••cdef.flv"},
		{"/api/v1/stream-keys", "/api/v1/stream-keys"},
		{"/", "/"},
		{"", ""},
	}
	for _, tc := range pathCases {
		if got := sanitizeAccessPath(tc.in); got != tc.want {
			t.Errorf("sanitizeAccessPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	queryCases := []struct{ in, want string }{
		{"", ""},
		{"token=secret", "token=***"},
		{"token=secret&x=1", "token=***&x=1"},
		{"x=1&TOKEN=secret&y=2", "x=1&TOKEN=***&y=2"},
		{"access_token=abc", "access_token=***"},
		{"foo=bar", "foo=bar"},
		// Percent-encoded parameter names are decoded by net/url's Query()
		// (and therefore by auth) so they must be matched here too.
		{"%74oken=secret", "%74oken=***"},
		{"x=1&%54OKEN=secret", "x=1&%54OKEN=***"},
		{"access%5Ftoken=abc", "access%5Ftoken=***"},
		{"token=a&token=b&", "token=***&token=***"},
		{"token", "token=***"},
		{"=x", "=x"},
		// Invalid escape: auth ignores the pair, value is kept as-is.
		{"%zz=1", "%zz=1"},
	}
	for _, tc := range queryCases {
		if got := sanitizeAccessQuery(tc.in); got != tc.want {
			t.Errorf("sanitizeAccessQuery(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSanitizeAccessControlsAndTruncate(t *testing.T) {
	if got := sanitizeAccessControls("plain/path"); got != "plain/path" {
		t.Fatalf("plain changed: %q", got)
	}
	if got := sanitizeAccessControls("a\nb\r\x1bc\x7f"); got != `a\x0ab\x0d\x1bc\x7f` {
		t.Fatalf("control escaping = %q", got)
	}
	if got := sanitizeAccessControls("café/中文"); got != "café/中文" {
		t.Fatalf("unicode changed: %q", got)
	}

	if got := truncateAccessString("short", 16); got != "short" {
		t.Fatalf("short truncation = %q", got)
	}
	if got := truncateAccessString("abcdef", 3); got != "abc…" {
		t.Fatalf("ascii truncation = %q", got)
	}
	// Multi-byte runes are never split: "••" is 6 bytes, so a 4-byte cap keeps
	// one bullet.
	if got := truncateAccessString("••••", 4); got != "•…" {
		t.Fatalf("multibyte truncation = %q", got)
	}
	if got := truncateAccessString("••••", 2); got != "…" {
		t.Fatalf("multibyte truncation below rune width = %q", got)
	}
	if got := truncateAccessString("abcdef", 1); len(got) > 1+len("…") {
		t.Fatalf("truncation too long: %q", got)
	}
}

func TestAccessLogEndpointAuthAndFilter(t *testing.T) {
	e := newTestEnv(t)

	// Auth: anonymous 401, non-admin 403.
	if code, _, _ := e.do("GET", "/api/v1/access-log", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous access-log status = %d, want 401", code)
	}
	if code, _, _ := e.do("GET", "/api/v1/access-log", e.aliceTok, nil); code != http.StatusForbidden {
		t.Fatalf("non-admin access-log status = %d, want 403", code)
	}
	// Validation.
	for _, q := range []string{"limit=0", "limit=501", "limit=abc", "kind=bogus"} {
		if code, _, _ := e.do("GET", "/api/v1/access-log?"+q, e.adminTok, nil); code != http.StatusBadRequest {
			t.Fatalf("access-log?%s status = %d, want 400", q, code)
		}
	}

	// An authenticated API call is recorded with the username.
	if code, _, _ := e.do("GET", "/api/v1/stream-keys", e.aliceTok, nil); code != http.StatusOK {
		t.Fatalf("alice list keys status = %d", code)
	}
	// A successful password login records the username that logged in.
	if code, _, _ := e.do("POST", "/api/v1/auth/login", "", map[string]string{"username": "alice", "password": "password123"}); code != http.StatusOK {
		t.Fatalf("alice login status = %d", code)
	}
	// An FLV request with ?token= is recorded masked and with the token redacted.
	flvURL := "/live/live/alice_live_key.flv?token=" + e.aliceTok + "&foo=1"
	if code, _, _ := e.do("GET", flvURL, "", nil); code != http.StatusNotFound {
		t.Fatalf("flv not-live status = %d, want 404", code)
	}
	// An unauthenticated FLV request (fresh client, no session cookie) keeps the
	// key masked and the bad token redacted.
	unauthResp, err := http.Get(e.srv.URL + "/live/live/super_secret_key_123.flv?token=secret-token")
	if err != nil {
		t.Fatalf("flv unauth GET: %v", err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("flv unauth status = %d, want 401", unauthResp.StatusCode)
	}

	var resp accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?limit=50", e.adminTok, nil, &resp); code != http.StatusOK {
		t.Fatalf("admin access-log status = %d", code)
	}
	if resp.Summary.WindowSeconds != 300 || resp.Summary.Requests < 3 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
	if len(resp.Entries) < 4 {
		t.Fatalf("entries = %d, want >= 4", len(resp.Entries))
	}
	var sawAPI, sawLogin, sawFLVMasked, sawFLVAuth, sawFLVUnauth, saw401, saw403 bool
	for i, en := range resp.Entries {
		if i > 0 && en.ID >= resp.Entries[i-1].ID {
			t.Fatalf("entries not newest-first at %d: %d >= %d", i, en.ID, resp.Entries[i-1].ID)
		}
		if strings.Contains(en.Path, "alice_live_key") || strings.Contains(en.Path, "super_secret_key") {
			t.Fatalf("access log leaked a full stream key: %+v", en)
		}
		if strings.Contains(en.Query, e.aliceTok) || strings.Contains(en.Query, "secret-token") {
			t.Fatalf("access log leaked a query token: %+v", en)
		}
		switch {
		case en.Method == "GET" && en.Path == "/api/v1/stream-keys" && en.User == "alice" && en.Kind == "api" && en.Status == 200:
			sawAPI = true
			if en.DurationMs < 0 || en.IP == "" {
				t.Fatalf("bad api entry: %+v", en)
			}
			if en.Bytes <= 0 {
				t.Fatalf("api entry bytes = %d, want > 0", en.Bytes)
			}
		case en.Path == "/api/v1/access-log" && en.Method == "GET" && en.Status == http.StatusUnauthorized:
			if en.User != "" || en.Kind != "api" {
				t.Fatalf("anonymous 401 entry = %+v", en)
			}
			saw401 = true
		case en.Path == "/api/v1/access-log" && en.Method == "GET" && en.Status == http.StatusForbidden:
			if en.User != "alice" || en.Kind != "api" {
				t.Fatalf("alice 403 entry = %+v", en)
			}
			saw403 = true
		case en.Path == "/api/v1/auth/login" && en.Method == "POST":
			if en.User != "alice" || en.Status != 200 {
				t.Fatalf("login entry = %+v", en)
			}
			sawLogin = true
		case en.Path == "/live/live/••••••••_key.flv" && en.Kind == "flv":
			sawFLVMasked = true
			if en.User != "alice" || en.Query != "token=***&foo=1" || en.Status != 404 {
				t.Fatalf("masked flv entry = %+v", en)
			}
		case en.Path == "/live/live/••••••••_123.flv":
			sawFLVUnauth = true
			if en.User != "" || en.Query != "token=***" || en.Status != 401 {
				t.Fatalf("unauth flv entry = %+v", en)
			}
		}
		if en.Path == "/api/v1/access-log" {
			sawFLVAuth = true
		}
	}
	if !sawAPI || !sawLogin || !sawFLVMasked || !sawFLVUnauth || !sawFLVAuth || !saw401 || !saw403 {
		t.Fatalf("missing entries: api=%v login=%v flvmasked=%v flvunauth=%v accesslog=%v 401=%v 403=%v",
			sawAPI, sawLogin, sawFLVMasked, sawFLVUnauth, sawFLVAuth, saw401, saw403)
	}

	// kind filter.
	var flvResp accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?kind=flv", e.adminTok, nil, &flvResp); code != http.StatusOK {
		t.Fatalf("flv filter status = %d", code)
	}
	if len(flvResp.Entries) < 2 {
		t.Fatalf("flv filter entries = %d", len(flvResp.Entries))
	}
	var sawAdminAccessLog bool
	for _, en := range flvResp.Entries {
		if en.Kind != "flv" {
			t.Fatalf("kind filter returned %q", en.Kind)
		}
	}
	// The second access-log call sees the first successful (admin) access-log
	// request recorded as kind=api with the admin username.
	var secondResp accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?kind=api&limit=500", e.adminTok, nil, &secondResp); code != http.StatusOK {
		t.Fatalf("second access-log status = %d", code)
	}
	for _, en := range secondResp.Entries {
		if en.Path == "/api/v1/access-log" && en.Status == http.StatusOK && en.User == "admin" {
			sawAdminAccessLog = true
		}
	}
	if !sawAdminAccessLog {
		t.Fatal("successful admin access-log request not recorded")
	}
	// Filter is applied before limit: newest entries are API calls, but
	// kind=flv&limit=1 must still return the newest FLV entry.
	var flvLim accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?kind=flv&limit=1", e.adminTok, nil, &flvLim); code != http.StatusOK {
		t.Fatalf("kind=flv&limit=1 status = %d", code)
	}
	if len(flvLim.Entries) != 1 || flvLim.Entries[0].Kind != "flv" {
		t.Fatalf("kind=flv&limit=1 = %+v", flvLim.Entries)
	}
	// limit is respected.
	var limResp accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?limit=1", e.adminTok, nil, &limResp); code != http.StatusOK {
		t.Fatalf("limit=1 status = %d", code)
	}
	if len(limResp.Entries) != 1 {
		t.Fatalf("limit=1 returned %d entries", len(limResp.Entries))
	}

	// Static asset requests surface through kind=asset.
	if code, _, _ := e.do("GET", "/", "", nil); code != http.StatusOK {
		t.Fatalf("GET / status = %d", code)
	}
	var assetResp accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?kind=asset&limit=10", e.adminTok, nil, &assetResp); code != http.StatusOK {
		t.Fatalf("kind=asset status = %d", code)
	}
	if len(assetResp.Entries) != 1 || assetResp.Entries[0].Path != "/" || assetResp.Entries[0].Kind != "asset" {
		t.Fatalf("kind=asset entries = %+v", assetResp.Entries)
	}

	// Default view is capped at 100 entries; kind=api returns only API calls.
	for i := 0; i < 105; i++ {
		if code, _, _ := e.do("GET", "/api/v1/server-info", e.adminTok, nil); code != http.StatusOK {
			t.Fatalf("server-info status = %d", code)
		}
	}
	var defResp accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log", e.adminTok, nil, &defResp); code != http.StatusOK {
		t.Fatalf("default access-log status = %d", code)
	}
	if len(defResp.Entries) != accessLogDefaultLimit {
		t.Fatalf("default limit returned %d entries, want %d", len(defResp.Entries), accessLogDefaultLimit)
	}
	var apiResp accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?kind=api&limit=500", e.adminTok, nil, &apiResp); code != http.StatusOK {
		t.Fatalf("kind=api status = %d", code)
	}
	if len(apiResp.Entries) < 105 {
		t.Fatalf("kind=api entries = %d, want >= 105", len(apiResp.Entries))
	}
	for _, en := range apiResp.Entries {
		if en.Kind != "api" {
			t.Fatalf("kind=api returned %q (%s)", en.Kind, en.Path)
		}
	}

	// Logout is attributed to the user who logged out (last: revokes alice's token).
	if code, _, _ := e.do("POST", "/api/v1/auth/logout", e.aliceTok, nil); code != http.StatusOK {
		t.Fatalf("alice logout status = %d", code)
	}
	var logoutResp accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?limit=5", e.adminTok, nil, &logoutResp); code != http.StatusOK {
		t.Fatalf("access-log after logout status = %d", code)
	}
	var sawLogout bool
	for _, en := range logoutResp.Entries {
		if en.Path == "/api/v1/auth/logout" && en.Method == "POST" && en.Status == 200 && en.User == "alice" {
			sawLogout = true
		}
	}
	if !sawLogout {
		t.Fatalf("logout entry not attributed to alice: %+v", logoutResp.Entries)
	}
}

func TestAccessLogEmptyResponseShapeAndRecorder(t *testing.T) {
	e := newTestEnv(t)
	// The very first access-log request is answered before it is recorded, so
	// the ring is empty: entries must encode as [] (not null) with zero summary.
	raw, resp := e.doRaw("GET", "/api/v1/access-log", e.adminTok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("empty access-log status = %d", resp.status)
	}
	var out struct {
		Entries json.RawMessage `json:"entries"`
		Summary latencySummary  `json:"summary"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode empty access-log: %v (%s)", err, raw)
	}
	if string(out.Entries) != "[]" {
		t.Fatalf("empty entries = %s, want []", out.Entries)
	}
	if out.Summary.WindowSeconds != 300 || out.Summary.Requests != 0 || out.Summary.P50Ms != 0 {
		t.Fatalf("empty summary = %+v", out.Summary)
	}

	// Flush before WriteHeader commits 200; a later WriteHeader must not change
	// the logged status.
	r1 := newAccessRecorder(httptest.NewRecorder())
	r1.Flush()
	r1.WriteHeader(http.StatusInternalServerError)
	if r1.status != http.StatusOK {
		t.Fatalf("status after Flush+500 = %d, want 200", r1.status)
	}
	// Repeated WriteHeader calls keep the first status and only forward once.
	rec2 := httptest.NewRecorder()
	r2 := newAccessRecorder(rec2)
	r2.WriteHeader(http.StatusCreated)
	r2.WriteHeader(http.StatusTeapot)
	if r2.status != http.StatusCreated || rec2.Code != http.StatusCreated {
		t.Fatalf("repeated WriteHeader: status=%d underlying=%d", r2.status, rec2.Code)
	}
	// Write implies 200 and counts bytes.
	r3 := newAccessRecorder(httptest.NewRecorder())
	if n, err := r3.Write([]byte("hello")); err != nil || n != 5 || r3.bytes != 5 || r3.status != http.StatusOK {
		t.Fatalf("Write tracking: n=%d err=%v bytes=%d status=%d", n, err, r3.bytes, r3.status)
	}
}

func TestAccessLogSanitizationAndBounds(t *testing.T) {
	e := newTestEnv(t)

	// Failed WebSocket handshake (no Upgrade headers) must be recorded as an
	// API error so it counts in the latency summary rather than as a session.
	if code, _, _ := e.do("GET", "/api/v1/ws", e.adminTok, nil); code != http.StatusBadRequest {
		t.Fatalf("plain GET /api/v1/ws status = %d, want 400", code)
	}

	// Percent-encoded token parameter name is decoded by auth's Query(), so the
	// request actually authenticates as alice (?%74oken= is accepted); the
	// sanitizer must redact it all the same.
	encodedTokenURL := "/live/live/alice_live_key.flv?%74oken=" + e.aliceTok
	if code, _, _ := e.do("GET", encodedTokenURL, "", nil); code != http.StatusNotFound {
		t.Fatalf("flv encoded token status = %d, want 404", code)
	}

	// Non-canonical /live/ paths (double slash, dot segments, malformed shape)
	// must still mask the stream key.
	for _, p := range []string{
		"//live/live/noncanon_secret_key.flv",
		"/x/../live/live/dotdot_secret_key.flv",
		"/live/missing_app_secret_key.flv",
		"/live//live/doubleslash_secret_key.flv",
	} {
		resp, err := http.Get(e.srv.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		resp.Body.Close()
	}

	// %0A / %1B decode into r.URL.Path; they must be escaped before storage/logging.
	if code, _, _ := e.do("GET", "/x%0Aaccess:%20forged%1B[31m", "", nil); code == 0 {
		t.Fatal("control-character path request failed")
	}

	// Oversized path and query are truncated before storage.
	longPath := "/" + strings.Repeat("a", 4000)
	longQuery := strings.Repeat("q=0123456789&", 800)
	if resp, err := http.Get(e.srv.URL + longPath + "?" + longQuery); err != nil {
		t.Fatalf("long GET: %v", err)
	} else {
		resp.Body.Close()
	}

	var resp accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?limit=200", e.adminTok, nil, &resp); code != http.StatusOK {
		t.Fatalf("access-log status = %d", code)
	}
	if resp.Summary.Requests < 1 || resp.Summary.Errors4xx < 1 {
		t.Fatalf("failed WS handshake not counted as API error: %+v", resp.Summary)
	}
	var sawEncodedToken, sawWSHandshake, sawControl, sawLong bool
	for _, en := range resp.Entries {
		for _, secret := range []string{"alice_live_key", "noncanon_secret_key", "dotdot_secret_key", "missing_app_secret_key", "doubleslash_secret_key"} {
			if strings.Contains(en.Path, secret) {
				t.Fatalf("unmasked stream key %q in entry: %+v", secret, en)
			}
		}
		if strings.Contains(en.Query, e.aliceTok) {
			t.Fatalf("percent-encoded query token leaked: %+v", en)
		}
		if strings.ContainsAny(en.Path, "\n\r\x1b") || strings.ContainsAny(en.Query, "\n\r") {
			t.Fatalf("raw control character stored in entry: %+v", en)
		}
		if len(en.Path) > accessLogMaxPathBytes+len("…") {
			t.Fatalf("path not truncated: %d bytes", len(en.Path))
		}
		if len(en.Query) > accessLogMaxQueryBytes+len("…") {
			t.Fatalf("query not truncated: %d bytes", len(en.Query))
		}
		switch {
		case en.Path == "/api/v1/ws" && en.Status == http.StatusBadRequest && en.Kind == "api":
			sawWSHandshake = true
		case en.Path == "/live/live/••••••••_key.flv" && en.Query == "%74oken=***" && en.Status == http.StatusNotFound && en.User == "alice":
			sawEncodedToken = true
		case en.Path == `/x\x0aaccess: forged\x1b[31m`:
			sawControl = true
		case strings.HasPrefix(en.Path, "/aaa") && strings.HasSuffix(en.Path, "…") && len(en.Query) > accessLogMaxQueryBytes:
			sawLong = true
		}
	}
	if !sawWSHandshake || !sawEncodedToken || !sawControl || !sawLong {
		t.Fatalf("missing entries: wsHandshake=%v encodedToken=%v control=%v long=%v (entries=%+v)",
			sawWSHandshake, sawEncodedToken, sawControl, sawLong, resp.Entries)
	}
}

func TestAccessLogStaticAndWS(t *testing.T) {
	e := newTestEnv(t)

	// Static SPA request is recorded as kind=asset without a user.
	if resp, err := http.Get(e.srv.URL + "/"); err != nil {
		t.Fatalf("GET /: %v", err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET / status = %d", resp.StatusCode)
		}
	}

	// WebSocket handshake through the wrapped ResponseWriter must still succeed
	// (Hijack), report 101 in the access log, redact ?token= and carry the user.
	wsBase := "ws" + strings.TrimPrefix(e.srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsBase+"/api/v1/ws?token="+e.adminTok, nil)
	if err != nil {
		t.Fatalf("ws dial through access recorder: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ws read: %v", err)
	}
	var msg struct {
		Type string          `json:"type"`
		HTTP *latencySummary `json:"http"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("ws json: %v", err)
	}
	if msg.Type != "stats" || msg.HTTP == nil || msg.HTTP.WindowSeconds != 300 {
		t.Fatalf("ws initial message = %+v", msg)
	}

	// A periodic broadcast frame carries the (admin-only) HTTP summary too.
	if code, _, _ := e.do("GET", "/api/v1/server-info", e.adminTok, nil); code != http.StatusOK {
		t.Fatalf("server-info status = %d", code)
	}
	var sawPeriodic bool
	for i := 0; i < 4 && !sawPeriodic; i++ {
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		var frame struct {
			Type string          `json:"type"`
			HTTP *latencySummary `json:"http"`
		}
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatalf("ws periodic json: %v", err)
		}
		if frame.HTTP != nil && frame.HTTP.WindowSeconds == 300 && frame.HTTP.Requests >= 1 {
			sawPeriodic = true
		}
	}
	if !sawPeriodic {
		t.Fatal("periodic ws frame did not include the HTTP latency summary")
	}
	conn.Close()

	// Non-admin connections must not receive the admin-only HTTP summary.
	aliceConn, _, err := websocket.DefaultDialer.Dial(wsBase+"/api/v1/ws?token="+e.aliceTok, nil)
	if err != nil {
		t.Fatalf("alice ws dial: %v", err)
	}
	_ = aliceConn.SetReadDeadline(time.Now().Add(4 * time.Second))
	_, aliceData, err := aliceConn.ReadMessage()
	if err != nil {
		t.Fatalf("alice ws read: %v", err)
	}
	aliceConn.Close()
	var rawFrame map[string]json.RawMessage
	if err := json.Unmarshal(aliceData, &rawFrame); err != nil {
		t.Fatalf("alice ws json: %v", err)
	}
	if _, ok := rawFrame["http"]; ok {
		t.Fatalf("non-admin ws frame leaked http summary: %s", aliceData)
	}

	// After close the WS session is recorded as kind=ws with status 101. Both
	// the admin and the alice sessions produce entries; pick out each one.
	var adminEntry, aliceEntry *AccessEntry
	waitUntil(t, 3*time.Second, "ws entries recorded", func() bool {
		var resp accessLogResp
		if code := e.doJSON("GET", "/api/v1/access-log?kind=ws&limit=50", e.adminTok, nil, &resp); code != http.StatusOK {
			return false
		}
		adminEntry, aliceEntry = nil, nil
		for i := range resp.Entries {
			if resp.Entries[i].Path != "/api/v1/ws" {
				continue
			}
			en := resp.Entries[i]
			switch en.User {
			case "admin":
				adminEntry = &en
			case "alice":
				aliceEntry = &en
			}
		}
		return adminEntry != nil && aliceEntry != nil
	})
	if adminEntry == nil || aliceEntry == nil {
		t.Fatal("ws access entries not recorded for admin and alice")
	}
	if adminEntry.Status != http.StatusSwitchingProtocols || adminEntry.User != "admin" || adminEntry.Query != "token=***" || adminEntry.Kind != "ws" {
		t.Fatalf("ws admin entry = %+v", *adminEntry)
	}
	if aliceEntry.Status != http.StatusSwitchingProtocols || aliceEntry.Query != "token=***" || aliceEntry.Kind != "ws" {
		t.Fatalf("ws alice entry = %+v", *aliceEntry)
	}
	// Hijacked connections bypass the ResponseWriter, so bytes stays 0 for WS.
	if adminEntry.Bytes != 0 || aliceEntry.Bytes != 0 {
		t.Fatalf("ws entry bytes = %d/%d, want 0", adminEntry.Bytes, aliceEntry.Bytes)
	}

	// Static asset + api entries exist with expected kinds.
	var all accessLogResp
	if code := e.doJSON("GET", "/api/v1/access-log?limit=500", e.adminTok, nil, &all); code != http.StatusOK {
		t.Fatalf("access-log status = %d", code)
	}
	var sawAsset bool
	for _, en := range all.Entries {
		if en.Kind == "asset" && en.Path == "/" && en.Status == 200 && en.Bytes > 0 {
			sawAsset = true
		}
	}
	if !sawAsset {
		t.Fatal("static asset request not recorded")
	}
}
