package rtmp

import (
	"context"
	"errors"
	"log"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Relay worker states surfaced to the API/UI.
const (
	RelayStateConnecting     = "connecting"
	RelayStateConnected      = "connected"
	RelayStateReconnecting   = "reconnecting"
	RelayStateError          = "error"
	RelayStateDisabled       = "disabled"
	RelayStateOffline        = "offline"
	RelayStateAwaitingSecret = "awaiting_secret"
	// RelayStateStandby marks an enabled bound target on a live stream key
	// that is not elected to publish because another live stream key sharing
	// the target owns it (shared targets publish from at most one key at a
	// time).
	RelayStateStandby = "standby"
)

const (
	defaultRelayQueueSize   = 256
	defaultRelayBaseBackoff = time.Second
	defaultRelayMaxBackoff  = 10 * time.Second
	defaultRelayDialTimeout = 10 * time.Second
	defaultRelayMaxRetries  = 10
	sessionSubBuffer        = 1024
	// relayStableConnectionReset is how long a relay connection must stay up
	// before it counts as healthy: a drop after at least this long starts a
	// fresh consecutive-failure streak and resets the reconnect backoff, while
	// shorter-lived connections (including a platform that accepts publish and
	// immediately closes) count toward MaxRetries.
	relayStableConnectionReset = 30 * time.Second
	// relayOwnerReclaimWindow is how long the most recently departed owner of a
	// shared target may reclaim it when its stream key resumes publishing (a
	// replacement publish reconnecting after the old session was torn down).
	relayOwnerReclaimWindow = 15 * time.Second
)

// Relay lifecycle event kinds delivered through RelayManagerOptions.OnEvent.
const (
	RelayEventDisconnected   = "relay.disconnected"
	RelayEventRetryExhausted = "relay.retry_exhausted"
)

// RelayEvent describes a relay lifecycle transition worth alerting on. Error
// is already sanitized and never contains the target's stream secret.
type RelayEvent struct {
	Kind                string
	TargetID            int64
	StreamKeyID         int64
	StreamKeyTitle      string
	Username            string
	Platform            string
	Name                string
	Error               string
	ErrorClass          string
	RetryExhausted      bool
	ConsecutiveFailures int
	ReconnectCount      uint64
	IsOneTime           bool
	OccurredAt          time.Time
}

// RelayTargetConfig is the immutable config of one relay destination.
type RelayTargetConfig struct {
	ID           int64
	StreamKeyID  int64
	Platform     string
	Name         string
	RTMPURL      string
	StreamSecret string
	Enabled      bool
	IsOneTime    bool
	// CandidateStreamKeyID is the shared target's persisted candidate key
	// (preferred_stream_key_id) when one is set: it owns the target whenever it
	// is live and eligible. Zero means automatic (first live wins).
	CandidateStreamKeyID int64
	// BindingDisabled is the persistent per-key switch
	// (stream_key_relays.is_enabled = 0): this stream key does not relay to the
	// target by default. A live temporary override (SetLiveOverride) supersedes
	// it for one broadcast; the target's Enabled master switch always wins.
	BindingDisabled bool
}

// RelayRuntime is a point-in-time status snapshot of one relay worker.
type RelayRuntime struct {
	TargetID       int64
	State          string
	DroppedFrames  uint64
	ReconnectCount uint64
	LastError      string
	// ErrorClass classifies LastError: "" (no error), RelayErrorClassRetryable
	// or RelayErrorClassPermanent.
	ErrorClass string
	// RetryExhausted is true when the worker gave up automatic reconnection and
	// stays in state "error" until it is force-restarted or retargeted.
	RetryExhausted bool
	BytesSent      uint64
	QueueLen       int
}

// RelayManagerOptions tunes relay workers (tests use shorter backoffs).
type RelayManagerOptions struct {
	QueueSize   int
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
	DialTimeout time.Duration
	// AllowPrivateNetworks permits relay targets on loopback/private/link-local
	// addresses. Off by default so non-admin users cannot use relays for SSRF.
	AllowPrivateNetworks bool
	// MaxRetries is the maximum number of consecutive failed attempts (a failed
	// connect, or a connection that drops before staying up for 30 seconds)
	// before a worker stops reconnecting and stays in the error state. Zero
	// uses the default (10); negative values mean unlimited retries.
	MaxRetries int
	// OnEvent, when set, is called from relay worker goroutines for
	// relay.disconnected and relay.retry_exhausted events. It must be fast and
	// must never block (the alert manager enqueues onto a bounded queue).
	OnEvent func(RelayEvent)
}

func (o RelayManagerOptions) withDefaults() RelayManagerOptions {
	if o.QueueSize <= 0 {
		o.QueueSize = defaultRelayQueueSize
	}
	if o.BaseBackoff <= 0 {
		o.BaseBackoff = defaultRelayBaseBackoff
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = defaultRelayMaxBackoff
	}
	if o.MaxBackoff < o.BaseBackoff {
		o.MaxBackoff = o.BaseBackoff
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = defaultRelayDialTimeout
	}
	if o.MaxRetries == 0 {
		o.MaxRetries = defaultRelayMaxRetries
	}
	return o
}

// RelayManager owns one relay session per live stream key and elects at most
// one active session per relay target, so two live stream keys bound to the
// same shared target never publish to the same platform stream at once.
type RelayManager struct {
	hub  *Hub
	opts RelayManagerOptions

	mu       sync.Mutex
	sessions map[int64]*relaySession
	// owners maps a relay target id to the live session currently elected to
	// publish to it (absent when no eligible bound key is live).
	owners map[int64]*relaySession
	// recent maps a relay target id to the stream key that owned it when its
	// session stopped, so a replacement broadcast of that key starting shortly
	// afterwards regains ownership instead of being treated as a newcomer.
	recent map[int64]recentRelayOwner
	// pendingOverrides parks a session's temporary per-broadcast switches when
	// its publisher was replaced and the old session was torn down before the
	// replacement's StartStream ran (the common production order: the hub
	// already holds the new stream when the old connection finalizes). The
	// replacement session consumes them within reclaimWindow; any other
	// session start or a real broadcast end discards them.
	pendingOverrides map[int64]pendingRelayOverrides
	// reclaimWindow bounds how long a recent entry can reclaim ownership
	// (relayOwnerReclaimWindow; tests may shorten it).
	reclaimWindow time.Duration

	// slotMu serialises lastWorker updates (restartWorker runs without mu).
	slotMu     sync.Mutex
	lastWorker map[int64]*relayWorker
}

// recentRelayOwner records the key that owned a shared target when its relay
// session stopped, and when.
type recentRelayOwner struct {
	keyID int64
	at    time.Time
}

// pendingRelayOverrides holds the live overrides of a session that was
// detached because a replacement publish for the same key had already
// registered in the hub, waiting for the replacement's StartStream.
type pendingRelayOverrides struct {
	overrides map[int64]bool
	at        time.Time
}

// NewRelayManager creates a RelayManager bound to hub.
func NewRelayManager(hub *Hub, opts RelayManagerOptions) *RelayManager {
	if hub == nil {
		hub = NewHub()
	}
	return &RelayManager{
		hub:              hub,
		opts:             opts.withDefaults(),
		sessions:         make(map[int64]*relaySession),
		owners:           make(map[int64]*relaySession),
		recent:           make(map[int64]recentRelayOwner),
		pendingOverrides: make(map[int64]pendingRelayOverrides),
		reclaimWindow:    relayOwnerReclaimWindow,
		lastWorker:       make(map[int64]*relayWorker),
	}
}

// StartStream attaches a relay session to a live stream. loadTargets is called
// once, under the manager lock after the session is registered, and returns
// every configured relay (enabled or not); only enabled targets with a secret
// get an elected worker (other live keys sharing a target are put on standby).
// Loading inside the lock guarantees a concurrent SyncTargets either observes
// the new session or is reflected in the loaded list.
func (m *RelayManager) StartStream(stream *Stream, loadTargets func() []RelayTargetConfig) {
	m.StartStreamWithPlan(stream, loadTargets, nil)
}

// StartStreamWithPlan is StartStream with a scheduled next-broadcast override
// plan (relay target id -> forced switch). The plan is merged into the new
// session's overrides before the first election so a target cannot publish
// against the plan and then be stopped; live overrides carried over from a
// replacement session win over the plan for the same target. It reports
// whether the session was actually installed (false when the stream was stale
// or resumed an existing session).
func (m *RelayManager) StartStreamWithPlan(stream *Stream, loadTargets func() []RelayTargetConfig, plan map[int64]bool) bool {
	if stream == nil {
		return false
	}
	keyID := stream.Info().StreamKeyID
	sub, err := m.hub.Subscribe(stream, "relay", sessionSubBuffer)
	if err != nil {
		return false
	}
	sess := &relaySession{
		mgr:         m,
		stream:      stream,
		streamKeyID: keyID,
		sub:         sub,
		workers:     make(map[int64]*relayWorker),
		targets:     make(map[int64]RelayTargetConfig),
		standby:     make(map[int64]RelayTargetConfig),
		overrides:   make(map[int64]bool),
		stopCh:      make(chan struct{}),
	}

	m.mu.Lock()
	// Ignore a late call from a publisher that has already been replaced or
	// unregistered; installing its session would evict the newer stream's.
	if cur := m.hub.Get(stream.Info().App, stream.Info().StreamKey); cur != stream {
		m.mu.Unlock()
		sub.Close()
		return false
	}
	old := m.sessions[keyID]
	if old != nil && old.stream == stream {
		// The same stream resumed after an ingest grace period: its relay
		// session and workers were kept alive, so leave them untouched.
		m.mu.Unlock()
		sub.Close()
		return false
	}
	if old != nil && old.stream != stream && old.stream.ID > stream.ID {
		m.mu.Unlock()
		sub.Close()
		return false
	}
	m.sessions[keyID] = sess
	affected := make(map[int64]struct{})
	if old != nil && old != sess {
		// A replacement publish for the same stream key keeps that key's active
		// ownership of shared targets: hand the old session's ownership to the
		// replacement before re-electing, so another live key bound to the same
		// target does not take it over just because its stream started earlier.
		for _, id := range old.targetIDs() {
			affected[id] = struct{}{}
			if m.owners[id] == old {
				m.owners[id] = sess
			}
		}
		// Temporary per-broadcast switches survive a replacement publish of the
		// same key (for example an OBS reconnect) just like ownership does.
		old.mu.Lock()
		for id, v := range old.overrides {
			sess.overrides[id] = v
		}
		old.mu.Unlock()
		delete(m.pendingOverrides, keyID)
	} else if pending, ok := m.pendingOverrides[keyID]; ok {
		// The old session was already torn down for a replacement publish and
		// parked its overrides; pick them up unless the reclaim window passed
		// (then this is a new broadcast and the persistent switches apply).
		delete(m.pendingOverrides, keyID)
		if time.Since(pending.at) <= m.reclaimWindow {
			for id, v := range pending.overrides {
				sess.overrides[id] = v
			}
		}
	}
	// Scheduled next-broadcast overrides apply to this new broadcast; live
	// overrides carried over above win if both somehow exist.
	for id, v := range plan {
		if _, exists := sess.overrides[id]; !exists {
			sess.overrides[id] = v
		}
	}
	var targets []RelayTargetConfig
	if loadTargets != nil {
		targets = loadTargets()
	}
	// Apply the loaded targets while still holding the manager lock so a
	// concurrent SyncTargets (which needs the lock to find the session) cannot
	// be overtaken by this older snapshot.
	for _, id := range sess.setTargets(targets) {
		affected[id] = struct{}{}
	}
	if old != nil && old != sess {
		old.stop()
	}
	for id := range affected {
		m.reconcileTargetLocked(id)
	}
	m.mu.Unlock()

	go sess.dispatch()
	return true
}

// SyncTargets reconciles the running session for streamKeyID with the latest
// target list (hot add/remove/toggle/edit while live). It is a no-op when the
// stream is offline. Shared target ownership is re-elected for every target
// whose desired config changed.
func (m *RelayManager) SyncTargets(streamKeyID int64, targets []RelayTargetConfig) {
	m.SyncTargetsBatch(map[int64][]RelayTargetConfig{streamKeyID: targets})
}

// SyncTargetsBatch installs the latest target lists for several stream keys and
// reconciles shared-target ownership once every list is in place. Use it
// whenever an edit can change the desired state of a target on more than one
// live key (target toggle/edit/delete, binding or candidate change): syncing
// keys one at a time would let the first synced key be elected against other
// sessions' stale lists (for example promoting a bystander to a target that is
// being disabled, or electing a later-starting key over the earliest one).
// Offline keys are ignored.
func (m *RelayManager) SyncTargetsBatch(lists map[int64][]RelayTargetConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	affected := make(map[int64]struct{})
	for keyID, targets := range lists {
		sess := m.sessions[keyID]
		if sess == nil {
			continue
		}
		for _, id := range sess.setTargets(targets) {
			affected[id] = struct{}{}
		}
	}
	for id := range affected {
		m.reconcileTargetLocked(id)
	}
}

// RestartWorker force-reconnects a single relay worker of streamKeyID. It
// returns false when the stream is offline, the target is disabled, the key is
// only on standby for the target, or no worker exists.
func (m *RelayManager) RestartWorker(streamKeyID, targetID int64) bool {
	m.mu.Lock()
	sess := m.sessions[streamKeyID]
	m.mu.Unlock()
	if sess == nil {
		return false
	}
	return sess.restartWorker(targetID)
}

// RestartTarget force-reconnects the active worker of targetID. A shared
// target runs at most one worker (the elected owner key), so only that worker
// is restarted. It returns true when the target had a running worker.
func (m *RelayManager) RestartTarget(targetID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.owners[targetID]
	if sess == nil || m.sessions[sess.streamKeyID] != sess {
		return false
	}
	return sess.restartWorker(targetID)
}

// ActiveStreamKey returns the stream key id currently elected to publish to
// targetID, or 0 when no bound stream key is live (or the target is not
// eligible).
func (m *RelayManager) ActiveStreamKey(targetID int64) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess := m.owners[targetID]; sess != nil && m.sessions[sess.streamKeyID] == sess {
		return sess.streamKeyID
	}
	return 0
}

