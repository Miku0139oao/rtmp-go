// Package alert delivers outbound webhook notifications (generic JSON,
// Discord and Telegram) for operational events such as relay failures,
// disconnects and certificate reload errors.
package alert

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

// Event names. Values are part of the public API contract (docs/API.md).
const (
	EventIngestDisconnected  = "ingest.disconnected"
	EventIngestStalled       = "ingest.stalled"
	EventRelayDisconnected   = "relay.disconnected"
	EventRelayRetryExhausted = "relay.retry_exhausted"
	EventTLSReloadFailed     = "tls.reload_failed"
	// EventTest is only used by the synchronous "send test notification" action.
	EventTest = "webhook.test"
)

// AllEvents is the ordered list of subscribable event names.
var AllEvents = []string{
	EventIngestDisconnected,
	EventIngestStalled,
	EventRelayDisconnected,
	EventRelayRetryExhausted,
	EventTLSReloadFailed,
}

// IsValidEvent reports whether name is a subscribable event.
func IsValidEvent(name string) bool {
	for _, ev := range AllEvents {
		if ev == name {
			return true
		}
	}
	return false
}

// Severity values carried in payloads.
const (
	SeverityWarning = "warning"
	SeverityError   = "error"
	SeverityInfo    = "info"
)

// Webhook kinds.
const (
	KindGeneric  = "generic"
	KindDiscord  = "discord"
	KindTelegram = "telegram"
)

// IsValidKind reports whether kind is a supported webhook kind.
func IsValidKind(kind string) bool {
	return kind == KindGeneric || kind == KindDiscord || kind == KindTelegram
}

const (
	defaultQueueSize     = 128
	defaultCooldown      = 60 * time.Second
	defaultTimeout       = 10 * time.Second
	maxDiscordContent    = 2000
	maxTelegramText      = 4096
	userAgent            = "rtmp-relay"
	signatureHeader      = "X-RTMP-Relay-Signature"
	eventHeader          = "X-RTMP-Relay-Event"
	cooldownPruneMinSize = 512
)

// telegramAPIBase is overridable in tests to point at an httptest server.
var telegramAPIBase = "https://api.telegram.org"

// Event is one notification handed to the alert manager.
type Event struct {
	Type       string
	Severity   string
	Title      string
	Message    string
	Data       map[string]any
	DedupeKey  string
	OccurredAt time.Time
}

// Options tunes the alert manager. Zero values pick safe defaults.
type Options struct {
	// QueueSize bounds the number of pending events (default 128). Notify never
	// blocks: events arriving at a full queue are dropped and counted.
	QueueSize int
	// Cooldown suppresses repeated notifications for the same
	// (webhook, event type, dedupe key). Zero uses the default (60s); a
	// negative value disables the cooldown.
	Cooldown time.Duration
	// Timeout bounds each outbound HTTP request (default 10s).
	Timeout time.Duration
	// AllowPrivateNetworks lets webhook URLs target loopback/private addresses.
	// Off by default (SSRF protection); only for tests.
	AllowPrivateNetworks bool
	// HTTPClient overrides the outbound client (tests). When nil a client with
	// the SSRF-safe dialer and Timeout is created.
	HTTPClient *http.Client
	// Now overrides the clock (tests).
	Now func() time.Time
	// Logf overrides the logger (tests). nil uses log.Printf.
	Logf func(format string, args ...any)
}

// Stats is a point-in-time copy of the manager's delivery counters.
type Stats struct {
	Dropped    uint64
	Delivered  uint64
	Failed     uint64
	Suppressed uint64
}

func logPrintf(format string, args ...any) { log.Printf(format, args...) }

// Manager owns the bounded event queue and the background delivery worker.
type Manager struct {
	db     *db.DB
	opts   Options
	queue  chan Event
	client *http.Client
	now    func() time.Time
	logf   func(format string, args ...any)

	// ctx is canceled by Close so in-flight requests are aborted and no further
	// webhooks or queued events are dispatched during shutdown.
	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	cooldowns map[string]time.Time

	dropped    atomic.Uint64
	delivered  atomic.Uint64
	failed     atomic.Uint64
	suppressed atomic.Uint64

	stopOnce sync.Once
	stopCh   chan struct{}
	done     chan struct{}
}

