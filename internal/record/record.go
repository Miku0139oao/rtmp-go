// Package record writes inbound RTMP streams to local FLV files as an
// accident-recovery backup (DVR) at near-zero CPU cost. Each recording is fed
// by a hub subscriber with a bounded buffer and written by its own goroutine,
// so a slow or full disk can never block ingest fan-out or relay workers.
package record

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rtmp-relay/internal/flv"
	"rtmp-relay/internal/rtmp"
)

const (
	// subBuffer is the per-recorder hub subscriber buffer. When the disk writer
	// falls behind the buffer fills and the hub drops packets for this
	// subscriber only (non-blocking); the recording stays a valid FLV file.
	subBuffer = 512
	// stopTimeout bounds how long Close/CloseAll wait for in-flight writers to
	// flush their files.
	stopTimeout = 10 * time.Second
	// sweepInterval is how often expired recordings are removed when a
	// retention period is configured.
	sweepInterval = time.Hour
)

// Recording states reported by Status and the API/UI.
const (
	// StateRecording means the writer is actively writing the file.
	StateRecording = "recording"
	// StateLimitReached means recording stopped because a size cap was hit.
	StateLimitReached = "limit_reached"
	// StateError means recording stopped because the file could not be written.
	StateError = "error"
)

// Options configures the DVR recorder. Zero size limits mean unlimited.
type Options struct {
	Enabled       bool
	Dir           string
	MaxFileBytes  int64
	MaxTotalBytes int64
	Retention     time.Duration
	// SegmentDuration and SegmentBytes rotate a continuous recording into a
	// new local FLV file once the current segment reaches the limit (zero
	// disables that rotation dimension). Each rotated segment is a standalone
	// playable FLV that starts at the next video keyframe with the current
	// onMetaData and sequence headers.
	SegmentDuration time.Duration
	SegmentBytes    int64
	// OnFinalized, when set, is called synchronously from a recording
	// goroutine after each finalized FLV file is flushed and closed (on
	// rotation and when the recording ends). It must return quickly and must
	// not call back into the Manager. The finalized file stays accounted in
	// MaxTotalBytes until removed from disk (see ForgetLocalFile).
	OnFinalized func(Finalized)
	// IsProtected, when set, reports that a recording file must not be
	// removed by the retention sweeper (for example while a cloud upload is
	// pending). It is called without Manager locks held and must not call
	// back into the Manager.
	IsProtected func(filename string) bool
	Logf        func(format string, args ...any)
	// now and slowWrite are test seams.
	now       func() time.Time
	slowWrite time.Duration
}

// LiveSettings are the recorder options that can be changed at runtime from
// the WebUI without restarting. The recording directory and callbacks stay
// fixed for the lifetime of the Manager.
type LiveSettings struct {
	Enabled         bool
	MaxFileBytes    int64
	MaxTotalBytes   int64
	Retention       time.Duration
	SegmentDuration time.Duration
	SegmentBytes    int64
}

// Finalized describes one closed recording file (a whole recording or one
// rotated segment).
type Finalized struct {
	StreamKeyID    int64
	UserID         int64
	Username       string
	StreamKeyTitle string
	AppName        string
	StreamID       uint64
	Filename       string
	FullPath       string
	Size           int64
	StartedAt      time.Time
	EndedAt        time.Time
	// State is the recording state at finalization: StateRecording for a
	// normal stop or rotation, StateLimitReached when a size cap stopped the
	// recording, or StateError when writing failed.
	State string
}

// Status is the runtime state of one stream's recording.
type Status struct {
	State     string    `json:"state"`
	Bytes     int64     `json:"bytes"`
	StartedAt time.Time `json:"started_at"`
	Filename  string    `json:"filename,omitempty"`
}

type recording struct {
	stream *rtmp.Stream
	sub    *rtmp.Subscriber
	// init holds the hub's cached metadata, sequence headers and GOP at Start
	// (non-empty only when recording starts mid-broadcast).
	init      []rtmp.Packet
	keyID     int64
	userID    int64
	username  string
	app       string
	title     string
	startedAt time.Time
	stopCh    chan struct{}
	stopOnce  sync.Once
	done      chan struct{}

	mu       sync.Mutex
	state    string
	bytes    int64
	filename string
}

