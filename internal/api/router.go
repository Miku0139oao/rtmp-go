package api

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/flv"
	"rtmp-relay/internal/record"
	"rtmp-relay/internal/recordupload"
	"rtmp-relay/internal/recsettings"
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
	// RTMPSPublicHost and RTMPSPublicPort optionally advertise a different
	// public RTMPS endpoint (e.g. an SNI-routed proxy on :443) in server-info;
	// empty/0 means the WebUI falls back to PublicDomain and RTMPSPort.
	RTMPSPublicHost string
	RTMPSPublicPort int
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
	// LiveOneTimeTracker, when set, is notified about one-time relay secrets
	// that become active on an already-live stream key mid-broadcast so the
	// ingest lifecycle still consumes them when that broadcast ends. When nil,
	// mid-broadcast bindings are not tracked for cleanup.
	LiveOneTimeTracker LiveOneTimeTracker
	// Alerts, when set, delivers test notifications for admin webhooks.
	Alerts *alert.Manager
	// AlertAllowPrivateNetworks lets webhook URLs point at loopback/private
	// addresses (off by default; SSRF protection, only for tests).
	AlertAllowPrivateNetworks bool
	// Recorder, when set and enabled, records live streams to local FLV files
	// and reports per-stream recording status in the API.
	Recorder *record.Manager
	// RecordingUploads, when set and enabled, uploads finalized local
	// recordings to an rclone remote and exposes the recording upload history
	// and retry endpoint. RecordingRuntime, when set, supersedes it so the
	// upload manager can be replaced at runtime by the admin settings API.
	RecordingUploads *recordupload.Manager
	RecordingRuntime RecordingRuntime
	// AuditRetentionDays and AuditMaxEntries configure audit-log pruning after
	// each recorded write action (0 disables that dimension).
	AuditRetentionDays int
	AuditMaxEntries    int
	// Version, Commit and BuildTime are build metadata shown in the startup
	// log and /api/v1/server-info (overridden via -ldflags -X main.*).
	Version   string
	Commit    string
	BuildTime string
}

// RecordingRuntime exposes the live recording/cloud runtime to the admin
// settings handlers: the environment-provided defaults, the current upload
// manager (swapped when cloud settings change) and applying validated
// effective settings without restarting the server.
type RecordingRuntime interface {
	Defaults() recsettings.Defaults
	CurrentUploads() *recordupload.Manager
	Apply(recsettings.Settings) error
}

// LiveOneTimeTracker records a one-time relay secret that became active on an
// already-live stream key after its broadcast started (target created or bound
// mid-broadcast). Callers hold the stream key lock, which serialises the call
// with the ingest lifecycle for that key.
type LiveOneTimeTracker interface {
	TrackLiveOneTimeSecret(streamKeyID, relayID int64, secret string)
}