// NewManager creates a Manager bound to database and starts its worker goroutine.
func NewManager(database *db.DB, opts Options) *Manager {
	if opts.QueueSize <= 0 {
		opts.QueueSize = defaultQueueSize
	}
	if opts.Cooldown < 0 {
		opts.Cooldown = 0
	} else if opts.Cooldown == 0 {
		opts.Cooldown = defaultCooldown
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logf == nil {
		opts.Logf = logPrintf
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		db:        database,
		opts:      opts,
		queue:     make(chan Event, opts.QueueSize),
		ctx:       ctx,
		cancel:    cancel,
		now:       opts.Now,
		logf:      opts.Logf,
		cooldowns: make(map[string]time.Time),
		stopCh:    make(chan struct{}),
		done:      make(chan struct{}),
	}
	if opts.HTTPClient != nil {
		m.client = opts.HTTPClient
	} else {
		m.client = NewHTTPClient(opts.AllowPrivateNetworks, opts.Timeout)
	}
	go m.loop()
	return m
}

// Close stops the delivery worker: queued events are dropped, in-flight
// requests are canceled and no further webhooks are dispatched for the event
// being processed. It returns once the worker goroutine has exited.
func (m *Manager) Close() {
	m.stopOnce.Do(func() {
		m.cancel()
		close(m.stopCh)
		<-m.done
	})
}

// Notify enqueues ev for asynchronous delivery. It never blocks; when the queue
// is full the event is dropped and counted.
func (m *Manager) Notify(ev Event) {
	if m == nil || ev.Type == "" {
		return
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = m.now().UTC()
	}
	if ev.Data == nil {
		ev.Data = map[string]any{}
	}
	select {
	case m.queue <- ev:
	default:
		m.dropped.Add(1)
		m.logf("alert: queue full (%d), dropping %s notification", cap(m.queue), ev.Type)
	}
}

// Stats returns the delivery counters.
func (m *Manager) Stats() Stats {
	return Stats{
		Dropped:    m.dropped.Load(),
		Delivered:  m.delivered.Load(),
		Failed:     m.failed.Load(),
		Suppressed: m.suppressed.Load(),
	}
}

func (m *Manager) loop() {
	defer close(m.done)
	for {
		// Prefer shutdown over queued work so Close does not drain the queue.
		select {
		case <-m.stopCh:
			return
		default:
		}
		select {
		case <-m.stopCh:
			return
		case ev := <-m.queue:
			m.dispatch(ev)
		}
	}
}

func (m *Manager) dispatch(ev Event) {
	if m.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	webhooks, err := m.db.ListEnabledWebhooksForEvent(ctx, ev.Type)
	cancel()
	if err != nil {
		if m.ctx.Err() != nil {
			return
		}
		m.failed.Add(1)
		m.logf("alert: load webhooks for %s: %v", ev.Type, err)
		return
	}
	for _, wh := range webhooks {
		if m.ctx.Err() != nil {
			return
		}
		if !m.allow(wh.ID, ev) {
			m.suppressed.Add(1)
			continue
		}
		reqCtx, reqCancel := context.WithTimeout(m.ctx, m.opts.Timeout+time.Second)
		sendErr := m.send(reqCtx, wh, ev)
		reqCancel()
		if sendErr != nil {
			if m.ctx.Err() != nil {
				return
			}
			m.failed.Add(1)
			m.logf("alert: webhook %d (%s, %s) delivery failed for %s: %v", wh.ID, wh.Name, wh.Kind, ev.Type, sendErr)
			continue
		}
		m.delivered.Add(1)
	}
}

// allow applies the per-(webhook, event, dedupe key) cooldown.
func (m *Manager) allow(webhookID int64, ev Event) bool {
	if m.opts.Cooldown <= 0 {
		return true
	}
	key := fmt.Sprintf("%d|%s|%s", webhookID, ev.Type, ev.DedupeKey)
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if last, ok := m.cooldowns[key]; ok && now.Sub(last) < m.opts.Cooldown {
		return false
	}
	m.cooldowns[key] = now
	// Opportunistic prune so the map stays bounded.
	if len(m.cooldowns) > cooldownPruneMinSize {
		cutoff := now.Add(-2 * m.opts.Cooldown)
		for k, t := range m.cooldowns {
			if t.Before(cutoff) {
				delete(m.cooldowns, k)
			}
		}
	}
	return true
}

// SendTest delivers a test notification to wh synchronously, bypassing
// subscription, enabled state and cooldown. The returned error is safe to show
// to an admin (no URL, token or secret).
func (m *Manager) SendTest(ctx context.Context, wh db.AlertWebhook) error {
	ev := Event{
		Type:     EventTest,
		Severity: SeverityInfo,
		Title:    "RTMP Relay test notification",
		Message:  "This is a test notification. Alert webhook delivery is working.",
		Data:     map[string]any{},
	}
	return m.send(ctx, wh, ev)
}

func (m *Manager) send(ctx context.Context, wh db.AlertWebhook, ev Event) error {
	req, err := buildRequest(ctx, wh, ev)
	if err != nil {
		return errors.New("could not build notification request")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return errors.New(rtmp.SanitizeErrorText(err.Error(), wh.URL, wh.Secret, wh.BotToken))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("platform responded with HTTP %d", resp.StatusCode)
	}
	if wh.Kind == KindTelegram {
		var tr struct {
			OK          bool   `json:"ok"`
			Description string `json:"description"`
		}
		if json.Unmarshal(body, &tr) == nil && !tr.OK {
			desc := strings.TrimSpace(tr.Description)
			if desc == "" {
				desc = "request was not accepted"
			}
			return errors.New("telegram error: " + rtmp.SanitizeErrorText(truncateRunes(desc, 200), wh.BotToken))
		}
	}
	return nil
}

// genericPayload is the JSON body POSTed to generic webhooks.
type genericPayload struct {
	Event     string         `json:"event"`
	Severity  string         `json:"severity"`
	Title     string         `json:"title"`
	Message   string         `json:"message"`
	Timestamp string         `json:"timestamp"`
	Data      map[string]any `json:"data"`
}

func buildRequest(ctx context.Context, wh db.AlertWebhook, ev Event) (*http.Request, error) {
	severity := ev.Severity
	if severity == "" {
		severity = SeverityWarning
	}
	data := ev.Data
	if data == nil {
		data = map[string]any{}
	}
	occurred := ev.OccurredAt
	if occurred.IsZero() {
		occurred = time.Now().UTC()
	}
	switch wh.Kind {
	case KindGeneric:
		body, err := json.Marshal(genericPayload{
			Event:     ev.Type,
			Severity:  severity,
			Title:     ev.Title,
			Message:   ev.Message,
			Timestamp: occurred.UTC().Format(time.RFC3339),
			Data:      data,
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, wh.URL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set(eventHeader, ev.Type)
		if wh.Secret != "" {
			mac := hmac.New(sha256.New, []byte(wh.Secret))
			_, _ = mac.Write(body)
			req.Header.Set(signatureHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}
		return req, nil
	case KindDiscord:
		content := ev.Message
		if ev.Title != "" {
			if content != "" {
				content = "**" + ev.Title + "**\n" + content
			} else {
				content = "**" + ev.Title + "**"
			}
		}
		payload := struct {
			Username        string `json:"username"`
			Content         string `json:"content"`
			AllowedMentions struct {
				Parse []string `json:"parse"`
			} `json:"allowed_mentions"`
		}{Username: "RTMP Relay", Content: truncateRunes(content, maxDiscordContent)}
		payload.AllowedMentions.Parse = []string{}
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, wh.URL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("User-Agent", userAgent)
		return req, nil
	case KindTelegram:
		text := ev.Title
		if ev.Message != "" {
			if text != "" {
				text += "\n\n" + ev.Message
			} else {
				text = ev.Message
			}
		}
		payload := struct {
			ChatID                string `json:"chat_id"`
			Text                  string `json:"text"`
			DisableWebPagePreview bool   `json:"disable_web_page_preview"`
		}{ChatID: wh.ChatID, Text: truncateRunes(text, maxTelegramText), DisableWebPagePreview: true}
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		endpoint := strings.TrimRight(telegramAPIBase, "/") + "/bot" + wh.BotToken + "/sendMessage"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("User-Agent", userAgent)
		return req, nil
	default:
		return nil, fmt.Errorf("unsupported webhook kind %q", wh.Kind)
	}
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// ValidateURL checks that raw is an http(s) URL with a host and, unless
// allowPrivate is set, rejects literal loopback/private hosts up front.
// Hostnames are checked again after DNS resolution by the outbound client.
func ValidateURL(raw string, allowPrivate bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("url is required")
	}
	if len(trimmed) > 1024 {
		return errors.New("url must be at most 1024 characters")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return errors.New("url must not contain whitespace")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return errors.New("url is not a valid URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return errors.New("url must start with http:// or https://")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("url must include a host")
	}
	if !allowPrivate {
		lower := strings.ToLower(host)
		if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
			return errors.New("url host must not be a loopback address")
		}
		if ip := net.ParseIP(host); ip != nil && rtmp.IsBlockedRelayIP(ip) {
			return errors.New("url host must not be a private or loopback address")
		}
	}
	return nil
}

// ValidateTelegramBotToken checks the shape of a Telegram bot token.
func ValidateTelegramBotToken(token string) error {
	if token == "" {
		return errors.New("bot_token is required")
	}
	if len(token) < 10 || len(token) > 200 {
		return errors.New("bot_token must be 10-200 characters")
	}
	for _, r := range token {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == ':' || r == '_' || r == '-') {
			return errors.New("bot_token contains invalid characters")
		}
	}
	return nil
}

// ValidateTelegramChatID checks the shape of a Telegram chat id (numeric id,
// optionally negative, or an @channel username).
func ValidateTelegramChatID(chatID string) error {
	if chatID == "" {
		return errors.New("chat_id is required")
	}
	if len(chatID) > 64 {
		return errors.New("chat_id must be at most 64 characters")
	}
	for _, r := range chatID {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '@' || r == '_' || r == '-') {
			return errors.New("chat_id contains invalid characters")
		}
	}
	return nil
}

// NewHTTPClient returns an outbound HTTP client with a timeout and an
// SSRF-safe dialer: hostnames are resolved once, every resolved address is
// checked against rtmp.IsBlockedRelayIP and the connection is dialed to the
// vetted IP directly (so DNS rebinding cannot bypass the check). Environment
// proxies are ignored on purpose.
func NewHTTPClient(allowPrivate bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if allowPrivate {
				return dialer.DialContext(ctx, network, addr)
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ip := range ips {
				if rtmp.IsBlockedRelayIP(ip.IP) {
					lastErr = fmt.Errorf("refusing to connect to private or loopback address %s", host)
					continue
				}
				conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
				if derr == nil {
					return conn, nil
				}
				lastErr = derr
				if ctx.Err() != nil {
					break
				}
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("host %s has no usable address", host)
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConns:          8,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			// Webhook URLs usually embed a credential (path or query token), and
			// Go attaches the previous URL as Referer before calling this hook.
			// Only same-origin redirects are followed so the token, the alert
			// body and the signature headers never reach another host or travel
			// in plaintext after HTTPS. The safe dialer still vets every hop.
			sch := strings.ToLower(req.URL.Scheme)
			if sch != "http" && sch != "https" {
				return fmt.Errorf("unsupported redirect scheme %q", req.URL.Scheme)
			}
			if len(via) > 0 {
				orig := via[0].URL
				if !strings.EqualFold(req.URL.Scheme, orig.Scheme) || !strings.EqualFold(req.URL.Host, orig.Host) {
					return errors.New("refusing cross-origin redirect")
				}
			}
			req.Header.Del("Referer")
			return nil
		},
	}
}
