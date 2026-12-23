// Package record writes inbound RTMP streams to local FLV files as an
// accident-recovery backup (DVR) at near-zero CPU cost. Each recording is fed
// by a hub subscriber with a bounded buffer and written by its own goroutine,
// so a slow or full disk can never block ingest fan-out or relay workers.
package record

import (
	"errors"
	"fmt"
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
	// stopTimeout bounds how long Stop waits for a writer to flush its file.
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
	Logf          func(format string, args ...any)
	// now and slowWrite are test seams.
	now       func() time.Time
	slowWrite time.Duration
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

	totalBytes atomic.Int64

	mu     sync.Mutex
	active map[uint64]*recording

	stopSweep chan struct{}
	sweepDone chan struct{}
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
	m := &Manager{hub: hub, opts: opts, active: make(map[uint64]*recording)}
	if opts.Enabled {
		m.totalBytes.Store(scanDirSize(opts.Dir))
		if opts.Retention > 0 {
			m.sweepExpired(opts.now())
			m.stopSweep = make(chan struct{})
			m.sweepDone = make(chan struct{})
			go m.sweepLoop()
		}
	}
	return m
}

// Enabled reports whether recording is enabled globally.
func (m *Manager) Enabled() bool { return m != nil && m.opts.Enabled }

// Dir returns the configured recording directory.
func (m *Manager) Dir() string {
	if m == nil {
		return ""
	}
	return m.opts.Dir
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
	if m == nil || stream == nil || !m.opts.Enabled {
		return
	}
	info := stream.Info()
	m.mu.Lock()
	defer m.mu.Unlock()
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
		startedAt: m.opts.now().UTC(),
		stopCh:    make(chan struct{}),
		done:      make(chan struct{}),
		state:     StateRecording,
	}
	m.active[stream.ID] = rec
	go m.run(rec)
}

// Stop finishes the recording for stream (if any), flushing and closing the
// FLV file before returning.
func (m *Manager) Stop(stream *rtmp.Stream) {
	if m == nil || stream == nil {
		return
	}
	m.mu.Lock()
	rec := m.active[stream.ID]
	if rec != nil && rec.stream == stream {
		delete(m.active, stream.ID)
	} else {
		rec = nil
	}
	m.mu.Unlock()
	if rec == nil {
		return
	}
	m.stopRecording(rec)
}

// CloseAll finishes every active recording, flushing and closing each file.
func (m *Manager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	recs := make([]*recording, 0, len(m.active))
	for id, rec := range m.active {
		recs = append(recs, rec)
		delete(m.active, id)
	}
	m.mu.Unlock()
	for _, rec := range recs {
		m.stopRecording(rec)
	}
}

// Close stops the retention sweeper and finishes every active recording.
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
	m.CloseAll()
}