// SetLiveOverride sets (or clears, when enabled is nil) the temporary
// per-broadcast relay switch of streamKeyID's live session for targetID. The
// override supersedes the session's persistent per-key binding switch
// (BindingDisabled) in both directions for this broadcast only; the target's
// Enabled master switch is never overridden. Overrides are in-memory and
// disappear when the broadcast ends (or are carried over to a replacement
// publish of the same key). It returns false when streamKeyID has no live relay
// session or is not bound to targetID.
func (m *RelayManager) SetLiveOverride(streamKeyID, targetID int64, enabled *bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.sessions[streamKeyID]
	if sess == nil {
		return false
	}
	sess.mu.Lock()
	_, bound := sess.targets[targetID]
	if !bound || sess.stopped {
		sess.mu.Unlock()
		return false
	}
	if enabled == nil {
		delete(sess.overrides, targetID)
	} else {
		sess.overrides[targetID] = *enabled
	}
	sess.mu.Unlock()
	m.reconcileTargetLocked(targetID)
	return true
}

// HasSession reports whether streamKeyID currently has an active relay
// session (a live broadcast whose relays are managed by this manager).
func (m *RelayManager) HasSession(streamKeyID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.sessions[streamKeyID]
	if sess == nil {
		return false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return !sess.stopped
}

// SetLiveOverrides replaces the temporary switches of several targets on
// streamKeyID's live session in one step without reconciling (the caller
// follows with a batch sync so all affected targets are re-elected once). A
// nil value clears the override for that target. It returns false when
// streamKeyID has no live session or any target is not bound to it.
func (m *RelayManager) SetLiveOverrides(streamKeyID int64, overrides map[int64]*bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.sessions[streamKeyID]
	if sess == nil {
		return false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.stopped {
		return false
	}
	for id := range overrides {
		if _, bound := sess.targets[id]; !bound {
			return false
		}
	}
	for id, v := range overrides {
		if v == nil {
			delete(sess.overrides, id)
		} else {
			sess.overrides[id] = *v
		}
	}
	return true
}

// ClearLiveOverrides removes every temporary per-broadcast relay switch of
// streamKeyID's live session and any switches parked for a replacement publish
// of the same key, returning how many were cleared. It does not reconcile; the
// caller follows with a batch sync so every affected target is re-elected once
// against the restored persistent switches. The boolean reports whether a live
// relay session existed (false when the key is offline or its session stopped).
// Parked switches are counted only while they are still reclaimable (inside the
// reclaim window and with the replacement stream registered in the hub), so
// the count matches LiveOverrides and ClearLiveOverridesFor; stale parked
// entries are still discarded either way.
func (m *RelayManager) ClearLiveOverrides(streamKeyID int64) (int, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cleared := 0
	if parked, has := m.pendingOverrides[streamKeyID]; has {
		if time.Since(parked.at) <= m.reclaimWindow && m.hub != nil && m.hub.FindByStreamKeyID(streamKeyID) != nil {
			cleared += len(parked.overrides)
		}
		delete(m.pendingOverrides, streamKeyID)
	}
	sess := m.sessions[streamKeyID]
	if sess == nil {
		return cleared, false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.stopped {
		return cleared, false
	}
	cleared += len(sess.overrides)
	clear(sess.overrides)
	return cleared, true
}

// ClearLiveOverridesFor removes the listed targets' temporary per-broadcast
// switches from streamKeyID's live session (if any) and from switches parked
// for a replacement publish of the same key, returning how many were removed;
// other targets' switches are left untouched. It does not reconcile; the caller
// follows with a batch sync. Like ClearLiveOverrides, parked switches are
// counted only while they are still reclaimable (inside the reclaim window and
// with the replacement stream registered in the hub); stale parked entries are
// still discarded either way.
func (m *RelayManager) ClearLiveOverridesFor(streamKeyID int64, targetIDs []int64) int {
	if len(targetIDs) == 0 {
		return 0
	}
	listed := make(map[int64]struct{}, len(targetIDs))
	for _, id := range targetIDs {
		listed[id] = struct{}{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cleared := 0
	if parked, has := m.pendingOverrides[streamKeyID]; has {
		reclaimable := time.Since(parked.at) <= m.reclaimWindow && m.hub != nil && m.hub.FindByStreamKeyID(streamKeyID) != nil
		for id := range listed {
			if _, ok := parked.overrides[id]; ok {
				delete(parked.overrides, id)
				if reclaimable {
					cleared++
				}
			}
		}
		if len(parked.overrides) == 0 {
			delete(m.pendingOverrides, streamKeyID)
		} else {
			m.pendingOverrides[streamKeyID] = parked
		}
	}
	sess := m.sessions[streamKeyID]
	if sess == nil {
		return cleared
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.stopped {
		return cleared
	}
	for id := range listed {
		if _, ok := sess.overrides[id]; ok {
			delete(sess.overrides, id)
			cleared++
		}
	}
	return cleared
}

// SetLiveOverridesAndTargets installs the latest target list and the given
// temporary per-broadcast switches together on streamKeyID's live session and
// reconciles every affected target once. It is the recovery path for an apply
// whose live session still held a stale target list; it returns false when
// there is no live session, the session is stopping, or an override names a
// target absent from targets (leaving the session untouched).
func (m *RelayManager) SetLiveOverridesAndTargets(streamKeyID int64, targets []RelayTargetConfig, overrides map[int64]*bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.sessions[streamKeyID]
	if sess == nil {
		return false
	}
	inTargets := make(map[int64]struct{}, len(targets))
	for _, t := range targets {
		inTargets[t.ID] = struct{}{}
	}
	for id := range overrides {
		if _, ok := inTargets[id]; !ok {
			return false
		}
	}
	sess.mu.Lock()
	stopped := sess.stopped
	sess.mu.Unlock()
	if stopped {
		return false
	}
	affected := sess.setTargets(targets)
	sess.mu.Lock()
	if sess.stopped {
		sess.mu.Unlock()
		return false
	}
	for id, v := range overrides {
		if _, ok := inTargets[id]; !ok {
			continue
		}
		if v == nil {
			delete(sess.overrides, id)
		} else {
			sess.overrides[id] = *v
		}
	}
	sess.mu.Unlock()
	for _, id := range affected {
		m.reconcileTargetLocked(id)
	}
	return true
}

// LiveOverrides returns a copy of the temporary per-broadcast relay switches
// of streamKeyID's live session (target id -> forced enabled). It returns nil
// when the stream key has no live relay session. Between the teardown of a
// replaced broadcast's session and the replacement's StartStream the switches
// are parked; while a replacement stream is registered in the hub and the
// reclaim window is still open they are reported too, so summaries and per-key
// views agree with what the replacement will adopt (and with
// ClearLiveOverrides).
func (m *RelayManager) LiveOverrides(streamKeyID int64) map[int64]bool {
	// Read the map while still holding m.mu so the lookup cannot straddle a
	// StartStream replacement that swaps the session and clears the old map.
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.sessions[streamKeyID]
	if sess == nil {
		pending, ok := m.pendingOverrides[streamKeyID]
		if !ok || len(pending.overrides) == 0 || time.Since(pending.at) > m.reclaimWindow {
			return nil
		}
		if m.hub == nil || m.hub.FindByStreamKeyID(streamKeyID) == nil {
			return nil
		}
		out := make(map[int64]bool, len(pending.overrides))
		for id, v := range pending.overrides {
			out[id] = v
		}
		return out
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if len(sess.overrides) == 0 {
		return nil
	}
	out := make(map[int64]bool, len(sess.overrides))
	for id, v := range sess.overrides {
		out[id] = v
	}
	return out
}

// LiveOverride returns the temporary per-broadcast switch of streamKeyID's
// live session for targetID and whether one is set.
func (m *RelayManager) LiveOverride(streamKeyID, targetID int64) (bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.sessions[streamKeyID]
	if sess == nil {
		return false, false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	v, ok := sess.overrides[targetID]
	return v, ok
}

// StopStream stops the relay session belonging to stream (if it is still
// current) and re-elects owners for every target it was bound to, so a standby
// live key on a shared target takes over automatically.
func (m *RelayManager) StopStream(stream *Stream) {
	if stream == nil {
		return
	}
	keyID := stream.Info().StreamKeyID
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.sessions[keyID]
	if sess == nil || sess.stream != stream {
		return
	}
	m.detachSessionLocked(sess)
}

// detachSessionLocked removes s from the live sessions, stops its workers and
// re-elects owners for every target it was bound to, so a standby live key on a
// shared target takes over automatically. Targets s owned are recorded in
// recent so a replacement session for the same key can reclaim them. The caller
// holds m.mu.
func (m *RelayManager) detachSessionLocked(s *relaySession) {
	delete(m.sessions, s.streamKeyID)
	affected := s.targetIDs()
	now := time.Now()
	for _, id := range affected {
		if m.owners[id] == s {
			m.recent[id] = recentRelayOwner{keyID: s.streamKeyID, at: now}
		}
	}
	// When the hub already holds a different stream for the same app/key this
	// session is being torn down as part of a replacement publish, not at the
	// end of the broadcast: park its temporary switches for the replacement's
	// StartStream (which runs after this onPublishEnd in that ordering). A real
	// broadcast end discards them together with the session.
	replaced := false
	if s.stream != nil {
		info := s.stream.Info()
		if cur := m.hub.Get(info.App, info.StreamKey); cur != nil && cur != s.stream {
			replaced = true
		}
	}
	if replaced {
		s.mu.Lock()
		if len(s.overrides) > 0 {
			cp := make(map[int64]bool, len(s.overrides))
			for id, v := range s.overrides {
				cp[id] = v
			}
			m.pendingOverrides[s.streamKeyID] = pendingRelayOverrides{overrides: cp, at: now}
		} else {
			delete(m.pendingOverrides, s.streamKeyID)
		}
		s.mu.Unlock()
	} else {
		delete(m.pendingOverrides, s.streamKeyID)
	}
	s.stop()
	for _, id := range affected {
		m.reconcileTargetLocked(id)
	}
}

// StopAll stops every relay session (used on shutdown).
func (m *RelayManager) StopAll() {
	m.mu.Lock()
	sessions := make([]*relaySession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.sessions = make(map[int64]*relaySession)
	m.owners = make(map[int64]*relaySession)
	m.recent = make(map[int64]recentRelayOwner)
	m.pendingOverrides = make(map[int64]pendingRelayOverrides)
	m.mu.Unlock()
	for _, s := range sessions {
		s.stop()
	}
}

// Snapshot returns runtime status for every worker of a live stream key,
// ordered by target ID. Returns nil when the key is not live.
func (m *RelayManager) Snapshot(streamKeyID int64) []RelayRuntime {
	m.mu.Lock()
	sess := m.sessions[streamKeyID]
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.snapshot()
}

// AllSnapshots returns runtime statuses keyed by stream key ID.
func (m *RelayManager) AllSnapshots() map[int64][]RelayRuntime {
	m.mu.Lock()
	sessions := make([]*relaySession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()
	out := make(map[int64][]RelayRuntime, len(sessions))
	for _, s := range sessions {
		if snaps := s.snapshot(); len(snaps) > 0 {
			out[s.streamKeyID] = snaps
		}
	}
	return out
}

// ActiveSessionCount returns the number of live relay sessions.
func (m *RelayManager) ActiveSessionCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

// removeSession tears down s when its hub subscription closed (stream ended,
// grace expired or the publisher was replaced). It mirrors StopStream so a
// subscriber-close that wins the race against onPublishEnd still re-elects
// owners and promotes a standby key.
func (m *RelayManager) removeSession(s *relaySession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[s.streamKeyID] != s {
		return
	}
	m.detachSessionLocked(s)
}

// relaySession ties one live stream to its relay workers.
type relaySession struct {
	mgr         *RelayManager
	stream      *Stream
	streamKeyID int64
	sub         *Subscriber
	stopCh      chan struct{}

	mu      sync.Mutex
	workers map[int64]*relayWorker
	// targets is the latest desired target list (every bound target, enabled
	// or not). standby holds eligible targets this session is bound to but is
	// not elected to publish to because another live key owns them.
	targets map[int64]RelayTargetConfig
	standby map[int64]RelayTargetConfig
	// overrides holds the temporary per-broadcast relay switches for this live
	// session (target id -> forced enabled). They are in-memory only, supersede
	// the persistent per-key binding switch for this broadcast and disappear
	// when the session ends.
	overrides map[int64]bool
	stopped   bool
}

func (s *relaySession) dispatch() {
	defer s.sub.Close()
	for {
		select {
		case pkt, ok := <-s.sub.C:
			if !ok {
				s.mgr.removeSession(s)
				return
			}
			s.mu.Lock()
			if s.stopped {
				s.mu.Unlock()
				return
			}
			for _, w := range s.workers {
				w.enqueue(pkt)
			}
			s.mu.Unlock()
		case <-s.stopCh:
			return
		}
	}
}

func (s *relaySession) stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	close(s.stopCh)
	workers := make([]*relayWorker, 0, len(s.workers))
	for id, w := range s.workers {
		workers = append(workers, w)
		delete(s.workers, id)
	}
	for id := range s.targets {
		delete(s.targets, id)
	}
	for id := range s.standby {
		delete(s.standby, id)
	}
	clear(s.overrides)
	s.mu.Unlock()
	for _, w := range workers {
		w.stop()
	}
	s.sub.Close()
}

// setTargets installs the session's desired target list and returns every
// target id whose role may have changed (all new targets plus removed ones).
func (s *relaySession) setTargets(targets []RelayTargetConfig) []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil
	}
	next := make(map[int64]RelayTargetConfig, len(targets))
	affected := make([]int64, 0, len(targets)+len(s.targets))
	for _, t := range targets {
		next[t.ID] = t
		affected = append(affected, t.ID)
	}
	for id := range s.targets {
		if _, ok := next[id]; !ok {
			affected = append(affected, id)
		}
	}
	// A temporary switch only applies to a target the key is bound to.
	for id := range s.overrides {
		if _, ok := next[id]; !ok {
			delete(s.overrides, id)
		}
	}
	s.targets = next
	return affected
}

// targetIDs returns the ids in the session's current desired target list.
func (s *relaySession) targetIDs() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int64, 0, len(s.targets))
	for id := range s.targets {
		out = append(out, id)
	}
	return out
}

// applyTargetLocked makes the session's worker/standby state match cfg and its
// elected role. active reports whether this session owns cfg.ID. The caller
// holds the manager lock and this session's mu.
func (s *relaySession) applyTargetLocked(cfg RelayTargetConfig, active bool) {
	if s.stopped {
		return
	}
	id := cfg.ID
	if !active || !relayTargetEligible(cfg) {
		if w, ok := s.workers[id]; ok {
			w.stop()
			delete(s.workers, id)
		}
		if !active && relayTargetEligible(cfg) {
			// Eligible but owned by another live key: wait as a candidate
			// without opening a second publish connection.
			s.standby[id] = cfg
		} else {
			delete(s.standby, id)
		}
		return
	}
	delete(s.standby, id)
	if w, ok := s.workers[id]; ok {
		if sameConnectionTarget(w.config(), cfg) {
			// Display-only change (name/platform/candidate): update metadata
			// without dropping the live publish connection.
			w.setConfig(cfg)
			return
		}
		w.stop()
		delete(s.workers, id)
	}
	s.startWorkerLocked(cfg)
}

// effectiveTargetLocked returns the session's desired config for targetID with
// its live temporary switch applied to BindingDisabled. The caller holds
// s.mu.
func (s *relaySession) effectiveTargetLocked(targetID int64) (RelayTargetConfig, bool) {
	cfg, ok := s.targets[targetID]
	if !ok {
		return cfg, false
	}
	if v, has := s.overrides[targetID]; has {
		cfg.BindingDisabled = !v
	}
	return cfg, true
}

// removeTargetLocked stops the session's worker for a target that is no longer
// bound to its stream key and clears any standby state and live override.
func (s *relaySession) removeTargetLocked(targetID int64) {
	if w, ok := s.workers[targetID]; ok {
		w.stop()
		delete(s.workers, targetID)
	}
	delete(s.standby, targetID)
	delete(s.overrides, targetID)
}

func (s *relaySession) startWorkerLocked(cfg RelayTargetConfig) {
	seed := s.mgr.hub.Cache(s.stream)
	w := newRelayWorker(s, cfg, seed, s.mgr.opts)
	s.mgr.slotMu.Lock()
	prev := s.mgr.lastWorker[cfg.ID]
	s.mgr.lastWorker[cfg.ID] = w
	s.mgr.slotMu.Unlock()
	if prev != nil {
		// The new worker must not dial the platform until the previous worker
		// for this target has closed its outbound connection, so a hot switch
		// or failover never has two platform publishes open at once.
		w.waitFor = prev.done
	}
	s.workers[cfg.ID] = w
	go w.run()
}

// relayTargetEligible reports whether a live session may publish to a target:
// the target's global master switch is enabled, its stream secret is present
// and the session's effective per-key switch (live override applied to the
// persistent BindingDisabled) is on. An enabled one-time target waiting for its
// next secret is not eligible (no worker, no standby entry).
func relayTargetEligible(cfg RelayTargetConfig) bool {
	return cfg.Enabled && !cfg.BindingDisabled && cfg.StreamSecret != ""
}

// relaySessionOlder orders two live sessions for the default "first live wins"
// election: earlier stream start first, then lower stream id, then lower
// stream key id so the choice is deterministic.
func relaySessionOlder(a, b *relaySession) bool {
	if a.stream == nil || b.stream == nil {
		return a.streamKeyID < b.streamKeyID
	}
	at, bt := a.stream.StartedAt(), b.stream.StartedAt()
	if !at.Equal(bt) {
		return at.Before(bt)
	}
	if a.stream.ID != b.stream.ID {
		return a.stream.ID < b.stream.ID
	}
	return a.streamKeyID < b.streamKeyID
}

// reconcileTargetLocked elects which live session (if any) may publish to
// targetID and applies the active/standby role to every session that has the
// target in its desired list. Shared relay targets run at most one worker at a
// time so two live bound stream keys never fight over the same platform
// stream.
//
// Election order:
//  1. the persisted candidate stream key (preferred_stream_key_id) when it is
//     live and eligible;
//  2. the key that owned the target and stopped within the reclaim window when
//     it is live and eligible again (its replacement publish reconnected after
//     the old session was torn down first);
//  3. the current owner when it is still live and eligible (keeps ownership
//     stable across target edits and replacement publishes of the same key);
//  4. the earliest-started live bound stream (first live wins).
//
// The caller holds m.mu.
func (m *RelayManager) reconcileTargetLocked(targetID int64) {
	type eligibleSession struct {
		sess *relaySession
		cfg  RelayTargetConfig
	}
	var eligible []eligibleSession
	candidateKey := int64(0)
	for _, sess := range m.sessions {
		sess.mu.Lock()
		cfg, ok := sess.effectiveTargetLocked(targetID)
		sess.mu.Unlock()
		if !ok {
			continue
		}
		if cfg.CandidateStreamKeyID != 0 {
			candidateKey = cfg.CandidateStreamKeyID
		}
		if relayTargetEligible(cfg) {
			eligible = append(eligible, eligibleSession{sess: sess, cfg: cfg})
		}
	}
	if rec, ok := m.recent[targetID]; ok && time.Since(rec.at) > m.reclaimWindow {
		delete(m.recent, targetID)
	}
	var owner *relaySession
	if candidateKey != 0 {
		for _, e := range eligible {
			if e.sess.streamKeyID == candidateKey {
				owner = e.sess
				break
			}
		}
		if owner != nil {
			// An explicit candidate supersedes a pending reclaim claim.
			delete(m.recent, targetID)
		}
	}
	if owner == nil {
		if rec, ok := m.recent[targetID]; ok {
			for _, e := range eligible {
				if e.sess.streamKeyID == rec.keyID {
					owner = e.sess
					delete(m.recent, targetID)
					break
				}
			}
		}
	}
	if owner == nil {
		if cur := m.owners[targetID]; cur != nil && m.sessions[cur.streamKeyID] == cur {
			for _, e := range eligible {
				if e.sess == cur {
					owner = cur
					break
				}
			}
		}
	}
	if owner == nil && len(eligible) > 0 {
		best := 0
		for i := 1; i < len(eligible); i++ {
			if relaySessionOlder(eligible[i].sess, eligible[best].sess) {
				best = i
			}
		}
		owner = eligible[best].sess
	}
	if owner != nil {
		m.owners[targetID] = owner
	} else {
		delete(m.owners, targetID)
	}
	for _, sess := range m.sessions {
		sess.mu.Lock()
		cfg, ok := sess.effectiveTargetLocked(targetID)
		if !ok {
			sess.removeTargetLocked(targetID)
		} else {
			sess.applyTargetLocked(cfg, sess == owner)
		}
		sess.mu.Unlock()
	}
}

// sameConnectionTarget reports whether two relay configs produce the same
// outbound connection. Name and Platform are display-only metadata.
func sameConnectionTarget(a, b RelayTargetConfig) bool {
	return a.ID == b.ID && a.StreamKeyID == b.StreamKeyID &&
		a.RTMPURL == b.RTMPURL && a.StreamSecret == b.StreamSecret && a.Enabled == b.Enabled
}

func (s *relaySession) restartWorker(targetID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return false
	}
	w, ok := s.workers[targetID]
	if !ok {
		return false
	}
	cfg := w.config()
	w.stop()
	delete(s.workers, targetID)
	s.startWorkerLocked(cfg)
	return true
}

func (s *relaySession) snapshot() []RelayRuntime {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RelayRuntime, 0, len(s.workers)+len(s.standby))
	for id, w := range s.workers {
		rt := w.status()
		rt.TargetID = id
		out = append(out, rt)
	}
	for id := range s.standby {
		out = append(out, RelayRuntime{TargetID: id, State: RelayStateStandby})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TargetID < out[j].TargetID })
	return out
}

// permanentRelayError marks a configuration error that retrying cannot fix.
type permanentRelayError struct{ err error }

func (e *permanentRelayError) Error() string { return e.err.Error() }
func (e *permanentRelayError) Unwrap() error { return e.err }

// relayWorker pumps packets from its queue to one outbound RTMP/RTMPS client.
type relayWorker struct {
	session *relaySession
	opts    RelayManagerOptions

	cfgMu sync.RWMutex
	cfg   RelayTargetConfig

	ctx    context.Context
	cancel context.CancelFunc
	stopCh chan struct{}
	once   sync.Once
	// done is closed when run exits, after the outbound connection (if any)
	// has been closed.
	done chan struct{}
	// waitFor, when set before run starts, is the done channel of the previous
	// worker for the same target; run waits for it before connecting so two
	// platform publishes never overlap.
	waitFor <-chan struct{}

	mu       sync.Mutex
	queue    []Packet
	notify   chan struct{}
	meta     *Packet
	videoSeq *Packet
	audioSeq *Packet
	// epoch is the publisher epoch of the cached headers and queued packets.
	// When a packet from a newer epoch arrives the cache and queue are reset.
	epoch     uint64
	haveEpoch bool

	// awaitingKey is true until the worker has seen a video keyframe to start
	// from. It is only touched under mu by enqueue (the session's dispatch
	// goroutine).
	awaitingKey bool

	stateMu        sync.RWMutex
	state          string
	lastError      string
	errorClass     string
	retryExhausted bool
	connected      bool

	dropped        atomic.Uint64
	reconnectCount atomic.Uint64
	bytesSent      atomic.Uint64
}

func (w *relayWorker) config() RelayTargetConfig {
	w.cfgMu.RLock()
	defer w.cfgMu.RUnlock()
	return w.cfg
}

func (w *relayWorker) setConfig(cfg RelayTargetConfig) {
	w.cfgMu.Lock()
	w.cfg = cfg
	w.cfgMu.Unlock()
}

func newRelayWorker(sess *relaySession, cfg RelayTargetConfig, seed []Packet, opts RelayManagerOptions) *relayWorker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &relayWorker{
		session:     sess,
		cfg:         cfg,
		opts:        opts,
		ctx:         ctx,
		cancel:      cancel,
		stopCh:      make(chan struct{}),
		done:        make(chan struct{}),
		queue:       make([]Packet, 0, opts.QueueSize),
		notify:      make(chan struct{}, 1),
		state:       RelayStateConnecting,
		awaitingKey: true,
	}
	for i := range seed {
		pkt := seed[i]
		w.cachePacket(&pkt)
		if pkt.IsVideo() && pkt.IsKeyFrame {
			w.awaitingKey = false
		}
		// Cached metadata and sequence headers are sent once by sendHeaders;
		// queueing them here as well would replay them a second time.
		if pkt.IsData() || pkt.IsSeqHeader {
			continue
		}
		if len(w.queue) < opts.QueueSize {
			w.queue = append(w.queue, pkt)
		}
	}
	return w
}

func (w *relayWorker) stop() {
	w.once.Do(func() {
		close(w.stopCh)
		w.cancel()
	})
}

func (w *relayWorker) stopped() bool {
	select {
	case <-w.stopCh:
		return true
	default:
		return false
	}
}

func isCriticalPacket(p Packet) bool {
	return p.IsKeyFrame || p.IsSeqHeader || p.IsData()
}

func (w *relayWorker) cachePacket(pkt *Packet) {
	switch {
	case pkt.IsData():
		// Only onMetaData is worth caching as the script header; side-channel
		// data such as |RtmpSampleAccess must not replace it.
		if pkt.TypeID == msgDataAMF0 && isOnMetaDataPayload(pkt.Payload) {
			cp := *pkt
			w.meta = &cp
		}
	case pkt.IsVideo() && pkt.IsSeqHeader:
		cp := *pkt
		w.videoSeq = &cp
	case pkt.IsAudio() && pkt.IsSeqHeader:
		cp := *pkt
		w.audioSeq = &cp
	}
}

// enqueue adds a packet to the worker queue without ever blocking the caller.
// On overflow it drops non-keyframe packets first; a critical packet (keyframe,
// sequence header, metadata) evicts the oldest non-critical packet instead.
// Every dropped packet increments dropped_frames.
func (w *relayWorker) enqueue(pkt Packet) {
	w.mu.Lock()
	if w.haveEpoch && pkt.Epoch != w.epoch {
		// A reconnecting publisher resumed the stream during its grace period.
		// Cached headers and queued frames from the previous epoch describe a
		// publisher that is gone: drop them so a platform reconnect or an
		// in-flight queue never mixes headers and frames from different
		// publishers, and wait for the new epoch's first keyframe.
		if n := len(w.queue); n > 0 {
			clear(w.queue)
			w.queue = w.queue[:0]
			w.dropped.Add(uint64(n))
		}
		w.meta = nil
		w.videoSeq = nil
		w.audioSeq = nil
		w.awaitingKey = true
	}
	w.epoch = pkt.Epoch
	w.haveEpoch = true
	// A worker that joined mid-GOP (no complete cached GOP) must not forward
	// video delta frames the platform cannot decode; wait for a keyframe.
	if w.awaitingKey && pkt.IsVideo() && !pkt.IsSeqHeader {
		if !pkt.IsKeyFrame {
			w.mu.Unlock()
			return
		}
		w.awaitingKey = false
	}
	w.cachePacket(&pkt)
	if len(w.queue) < w.opts.QueueSize {
		w.queue = append(w.queue, pkt)
		w.mu.Unlock()
		w.wake()
		return
	}
	if !isCriticalPacket(pkt) {
		// Non-IDR media frame arriving at a full queue: drop it immediately.
		w.mu.Unlock()
		w.dropped.Add(1)
		return
	}
	// Critical packet: make room by evicting the oldest non-critical packet.
	idx := -1
	for i := range w.queue {
		if !isCriticalPacket(w.queue[i]) {
			idx = i
			break
		}
	}
	if idx < 0 {
		w.mu.Unlock()
		w.dropped.Add(1)
		return
	}
	copy(w.queue[idx:], w.queue[idx+1:])
	w.queue[len(w.queue)-1] = Packet{}
	w.queue = w.queue[:len(w.queue)-1]
	w.queue = append(w.queue, pkt)
	w.mu.Unlock()
	w.dropped.Add(1)
	w.wake()
}

func (w *relayWorker) wake() {
	select {
	case w.notify <- struct{}{}:
	default:
	}
}

func (w *relayWorker) nextPacket(clientDone <-chan struct{}) (Packet, bool) {
	for {
		w.mu.Lock()
		if len(w.queue) > 0 {
			pkt := w.queue[0]
			copy(w.queue, w.queue[1:])
			w.queue[len(w.queue)-1] = Packet{}
			w.queue = w.queue[:len(w.queue)-1]
			w.mu.Unlock()
			return pkt, true
		}
		w.mu.Unlock()
		select {
		case <-w.notify:
		case <-clientDone:
			return Packet{}, false
		case <-w.stopCh:
			return Packet{}, false
		}
	}
}

func (w *relayWorker) setConnected() {
	w.stateMu.Lock()
	w.state = RelayStateConnected
	w.lastError = ""
	w.errorClass = ""
	w.retryExhausted = false
	w.stateMu.Unlock()
}

func (w *relayWorker) setConnecting() {
	w.stateMu.Lock()
	w.state = RelayStateConnecting
	w.lastError = ""
	w.errorClass = ""
	w.retryExhausted = false
	w.stateMu.Unlock()
}

// setFailure records a failed attempt or a lost connection. msg must already be
// sanitized (see SanitizeErrorText).
func (w *relayWorker) setFailure(state, class, msg string, exhausted bool) {
	w.stateMu.Lock()
	w.state = state
	w.lastError = msg
	w.errorClass = class
	w.retryExhausted = exhausted
	w.stateMu.Unlock()
}

func (w *relayWorker) status() RelayRuntime {
	w.stateMu.RLock()
	state := w.state
	lastErr := w.lastError
	errorClass := w.errorClass
	exhausted := w.retryExhausted
	w.stateMu.RUnlock()
	w.mu.Lock()
	qlen := len(w.queue)
	w.mu.Unlock()
	return RelayRuntime{
		State:          state,
		DroppedFrames:  w.dropped.Load(),
		ReconnectCount: w.reconnectCount.Load(),
		LastError:      lastErr,
		ErrorClass:     errorClass,
		RetryExhausted: exhausted,
		BytesSent:      w.bytesSent.Load(),
		QueueLen:       qlen,
	}
}

// emit delivers a relay lifecycle event to the manager's alert sink, if any.
// It is called from the worker goroutine and must stay non-blocking.
func (w *relayWorker) emit(kind, errMsg, class string, exhausted bool, consecutive int) {
	mgr := w.session.mgr
	if mgr == nil || mgr.opts.OnEvent == nil {
		return
	}
	cfg := w.config()
	ev := RelayEvent{
		Kind:                kind,
		TargetID:            cfg.ID,
		StreamKeyID:         cfg.StreamKeyID,
		Platform:            cfg.Platform,
		Name:                cfg.Name,
		Error:               errMsg,
		ErrorClass:          class,
		RetryExhausted:      exhausted,
		ConsecutiveFailures: consecutive,
		ReconnectCount:      w.reconnectCount.Load(),
		IsOneTime:           cfg.IsOneTime,
		OccurredAt:          time.Now().UTC(),
	}
	if s := w.session.stream; s != nil {
		ev.StreamKeyTitle = s.Info().Title
		ev.Username = s.Info().Username
	}
	mgr.opts.OnEvent(ev)
}

func (w *relayWorker) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-w.stopCh:
		return false
	case <-t.C:
		return true
	}
}

