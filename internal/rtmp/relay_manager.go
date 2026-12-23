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

// RelayManager owns one relay session per live stream key.
type RelayManager struct {
	hub  *Hub
	opts RelayManagerOptions

	mu       sync.Mutex
	sessions map[int64]*relaySession
}

// NewRelayManager creates a RelayManager bound to hub.
func NewRelayManager(hub *Hub, opts RelayManagerOptions) *RelayManager {
	if hub == nil {
		hub = NewHub()
	}
	return &RelayManager{
		hub:      hub,
		opts:     opts.withDefaults(),
		sessions: make(map[int64]*relaySession),
	}
}

// StartStream attaches a relay session to a live stream. loadTargets is called
// once, under the manager lock after the session is registered, and returns
// every configured relay (enabled or not); only enabled targets get workers.
// Loading inside the lock guarantees a concurrent SyncTargets either observes
// the new session or is reflected in the loaded list.
func (m *RelayManager) StartStream(stream *Stream, loadTargets func() []RelayTargetConfig) {
	if stream == nil {
		return
	}
	keyID := stream.Info().StreamKeyID
	sub, err := m.hub.Subscribe(stream, "relay", sessionSubBuffer)
	if err != nil {
		return
	}
	sess := &relaySession{
		mgr:         m,
		stream:      stream,
		streamKeyID: keyID,
		sub:         sub,
		workers:     make(map[int64]*relayWorker),
		stopCh:      make(chan struct{}),
	}

	m.mu.Lock()
	// Ignore a late call from a publisher that has already been replaced or
	// unregistered; installing its session would evict the newer stream's.
	if cur := m.hub.Get(stream.Info().App, stream.Info().StreamKey); cur != stream {
		m.mu.Unlock()
		sub.Close()
		return
	}
	old := m.sessions[keyID]
	if old != nil && old.stream == stream {
		// The same stream resumed after an ingest grace period: its relay
		// session and workers were kept alive, so leave them untouched.
		m.mu.Unlock()
		sub.Close()
		return
	}
	if old != nil && old.stream != stream && old.stream.ID > stream.ID {
		m.mu.Unlock()
		sub.Close()
		return
	}
	m.sessions[keyID] = sess
	var targets []RelayTargetConfig
	if loadTargets != nil {
		targets = loadTargets()
	}
	// Apply the loaded targets while still holding the manager lock so a
	// concurrent SyncTargets (which needs the lock to find the session) cannot
	// be overtaken by this older snapshot.
	sess.syncWorkers(targets)
	m.mu.Unlock()
	if old != nil && old != sess {
		old.stop()
	}

	go sess.dispatch()
}

// SyncTargets reconciles the running session for streamKeyID with the latest
// target list (hot add/remove/toggle/edit while live). It is a no-op when the
// stream is offline.
func (m *RelayManager) SyncTargets(streamKeyID int64, targets []RelayTargetConfig) {
	m.mu.Lock()
	sess := m.sessions[streamKeyID]
	m.mu.Unlock()
	if sess == nil {
		return
	}
	sess.syncWorkers(targets)
}

// RestartWorker force-reconnects a single relay worker. It returns false when
// the stream is offline, the target is disabled, or no worker exists.
func (m *RelayManager) RestartWorker(streamKeyID, targetID int64) bool {
	m.mu.Lock()
	sess := m.sessions[streamKeyID]
	m.mu.Unlock()
	if sess == nil {
		return false
	}
	return sess.restartWorker(targetID)
}

// RestartTarget force-reconnects targetID in every live session that relays
// it (shared targets can be bound to several stream keys). It returns true
// when at least one worker was restarted.
func (m *RelayManager) RestartTarget(targetID int64) bool {
	m.mu.Lock()
	sessions := make([]*relaySession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()
	restarted := false
	for _, s := range sessions {
		if s.restartWorker(targetID) {
			restarted = true
		}
	}
	return restarted
}

// StopStream stops the relay session belonging to stream (if it is still current).
func (m *RelayManager) StopStream(stream *Stream) {
	if stream == nil {
		return
	}
	keyID := stream.Info().StreamKeyID
	m.mu.Lock()
	sess := m.sessions[keyID]
	if sess != nil && sess.stream == stream {
		delete(m.sessions, keyID)
	}
	m.mu.Unlock()
	if sess != nil && sess.stream == stream {
		sess.stop()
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

func (m *RelayManager) removeSession(s *relaySession) {
	m.mu.Lock()
	if m.sessions[s.streamKeyID] == s {
		delete(m.sessions, s.streamKeyID)
	}
	m.mu.Unlock()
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
	stopped bool
}

func (s *relaySession) dispatch() {
	defer s.sub.Close()
	for {
		select {
		case pkt, ok := <-s.sub.C:
			if !ok {
				s.mgr.removeSession(s)
				s.stop()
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
	s.mu.Unlock()
	for _, w := range workers {
		w.stop()
	}
	s.sub.Close()
}

func (s *relaySession) syncWorkers(targets []RelayTargetConfig) {
	enabled := make(map[int64]RelayTargetConfig, len(targets))
	for _, t := range targets {
		// An enabled target without a secret (a one-time target waiting for
		// this broadcast's key) has nothing to publish to; no worker runs until
		// a secret is set.
		if t.Enabled && t.StreamSecret != "" {
			enabled[t.ID] = t
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	for id, w := range s.workers {
		if _, keep := enabled[id]; !keep {
			w.stop()
			delete(s.workers, id)
		}
	}
	for id, cfg := range enabled {
		if w, ok := s.workers[id]; ok {
			if sameConnectionTarget(w.config(), cfg) {
				// Display-only change (name/platform): update metadata without
				// dropping the live publish connection.
				w.setConfig(cfg)
				continue
			}
			w.stop()
			delete(s.workers, id)
		}
		s.startWorkerLocked(cfg)
	}
}

// sameConnectionTarget reports whether two relay configs produce the same
// outbound connection. Name and Platform are display-only metadata.
func sameConnectionTarget(a, b RelayTargetConfig) bool {
	return a.ID == b.ID && a.StreamKeyID == b.StreamKeyID &&
		a.RTMPURL == b.RTMPURL && a.StreamSecret == b.StreamSecret && a.Enabled == b.Enabled
}

func (s *relaySession) startWorkerLocked(cfg RelayTargetConfig) {
	seed := s.mgr.hub.Cache(s.stream)
	w := newRelayWorker(s, cfg, seed, s.mgr.opts)
	s.workers[cfg.ID] = w
	go w.run()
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
	out := make([]RelayRuntime, 0, len(s.workers))
	for id, w := range s.workers {
		rt := w.status()
		rt.TargetID = id
		out = append(out, rt)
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
