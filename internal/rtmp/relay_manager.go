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
	RelayStateConnecting   = "connecting"
	RelayStateConnected    = "connected"
	RelayStateReconnecting = "reconnecting"
	RelayStateError        = "error"
	RelayStateDisabled     = "disabled"
	RelayStateOffline      = "offline"
)

const (
	defaultRelayQueueSize   = 256
	defaultRelayBaseBackoff = time.Second
	defaultRelayMaxBackoff  = 10 * time.Second
	defaultRelayDialTimeout = 10 * time.Second
	sessionSubBuffer        = 1024
)

// RelayTargetConfig is the immutable config of one relay destination.
type RelayTargetConfig struct {
	ID           int64
	StreamKeyID  int64
	Platform     string
	Name         string
	RTMPURL      string
	StreamSecret string
	Enabled      bool
}

// RelayRuntime is a point-in-time status snapshot of one relay worker.
type RelayRuntime struct {
	TargetID       int64
	State          string
	DroppedFrames  uint64
	ReconnectCount uint64
	LastError      string
	BytesSent      uint64
	QueueLen       int
}

// RelayManagerOptions tunes relay workers (tests use shorter backoffs).
type RelayManagerOptions struct {
	QueueSize   int
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
	DialTimeout time.Duration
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

// StartStream attaches a relay session to a live stream. targets contains every
// configured relay (enabled or not); only enabled targets get workers.
func (m *RelayManager) StartStream(stream *Stream, targets []RelayTargetConfig) {
	if stream == nil {
		return
	}
	keyID := stream.Info.StreamKeyID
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
	old := m.sessions[keyID]
	m.sessions[keyID] = sess
	m.mu.Unlock()
	if old != nil && old != sess {
		old.stop()
	}

	sess.syncWorkers(targets)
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

// StopStream stops the relay session belonging to stream (if it is still current).
func (m *RelayManager) StopStream(stream *Stream) {
	if stream == nil {
		return
	}
	keyID := stream.Info.StreamKeyID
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
		if t.Enabled {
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
			if w.cfg == cfg {
				continue
			}
			w.stop()
			delete(s.workers, id)
		}
		s.startWorkerLocked(cfg)
	}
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
	cfg := w.cfg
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
	cfg     RelayTargetConfig
	opts    RelayManagerOptions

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

	stateMu   sync.RWMutex
	state     string
	lastError string
	connected bool

	dropped        atomic.Uint64
	reconnectCount atomic.Uint64
	bytesSent      atomic.Uint64
}

func newRelayWorker(sess *relaySession, cfg RelayTargetConfig, seed []Packet, opts RelayManagerOptions) *relayWorker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &relayWorker{
		session: sess,
		cfg:     cfg,
		opts:    opts,
		ctx:     ctx,
		cancel:  cancel,
		stopCh:  make(chan struct{}),
		queue:   make([]Packet, 0, opts.QueueSize),
		notify:  make(chan struct{}, 1),
		state:   RelayStateConnecting,
	}
	for _, pkt := range seed {
		w.cachePacket(&pkt)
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
		if pkt.TypeID == msgDataAMF0 {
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

func (w *relayWorker) setState(state, lastErr string) {
	w.stateMu.Lock()
	w.state = state
	if lastErr != "" {
		w.lastError = lastErr
	}
	if state == RelayStateConnected {
		w.lastError = ""
	}
	if state == RelayStateConnecting {
		w.lastError = ""
	}
	w.stateMu.Unlock()
}

func (w *relayWorker) status() RelayRuntime {
	w.stateMu.RLock()
	state := w.state
	lastErr := w.lastError
	w.stateMu.RUnlock()
	w.mu.Lock()
	qlen := len(w.queue)
	w.mu.Unlock()
	return RelayRuntime{
		State:          state,
		DroppedFrames:  w.dropped.Load(),
		ReconnectCount: w.reconnectCount.Load(),
		LastError:      lastErr,
		BytesSent:      w.bytesSent.Load(),
		QueueLen:       qlen,
	}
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
	fullURL, err := BuildPublishURL(w.cfg.RTMPURL, w.cfg.StreamSecret)
	if err != nil {
		return nil, &permanentRelayError{err: err}
	}
	c, err := Publish(w.ctx, fullURL, w.opts.DialTimeout)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (w *relayWorker) run() {
	backoff := w.opts.BaseBackoff
	firstAttempt := true
	for {
		if w.stopped() {
			return
		}
		if firstAttempt {
			w.setState(RelayStateConnecting, "")
		} else {
			w.setState(RelayStateReconnecting, "")
		}
		client, err := w.connect()
		if err != nil {
			if w.stopped() {
				return
			}
			var perm *permanentRelayError
			if errors.As(err, &perm) {
				w.setState(RelayStateError, err.Error())
				log.Printf("relay: target %d (%s): permanent error: %v", w.cfg.ID, w.cfg.Name, err)
				return
			}
			firstAttempt = false
			w.setState(RelayStateReconnecting, err.Error())
			w.reconnectCount.Add(1)
			if !w.sleep(backoff) {
				return
			}
			backoff = nextBackoff(backoff, w.opts.MaxBackoff)
			continue
		}
		firstAttempt = false
		backoff = w.opts.BaseBackoff
		w.setState(RelayStateConnected, "")

		pumpErr := w.pump(client)
		client.Close()
		if w.stopped() {
			return
		}
		if pumpErr == nil {
			pumpErr = errors.New("connection closed")
		}
		w.setState(RelayStateReconnecting, pumpErr.Error())
		w.reconnectCount.Add(1)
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
	var tsOffset uint32
	haveOffset := false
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
		var ts uint32
		if pkt.IsMedia() {
			if !haveOffset {
				tsOffset = pkt.Timestamp
				haveOffset = true
			}
			ts = pkt.Timestamp - tsOffset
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
