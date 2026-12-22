package api

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/flv"
	"rtmp-relay/internal/rtmp"
)

//go:embed all:dist
var distFS embed.FS

// Options are runtime settings exposed to the API/UI.
type Options struct {
	PublicDomain string
	RTMPEnabled  bool
	RTMPPort     int
	RTMPSEnabled bool
	RTMPSPort    int
	// RTMPSActive, when set, overrides RTMPSEnabled with the live listener
	// state (RTMPS may come up after startup once certificates appear).
	RTMPSActive func() bool
	// RelayAllowPrivateNetworks lets relay targets point at loopback/private
	// addresses (off by default to prevent SSRF by non-admin users).
	RelayAllowPrivateNetworks bool
	// StreamKeyLocker, when set, is shared with the ingest server so relay
	// mutations and stream start/end cleanup for the same stream key are
	// serialised against each other. When nil the router uses its own.
	StreamKeyLocker *StreamKeyLocker
}

const streamKeyLockStripes = 64

// StreamKeyLocker serialises relay target mutations and stream lifecycle
// cleanup for one stream key across the API router and the ingest server.
type StreamKeyLocker struct {
	locks [streamKeyLockStripes]sync.Mutex
}

// NewStreamKeyLocker returns a ready-to-use StreamKeyLocker.
func NewStreamKeyLocker() *StreamKeyLocker { return &StreamKeyLocker{} }

// Lock acquires the stripe for stream key id and returns its unlock function.
func (l *StreamKeyLocker) Lock(id int64) func() {
	m := &l.locks[uint64(id)%streamKeyLockStripes]
	m.Lock()
	return m.Unlock
}

// Router wires the HTTP API, WebSocket, HTTP-FLV and embedded WebUI together.
type Router struct {
	opts   Options
	db     *db.DB
	hub    *rtmp.Hub
	relays *rtmp.RelayManager
	tokens *auth.TokenManager
	mw     *auth.Middleware
	stats  *StatsEngine
	access *accessLog
	ws     *wsHub
	api    *http.ServeMux
	static http.Handler

	logins     *loginLimiter
	pkBegins   *fixedWindowLimiter
	ceremonies *ceremonyStore
	webauthnMu sync.Mutex
	webauthns  map[string]*webauthn.WebAuthn
	// passkeyAuthMu serialises assertion verification + sign-count update so
	// concurrent logins with one credential cannot lose a clone warning.
	passkeyAuthMu sync.Mutex
	bcryptSem     chan struct{}
	keyLocks      *StreamKeyLocker

	cancel    context.CancelFunc
	statsDone chan struct{}
}

// NewRouter builds the router and starts the 1-second stats/WebSocket loop.
func NewRouter(opts Options, database *db.DB, hub *rtmp.Hub, relays *rtmp.RelayManager, tokens *auth.TokenManager) *Router {
	keyLocker := opts.StreamKeyLocker
	if keyLocker == nil {
		keyLocker = NewStreamKeyLocker()
	}
	rt := &Router{
		opts:       opts,
		db:         database,
		hub:        hub,
		relays:     relays,
		tokens:     tokens,
		mw:         auth.NewMiddleware(tokens, database),
		stats:      NewStatsEngine(hub, relays),
		access:     newAccessLog(accessLogMaxEntries, latencyWindow, latencyMaxSamples),
		ws:         newWSHub(),
		api:        http.NewServeMux(),
		static:     newStaticHandler(),
		logins:     newLoginLimiter(),
		pkBegins:   newFixedWindowLimiter(60, time.Minute),
		ceremonies: newCeremonyStore(),
		bcryptSem:  make(chan struct{}, bcryptConcurrency),
		keyLocks:   keyLocker,
	}
	rt.routes()
	ctx, cancel := context.WithCancel(context.Background())
	rt.cancel = cancel
	rt.statsDone = make(chan struct{})
	go rt.runStats(ctx)
	return rt
}

// lockStreamKey serialises mutations (and the relay sync that follows them) for
// one stream key so concurrent requests cannot clobber each other or push a
// stale relay target list onto live workers.
func (rt *Router) lockStreamKey(id int64) func() {
	return rt.keyLocks.Lock(id)
}

// Close stops the stats loop and closes WebSocket clients.
func (rt *Router) Close() {
	if rt.cancel != nil {
		rt.cancel()
		<-rt.statsDone
	}
	rt.ws.closeAll()
}

func (rt *Router) protect(h http.HandlerFunc) http.Handler {
	inner := rt.mw.RequireUser(h)
	return rt.mw.Authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noteAccessUser(r)
		inner.ServeHTTP(w, r)
	}))
}

