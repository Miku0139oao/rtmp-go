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
	Info      PublishInfo
	startedAt time.Time
	closeFn   func()
	closeOnce sync.Once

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

	mu          sync.Mutex
	subscribers map[*Subscriber]struct{}
	viewers     int
	closed      bool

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
// publish) rather than the publisher disconnecting on its own.
func (s *Stream) MarkIntentionalStop() { s.intentional.Store(true) }

// IntentionalStop reports whether MarkIntentionalStop was called.
func (s *Stream) IntentionalStop() bool { return s.intentional.Load() }

// Kick closes the publisher's connection once. The handler then unregisters the stream.
func (s *Stream) Kick() {
	s.closeOnce.Do(func() {
		if s.closeFn != nil {
			s.closeFn()
		}
	})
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
}

// NewHub creates an empty Hub.
func NewHub() *Hub {
	return &Hub{streams: make(map[string]*Stream)}
}

func streamMapKey(app, key string) string { return app + "\x00" + key }

// Register makes s the active stream for its app/key and returns the stream
// that was previously active under the same key (if any). The caller should
// call Kick() on the replaced stream.
func (h *Hub) Register(info PublishInfo, closeFn func()) (current, replaced *Stream) {
	key := streamMapKey(info.App, info.StreamKey)
	s := &Stream{
		ID:          h.nextID.Add(1),
		Info:        info,
		startedAt:   time.Now().UTC(),
		closeFn:     closeFn,
		subscribers: make(map[*Subscriber]struct{}),
	}
	h.mu.Lock()
	old := h.streams[key]
	h.streams[key] = s
	h.mu.Unlock()
	return s, old
}

// Unregister removes s if it is still the active stream for its key and closes
// all of its subscriber channels.
func (h *Hub) Unregister(s *Stream) {
	if s == nil {
		return
	}
	key := streamMapKey(s.Info.App, s.Info.StreamKey)
	h.mu.Lock()
	if h.streams[key] == s {
		delete(h.streams, key)
	}
	h.mu.Unlock()

	s.mu.Lock()
	if !s.closed {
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
	s.mu.Unlock()
}

// Publish classifies a packet, updates the GOP cache and fans it out to every
// subscriber without ever blocking on a slow consumer.
func (h *Hub) Publish(s *Stream, pkt Packet) {
	if s == nil {
		return
	}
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
}

// Snapshot returns a race-free copy of the stream state.
func (s *Stream) Snapshot() StreamSnapshot {
	s.mu.Lock()
	snap := StreamSnapshot{
		ID:          s.ID,
		StreamKeyID: s.Info.StreamKeyID,
		UserID:      s.Info.UserID,
		Username:    s.Info.Username,
		App:         s.Info.App,
		StreamKey:   s.Info.StreamKey,
		Title:       s.Info.Title,
		RemoteAddr:  s.Info.RemoteAddr,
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

// Snapshots returns snapshots of all live streams ordered by start time.
func (h *Hub) Snapshots() []StreamSnapshot {
	streams := h.ActiveStreams()
	out := make([]StreamSnapshot, 0, len(streams))
	for _, s := range streams {
		out = append(out, s.Snapshot())
	}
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
		if s.Info.StreamKeyID == streamKeyID {
			return s
		}
	}
	return nil
}

// FindByUserID returns all active streams owned by userID.
func (h *Hub) FindByUserID(userID int64) []*Stream {
	var out []*Stream
	for _, s := range h.ActiveStreams() {
		if s.Info.UserID == userID {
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
		s.MarkIntentionalStop()
		s.Kick()
		h.Unregister(s)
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
	s.MarkIntentionalStop()
	s.Kick()
	h.Unregister(s)
	return 1
}

// KickAll closes every active stream and returns the count.
func (h *Hub) KickAll() int {
	streams := h.ActiveStreams()
	for _, s := range streams {
		s.MarkIntentionalStop()
		s.Kick()
	}
	return len(streams)
}