// GraceFinalizer is optionally implemented by LiveOneTimeTracker. It finalizes
// a stream that was intentionally removed from the hub (kicked) while in the
// ingest grace state. The caller must hold the stream key lock
// (StreamKeyLocker) for the stream's key.
type GraceFinalizer interface {
	FinalizeKickedStream(s *rtmp.Stream)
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

// LockMany acquires the stripes for every given stream key id (deduplicated,
// in ascending stripe order to avoid deadlocks) and returns one unlock
// function. Used for mutations of shared relay targets, which affect all their
// bound stream keys at once.
func (l *StreamKeyLocker) LockMany(ids []int64) func() {
	seen := make(map[int]struct{}, len(ids))
	stripes := make([]int, 0, len(ids))
	for _, id := range ids {
		s := int(uint64(id) % streamKeyLockStripes)
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		stripes = append(stripes, s)
	}
	sort.Ints(stripes)
	for _, s := range stripes {
		l.locks[s].Lock()
	}
	return func() {
		for i := len(stripes) - 1; i >= 0; i-- {
			l.locks[stripes[i]].Unlock()
		}
	}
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
	passkeyAuthMu    sync.Mutex
	bcryptSem        chan struct{}
	keyLocks         *StreamKeyLocker
	oneTimeTrack     LiveOneTimeTracker
	graceFinalize    GraceFinalizer
	recorder         *record.Manager
	uploads          *recordupload.Manager
	recordingRuntime RecordingRuntime
	alerts           *alert.Manager
	// webhookMu serialises alert webhook mutations (read-modify-write updates,
	// the webhook count limit and deletes).
	webhookMu sync.Mutex
	// relayMu serialises every relay target / binding mutation so that shared
	// target edits and binding changes never interleave with each other's
	// SyncTargets calls. Key stripes (keyLocks) are taken after relayMu when
	// needed to serialise with the ingest lifecycle for the bound keys.
	relayMu sync.Mutex
	// recordingMu serialises recording-settings updates (DB overrides + runtime
	// Apply) against each other (Lock) and against upload-manager actions that
	// must not race a manager swap such as retry and the settings view (RLock).
	recordingMu sync.RWMutex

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
		opts:         opts,
		db:           database,
		hub:          hub,
		relays:       relays,
		tokens:       tokens,
		mw:           auth.NewMiddleware(tokens, database),
		stats:        NewStatsEngine(hub, relays),
		access:       newAccessLog(accessLogMaxEntries, latencyWindow, latencyMaxSamples),
		ws:           newWSHub(),
		api:          http.NewServeMux(),
		static:       newStaticHandler(),
		logins:       newLoginLimiter(),
		pkBegins:     newFixedWindowLimiter(60, time.Minute),
		ceremonies:   newCeremonyStore(),
		bcryptSem:    make(chan struct{}, bcryptConcurrency),
		keyLocks:     keyLocker,
		oneTimeTrack: opts.LiveOneTimeTracker,
		alerts:       opts.Alerts,
	}
	rt.recorder = opts.Recorder
	rt.recordingRuntime = opts.RecordingRuntime
	rt.uploads = opts.RecordingUploads
	if gf, ok := opts.LiveOneTimeTracker.(GraceFinalizer); ok {
		rt.graceFinalize = gf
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

// lockStreamKeys acquires the stripes for several stream keys at once (see
// StreamKeyLocker.LockMany).
func (rt *Router) lockStreamKeys(ids []int64) func() {
	return rt.keyLocks.LockMany(ids)
}

// Close stops the stats loop and closes WebSocket clients.
func (rt *Router) Close() {
	if rt.cancel != nil {
		rt.cancel()
		<-rt.statsDone
	}
	rt.ws.closeAll()
}

// uploadsManager returns the live upload manager (dynamic when a recording
// runtime is wired, otherwise the static option used by tests).
func (rt *Router) uploadsManager() *recordupload.Manager {
	if rt.recordingRuntime != nil {
		return rt.recordingRuntime.CurrentUploads()
	}
	return rt.uploads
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
	m.Handle("POST /api/v1/auth/passkeys/register/finish", rt.protect(rt.audited("passkey.create", rt.handlePasskeyRegisterFinish)))
	m.Handle("DELETE /api/v1/auth/passkeys/{id}", rt.protect(rt.audited("passkey.delete", rt.handleDeletePasskey)))
	m.Handle("GET /api/v1/server-info", rt.protect(rt.handleServerInfo))
	m.Handle("GET /api/v1/access-log", rt.admin(rt.handleAccessLog))
	m.Handle("GET /api/v1/audit-logs", rt.admin(rt.handleListAuditLogs))
	m.Handle("GET /api/v1/config/export", rt.admin(rt.handleExportConfig))
	m.Handle("POST /api/v1/config/import", rt.admin(rt.audited("config.import", rt.handleImportConfig)))

	m.Handle("GET /api/v1/webhooks", rt.admin(rt.handleListWebhooks))
	m.Handle("POST /api/v1/webhooks", rt.admin(rt.audited("webhook.create", rt.handleCreateWebhook)))
	m.Handle("PUT /api/v1/webhooks/{id}", rt.admin(rt.audited("webhook.update", rt.handleUpdateWebhook)))
	m.Handle("DELETE /api/v1/webhooks/{id}", rt.admin(rt.audited("webhook.delete", rt.handleDeleteWebhook)))
	m.Handle("POST /api/v1/webhooks/{id}/test", rt.admin(rt.audited("webhook.test", rt.handleTestWebhook)))

	m.Handle("GET /api/v1/streams", rt.protect(rt.handleListStreams))
	m.Handle("DELETE /api/v1/streams/{id}", rt.protect(rt.handleKickStream))

	m.Handle("GET /api/v1/recordings", rt.protect(rt.handleListRecordings))
	m.Handle("POST /api/v1/recordings/{id}/retry", rt.protect(rt.audited("recording.upload_retry", rt.handleRetryRecording)))
	m.Handle("GET /api/v1/recordings/settings", rt.admin(rt.handleGetRecordingSettings))
	m.Handle("PUT /api/v1/recordings/settings", rt.admin(rt.audited("recording.settings_update", rt.handleUpdateRecordingSettings)))
	m.Handle("POST /api/v1/recordings/settings/test", rt.admin(rt.audited("recording.settings_test", rt.handleTestRecordingDestination)))
	m.Handle("POST /api/v1/recordings/settings/rclone-config", rt.admin(rt.audited("recording.rclone_config_update", rt.handleWriteRcloneConfig)))
	m.Handle("POST /api/v1/recordings/settings/rclone-remote/test", rt.admin(rt.audited("recording.rclone_remote_test", rt.handleTestRcloneRemote)))
	m.Handle("POST /api/v1/recordings/settings/rclone-remote", rt.admin(rt.audited("recording.rclone_remote_configure", rt.handleConfigureRcloneRemote)))

	m.Handle("GET /api/v1/stream-keys", rt.protect(rt.handleListStreamKeys))
	m.Handle("POST /api/v1/stream-keys", rt.protect(rt.audited("stream_key.create", rt.handleCreateStreamKey)))
	m.Handle("PUT /api/v1/stream-keys/{id}", rt.protect(rt.audited("stream_key.update", rt.handleUpdateStreamKey)))
	m.Handle("DELETE /api/v1/stream-keys/{id}", rt.protect(rt.audited("stream_key.delete", rt.handleDeleteStreamKey)))

	m.Handle("GET /api/v1/stream-keys/{id}/relays", rt.protect(rt.handleListRelays))
	m.Handle("POST /api/v1/stream-keys/{id}/relays", rt.protect(rt.audited("relay.create", rt.handleCreateRelay)))
	m.Handle("PUT /api/v1/stream-keys/{id}/relays/{relayID}", rt.protect(rt.audited("relay.bind", rt.handleBindRelay)))
	m.Handle("DELETE /api/v1/stream-keys/{id}/relays/{relayID}", rt.protect(rt.audited("relay.unbind", rt.handleUnbindRelay)))
	m.Handle("GET /api/v1/relays", rt.protect(rt.handleListAllRelays))
	m.Handle("POST /api/v1/relays", rt.protect(rt.audited("relay.create", rt.handleCreateRelayStandalone)))
	m.Handle("GET /api/v1/relays/{id}/secret", rt.protect(rt.handleRevealRelaySecret))
	m.Handle("PUT /api/v1/relays/{id}", rt.protect(rt.audited("relay.update", rt.handleUpdateRelay)))
	m.Handle("PUT /api/v1/relays/{id}/stream-keys", rt.protect(rt.audited("relay.bindings_update", rt.handleSetRelayStreamKeys)))
	m.Handle("PUT /api/v1/relays/{id}/stream-keys/{keyID}", rt.protect(rt.audited("relay.binding_toggle", rt.handleSetRelayBindingEnabled)))
	m.Handle("DELETE /api/v1/relays/{id}", rt.protect(rt.audited("relay.delete", rt.handleDeleteRelay)))
	m.Handle("POST /api/v1/relays/{id}/toggle", rt.protect(rt.audited("relay.toggle", rt.handleToggleRelay)))
	m.Handle("POST /api/v1/relays/{id}/restart", rt.protect(rt.audited("relay.restart", rt.handleRestartRelay)))
	m.Handle("PUT /api/v1/relays/{id}/candidate", rt.protect(rt.audited("relay.select_key", rt.handleSetRelayCandidate)))
	m.Handle("PUT /api/v1/stream-keys/{id}/relays/{relayID}/live", rt.protect(rt.audited("relay.live_toggle", rt.handleSetRelayLiveOverride)))
	m.Handle("PUT /api/v1/stream-keys/{id}/broadcast-plan", rt.protect(rt.audited("stream_key.broadcast_plan", rt.handleApplyBroadcastPlan)))
	m.Handle("DELETE /api/v1/stream-keys/{id}/broadcast-plan", rt.protect(rt.audited("stream_key.broadcast_plan_cancel", rt.handleCancelBroadcastPlan)))

	m.Handle("GET /api/v1/users", rt.admin(rt.handleListUsers))
	m.Handle("POST /api/v1/users", rt.admin(rt.audited("user.create", rt.handleCreateUser)))
	m.Handle("PUT /api/v1/users/{id}", rt.admin(rt.audited("user.update", rt.handleUpdateUser)))
	m.Handle("DELETE /api/v1/users/{id}", rt.admin(rt.audited("user.delete", rt.handleDeleteUser)))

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
	case p == "/healthz":
		rt.handleHealthz(w, r)
	default:
		rt.static.ServeHTTP(w, r)
	}
}

// handleHealthz serves the lightweight unauthenticated liveness probe. It
// reports only that the HTTP server is up and never exposes configuration,
// stream or credential state.
func (rt *Router) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		auth.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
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
	// Snapshots are taken atomically under the hub lock so a stream finalized
	// concurrently (grace expiry, kick, unregister) is omitted instead of
	// leaking the internal "ended" state into API/WebSocket views.
	snaps := rt.hub.Snapshots()
	runtimeByKey := rt.relays.AllSnapshots()
	out := make([]StreamView, 0, len(snaps))
	for _, snap := range snaps {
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
		state := snap.State
		if state == "" {
			state = rtmp.StreamStateLive
		}
		var graceUntil *time.Time
		if state == rtmp.StreamStateReconnecting && !snap.GraceUntil.IsZero() {
			t := snap.GraceUntil.UTC()
			graceUntil = &t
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
			State:         state,
			GraceUntil:    graceUntil,
			Recording:     rt.recordingViewFor(snap.ID),
		})
	}
	return out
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