func (rt *Router) admin(h http.HandlerFunc) http.Handler {
	inner := rt.mw.RequireAdmin(h)
	return rt.mw.Authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noteAccessUser(r)
		inner.ServeHTTP(w, r)
	}))
}

func (rt *Router) routes() {
	m := rt.api
	m.HandleFunc("POST /api/v1/auth/login", rt.handleLogin)
	m.HandleFunc("POST /api/v1/auth/passkey/login/begin", rt.handlePasskeyLoginBegin)
	m.HandleFunc("POST /api/v1/auth/passkey/login/finish", rt.handlePasskeyLoginFinish)
	m.Handle("POST /api/v1/auth/logout", rt.mw.Authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noteAccessUser(r)
		rt.handleLogout(w, r)
	})))
	m.Handle("GET /api/v1/auth/me", rt.protect(rt.handleMe))
	m.Handle("GET /api/v1/auth/passkeys", rt.protect(rt.handleListPasskeys))
	m.Handle("POST /api/v1/auth/passkeys/register/begin", rt.protect(rt.handlePasskeyRegisterBegin))
	m.Handle("POST /api/v1/auth/passkeys/register/finish", rt.protect(rt.handlePasskeyRegisterFinish))
	m.Handle("DELETE /api/v1/auth/passkeys/{id}", rt.protect(rt.handleDeletePasskey))
	m.Handle("GET /api/v1/server-info", rt.protect(rt.handleServerInfo))
	m.Handle("GET /api/v1/access-log", rt.admin(rt.handleAccessLog))

	m.Handle("GET /api/v1/streams", rt.protect(rt.handleListStreams))
	m.Handle("DELETE /api/v1/streams/{id}", rt.protect(rt.handleKickStream))

	m.Handle("GET /api/v1/stream-keys", rt.protect(rt.handleListStreamKeys))
	m.Handle("POST /api/v1/stream-keys", rt.protect(rt.handleCreateStreamKey))
	m.Handle("PUT /api/v1/stream-keys/{id}", rt.protect(rt.handleUpdateStreamKey))
	m.Handle("DELETE /api/v1/stream-keys/{id}", rt.protect(rt.handleDeleteStreamKey))

	m.Handle("GET /api/v1/stream-keys/{id}/relays", rt.protect(rt.handleListRelays))
	m.Handle("POST /api/v1/stream-keys/{id}/relays", rt.protect(rt.handleCreateRelay))
	m.Handle("GET /api/v1/relays/{id}/secret", rt.protect(rt.handleRevealRelaySecret))
	m.Handle("PUT /api/v1/relays/{id}", rt.protect(rt.handleUpdateRelay))
	m.Handle("DELETE /api/v1/relays/{id}", rt.protect(rt.handleDeleteRelay))
	m.Handle("POST /api/v1/relays/{id}/toggle", rt.protect(rt.handleToggleRelay))
	m.Handle("POST /api/v1/relays/{id}/restart", rt.protect(rt.handleRestartRelay))

	m.Handle("GET /api/v1/users", rt.admin(rt.handleListUsers))
	m.Handle("POST /api/v1/users", rt.admin(rt.handleCreateUser))
	m.Handle("PUT /api/v1/users/{id}", rt.admin(rt.handleUpdateUser))
	m.Handle("DELETE /api/v1/users/{id}", rt.admin(rt.handleDeleteUser))

	m.Handle("GET /api/v1/ws", rt.protect(rt.handleWS))
}

// ServeHTTP dispatches API, HTTP-FLV and static WebUI requests and records an
// access-log entry for each completed request.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rt.withAccessLog(w, r, rt.dispatch)
}

func (rt *Router) dispatch(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/api" || strings.HasPrefix(p, "/api/"):
		serveAPI(rt.api, w, r)
	case strings.HasPrefix(p, "/live/"):
		rt.handleFLV(w, r)
	default:
		rt.static.ServeHTTP(w, r)
	}
}

// handleFLV serves GET /live/{app}/{stream_key}.flv to any authenticated user.
// Cookie or ?token= authentication is accepted for this streaming endpoint.
func (rt *Router) handleFLV(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		auth.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if u := rt.mw.ResolveUserAllowQuery(r, true); u == nil {
		auth.WriteError(w, http.StatusUnauthorized, "authentication required")
		return
	} else {
		noteAccessUserFor(r, u)
	}
	rest := strings.TrimPrefix(r.URL.Path, "/live/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || !strings.HasSuffix(parts[1], ".flv") {
		auth.WriteError(w, http.StatusNotFound, "not found")
		return
	}
	app := parts[0]
	key := strings.TrimSuffix(parts[1], ".flv")
	if key == "" {
		auth.WriteError(w, http.StatusNotFound, "not found")
		return
	}
	flv.Serve(w, r, rt.hub, app, key)
}

