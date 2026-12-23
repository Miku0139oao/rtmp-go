package rtmp

import (
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Packet is one RTMP media/data message flowing through the hub.
type Packet struct {
	TypeID      uint8
	Timestamp   uint32
	Payload     []byte
	IsKeyFrame  bool
	IsSeqHeader bool
	// Epoch identifies the publisher clock epoch that produced the packet. It
	// starts at 0 and is incremented each time a reconnecting publisher resumes
	// a stream kept alive by the ingest grace period (see Hub.BeginGrace).
	// Timestamp rebasers use it to continue downstream timestamps monotonically
	// across a publisher that restarts its clock.
	Epoch uint64
}

// IsAudio reports whether the packet is an audio message.
func (p Packet) IsAudio() bool { return p.TypeID == msgAudio }

// IsVideo reports whether the packet is a video message.
func (p Packet) IsVideo() bool { return p.TypeID == msgVideo }

// IsData reports whether the packet is a data (metadata) message.
func (p Packet) IsData() bool { return p.TypeID == msgDataAMF0 || p.TypeID == msgDataAMF3 }

// IsMedia reports whether the packet is audio or video.
func (p Packet) IsMedia() bool { return p.IsAudio() || p.IsVideo() }

const (
	gopMaxPackets    = 600
	gopMaxBytes      = 16 << 20
	defaultSubBuffer = 512
)

// Stream lifecycle states reported by Stream.State and the API/UI.
const (
	// StreamStateLive marks a stream with an active publisher connection.
	StreamStateLive = "live"
	// StreamStateReconnecting marks a stream whose publisher disconnected
	// unexpectedly and whose session (relay workers, subscribers) is kept alive
	// for the ingest grace period while waiting for a reconnect.
	StreamStateReconnecting = "reconnecting"
	// StreamStateEnded marks a stream that has been finalized.
	StreamStateEnded = "ended"
)

// kickTarget closes one publisher connection at most once. A new value is
// installed each time a reconnecting publisher takes over a grace stream.
type kickTarget struct {
	once sync.Once
	fn   func()
}

// PublishInfo describes an authenticated publisher.
type PublishInfo struct {
	StreamKeyID int64
	UserID      int64
	Username    string
	App         string
	StreamKey   string
	Title       string
	RemoteAddr  string
}

// Stream is one live ingest stream tracked by the Hub.
type Stream struct {
	ID        uint64
	startedAt time.Time
	// info is replaced atomically when a reconnecting publisher resumes the
	// stream with a new connection, so readers never race with the update.
	info atomic.Pointer[PublishInfo]
	// kick is replaced (under mu) when a reconnecting publisher resumes the
	// stream, so Kick always closes the current publisher connection.
	kick *kickTarget

	bytesIn     atomic.Uint64
	videoFrames atomic.Uint64
	audioFrames atomic.Uint64
	// lastMediaUnix holds the UnixNano of the most recent audio/video packet
	// (sequence headers excluded); 0 before the first media packet.
	lastMediaUnix atomic.Int64
	// intentional is set when the server itself closes the publisher (admin
	// kick, key rotation/disable, account deactivation, replacement publish) so
	// lifecycle alerts can skip server-initiated stops.
	intentional atomic.Bool
	// resumeGen is incremented every time a publisher resumes this stream
	// during the grace period; published packets are stamped with it.
	resumeGen atomic.Uint64

	mu          sync.Mutex
	subscribers map[*Subscriber]struct{}
	viewers     int
	closed      bool
	state       string
	graceUntil  time.Time
	graceTimer  *time.Timer
	graceGen    uint64
	// disconnectedAt is when the last unexpected publisher disconnect happened
	// (zero while a publisher is attached).
	disconnectedAt time.Time

	meta        Packet
	hasMeta     bool
	videoSeq    Packet
	hasVideoSeq bool
	audioSeq    Packet
	hasAudioSeq bool

	gop      []Packet
	gopBytes int

	videoCodec string
	audioCodec string
	hasVideo   bool
	hasAudio   bool
	width      int
	height     int
}

// StartedAt returns the stream start time (UTC).
func (s *Stream) StartedAt() time.Time { return s.startedAt }

// Info returns a copy of the publisher information for the connection that is
// currently producing the stream. It is refreshed when a reconnecting
// publisher resumes the stream during its ingest grace period.
func (s *Stream) Info() PublishInfo {
	if p := s.info.Load(); p != nil {
		return *p
	}
	return PublishInfo{}
}

// LastMediaAt returns the time of the most recent audio/video packet, or the
// zero time if none has been published yet.
func (s *Stream) LastMediaAt() time.Time {
	ns := s.lastMediaUnix.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

// MarkIntentionalStop records that the server is closing the publisher
// connection (admin kick, key rotation, account deactivation, replacement
// publish, shutdown, or rejecting an unsupported video codec) rather than the
// publisher disconnecting on its own.
func (s *Stream) MarkIntentionalStop() { s.intentional.Store(true) }

// IntentionalStop reports whether MarkIntentionalStop was called.
func (s *Stream) IntentionalStop() bool { return s.intentional.Load() }

// Kick closes the publisher's connection once. The handler then unregisters the stream.
func (s *Stream) Kick() {
	s.mu.Lock()
	k := s.kick
	s.mu.Unlock()
	if k != nil {
		k.once.Do(func() {
			if k.fn != nil {
				k.fn()
			}
		})
	}
}

// State returns the stream lifecycle state (StreamStateLive,
// StreamStateReconnecting or StreamStateEnded).
func (s *Stream) State() string {
	s.mu.Lock()
	st := s.state
	s.mu.Unlock()
	if st == "" {
		return StreamStateLive
	}
	return st
}

// DisconnectedAt returns when the publisher's unexpected disconnect was
// observed, or the zero time while a publisher is attached.
func (s *Stream) DisconnectedAt() time.Time {
	s.mu.Lock()
	t := s.disconnectedAt
	s.mu.Unlock()
	return t
}

// resetCachesLocked drops metadata, sequence headers and the GOP cache from the
// previous publisher epoch. Caller holds s.mu.
func (s *Stream) resetCachesLocked() {
	s.meta = Packet{}
	s.hasMeta = false
	s.videoSeq = Packet{}
	s.hasVideoSeq = false
	s.audioSeq = Packet{}
	s.hasAudioSeq = false
	clear(s.gop)
	s.gop = nil
	s.gopBytes = 0
	s.hasVideo = false
	s.hasAudio = false
	s.videoCodec = ""
	s.audioCodec = ""
	s.width = 0
	s.height = 0
}

// Subscriber receives packets published to a stream.
type Subscriber struct {
	stream    *Stream
	hub       *Hub
	source    string
	C         chan Packet
	init      []Packet
	dropped   atomic.Uint64
	closeOnce sync.Once
}

// Init returns the cached packets (metadata, sequence headers, GOP) that should
// be delivered before reading from C.
func (s *Subscriber) Init() []Packet { return s.init }

// Dropped returns the number of packets dropped because C was full.
func (s *Subscriber) Dropped() uint64 { return s.dropped.Load() }

// Stream returns the subscribed stream.
func (s *Subscriber) Stream() *Stream { return s.stream }

// Close unsubscribes and closes C. It is safe to call multiple times.
func (s *Subscriber) Close() {
	s.closeOnce.Do(func() { s.hub.Unsubscribe(s) })
}

// Hub is the pub/sub distribution centre for live streams.
type Hub struct {
	mu      sync.RWMutex
	streams map[string]*Stream
	nextID  atomic.Uint64

	// gracePeriod keeps an unexpectedly disconnected publisher's stream (and
	// its subscribers and relay workers) alive for this long waiting for a
	// reconnect. Zero disables the grace period.
	gracePeriod time.Duration
	// onGraceExpired is called after a grace stream has been finalized without
	// a reconnect (or intentionally ended while in grace). It must be safe to
	// call from a timer or another goroutine.
	onGraceExpired func(*Stream)
}

// NewHub creates an empty Hub.
func NewHub() *Hub {
	return &Hub{streams: make(map[string]*Stream)}
}

// SetGracePeriod configures how long an unexpectedly disconnected publisher's
// stream is kept alive waiting for a reconnect. Zero disables grace handling.
// It should be called before serving.
func (h *Hub) SetGracePeriod(d time.Duration) {
	h.mu.Lock()
	if d < 0 {
		d = 0
	}
	h.gracePeriod = d
	h.mu.Unlock()
}

// SetOnGraceExpired registers the finalization callback for streams that leave
// the grace state without a reconnect. It should be called before serving.
func (h *Hub) SetOnGraceExpired(fn func(*Stream)) {
	h.mu.Lock()
	h.onGraceExpired = fn
	h.mu.Unlock()
}

func streamMapKey(app, key string) string { return app + "\x00" + key }

// Register makes s the active stream for its app/key and returns the stream
// that was previously active under the same key (if any). The caller should
// call Kick() on the replaced stream.
//
// If the previous stream for the same key is in the grace state (its publisher
// dropped unexpectedly and is waiting for a reconnect), Register resumes that
// stream instead of creating a new one: the existing subscribers and relay
// workers stay attached, the close function is replaced with closeFn, the
// publisher info is refreshed from info and the returned replaced stream is
// nil. The resumed stream's packet epoch is incremented so downstream timestamp
// rebasers continue monotonically.
//
// A grace stream that was marked as an intentional stop is never resumed: it
// is finalized and a fresh stream is created instead.
func (h *Hub) Register(info PublishInfo, closeFn func()) (current, replaced *Stream) {
	key := streamMapKey(info.App, info.StreamKey)
	var stale *Stream
	var staleKick func()
	var staleCB func(*Stream)
	h.mu.Lock()
	old := h.streams[key]
	if old != nil {
		old.mu.Lock()
		if old.state == StreamStateReconnecting {
			if !old.closed && !old.intentional.Load() {
				if old.graceTimer != nil {
					old.graceTimer.Stop()
					old.graceTimer = nil
				}
				old.graceGen++
				old.graceUntil = time.Time{}
				old.disconnectedAt = time.Time{}
				// Refresh the publisher identity/address so snapshots and alerts
				// describe the connection that is actually producing the broadcast.
				next := info
				old.info.Store(&next)
				// Record the resume time and epoch before publishing state=live so
				// the stall monitor never sees live with the pre-disconnect media
				// timestamp.
				old.lastMediaUnix.Store(time.Now().UnixNano())
				old.resumeGen.Add(1)
				old.state = StreamStateLive
				old.kick = &kickTarget{fn: closeFn}
				// The new publisher sends fresh metadata, sequence headers and a
				// keyframe; drop the previous epoch's cache so late subscribers do
				// not get stale headers.
				old.resetCachesLocked()
				old.mu.Unlock()
				h.mu.Unlock()
				return old, nil
			}
			old.mu.Unlock()
			// A grace stream marked for intentional stop (or already closed) must
			// not be handed to the new publisher: remove it now so its grace
			// callback still runs.
			stale = old
			staleKick, _, staleCB = h.removeLocked(old)
			old = nil
		} else {
			old.mu.Unlock()
		}
	}
	infoCopy := info
	s := &Stream{
		ID:          h.nextID.Add(1),
		startedAt:   time.Now().UTC(),
		kick:        &kickTarget{fn: closeFn},
		state:       StreamStateLive,
		subscribers: make(map[*Subscriber]struct{}),
	}
	s.info.Store(&infoCopy)
	h.streams[key] = s
	h.mu.Unlock()
	if staleKick != nil {
		staleKick()
	}
	if staleCB != nil {
		go staleCB(stale)
	}
	return s, old
}

// BeginGrace puts s into the reconnecting/grace state after its publisher
// disconnected unexpectedly. It returns true when the stream was kept alive
// (subscribers and relay workers keep running and a reconnect within the grace
// period resumes the same stream); the caller must then neither unregister nor
// finalize it. It returns false when grace does not apply (disabled, stream
// already replaced/unregistered, or an intentional stop), in which case the
// caller finalizes the stream immediately as before.
func (h *Hub) BeginGrace(s *Stream) bool {
	if s == nil {
		return false
	}
	key := streamMapKey(s.Info().App, s.Info().StreamKey)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gracePeriod <= 0 || h.streams[key] != s {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StreamStateLive || s.closed || s.intentional.Load() {
		return false
	}
	now := time.Now().UTC()
	s.state = StreamStateReconnecting
	s.disconnectedAt = now
	s.graceUntil = now.Add(h.gracePeriod)
	s.graceGen++
	gen := s.graceGen
	s.graceTimer = time.AfterFunc(h.gracePeriod, func() { h.expireGrace(s, gen) })
	return true
}

// expireGrace finalizes a grace stream whose reconnect window elapsed. It runs
// on the grace timer goroutine.
func (h *Hub) expireGrace(s *Stream, gen uint64) {
	key := streamMapKey(s.Info().App, s.Info().StreamKey)
	h.mu.Lock()
	if h.streams[key] != s {
		h.mu.Unlock()
		return
	}
	s.mu.Lock()
	if s.state != StreamStateReconnecting || s.graceGen != gen {
		s.mu.Unlock()
		h.mu.Unlock()
		return
	}
	s.state = StreamStateEnded
	s.graceTimer = nil
	s.graceUntil = time.Time{}
	s.closeSubscribersLocked()
	s.mu.Unlock()
	delete(h.streams, key)
	cb := h.onGraceExpired
	h.mu.Unlock()
	if cb != nil {
		cb(s)
	}
}

// Unregister removes s if it is still the active stream for its key, marks it
// ended and closes all of its subscriber channels. When s is in the grace
// state, the grace timer is cancelled and the onGraceExpired callback runs
// asynchronously so relay workers and one-time secrets are finalized even
// though the publisher handler has already exited.
func (h *Hub) Unregister(s *Stream) {
	if s == nil {
		return
	}
	key := streamMapKey(s.Info().App, s.Info().StreamKey)
	h.mu.Lock()
	if h.streams[key] == s {
		delete(h.streams, key)
	}
	cb := h.onGraceExpired
	s.mu.Lock()
	wasGrace := s.state == StreamStateReconnecting
	s.state = StreamStateEnded
	s.graceGen++
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	s.graceUntil = time.Time{}
	s.closeSubscribersLocked()
	s.mu.Unlock()
	h.mu.Unlock()
	if wasGrace && cb != nil {
		go cb(s)
	}
}

// removeLocked removes s from the hub as an intentional stop, transitions it
// to the ended state, stops any grace timer and closes its subscribers. It
// returns the function that closes the publisher connection and, when s was in
// the grace state, the grace finalization callback. Caller holds h.mu; the
// returned kick function must only be invoked after h.mu is released.
func (h *Hub) removeLocked(s *Stream) (kick func(), wasGrace bool, cb func(*Stream)) {
	key := streamMapKey(s.Info().App, s.Info().StreamKey)
	if h.streams[key] == s {
		delete(h.streams, key)
	}
	s.intentional.Store(true)
	s.mu.Lock()
	wasGrace = s.state == StreamStateReconnecting
	s.state = StreamStateEnded
	s.graceGen++
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	s.graceUntil = time.Time{}
	k := s.kick
	s.kick = nil
	s.closeSubscribersLocked()
	s.mu.Unlock()
	if k != nil {
		kick = func() {
			k.once.Do(func() {
				if k.fn != nil {
					k.fn()
				}
			})
		}
	}
	if wasGrace {
		cb = h.onGraceExpired
	}
	return kick, wasGrace, cb
}

// KickStream atomically marks s as an intentional stop, removes it from the
// hub (stopping any grace timer and closing subscribers) and closes its
// publisher connection. Doing all of this under the hub lock guarantees that a
// reconnect racing the kick either resumes before it (and is then kicked too)
// or registers a fresh stream after it; the removed stream can never be
// resumed.
//
// When s was in the grace state its publisher handler has already exited, so
// nobody else will finalize it: KickStream then reports wasGrace and returns
// the grace finalization callback (which may be nil when none is registered),
// and the caller must invoke it. For a live stream wasGrace is false; its
// handler reports the end through OnPublishEnd after the connection closes.
func (h *Hub) KickStream(s *Stream) (wasGrace bool, finalize func(*Stream)) {
	if s == nil {
		return false, nil
	}
	h.mu.Lock()
	kick, wasGrace, cb := h.removeLocked(s)
	h.mu.Unlock()
	if kick != nil {
		kick()
	}
	return wasGrace, cb
}

// closeSubscribersLocked marks s closed and closes all subscriber channels.
// Caller holds s.mu.
func (s *Stream) closeSubscribersLocked() {
	if s.closed {
		return
	}
	s.closed = true
	for sub := range s.subscribers {
		delete(s.subscribers, sub)
		close(sub.C)
	}
	s.viewers = 0
	clear(s.gop)
	s.gop = nil
	s.gopBytes = 0
}

// Publish classifies a packet, updates the GOP cache and fans it out to every
// subscriber without ever blocking on a slow consumer.
func (h *Hub) Publish(s *Stream, pkt Packet) {
	if s == nil {
		return
	}
	pkt.Epoch = s.resumeGen.Load()
	s.bytesIn.Add(uint64(len(pkt.Payload)))
	if pkt.IsMedia() && !pkt.IsSeqHeader {
		s.lastMediaUnix.Store(time.Now().UnixNano())
	}
	switch pkt.TypeID {
	case msgVideo:
		if !pkt.IsSeqHeader {
			s.videoFrames.Add(1)
		}
	case msgAudio:
		if !pkt.IsSeqHeader {
			s.audioFrames.Add(1)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}

	switch pkt.TypeID {
	case msgDataAMF0:
		// Only onMetaData becomes the cached metadata; side-channel data such
		// as |RtmpSampleAccess or onTextData must not overwrite it.
		if isOnMetaDataPayload(pkt.Payload) {
			s.meta = pkt
			s.hasMeta = true
			mi := parseMetadata(pkt.Payload)
			if mi.Width > 0 {
				s.width = mi.Width
			}
			if mi.Height > 0 {
				s.height = mi.Height
			}
			if s.videoCodec == "" && mi.VideoCodec != "" {
				s.videoCodec = mi.VideoCodec
			}
			if s.audioCodec == "" && mi.AudioCodec != "" {
				s.audioCodec = mi.AudioCodec
			}
		}
	case msgVideo:
		s.hasVideo = true
		if pkt.IsSeqHeader {
			s.videoSeq = pkt
			s.hasVideoSeq = true
			if _, _, codec := videoPacketInfo(pkt.Payload); codec != "" {
				s.videoCodec = codec
			}
		} else if pkt.IsKeyFrame {
			// Drop references to the previous GOP's payloads before starting over.
			clear(s.gop)
			s.gop = s.gop[:0]
			s.gopBytes = 0
			s.appendGopLocked(pkt)
		} else if len(s.gop) > 0 {
			s.appendGopLocked(pkt)
		}
	case msgAudio:
		s.hasAudio = true
		if pkt.IsSeqHeader {
			s.audioSeq = pkt
			s.hasAudioSeq = true
			if _, codec := audioPacketInfo(pkt.Payload); codec != "" {
				s.audioCodec = codec
			}
		} else if len(s.gop) > 0 {
			s.appendGopLocked(pkt)
		}
	}

	for sub := range s.subscribers {
		select {
		case sub.C <- pkt:
		default:
			sub.dropped.Add(1)
		}
	}
}

func (s *Stream) appendGopLocked(pkt Packet) {
	if len(s.gop) == 0 {
		// Always keep the keyframe that starts a GOP.
		s.gop = append(s.gop, pkt)
		s.gopBytes += len(pkt.Payload)
		return
	}
	if len(s.gop) >= gopMaxPackets || s.gopBytes+len(pkt.Payload) > gopMaxBytes {
		// The GOP outgrew the cache. Invalidate it completely instead of
		// handing new subscribers a truncated prefix that jumps to live
		// mid-GOP; they will start cleanly at the next keyframe.
		clear(s.gop)
		s.gop = s.gop[:0]
		s.gopBytes = 0
		return
	}
	s.gop = append(s.gop, pkt)
	s.gopBytes += len(pkt.Payload)
}

// Subscribe registers a new subscriber. Cached metadata, sequence headers and
// the current GOP are returned via sub.Init(); live packets arrive on sub.C.
// source "flv" subscribers are counted as viewers.
func (h *Hub) Subscribe(s *Stream, source string, buffer int) (*Subscriber, error) {
	if s == nil {
		return nil, errors.New("rtmp: nil stream")
	}
	if buffer <= 0 {
		buffer = defaultSubBuffer
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("rtmp: stream closed")
	}
	init := s.cacheLocked()

	sub := &Subscriber{
		stream: s,
		hub:    h,
		source: source,
		C:      make(chan Packet, buffer),
		init:   init,
	}
	s.subscribers[sub] = struct{}{}
	if source == "flv" {
		s.viewers++
	}
	return sub, nil
}

// cacheLocked returns metadata, sequence headers and the current GOP. Caller holds s.mu.
func (s *Stream) cacheLocked() []Packet {
	init := make([]Packet, 0, 3+len(s.gop))
	if s.hasMeta {
		init = append(init, s.meta)
	}
	if s.hasVideoSeq {
		init = append(init, s.videoSeq)
	}
	if s.hasAudioSeq {
		init = append(init, s.audioSeq)
	}
	init = append(init, s.gop...)
	return init
}

// Cache returns a copy of the stream's cached metadata, sequence headers and
// current GOP (used to prime newly added relay workers).
func (h *Hub) Cache(s *Stream) []Packet {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	return s.cacheLocked()
}

// Unsubscribe removes a subscriber and closes its channel. It is idempotent.
func (h *Hub) Unsubscribe(sub *Subscriber) {
	if sub == nil || sub.stream == nil {
		return
	}
	s := sub.stream
	s.mu.Lock()
	if _, ok := s.subscribers[sub]; ok {
		delete(s.subscribers, sub)
		if sub.source == "flv" && s.viewers > 0 {
			s.viewers--
		}
		close(sub.C)
	}
	s.mu.Unlock()
}

// StreamSnapshot is a point-in-time copy of a stream's metadata and counters.
type StreamSnapshot struct {
	ID          uint64
	StreamKeyID int64
	UserID      int64
	Username    string
	App         string
	StreamKey   string
	Title       string
	RemoteAddr  string
	StartedAt   time.Time
	BytesIn     uint64
	VideoFrames uint64
	AudioFrames uint64
	VideoCodec  string
	AudioCodec  string
	Width       int
	Height      int
	Viewers     int
	HasVideo    bool
	HasAudio    bool
	Subscribers int
	// State is StreamStateLive, StreamStateReconnecting or StreamStateEnded.
	State string
	// GraceUntil is when a reconnecting stream's grace window expires; zero
	// unless State is StreamStateReconnecting.
	GraceUntil time.Time
}

// Snapshot returns a race-free copy of the stream state.
func (s *Stream) Snapshot() StreamSnapshot {
	info := s.Info()
	s.mu.Lock()
	snap := StreamSnapshot{
		ID:          s.ID,
		StreamKeyID: info.StreamKeyID,
		UserID:      info.UserID,
		Username:    info.Username,
		App:         info.App,
		StreamKey:   info.StreamKey,
		Title:       info.Title,
		RemoteAddr:  info.RemoteAddr,
		StartedAt:   s.startedAt,
		BytesIn:     s.bytesIn.Load(),
		VideoFrames: s.videoFrames.Load(),
		AudioFrames: s.audioFrames.Load(),
		VideoCodec:  s.videoCodec,
		AudioCodec:  s.audioCodec,
		Width:       s.width,
		Height:      s.height,
		Viewers:     s.viewers,
		HasVideo:    s.hasVideo,
		HasAudio:    s.hasAudio,
		Subscribers: len(s.subscribers),
		State:       s.state,
		GraceUntil:  s.graceUntil,
	}
	if snap.State == "" {
		snap.State = StreamStateLive
	}
	s.mu.Unlock()
	return snap
}

// ActiveStreams returns all live streams ordered by start time.
func (h *Hub) ActiveStreams() []*Stream {
	h.mu.RLock()
	out := make([]*Stream, 0, len(h.streams))
	for _, s := range h.streams {
		out = append(out, s)
	}
	h.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].startedAt.Equal(out[j].startedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].startedAt.Before(out[j].startedAt)
	})
	return out
}

// Snapshots returns snapshots of all live streams ordered by start time. It
// captures every stream while holding the hub lock, so a stream finalized
// concurrently is either reported with its reconnecting state or omitted,
// never as ended.
func (h *Hub) Snapshots() []StreamSnapshot {
	h.mu.RLock()
	out := make([]StreamSnapshot, 0, len(h.streams))
	for _, s := range h.streams {
		out = append(out, s.Snapshot())
	}
	h.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].StartedAt.Before(out[j].StartedAt)
	})
	return out
}