func nextBackoff(cur, max time.Duration) time.Duration {
	next := cur * 2
	if next > max || next <= 0 {
		next = max
	}
	return next
}

func (w *relayWorker) connect() (*Client, error) {
	cfg := w.config()
	fullURL, err := BuildPublishURL(cfg.RTMPURL, cfg.StreamSecret)
	if err != nil {
		return nil, &permanentRelayError{err: err}
	}
	c, err := PublishWithOptions(w.ctx, fullURL, w.opts.DialTimeout, PublishOptions{
		AllowPrivateNetworks: w.opts.AllowPrivateNetworks,
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// run keeps the relay connection alive: transient failures (dial/TCP/TLS
// errors, timeouts, DNS errors, EOF, dropped connections, short-lived
// connections) are retried with exponential backoff up to MaxRetries
// consecutive failed attempts; permanent errors (invalid URL, SSRF-blocked
// address, explicit platform rejection) stop the worker immediately. In both
// cases the worker ends in the "error" state with RetryExhausted set until it
// is force-restarted or the target is retargeted.
func (w *relayWorker) run() {
	defer close(w.done)
	if w.waitFor != nil {
		select {
		case <-w.waitFor:
		case <-w.stopCh:
			return
		}
	}
	backoff := w.opts.BaseBackoff
	failures := 0 // consecutive failed attempts (connect failure or short-lived connection)
	firstAttempt := true
	for {
		if w.stopped() {
			return
		}
		cfg := w.config()
		if firstAttempt {
			w.setConnecting()
		}
		client, err := w.connect()
		if err != nil {
			if w.stopped() {
				return
			}
			class := RelayErrorClass(err)
			msg := SanitizeErrorText(err.Error(), relayErrorSecrets(cfg.RTMPURL, cfg.StreamSecret)...)
			log.Printf("relay: target %d (%s): connect failed (%s): %s", cfg.ID, cfg.Name, class, msg)
			if class == RelayErrorClassPermanent {
				w.setFailure(RelayStateError, class, msg, true)
				w.emit(RelayEventRetryExhausted, msg, class, true, failures)
				return
			}
			firstAttempt = false
			failures++
			w.reconnectCount.Add(1)
			if w.opts.MaxRetries > 0 && failures >= w.opts.MaxRetries {
				w.setFailure(RelayStateError, class, msg, true)
				log.Printf("relay: target %d (%s): giving up after %d consecutive failed attempts", cfg.ID, cfg.Name, failures)
				w.emit(RelayEventRetryExhausted, msg, class, true, failures)
				return
			}
			w.setFailure(RelayStateReconnecting, class, msg, false)
			if !w.sleep(backoff) {
				return
			}
			backoff = nextBackoff(backoff, w.opts.MaxBackoff)
			continue
		}
		// The worker may have been stopped (disabled, restarted or shutting
		// down) while dialing; never publish or send headers after that.
		if w.stopped() {
			client.Close()
			return
		}
		firstAttempt = false
		w.setConnected()
		connectedAt := time.Now()

		pumpErr := w.pump(client)
		client.Close()
		if w.stopped() {
			return
		}
		if pumpErr == nil {
			pumpErr = errors.New("connection closed")
		}
		// A connection that stayed up for a while counts as healthy: the next
		// drop starts a fresh failure streak and resets the backoff. Short-lived
		// connections (for example a platform that accepts publish and closes
		// immediately) keep counting so a flapping target cannot reconnect
		// forever.
		if time.Since(connectedAt) >= relayStableConnectionReset {
			failures = 0
			backoff = w.opts.BaseBackoff
		}
		class := RelayErrorClass(pumpErr)
		msg := SanitizeErrorText(pumpErr.Error(), relayErrorSecrets(cfg.RTMPURL, cfg.StreamSecret)...)
		failures++
		w.reconnectCount.Add(1)
		log.Printf("relay: target %d (%s): connection lost (%s): %s", cfg.ID, cfg.Name, class, msg)
		w.emit(RelayEventDisconnected, msg, class, false, failures)
		if class == RelayErrorClassPermanent {
			w.setFailure(RelayStateError, class, msg, true)
			w.emit(RelayEventRetryExhausted, msg, class, true, failures)
			return
		}
		if w.opts.MaxRetries > 0 && failures >= w.opts.MaxRetries {
			w.setFailure(RelayStateError, class, msg, true)
			log.Printf("relay: target %d (%s): giving up after %d consecutive failed attempts", cfg.ID, cfg.Name, failures)
			w.emit(RelayEventRetryExhausted, msg, class, true, failures)
			return
		}
		w.setFailure(RelayStateReconnecting, class, msg, false)
		if !w.sleep(backoff) {
			return
		}
		backoff = nextBackoff(backoff, w.opts.MaxBackoff)
	}
}

func clientStopError(c *Client) error {
	if err := c.Err(); err != nil {
		return err
	}
	return errors.New("rtmp: connection closed")
}

func (w *relayWorker) pump(client *Client) error {
	// Always prime the platform with the latest metadata and sequence headers
	// immediately after (re)connecting, then relay queued/live packets.
	if err := w.sendHeaders(client); err != nil {
		return err
	}
	var rebaser TimestampRebaser
	var epoch uint64
	haveEpoch := false
	for {
		if w.stopped() {
			return nil
		}
		select {
		case <-client.Done():
			return clientStopError(client)
		default:
		}
		pkt, ok := w.nextPacket(client.Done())
		if !ok {
			if w.stopped() {
				return nil
			}
			return clientStopError(client)
		}
		// Rebase media timestamps per connection. Sequence headers stay at 0
		// and must not anchor the offset; non-media data keeps timestamp 0.
		// When a reconnecting publisher resumes the stream (packet epoch
		// changes), continue the output timeline from the last mapped
		// timestamp so a restarted publisher clock cannot make timestamps jump
		// backwards on the platform connection.
		var ts uint32
		if pkt.IsMedia() && !pkt.IsSeqHeader {
			if haveEpoch && pkt.Epoch != epoch {
				rebaser.Discontinuity()
			}
			epoch = pkt.Epoch
			haveEpoch = true
			ts = rebaser.Map(pkt.Timestamp)
		}
		out := Packet{TypeID: pkt.TypeID, Timestamp: ts, Payload: pkt.Payload}
		if err := client.WritePacket(out); err != nil {
			return err
		}
		w.bytesSent.Add(uint64(len(pkt.Payload)))
	}
}

func (w *relayWorker) sendHeaders(client *Client) error {
	w.mu.Lock()
	var meta, vseq, aseq *Packet
	if w.meta != nil {
		cp := *w.meta
		meta = &cp
	}
	if w.videoSeq != nil {
		cp := *w.videoSeq
		vseq = &cp
	}
	if w.audioSeq != nil {
		cp := *w.audioSeq
		aseq = &cp
	}
	w.mu.Unlock()

	if meta != nil {
		if err := client.WriteData(0, meta.Payload); err != nil {
			return err
		}
	}
	if vseq != nil {
		if err := client.WriteVideo(0, vseq.Payload); err != nil {
			return err
		}
	}
	if aseq != nil {
		if err := client.WriteAudio(0, aseq.Payload); err != nil {
			return err
		}
	}
	return nil
}