func (m *Manager) stopRecording(rec *recording) {
	rec.stopOnce.Do(func() { close(rec.stopCh) })
	select {
	case <-rec.done:
	case <-time.After(stopTimeout):
		m.logf("record: stream %d (key #%d): timed out waiting for recording to flush", rec.stream.ID, rec.keyID)
	}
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

// run writes one recording. It owns the file and the recording goroutine.
func (m *Manager) run(rec *recording) {
	sub := rec.sub
	defer sub.Close()
	defer close(rec.done)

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
	if m.opts.MaxTotalBytes > 0 && m.totalBytes.Load() >= m.opts.MaxTotalBytes {
		m.logf("record: stream %d (key #%d): total storage limit reached, not recording", rec.stream.ID, rec.keyID)
		setState(StateLimitReached)
		return
	}
	f, name, err := m.createFile(rec)
	if err != nil {
		m.logf("record: stream %d (key #%d): create recording file: %v", rec.stream.ID, rec.keyID, err)
		setState(StateError)
		return
	}
	m.logf("record: stream %d (key #%d): recording to %s", rec.stream.ID, rec.keyID, name)
	rec.mu.Lock()
	rec.filename = name
	rec.mu.Unlock()

	w := &flvWriter{m: m, f: f, rec: rec, awaitingKey: true}
	removeEmpty := func() { _ = f.Close(); _ = os.Remove(filepath.Join(m.opts.Dir, name)) }
	state := StateRecording
	if limit, err := w.writeHeader(); err != nil {
		m.logf("record: stream %d (key #%d): write FLV header: %v", rec.stream.ID, rec.keyID, err)
		state = StateError
		removeEmpty()
		setState(state)
		return
	} else if limit {
		m.logf("record: stream %d (key #%d): total storage limit reached, recording stopped", rec.stream.ID, rec.keyID)
		state = StateLimitReached
		removeEmpty()
		setState(state)
		return
	}

	process := func(pkt rtmp.Packet) (done bool) {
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
		rec.mu.Lock()
		rec.bytes = w.written
		rec.mu.Unlock()
		return false
	}

	// A recording that started mid-broadcast is primed with the hub's cached
	// metadata, sequence headers and GOP so the file is immediately decodable.
	for _, pkt := range rec.init {
		if process(pkt) {
			break
		}
	}

loop:
	for {
		if state != StateRecording {
			break
		}
		select {
		case <-rec.stopCh:
			// Flush packets already buffered by the hub, then finalize.
			for {
				select {
				case pkt, ok := <-sub.C:
					if !ok || process(pkt) {
						break loop
					}
				default:
					break loop
				}
			}
		case pkt, ok := <-sub.C:
			if !ok {
				break loop
			}
			if process(pkt) {
				break loop
			}
		}
	}

	w.closeAndFinalize()
	if dropped := sub.Dropped(); dropped > 0 {
		m.logf("record: stream %d (key #%d): %d packet(s) dropped because the recording queue was full (disk too slow)", rec.stream.ID, rec.keyID, dropped)
	}
	rec.mu.Lock()
	rec.state = state
	rec.bytes = w.written
	rec.mu.Unlock()
	m.logf("record: stream %d (key #%d): finalized %s (%d bytes, state %s)", rec.stream.ID, rec.keyID, name, w.written, state)
}

// createFile allocates a unique file name that never contains the raw stream
// key or any user-controlled text: key row id, UTC start time and runtime
// stream id only.
func (m *Manager) createFile(rec *recording) (*os.File, string, error) {
	base := fmt.Sprintf("key%d_%s_s%d", rec.keyID, rec.startedAt.Format("20060102-150405Z"), rec.stream.ID)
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
	hasAudio    bool
	hasVideo    bool
	written     int64
}

// reserve accounts n bytes against the total storage cap.
func (w *flvWriter) reserve(n int64) bool {
	if w.m.opts.MaxTotalBytes <= 0 {
		w.m.totalBytes.Add(n)
		return true
	}
	for {
		cur := w.m.totalBytes.Load()
		if cur+n > w.m.opts.MaxTotalBytes {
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
	if _, err := w.f.Write(hdr); err != nil {
		w.m.totalBytes.Add(-int64(len(hdr)))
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
	// A recording started mid-GOP must not lead with undecodable video delta
	// frames; wait for the next keyframe.
	if pkt.IsVideo() && !pkt.IsSeqHeader && w.awaitingKey {
		if !pkt.IsKeyFrame {
			return false, nil
		}
		w.awaitingKey = false
	}
	ts := uint32(0)
	if pkt.IsMedia() && !pkt.IsSeqHeader {
		// Continue monotonically across a publisher reconnect during the ingest
		// grace period (packet epoch change).
		if w.haveEpoch && pkt.Epoch != w.epoch {
			w.rebaser.Discontinuity()
		}
		w.epoch = pkt.Epoch
		w.haveEpoch = true
		ts = w.rebaser.Map(pkt.Timestamp)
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
	if w.m.opts.MaxFileBytes > 0 && w.written+size > w.m.opts.MaxFileBytes {
		return true, nil
	}
	if !w.reserve(size) {
		return true, nil
	}
	if w.m.opts.slowWrite > 0 {
		time.Sleep(w.m.opts.slowWrite)
	}
	if _, err := w.f.Write(buf); err != nil {
		w.m.totalBytes.Add(-size)
		return false, err
	}
	w.written += size
	return false, nil
}

// closeAndFinalize patches the FLV header flags to the tracks actually
// recorded, syncs and closes the file.
func (w *flvWriter) closeAndFinalize() {
	flags := byte(0x05)
	if w.hasAudio || w.hasVideo {
		flags = flv.Header(w.hasAudio, w.hasVideo)[4]
	}
	if _, err := w.f.WriteAt([]byte{flags}, 4); err != nil {
		w.m.logf("record: stream %d (key #%d): patch FLV header: %v", w.rec.stream.ID, w.rec.keyID, err)
	}
	if err := w.f.Sync(); err != nil {
		w.m.logf("record: stream %d (key #%d): sync recording: %v", w.rec.stream.ID, w.rec.keyID, err)
	}
	if err := w.f.Close(); err != nil {
		w.m.logf("record: stream %d (key #%d): close recording: %v", w.rec.stream.ID, w.rec.keyID, err)
	}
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
		}
	}
}

// sweepExpired removes *.flv files in the recording directory older than the
// configured retention period and returns how many were removed.
func (m *Manager) sweepExpired(now time.Time) int {
	if m == nil || m.opts.Retention <= 0 {
		return 0
	}
	entries, err := os.ReadDir(m.opts.Dir)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-m.opts.Retention)
	// Never delete a file that is currently being recorded, even if a stalled
	// publisher has kept it unmodified past the retention age.
	m.mu.Lock()
	activeNames := make(map[string]struct{}, len(m.active))
	for _, rec := range m.active {
		rec.mu.Lock()
		if rec.filename != "" {
			activeNames[rec.filename] = struct{}{}
		}
		rec.mu.Unlock()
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
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(m.opts.Dir, e.Name())); err != nil {
			continue
		}
		removed++
		m.totalBytes.Add(-info.Size())
		m.logf("record: removed expired recording %s", e.Name())
	}
	return removed
}