// Get returns the active stream for app/key, or nil.
func (h *Hub) Get(app, key string) *Stream {
	h.mu.RLock()
	s := h.streams[streamMapKey(app, key)]
	h.mu.RUnlock()
	return s
}

// FindByID returns the active stream with the given runtime ID, or nil.
func (h *Hub) FindByID(id uint64) *Stream {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, s := range h.streams {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// FindByStreamKeyID returns the active stream publishing with the given stream key row ID, or nil.
func (h *Hub) FindByStreamKeyID(streamKeyID int64) *Stream {
	for _, s := range h.ActiveStreams() {
		if s.Info().StreamKeyID == streamKeyID {
			return s
		}
	}
	return nil
}

// FindByUserID returns all active streams owned by userID.
func (h *Hub) FindByUserID(userID int64) []*Stream {
	var out []*Stream
	for _, s := range h.ActiveStreams() {
		if s.Info().UserID == userID {
			out = append(out, s)
		}
	}
	return out
}

// KickUser closes every active stream owned by userID, removes them from the
// hub immediately, and returns the count.
func (h *Hub) KickUser(userID int64) int {
	streams := h.FindByUserID(userID)
	for _, s := range streams {
		if wasGrace, finalize := h.KickStream(s); wasGrace && finalize != nil {
			go finalize(s)
		}
	}
	return len(streams)
}

// KickStreamKey closes the active stream for a stream key row ID, if any, and
// removes it from the hub immediately so is_live reflects the change at once.
func (h *Hub) KickStreamKey(streamKeyID int64) int {
	s := h.FindByStreamKeyID(streamKeyID)
	if s == nil {
		return 0
	}
	if wasGrace, finalize := h.KickStream(s); wasGrace && finalize != nil {
		go finalize(s)
	}
	return 1
}

// KickAll closes every active stream, finalizes streams in the grace state
// (invoking their grace callbacks synchronously so subscribers, relay sessions
// and timers are torn down before shutdown completes) and returns the count.
func (h *Hub) KickAll() int {
	streams := h.ActiveStreams()
	for _, s := range streams {
		if wasGrace, finalize := h.KickStream(s); wasGrace && finalize != nil {
			finalize(s)
		}
	}
	return len(streams)
}