// Manager owns the recordings of all active streams.
type Manager struct {
	hub  *rtmp.Hub
	opts Options
	// liveCfg holds the mutable settings (see ApplySettings); always non-nil
	// after NewManager.
	liveCfg atomic.Pointer[LiveSettings]

	totalBytes atomic.Int64

	mu       sync.Mutex
	active   map[uint64]*recording
	stopping map[*recording]struct{}
	closed   bool
	wg       sync.WaitGroup

	stopSweep chan struct{}
	sweepDone chan struct{}
	sweepNow  chan struct{}
	closeOnce sync.Once
}

// NewManager creates a recorder bound to hub. When enabled it scans the
// recording directory for the current disk usage and starts the retention
// sweeper if a retention period is configured. It never creates files until a
// stream starts recording.
func NewManager(hub *rtmp.Hub, opts Options) *Manager {
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.Dir == "" {
		opts.Dir = "./data/recordings"
	}
	m := &Manager{
		hub:      hub,
		opts:     opts,
		active:   make(map[uint64]*recording),
		stopping: make(map[*recording]struct{}),
	}
	live := LiveSettings{
		Enabled:         opts.Enabled,
		MaxFileBytes:    opts.MaxFileBytes,
		MaxTotalBytes:   opts.MaxTotalBytes,
		Retention:       opts.Retention,
		SegmentDuration: opts.SegmentDuration,
		SegmentBytes:    opts.SegmentBytes,
	}
	m.liveCfg.Store(&live)
	m.totalBytes.Store(scanDirSize(opts.Dir))
	if opts.Retention > 0 {
		m.sweepExpired(opts.now())
	}
	// The sweeper runs for the lifetime of the manager so retention and the
	// enable switch can be changed at runtime; each tick is a no-op when no
	// retention period is configured.
	m.stopSweep = make(chan struct{})
	m.sweepDone = make(chan struct{})
	m.sweepNow = make(chan struct{}, 1)
	go m.sweepLoop()
	return m
}

// liveSettings returns a snapshot of the current mutable settings.
func (m *Manager) liveSettings() LiveSettings {
	if m == nil {
		return LiveSettings{}
	}
	if p := m.liveCfg.Load(); p != nil {
		return *p
	}
	return LiveSettings{}
}

// ApplySettings replaces the live recording settings (enable switch, size
// caps, retention and segment rotation). It is safe to call while recordings
// are active: size and segment changes apply to the next packet, enabling
// rescans the recording directory for storage accounting, and disabling stops
// active recordings gracefully so each flushes and finalizes through the
// normal OnFinalized path. The recording directory and callbacks are fixed at
// construction.
func (m *Manager) ApplySettings(s LiveSettings) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	prev := m.liveSettings()
	m.liveCfg.Store(&s)
	m.mu.Unlock()
	if s.Enabled && !prev.Enabled {
		m.totalBytes.Store(scanDirSize(m.opts.Dir))
	}
	if s.Retention > 0 {
		select {
		case m.sweepNow <- struct{}{}:
		default:
		}
	}
	if prev.Enabled && !s.Enabled {
		m.stopActive()
	}
}

// stopActive signals every active recording to finalize without waiting and
// removes them from the active set.
func (m *Manager) stopActive() {
	m.mu.Lock()
	for id, rec := range m.active {
		delete(m.active, id)
		select {
		case <-rec.done:
		default:
			m.stopping[rec] = struct{}{}
			rec.stopOnce.Do(func() { close(rec.stopCh) })
		}
	}
	for rec := range m.stopping {
		rec.stopOnce.Do(func() { close(rec.stopCh) })
	}
	m.mu.Unlock()
}

// Enabled reports whether recording is enabled globally.
func (m *Manager) Enabled() bool { return m != nil && m.liveSettings().Enabled }

// Dir returns the configured recording directory.
func (m *Manager) Dir() string {
	if m == nil {
		return ""
	}
	return m.opts.Dir
}