// relayTargetsFor loads the current DB relay configs of a stream key.
func (rt *Router) relayTargetsFor(streamKeyID int64) ([]rtmp.RelayTargetConfig, bool) {
	targets, err := rt.db.ListRelayTargetsByStreamKey(rt.ctx(), streamKeyID)
	if err != nil {
		log.Printf("api: sync relays: load targets for key %d: %v", streamKeyID, err)
		return nil, false
	}
	cfgs := make([]rtmp.RelayTargetConfig, 0, len(targets))
	for _, t := range targets {
		var candidateKey int64
		if t.PreferredStreamKeyID != nil {
			candidateKey = *t.PreferredStreamKeyID
		}
		cfgs = append(cfgs, rtmp.RelayTargetConfig{
			ID:                   t.ID,
			StreamKeyID:          streamKeyID,
			Platform:             t.Platform,
			Name:                 t.Name,
			RTMPURL:              t.RTMPURL,
			StreamSecret:         t.StreamSecret,
			Enabled:              t.IsEnabled,
			IsOneTime:            t.IsOneTime,
			CandidateStreamKeyID: candidateKey,
			BindingDisabled:      t.BindingDisabled,
		})
	}
	return cfgs, true
}

// syncRelays pushes the current DB relay list of a stream key to the relay
// manager (hot add/remove/toggle/edit). It is a no-op when the key is offline.
// When the change can affect other keys bound to a shared target, use
// syncRelaysForKeys / syncRelaysForTarget instead so every affected live key is
// updated in one election pass.
func (rt *Router) syncRelays(streamKeyID int64) {
	if cfgs, ok := rt.relayTargetsFor(streamKeyID); ok {
		rt.relays.SyncTargets(streamKeyID, cfgs)
	}
}

// syncRelaysForKeys pushes fresh relay lists to every listed stream key in a
// single atomic election pass, so shared-target changes never let a key be
// elected against another live key's stale list.
func (rt *Router) syncRelaysForKeys(keyIDs []int64) {
	lists := make(map[int64][]rtmp.RelayTargetConfig, len(keyIDs))
	for _, id := range keyIDs {
		if cfgs, ok := rt.relayTargetsFor(id); ok {
			lists[id] = cfgs
		}
	}
	if len(lists) > 0 {
		rt.relays.SyncTargetsBatch(lists)
	}
}

// syncRelaysForTarget pushes fresh relay lists to every stream key bound to
// relayID so shared target edits/toggles/deletes hot-apply everywhere.
func (rt *Router) syncRelaysForTarget(relayID int64) {
	ids, err := rt.db.ListStreamKeyIDsByRelayTarget(rt.ctx(), relayID)
	if err != nil {
		log.Printf("api: sync relays: load bindings for relay %d: %v", relayID, err)
		return
	}
	rt.syncRelaysForKeys(ids)
}