func (rt *Router) runStats(ctx context.Context) {
	defer close(rt.statsDone)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			now = now.UTC()
			rt.stats.Tick(now)
			all := rt.buildStreamViews(context.Background(), nil, true)
			rt.broadcastStats(now, all, rt.access.summary())
		}
	}
}

// buildStreamViews returns live streams visible to caller (nil caller = admin/all).
func (rt *Router) buildStreamViews(ctx context.Context, caller *db.User, withMetrics bool) []StreamView {
	streams := rt.hub.ActiveStreams()
	runtimeByKey := rt.relays.AllSnapshots()
	out := make([]StreamView, 0, len(streams))
	for _, s := range streams {
		snap := s.Snapshot()
		if caller != nil && !auth.IsAdmin(caller) && snap.UserID != caller.ID {
			continue
		}
		var bitrate, fps float64
		if withMetrics {
			if sample, ok := rt.stats.Stream(snap.ID); ok {
				bitrate, fps = sample.BitrateKbps, sample.FPS
			}
		}
		relays, err := rt.relayViewsForKeyCtx(ctx, snap.StreamKeyID, true, runtimeByKey[snap.StreamKeyID])
		if err != nil {
			log.Printf("api: list relays for stream key %d: %v", snap.StreamKeyID, err)
			relays = []RelayView{}
		}
		uptime := int64(time.Since(snap.StartedAt).Seconds())
		if uptime < 0 {
			uptime = 0
		}
		out = append(out, StreamView{
			ID:            snap.ID,
			StreamKeyID:   snap.StreamKeyID,
			App:           snap.App,
			StreamKey:     snap.StreamKey,
			Title:         snap.Title,
			Username:      snap.Username,
			UserID:        snap.UserID,
			RemoteAddr:    snap.RemoteAddr,
			StartedAt:     snap.StartedAt,
			UptimeSeconds: uptime,
			BitrateKbps:   bitrate,
			FPS:           fps,
			Viewers:       snap.Viewers,
			VideoCodec:    snap.VideoCodec,
			AudioCodec:    snap.AudioCodec,
			Width:         snap.Width,
			Height:        snap.Height,
			BytesIn:       snap.BytesIn,
			Relays:        relays,
		})
	}
	return out
}

// relayViewByID builds the merged relay view for one DB row.
func (rt *Router) relayViewByID(ctx context.Context, t *db.RelayTarget) (RelayView, bool) {
	live := rt.hub.FindByStreamKeyID(t.StreamKeyID) != nil
	var ptr *rtmp.RelayRuntime
	if live {
		for _, rr := range rt.relays.Snapshot(t.StreamKeyID) {
			if rr.TargetID == t.ID {
				cp := rr
				ptr = &cp
				break
			}
		}
	}
	return rt.makeRelayView(*t, ptr, live), live
}

func (rt *Router) ctx() context.Context { return context.Background() }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	auth.WriteError(w, status, msg)
}

// bodyReadTimeout bounds how long a client may take to deliver a JSON request
// body; the HTTP server only sets a header timeout, so without this a stalled
// body could pin a handler goroutine indefinitely.
const bodyReadTimeout = 10 * time.Second

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("empty request body")
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(bodyReadTimeout))
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeBodyError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON body")
	}
	return nil
}

// decodeOptionalJSON decodes a JSON body when present; an empty body is not an error.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(bodyReadTimeout))
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return decodeBodyError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON body")
	}
	return nil
}

func decodeBodyError(err error) error {
	if errors.Is(err, io.EOF) {
		return errors.New("empty request body")
	}
	if strings.HasPrefix(err.Error(), "json: unknown field ") {
		return errors.New("invalid JSON body: " + err.Error())
	}
	return errors.New("invalid JSON body")
}

func parseIDParam(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// syncRelays pushes the current DB relay list of a stream key to the relay
// manager (hot add/remove/toggle/edit). It is a no-op when the key is offline.
func (rt *Router) syncRelays(streamKeyID int64) {
	targets, err := rt.db.ListRelayTargetsByStreamKey(rt.ctx(), streamKeyID)
	if err != nil {
		log.Printf("api: sync relays: load targets for key %d: %v", streamKeyID, err)
		return
	}
	cfgs := make([]rtmp.RelayTargetConfig, 0, len(targets))
	for _, t := range targets {
		cfgs = append(cfgs, rtmp.RelayTargetConfig{
			ID:           t.ID,
			StreamKeyID:  t.StreamKeyID,
			Platform:     t.Platform,
			Name:         t.Name,
			RTMPURL:      t.RTMPURL,
			StreamSecret: t.StreamSecret,
			Enabled:      t.IsEnabled,
		})
	}
	rt.relays.SyncTargets(streamKeyID, cfgs)
}