// IsRecordingFile reports whether filename is the current file of an active
// or still-finalizing recording. The cloud uploader uses it while adopting
// untracked files during a runtime settings swap so it never uploads a
// segment that is still being written.
func (m *Manager) IsRecordingFile(filename string) bool {
	if m == nil || filename == "" {
		return false
	}
	m.mu.Lock()
	recs := make([]*recording, 0, len(m.active)+len(m.stopping))
	for _, rec := range m.active {
		recs = append(recs, rec)
	}
	for rec := range m.stopping {
		recs = append(recs, rec)
	}
	m.mu.Unlock()
	for _, rec := range recs {
		rec.mu.Lock()
		name := rec.filename
		rec.mu.Unlock()
		if name == filename {
			return true
		}
	}
	return false
}

// ForgetLocalFile releases bytes that were removed from the recording
// directory outside the recorder (for example a cloud uploader deleting a
// local file after a successful upload), so the total storage cap frees up.
func (m *Manager) ForgetLocalFile(size int64) {
	if m == nil || size <= 0 {
		return
	}
	for {
		cur := m.totalBytes.Load()
		next := cur - size
		if next < 0 {
			next = 0
		}
		if m.totalBytes.CompareAndSwap(cur, next) {
			return
		}
	}
}

func (m *Manager) logf(format string, args ...any) {
	if m != nil && m.opts.Logf != nil {
		m.opts.Logf(format, args...)
	}
}

// Start begins recording stream. It is idempotent for a stream that is
// already being recorded (including one that stopped on a size limit or
// write error) and never blocks the caller on disk I/O.
func (m *Manager) Start(stream *rtmp.Stream) {
	if m == nil || stream == nil || !m.Enabled() {
		return
	}
	info := stream.Info()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || !m.Enabled() {
		return
	}
	if _, exists := m.active[stream.ID]; exists {
		return
	}
	sub, err := m.hub.Subscribe(stream, "recorder", subBuffer)
	if err != nil {
		return
	}
	rec := &recording{
		stream:    stream,
		sub:       sub,
		init:      sub.Init(),
		keyID:     info.StreamKeyID,
		userID:    info.UserID,
		username:  info.Username,
		app:       info.App,
		title:     info.Title,
		startedAt: m.opts.now().UTC(),
		stopCh:    make(chan struct{}),
		done:      make(chan struct{}),
		state:     StateRecording,
	}
	m.active[stream.ID] = rec
	m.wg.Add(1)
	go m.run(rec)
}

// Stop signals the recording for stream (if any) to finish. It never waits for
// disk I/O: the writer flushes and closes the FLV file in the background, so a
// slow disk cannot stall stream teardown or hold stream-key locks. Close and
// CloseAll wait for pending flushes.
func (m *Manager) Stop(stream *rtmp.Stream) {
	if m == nil || stream == nil {
		return
	}
	m.mu.Lock()
	rec := m.active[stream.ID]
	if rec == nil || rec.stream != stream {
		m.mu.Unlock()
		return
	}
	delete(m.active, stream.ID)
	pending := false
	select {
	case <-rec.done:
		// The writer already finished (size limit or write error); only the
		// visible status needs to be dropped.
	default:
		m.stopping[rec] = struct{}{}
		pending = true
	}
	m.mu.Unlock()
	if pending {
		rec.stopOnce.Do(func() { close(rec.stopCh) })
	}
}

// CloseAll signals every active recording to finish and waits (bounded) for
// their files to be flushed and closed. It does not prevent later Start calls.
func (m *Manager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	for id, rec := range m.active {
		delete(m.active, id)
		select {
		case <-rec.done:
		default:
			m.stopping[rec] = struct{}{}
			rec.stopOnce.Do(func() { close(rec.stopCh) })
		}
	}
	for rec := range m.stopping {
		rec.stopOnce.Do(func() { close(rec.stopCh) })
	}
	pending := len(m.stopping)
	m.mu.Unlock()
	if pending == 0 {
		return
	}
	waitDone := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(stopTimeout):
		m.logf("record: timed out waiting for %d recording(s) to flush", pending)
	}
}

// Close stops the retention sweeper, prevents new recordings from starting and
// finishes every active recording (waiting bounded for pending flushes).
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		if m.stopSweep != nil {
			close(m.stopSweep)
			<-m.sweepDone
		}
	})
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.CloseAll()
}

