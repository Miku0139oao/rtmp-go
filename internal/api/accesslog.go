package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
)

const (
	// accessLogMaxEntries bounds the in-memory access log ring buffer.
	accessLogMaxEntries = 500
	// accessLogDefaultLimit / accessLogMaxLimit bound the API page size.
	accessLogDefaultLimit = 100
	accessLogMaxLimit     = accessLogMaxEntries
	// latencyWindow is the rolling window used for the p50/p95/p99 summary.
	latencyWindow = 5 * time.Minute
	// latencyMaxSamples caps the samples kept even under extreme request rates.
	latencyMaxSamples = 4096

	// Stored/logged field caps: a single request line can be up to 1 MiB, so
	// every field is bounded before it enters the ring buffer or process log.
	accessLogMaxPathBytes     = 2048
	accessLogMaxQueryBytes    = 2048
	accessLogMaxRawQueryBytes = 8192
	accessLogMaxMethodBytes   = 16
	accessLogMaxIPBytes       = 64
	accessLogMaxUserBytes     = 64
)

// AccessEntry is one completed HTTP request (API call, static asset, HTTP-FLV
// stream or WebSocket session). Paths and queries are sanitized by the caller:
// stream keys are masked and ?token= values are redacted before recording.
type AccessEntry struct {
	ID         uint64    `json:"id"`
	Time       time.Time `json:"time"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Query      string    `json:"query,omitempty"`
	Kind       string    `json:"kind"`
	Status     int       `json:"status"`
	DurationMs float64   `json:"duration_ms"`
	Bytes      int64     `json:"bytes"`
	IP         string    `json:"ip"`
	User       string    `json:"user"`
}

// latencySummary is the rolling HTTP latency aggregation broadcast over the
// WebSocket and returned by GET /api/v1/access-log. Only "api" requests are
// sampled: HTTP-FLV and WebSocket durations are session lifetimes, not handler
// latency, and static assets are not interesting.
type latencySummary struct {
	WindowSeconds int     `json:"window_seconds"`
	Requests      int     `json:"requests"`
	Errors4xx     int     `json:"errors_4xx"`
	Errors5xx     int     `json:"errors_5xx"`
	P50Ms         float64 `json:"p50_ms"`
	P95Ms         float64 `json:"p95_ms"`
	P99Ms         float64 `json:"p99_ms"`
	AvgMs         float64 `json:"avg_ms"`
	MaxMs         float64 `json:"max_ms"`
}

type latencySample struct {
	at     time.Time
	ms     float64
	status int
}

// accessLog keeps the most recent access entries in a ring buffer and a
// rolling window of API request latencies for percentile calculation.
type accessLog struct {
	mu      sync.Mutex
	entries []AccessEntry
	next    int
	size    int
	max     int
	nextID  uint64
	now     func() time.Time

	latency           []latencySample
	window            time.Duration
	maxLatencySamples int
}

func newAccessLog(maxEntries int, window time.Duration, maxLatencySamples int) *accessLog {
	if maxEntries <= 0 {
		maxEntries = accessLogMaxEntries
	}
	if window <= 0 {
		window = latencyWindow
	}
	if maxLatencySamples <= 0 {
		maxLatencySamples = latencyMaxSamples
	}
	return &accessLog{
		entries:           make([]AccessEntry, maxEntries),
		max:               maxEntries,
		now:               time.Now,
		window:            window,
		maxLatencySamples: maxLatencySamples,
	}
}

// record stores one completed request. IDs and timestamps are assigned here.
func (l *accessLog) record(e AccessEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Keep the raw time.Time (including its monotonic reading) for latency
	// window arithmetic; entries store the UTC wall-clock form.
	mono := l.now()
	now := mono.UTC()
	l.nextID++
	e.ID = l.nextID
	e.Time = now
	l.entries[l.next] = e
	l.next = (l.next + 1) % l.max
	if l.size < l.max {
		l.size++
	}
	if e.Kind == "api" {
		l.latency = append(l.latency, latencySample{at: mono, ms: e.DurationMs, status: e.Status})
		cutoff := mono.Add(-l.window)
		drop := 0
		for drop < len(l.latency) && (l.latency[drop].at.Before(cutoff) || len(l.latency)-drop > l.maxLatencySamples) {
			drop++
		}
		if drop > 0 {
			l.latency = append(l.latency[:0], l.latency[drop:]...)
		}
	}
}

// recent returns up to limit entries, newest first. When kind is non-empty only
// entries of that kind are returned.
func (l *accessLog) recent(limit int, kind string) []AccessEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit <= 0 || limit > l.max {
		limit = l.max
	}
	out := make([]AccessEntry, 0, min(limit, l.size))
	for i := 0; i < l.size && len(out) < limit; i++ {
		idx := (l.next - 1 - i + l.max) % l.max
		e := l.entries[idx]
		if kind != "" && e.Kind != kind {
			continue
		}
		out = append(out, e)
	}
	return out
}

// summary aggregates API request latencies inside the rolling window.
func (l *accessLog) summary() latencySummary {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	drop := 0
	for drop < len(l.latency) && l.latency[drop].at.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		l.latency = append(l.latency[:0], l.latency[drop:]...)
	}
	out := latencySummary{WindowSeconds: int(l.window.Seconds()), Requests: len(l.latency)}
	if len(l.latency) == 0 {
		return out
	}
	values := make([]float64, 0, len(l.latency))
	var sum float64
	var maxVal float64
	for _, s := range l.latency {
		values = append(values, s.ms)
		sum += s.ms
		if s.ms > maxVal {
			maxVal = s.ms
		}
		switch {
		case s.status >= 500:
			out.Errors5xx++
		case s.status >= 400:
			out.Errors4xx++
		}
	}
	sort.Float64s(values)
	out.P50Ms = roundMs(percentile(values, 50))
	out.P95Ms = roundMs(percentile(values, 95))
	out.P99Ms = roundMs(percentile(values, 99))
	out.AvgMs = roundMs(sum / float64(len(values)))
	out.MaxMs = roundMs(maxVal)
	return out
}

// percentile returns the nearest-rank percentile p (0..100) of pre-sorted values.
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

func roundMs(v float64) float64 {
	return math.Round(v*100) / 100
}

// accessMeta carries per-request details discovered by inner handlers (the
// authenticated username) back to the access-log wrapper in ServeHTTP.
type accessMeta struct {
	user string
}

type accessMetaKey struct{}

// noteAccessUserFor records the authenticated username for the access log.
func noteAccessUserFor(r *http.Request, u *db.User) {
	if u == nil {
		return
	}
	if m, ok := r.Context().Value(accessMetaKey{}).(*accessMeta); ok && m != nil {
		m.user = u.Username
	}
}

// noteAccessUser records the user already attached to r's context by the auth
// middleware (used inside authenticate wrappers).
func noteAccessUser(r *http.Request) {
	noteAccessUserFor(r, auth.UserFromContext(r.Context()))
}

// classifyAccessKind buckets a request path for the access log.
func classifyAccessKind(reqPath string) string {
	switch {
	case reqPath == "/api/v1/ws":
		return "ws"
	case reqPath == "/api" || strings.HasPrefix(reqPath, "/api/"):
		return "api"
	case strings.HasPrefix(reqPath, "/live/"):
		return "flv"
	default:
		return "asset"
	}
}

// normalizeAccessPath canonicalizes a request path before masking and
// classification: repeated slashes and dot segments are resolved so
// non-canonical requests such as //live/app/key.flv or /x/../live/app/key.flv
// cannot bypass stream-key masking.
func normalizeAccessPath(rawPath string) string {
	if rawPath == "" {
		return ""
	}
	return path.Clean("/" + rawPath)
}

// sanitizeAccessPath masks the stream key of HTTP-FLV paths so the access log
// never stores a full ingest key. Every segment after /live/ is treated as
// sensitive: a well-formed /live/{app}/{key}.flv keeps the app segment and masks
// the key (last 4 characters visible), while any other /live/ shape hides
// everything after the prefix.
func sanitizeAccessPath(rawPath string) string {
	if rawPath == "" {
		return ""
	}
	cleaned := normalizeAccessPath(rawPath)
	idx := strings.Index(cleaned, "/live/")
	if idx < 0 {
		return cleaned
	}
	prefix := cleaned[:idx+len("/live/")]
	rest := cleaned[idx+len("/live/"):]
	if rest == "" {
		return prefix
	}
	app, key, hasKey := strings.Cut(rest, "/")
	if !hasKey || key == "" {
		return prefix + MaskSecret(rest)
	}
	suffix := ""
	if strings.HasSuffix(key, ".flv") {
		key = strings.TrimSuffix(key, ".flv")
		suffix = ".flv"
	}
	return prefix + app + "/" + MaskSecret(key) + suffix
}

// sanitizeAccessQuery redacts credential-like query values (?token=) that the
// WebSocket and HTTP-FLV endpoints accept, keeping the rest of the query for
// diagnostics. Parameter names are compared after percent-decoding because
// net/url's Query() (used by the auth middleware) decodes them too, so
// ?%74oken=... would otherwise slip through as an unredacted value.
func sanitizeAccessQuery(raw string) string {
	if raw == "" {
		return ""
	}
	if len(raw) > accessLogMaxRawQueryBytes {
		raw = raw[:accessLogMaxRawQueryBytes]
	}
	parts := strings.Split(raw, "&")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		key := p
		if i := strings.IndexByte(p, '='); i >= 0 {
			key = p[:i]
		}
		if isRedactedQueryKey(key) {
			out = append(out, key+"=***")
		} else {
			out = append(out, p)
		}
	}
	return strings.Join(out, "&")
}

func isRedactedQueryKey(key string) bool {
	if isTokenQueryKey(key) {
		return true
	}
	decoded, err := url.QueryUnescape(key)
	if err != nil {
		return false
	}
	return isTokenQueryKey(decoded)
}

func isTokenQueryKey(key string) bool {
	switch strings.ToLower(key) {
	case "token", "access_token":
		return true
	}
	return false
}

// sanitizeAccessControls escapes control characters (C0/C1/DEL) so values stay
// on one line in the process log and cannot inject forged log lines or
// terminal escape sequences. Percent-encoded bytes like %0A are decoded by
// net/url into r.URL.Path, so this is applied to every logged field.
func sanitizeAccessControls(s string) string {
	clean := true
	for _, r := range s {
		if unicode.IsControl(r) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		if unicode.IsControl(r) {
			if r <= 0xff {
				fmt.Fprintf(&b, "\\x%02x", r)
			} else {
				fmt.Fprintf(&b, "\\u%04x", r)
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// truncateAccessString caps s to maxBytes bytes (plus a trailing "…" marker)
// without splitting a multi-byte rune.
func truncateAccessString(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// accessRecorder wraps a ResponseWriter to capture status and bytes written
// while preserving the optional interfaces used by the WebSocket upgrader
// (http.Hijacker), the HTTP-FLV streamer (http.Flusher via ResponseController)
// and JSON body dead-lines (Unwrap).
type accessRecorder struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func newAccessRecorder(w http.ResponseWriter) *accessRecorder {
	return &accessRecorder{ResponseWriter: w, status: http.StatusOK}
}

func (r *accessRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.status = code
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *accessRecorder) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *accessRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (r *accessRecorder) Flush() {
	// Flushing commits the headers (implicitly 200) on the underlying writer,
	// so record that transition instead of letting a later WriteHeader override
	// the logged status.
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *accessRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijacking not supported")
	}
	conn, rw, err := h.Hijack()
	if err == nil {
		r.status = http.StatusSwitchingProtocols
		r.wroteHeader = true
	}
	return conn, rw, err
}

var validAccessKinds = map[string]bool{
	"":      true,
	"api":   true,
	"flv":   true,
	"ws":    true,
	"asset": true,
}

// handleAccessLog serves GET /api/v1/access-log (admin only).
func (rt *Router) handleAccessLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := accessLogDefaultLimit
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > accessLogMaxLimit {
			writeErr(w, http.StatusBadRequest, "limit must be between 1 and "+strconv.Itoa(accessLogMaxLimit))
			return
		}
		limit = n
	}
	kind := q.Get("kind")
	if !validAccessKinds[kind] {
		writeErr(w, http.StatusBadRequest, "kind must be one of api, flv, ws, asset")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": rt.access.recent(limit, kind),
		"summary": rt.access.summary(),
	})
}

// withAccessLog wraps serving of one request: it records the entry, updates
// the latency window and writes a compact line to the process log.
func (rt *Router) withAccessLog(w http.ResponseWriter, r *http.Request, serve func(http.ResponseWriter, *http.Request)) {
	start := time.Now()
	cleanPath := normalizeAccessPath(r.URL.Path)
	path := truncateAccessString(sanitizeAccessControls(sanitizeAccessPath(cleanPath)), accessLogMaxPathBytes)
	query := truncateAccessString(sanitizeAccessControls(sanitizeAccessQuery(r.URL.RawQuery)), accessLogMaxQueryBytes)
	kind := classifyAccessKind(cleanPath)
	method := truncateAccessString(sanitizeAccessControls(r.Method), accessLogMaxMethodBytes)
	meta := &accessMeta{}
	rec := newAccessRecorder(w)
	rec.Header().Set("X-Content-Type-Options", "nosniff")
	r = r.WithContext(context.WithValue(r.Context(), accessMetaKey{}, meta))
	serve(rec, r)
	durMs := float64(time.Since(start).Microseconds()) / 1000
	if kind == "ws" && rec.status != http.StatusSwitchingProtocols {
		// Failed handshakes (401/403/405, ...) are ordinary API errors: count
		// them in the latency summary instead of recording them as sessions.
		kind = "api"
	}
	ip := truncateAccessString(sanitizeAccessControls(clientIP(r)), accessLogMaxIPBytes)
	user := truncateAccessString(sanitizeAccessControls(meta.user), accessLogMaxUserBytes)
	rt.access.record(AccessEntry{
		Method:     method,
		Path:       path,
		Query:      query,
		Kind:       kind,
		Status:     rec.status,
		DurationMs: durMs,
		Bytes:      rec.bytes,
		IP:         ip,
		User:       user,
	})
	target := path
	if query != "" {
		target += "?" + query
	}
	logUser := user
	if logUser == "" {
		logUser = "-"
	}
	log.Printf("access: %s %s %d %.2fms %dB ip=%s user=%s", method, target, rec.status, durMs, rec.bytes, ip, logUser)
}