// Status returns the recording status for streamID, if a recording session
// exists (including one that stopped on a limit or error until the stream ends).
func (m *Manager) Status(streamID uint64) (Status, bool) {
	if m == nil {
		return Status{}, false
	}
	m.mu.Lock()
	rec := m.active[streamID]
	m.mu.Unlock()
	if rec == nil {
		return Status{}, false
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return Status{
		State:     rec.state,
		Bytes:     rec.bytes,
		StartedAt: rec.startedAt,
		Filename:  rec.filename,
	}, true
}

// run writes one recording. It owns the file(s) and the recording goroutine.
func (m *Manager) run(rec *recording) {
	sub := rec.sub
	defer func() {
		sub.Close()
		m.mu.Lock()
		rec.mu.Lock()
		state := rec.state
		rec.mu.Unlock()
		if state == StateRecording && m.active[rec.stream.ID] == rec {
			// The hub closed the subscription without a Stop call; there is
			// no finished session worth reporting.
			delete(m.active, rec.stream.ID)
		}
		delete(m.stopping, rec)
		close(rec.done)
		m.mu.Unlock()
		m.wg.Done()
	}()

	setState := func(state string) {
		rec.mu.Lock()
		rec.state = state
		rec.mu.Unlock()
	}

	if err := os.MkdirAll(m.opts.Dir, 0o750); err != nil {
		m.logf("record: stream %d (key #%d): create recording directory: %v", rec.stream.ID, rec.keyID, err)
		setState(StateError)
		return
	}
	if maxTotal := m.liveSettings().MaxTotalBytes; maxTotal > 0 && m.totalBytes.Load() >= maxTotal {
		m.logf("record: stream %d (key #%d): total storage limit reached, not recording", rec.stream.ID, rec.keyID)
		setState(StateLimitReached)
		return
	}

	state := StateRecording
	var w *flvWriter
	var segName string
	var segStarted time.Time
	var lastBytes int64

	// Latest onMetaData and sequence headers are carried into each new segment
	// so a rotated segment is self-contained and playable on its own.
	var metaPkt, videoSeqPkt, audioSeqPkt rtmp.Packet
	haveMeta, haveVideoSeq, haveAudioSeq := false, false, false
	remember := func(pkt rtmp.Packet) {
		switch {
		case pkt.TypeID == rtmp.MsgDataAMF0 && isOnMetaDataPayload(pkt.Payload):
			metaPkt = clonePacket(pkt)
			haveMeta = true
		case pkt.TypeID == rtmp.MsgVideo && pkt.IsSeqHeader:
			videoSeqPkt = clonePacket(pkt)
			haveVideoSeq = true
		case pkt.TypeID == rtmp.MsgAudio && pkt.IsSeqHeader:
			audioSeqPkt = clonePacket(pkt)
			haveAudioSeq = true
		}
	}

	finalizeSegment := func(finalState string) error {
		if w == nil {
			return nil
		}
		finErr := w.closeAndFinalize()
		lastBytes = w.written
		name, written, started, media := segName, w.written, segStarted, w.mediaTags
		rec.mu.Lock()
		rec.bytes = written
		rec.filename = name
		rec.mu.Unlock()
		w = nil
		if name != "" && written > 0 {
			switch {
			case media == 0:
				// A segment with only a header/priming metadata (for example
				// stop right after a rotation) is useless; delete it and do
				// not report it to the cloud uploader.
				if rerr := os.Remove(filepath.Join(m.opts.Dir, name)); rerr == nil {
					m.ForgetLocalFile(written)
					rec.mu.Lock()
					rec.filename = ""
					rec.bytes = 0
					rec.mu.Unlock()
					lastBytes = 0
				} else {
					m.logf("record: stream %d (key #%d): remove empty recording %s: %v", rec.stream.ID, rec.keyID, name, rerr)
				}
				m.logf("record: stream %d (key #%d): discarded empty recording %s (%d bytes, state %s)", rec.stream.ID, rec.keyID, name, written, finalState)
			case m.opts.OnFinalized != nil:
				// Write errors are reported too (with State=StateError) so the
				// uploader can record a failed history row and never adopt the
				// kept-for-inspection file as an automatic upload later.
				evState := finalState
				if finErr != nil || finalState == StateError {
					evState = StateError
				}
				m.opts.OnFinalized(Finalized{
					StreamKeyID:    rec.keyID,
					UserID:         rec.userID,
					Username:       rec.username,
					StreamKeyTitle: rec.title,
					AppName:        rec.app,
					StreamID:       rec.stream.ID,
					Filename:       name,
					FullPath:       filepath.Join(m.opts.Dir, name),
					Size:           written,
					StartedAt:      started,
					EndedAt:        m.opts.now().UTC(),
					State:          evState,
				})
			}
		}
		if finErr != nil {
			m.logf("record: stream %d (key #%d): finalize %s failed: %v", rec.stream.ID, rec.keyID, name, finErr)
		}
		m.logf("record: stream %d (key #%d): finalized %s (%d bytes, state %s)", rec.stream.ID, rec.keyID, name, written, finalState)
		return finErr
	}

	// openSegment creates the next local FLV file and writes its header. When
	// primeCarry is true the latest metadata and sequence headers are copied
	// into the new file and the writer waits for the next video keyframe.
	openSegment := func(startedAt time.Time, primeCarry bool) bool {
		if maxTotal := m.liveSettings().MaxTotalBytes; maxTotal > 0 && m.totalBytes.Load() >= maxTotal {
			m.logf("record: stream %d (key #%d): total storage limit reached, recording stopped", rec.stream.ID, rec.keyID)
			state = StateLimitReached
			return false
		}
		f, name, err := m.createFile(rec, startedAt)
		if err != nil {
			m.logf("record: stream %d (key #%d): create recording file: %v", rec.stream.ID, rec.keyID, err)
			state = StateError
			return false
		}
		nw := &flvWriter{m: m, f: f, rec: rec, awaitingKey: true}
		discard := func() {
			_ = f.Close()
			if rerr := os.Remove(filepath.Join(m.opts.Dir, name)); rerr == nil || errors.Is(rerr, os.ErrNotExist) {
				if nw.written > 0 {
					m.ForgetLocalFile(nw.written)
				}
			}
		}
		if limit, err := nw.writeHeader(); err != nil {
			m.logf("record: stream %d (key #%d): write FLV header: %v", rec.stream.ID, rec.keyID, err)
			state = StateError
			discard()
			return false
		} else if limit {
			m.logf("record: stream %d (key #%d): total storage limit reached, recording stopped", rec.stream.ID, rec.keyID)
			state = StateLimitReached
			discard()
			return false
		}
		if primeCarry {
			carry := make([]rtmp.Packet, 0, 3)
			if haveMeta {
				carry = append(carry, metaPkt)
			}
			if haveVideoSeq {
				carry = append(carry, videoSeqPkt)
			}
			if haveAudioSeq {
				carry = append(carry, audioSeqPkt)
			}
			for _, pkt := range carry {
				if limit, err := nw.writeTag(pkt); err != nil {
					m.logf("record: stream %d (key #%d): write segment headers: %v", rec.stream.ID, rec.keyID, err)
					state = StateError
					discard()
					return false
				} else if limit {
					m.logf("record: stream %d (key #%d): total storage limit reached, recording stopped", rec.stream.ID, rec.keyID)
					state = StateLimitReached
					discard()
					return false
				}
			}
		}
		w = nw
		segName = name
		segStarted = startedAt
		rec.mu.Lock()
		rec.filename = name
		rec.bytes = nw.written
		rec.mu.Unlock()
		m.logf("record: stream %d (key #%d): recording to %s", rec.stream.ID, rec.keyID, name)
		return true
	}

	if !openSegment(rec.startedAt, false) {
		setState(state)
		return
	}

	// rotateAtBytes is the segment size threshold. When segmentation is
	// active and MaxFileBytes is smaller, the file cap becomes the segment
	// size so a continuous recording keeps rotating instead of stopping with
	// limit_reached (e.g. RECORD_MAX_SIZE_MB equal to the 512 MiB cloud
	// segment default).
	rotateAtBytes := func() int64 {
		live := m.liveSettings()
		seg := live.SegmentBytes
		segmented := live.SegmentDuration > 0 || live.SegmentBytes > 0
		switch {
		case seg > 0 && live.MaxFileBytes > 0 && live.MaxFileBytes < seg:
			return live.MaxFileBytes
		case seg > 0:
			return seg
		case segmented && live.MaxFileBytes > 0:
			return live.MaxFileBytes
		default:
			return 0
		}
	}
	rotateDue := func(nextSize int64) bool {
		headerLen := int64(len(flv.Header(true, true)))
		if w == nil || w.mediaTags == 0 || w.written <= headerLen {
			return false
		}
		if segDur := m.liveSettings().SegmentDuration; segDur > 0 && m.opts.now().Sub(segStarted) >= segDur {
			return true
		}
		if at := rotateAtBytes(); at > 0 && (w.written >= at || (nextSize > 0 && w.written+nextSize > at)) {
			return true
		}
		return false
	}

	process := func(pkt rtmp.Packet) (done bool) {
		if state != StateRecording || w == nil {
			return true
		}
		// FLV tag header (11 bytes) + previous tag size (4 bytes) + payload.
		nextTagSize := int64(len(pkt.Payload)) + 15
		if rotateDue(nextTagSize) {
			prevName, prevBytes := segName, w.written
			if err := finalizeSegment(StateRecording); err != nil {
				state = StateError
				return true
			}
			nextStarted := m.opts.now().UTC()
			if !openSegment(nextStarted, true) {
				return true
			}
			m.logf("record: stream %d (key #%d): rotated segment %s (%d bytes) -> %s", rec.stream.ID, rec.keyID, prevName, prevBytes, segName)
		}
		limit, err := w.writeTag(pkt)
		if err != nil {
			m.logf("record: stream %d (key #%d): write failed, stopping recording: %v", rec.stream.ID, rec.keyID, err)
			state = StateError
			return true
		}
		if limit {
			m.logf("record: stream %d (key #%d): recording size limit reached, recording stopped", rec.stream.ID, rec.keyID)
			state = StateLimitReached
			return true
		}
		remember(pkt)
		rec.mu.Lock()
		rec.bytes = w.written
		rec.mu.Unlock()
		return false
	}

	// A recording that started mid-broadcast is primed with the hub's cached
	// metadata, sequence headers and GOP so the file is immediately decodable.
priming:
	for _, pkt := range rec.init {
		select {
		case <-rec.stopCh:
			break priming
		default:
		}
		if process(pkt) {
			break priming
		}
	}

loop:
	for {
		if state != StateRecording {
			break
		}
		select {
		case <-rec.stopCh:
			// Stop receiving new packets first; the channel is then closed
			// after its buffered packets, so the drain is bounded by the
			// subscriber buffer instead of racing a live publisher.
			sub.Close()
			for pkt := range sub.C {
				if process(pkt) {
					break
				}
			}
			break loop
		case pkt, ok := <-sub.C:
			if !ok {
				break loop
			}
			if process(pkt) {
				break loop
			}
		}
	}

	if err := finalizeSegment(state); err != nil && state == StateRecording {
		state = StateError
	}
	if dropped := sub.Dropped(); dropped > 0 {
		m.logf("record: stream %d (key #%d): %d packet(s) dropped because the recording queue was full (disk too slow)", rec.stream.ID, rec.keyID, dropped)
	}
	rec.mu.Lock()
	rec.state = state
	rec.bytes = lastBytes
	rec.mu.Unlock()
}

// createFile allocates a unique file name that never contains the raw stream
// key or any user-controlled text: key row id, UTC segment start time, runtime
// stream id and a random suffix. The suffix makes names unique even when a
// previous file with the same timestamp was already uploaded and deleted (or
// across process restarts, where stream ids restart), so recording_uploads'
// UNIQUE filename constraint can never collide with a new recording.
func (m *Manager) createFile(rec *recording, startedAt time.Time) (*os.File, string, error) {
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		nonce = [4]byte{byte(time.Now().UnixNano()), byte(time.Now().UnixNano() >> 8), byte(time.Now().UnixNano() >> 16), byte(time.Now().UnixNano() >> 24)}
	}
	base := fmt.Sprintf("key%d_%s_s%d_%s", rec.keyID, startedAt.UTC().Format("20060102-150405Z"), rec.stream.ID, hex.EncodeToString(nonce[:]))
	for i := 0; i < 100; i++ {
		name := base + ".flv"
		if i > 0 {
			name = fmt.Sprintf("%s_%d.flv", base, i)
		}
		f, err := os.OpenFile(filepath.Join(m.opts.Dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
		if err == nil {
			return f, name, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", errors.New("could not allocate a unique recording file name")
}

// flvWriter writes FLV tags for one recording file. Only the recording
// goroutine touches it.
type flvWriter struct {
	m   *Manager
	f   *os.File
	rec *recording

	rebaser     rtmp.TimestampRebaser
	epoch       uint64
	haveEpoch   bool
	awaitingKey bool
	lastTS      uint32
	haveTS      bool
	hasAudio    bool
	hasVideo    bool
	mediaTags   int
	written     int64
}

// reserve accounts n bytes against the total storage cap.
func (w *flvWriter) reserve(n int64) bool {
	maxTotal := w.m.liveSettings().MaxTotalBytes
	if maxTotal <= 0 {
		w.m.totalBytes.Add(n)
		return true
	}
	for {
		cur := w.m.totalBytes.Load()
		if cur+n > maxTotal {
			return false
		}
		if w.m.totalBytes.CompareAndSwap(cur, cur+n) {
			return true
		}
	}
}

// writeHeader writes an FLV header with both track flags set. The flags byte
// is patched with the tracks actually seen when the file is finalized. It
// reports limit=true when the total storage cap is already exhausted.
func (w *flvWriter) writeHeader() (limit bool, err error) {
	hdr := flv.Header(true, true)
	if !w.reserve(int64(len(hdr))) {
		return true, nil
	}
	if n, err := w.f.Write(hdr); err != nil || n != len(hdr) {
		// The caller removes the file on a header failure.
		w.m.totalBytes.Add(-int64(len(hdr)))
		if err == nil {
			err = io.ErrShortWrite
		}
		return false, err
	}
	w.written = int64(len(hdr))
	return false, nil
}

// writeTag encodes and writes one hub packet as an FLV tag. It reports
// limit=true when a size cap prevented the tag from being written, and err on
// write failure.
func (w *flvWriter) writeTag(pkt rtmp.Packet) (limit bool, err error) {
	switch pkt.TypeID {
	case rtmp.MsgAudio:
		w.hasAudio = true
	case rtmp.MsgVideo:
		w.hasVideo = true
	case rtmp.MsgDataAMF0:
	default:
		return false, nil
	}
	// A publisher reconnect during the ingest grace period changes the packet
	// epoch: continue timestamps monotonically and wait for a fresh keyframe so
	// the new GOP starts cleanly (delta frames before it are skipped).
	if w.haveEpoch && pkt.Epoch != w.epoch {
		w.rebaser.Discontinuity()
		w.awaitingKey = true
	}
	w.epoch = pkt.Epoch
	w.haveEpoch = true
	// A recording started mid-GOP must not lead with undecodable video delta
	// frames; wait for the next keyframe.
	if pkt.IsVideo() && !pkt.IsSeqHeader && w.awaitingKey {
		if !pkt.IsKeyFrame {
			return false, nil
		}
		w.awaitingKey = false
	}
	var ts uint32
	if pkt.IsMedia() && !pkt.IsSeqHeader {
		ts = w.rebaser.Map(pkt.Timestamp)
		w.lastTS = ts
		w.haveTS = true
	} else if w.haveTS {
		// Stamp sequence headers and metadata with the latest media timestamp;
		// writing 0 mid-file would look like a backward jump to players.
		ts = w.lastTS
	}
	tagType := pkt.TypeID
	if tagType == rtmp.MsgDataAMF0 {
		tagType = flv.TagScript
	}
	buf, err := flv.EncodeTag(flv.Tag{Type: tagType, Timestamp: ts, Data: pkt.Payload})
	if err != nil {
		return false, err
	}
	size := int64(len(buf))
	if maxFile := w.m.liveSettings().MaxFileBytes; maxFile > 0 && w.written+size > maxFile {
		return true, nil
	}
	if !w.reserve(size) {
		return true, nil
	}
	if w.m.opts.slowWrite > 0 {
		time.Sleep(w.m.opts.slowWrite)
	}
	n, werr := w.f.Write(buf)
	if werr != nil || n != len(buf) {
		if n == len(buf) {
			// The whole tag reached the file despite the reported error; keep
			// the reservation and stop recording.
			return false, werr
		}
		if terr := w.f.Truncate(w.written); terr != nil {
			// The partial tag could not be rolled back; keep accounting for the
			// bytes that did reach the file.
			w.m.totalBytes.Add(-(size - int64(n)))
		} else {
			w.m.totalBytes.Add(-size)
		}
		if werr == nil {
			werr = io.ErrShortWrite
		}
		return false, werr
	}
	w.written += size
	if pkt.IsMedia() && !pkt.IsSeqHeader {
		w.mediaTags++
	}
	return false, nil
}

// closeAndFinalize patches the FLV header flags to the tracks actually
// recorded, syncs and closes the file.
func (w *flvWriter) closeAndFinalize() error {
	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	flags := byte(0x05)
	if w.hasAudio || w.hasVideo {
		flags = flv.Header(w.hasAudio, w.hasVideo)[4]
	}
	if _, err := w.f.WriteAt([]byte{flags}, 4); err != nil {
		w.m.logf("record: stream %d (key #%d): patch FLV header: %v", w.rec.stream.ID, w.rec.keyID, err)
		note(fmt.Errorf("patch FLV header: %w", err))
	}
	if err := w.f.Sync(); err != nil {
		w.m.logf("record: stream %d (key #%d): sync recording: %v", w.rec.stream.ID, w.rec.keyID, err)
		note(fmt.Errorf("sync recording: %w", err))
	}
	if err := w.f.Close(); err != nil {
		w.m.logf("record: stream %d (key #%d): close recording: %v", w.rec.stream.ID, w.rec.keyID, err)
		note(fmt.Errorf("close recording: %w", err))
	}
	return firstErr
}

// scanDirSize returns the total size of the *.flv files directly inside dir.
func scanDirSize(dir string) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".flv") {
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	return total
}

// isOnMetaDataPayload reports whether an AMF0 data payload starts with the
// "onMetaData" command, matching the hub's metadata cache rule.
func isOnMetaDataPayload(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	first, _, err := rtmp.DecodeAMF0(payload)
	if err != nil {
		return false
	}
	s, ok := first.(string)
	return ok && s == "onMetaData"
}

func clonePacket(pkt rtmp.Packet) rtmp.Packet {
	pkt.Payload = append([]byte(nil), pkt.Payload...)
	return pkt
}

func (m *Manager) sweepLoop() {
	defer close(m.sweepDone)
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopSweep:
			return
		case now := <-ticker.C:
			m.sweepExpired(now)
		case <-m.sweepNow:
			m.sweepExpired(m.opts.now())
		}
	}
}

// sweepExpired removes *.flv files in the recording directory older than the
// configured retention period and returns how many were removed.
func (m *Manager) sweepExpired(now time.Time) int {
	if m == nil {
		return 0
	}
	retention := m.liveSettings().Retention
	if retention <= 0 {
		return 0
	}
	entries, err := os.ReadDir(m.opts.Dir)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-retention)
	// Never delete a file that is currently being recorded, even if a stalled
	// publisher has kept it unmodified past the retention age.
	m.mu.Lock()
	activeNames := make(map[string]struct{}, len(m.active)+len(m.stopping))
	collect := func(rec *recording) {
		rec.mu.Lock()
		if rec.filename != "" {
			activeNames[rec.filename] = struct{}{}
		}
		rec.mu.Unlock()
	}
	for _, rec := range m.active {
		collect(rec)
	}
	for rec := range m.stopping {
		collect(rec)
	}
	m.mu.Unlock()
	removed := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".flv") {
			continue
		}
		if _, active := activeNames[e.Name()]; active {
			continue
		}
		if m.opts.IsProtected != nil && m.opts.IsProtected(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(m.opts.Dir, e.Name())); err != nil {
			continue
		}
		removed++
		m.ForgetLocalFile(info.Size())
		m.logf("record: removed expired recording %s", e.Name())
	}
	return removed
}
