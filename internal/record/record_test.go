package record

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rtmp-relay/internal/rtmp"
)

type flvTag struct {
	Type uint8
	TS   uint32
	Data []byte
}

func parseFLVFile(t *testing.T, path string) (flags byte, tags []flvTag) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read recording %s: %v", path, err)
	}
	if len(b) < 13 || string(b[:3]) != "FLV" || b[3] != 1 {
		t.Fatalf("recording %s: invalid FLV header % x", path, b[:min(len(b), 13)])
	}
	flags = b[4]
	if binary.BigEndian.Uint32(b[5:9]) != 9 || binary.BigEndian.Uint32(b[9:13]) != 0 {
		t.Fatalf("recording %s: bad FLV header offset/prev size", path)
	}
	r := bytes.NewReader(b[13:])
	for {
		var hdr [11]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatalf("recording %s: truncated tag header: %v", path, err)
		}
		size := uint32(hdr[1])<<16 | uint32(hdr[2])<<8 | uint32(hdr[3])
		ts := uint32(hdr[4])<<16 | uint32(hdr[5])<<8 | uint32(hdr[6]) | uint32(hdr[7])<<24
		data := make([]byte, size)
		if _, err := io.ReadFull(r, data); err != nil {
			t.Fatalf("recording %s: truncated tag payload: %v", path, err)
		}
		var prev [4]byte
		if _, err := io.ReadFull(r, prev[:]); err != nil {
			t.Fatalf("recording %s: missing previous tag size: %v", path, err)
		}
		if got := binary.BigEndian.Uint32(prev[:]); got != size+11 {
			t.Fatalf("recording %s: previous tag size = %d, want %d", path, got, size+11)
		}
		tags = append(tags, flvTag{Type: hdr[0], TS: ts, Data: data})
	}
	return flags, tags
}

func onlyFile(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e.Name())
		}
	}
	if len(files) != 1 {
		t.Fatalf("recordings in %s = %v, want exactly 1", dir, files)
	}
	return filepath.Join(dir, files[0])
}

func TestRecordWritesPlayableFLVAndContinuesAcrossGraceResume(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	var logs []string
	m := NewManager(hub, Options{
		Enabled: true,
		Dir:     dir,
		Logf:    func(format string, args ...any) { logs = append(logs, format) },
	})
	defer m.Close()

	const secretKey = "sk_super-secret-stream-key"
	stream, _ := hub.Register(rtmp.PublishInfo{
		App: "live", StreamKey: secretKey, StreamKeyID: 7, UserID: 1, Username: "alice", Title: "Backup",
	}, func() {})
	defer hub.Unregister(stream)
	if !m.Enabled() {
		t.Fatal("manager should be enabled")
	}
	m.Start(stream)
	if st, ok := m.Status(stream.ID); !ok || st.State != StateRecording {
		t.Fatalf("status after Start = %+v ok=%v", st, ok)
	}

	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(1280), "height": float64(720)})
	vseq := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}
	aseq := []byte{0xAF, 0x00, 0x12, 0x10}
	key1 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11, 0x22}
	delta1 := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x33, 0x44}
	audio1 := []byte{0xAF, 0x01, 0x00, 0x00, 0x55}

	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: vseq, IsSeqHeader: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Payload: aseq, IsSeqHeader: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 1000, Payload: key1, IsKeyFrame: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 1040, Payload: delta1})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: 1040, Payload: audio1})

	// Publisher drops and resumes during the ingest grace period: the same
	// stream (and recording) continues with a new epoch whose clock restarts.
	hub.SetGracePeriod(time.Minute)
	if !hub.BeginGrace(stream) {
		t.Fatal("BeginGrace returned false")
	}
	key2 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x77, 0x88}
	earlyDelta := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x66, 0x77}
	delta2 := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x99, 0xAA}
	resumed, replaced := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: secretKey, StreamKeyID: 7, UserID: 1}, func() {})
	if resumed != stream || replaced != nil {
		t.Fatalf("resume = (%p, %p), want the same stream", resumed, replaced)
	}
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: vseq, IsSeqHeader: true})
	// A delta frame before the resumed keyframe must be skipped again.
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 0, Payload: earlyDelta})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 0, Payload: key2, IsKeyFrame: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 40, Payload: delta2})

	// Stop only signals the writer; CloseAll waits for the background flush.
	m.Stop(stream)
	if _, ok := m.Status(stream.ID); ok {
		t.Fatal("status still present after Stop")
	}
	m.CloseAll()

	path := onlyFile(t, dir)
	name := filepath.Base(path)
	if strings.Contains(name, secretKey) || strings.Contains(name, "super-secret") {
		t.Fatalf("recording file name leaks the stream key: %q", name)
	}
	if strings.ContainsAny(name, `/\`) || !strings.HasSuffix(name, ".flv") {
		t.Fatalf("unsafe recording file name: %q", name)
	}
	flags, tags := parseFLVFile(t, path)
	if flags != 0x05 {
		t.Fatalf("FLV flags = %#x, want audio+video 0x05", flags)
	}
	type want struct {
		typ uint8
		ts  uint32
		dat []byte
	}
	wantTags := []want{
		{18, 0, meta},
		{9, 0, vseq},
		{8, 0, aseq},
		{9, 0, key1},
		{9, 40, delta1},
		{8, 40, audio1},
		// Sequence headers carry the latest media timestamp once media exists
		// so players do not see a backward jump after the resume.
		{9, 40, vseq},
		{9, 40, key2},
		{9, 80, delta2},
	}
	if len(tags) != len(wantTags) {
		t.Fatalf("recording has %d tags, want %d: %+v", len(tags), len(wantTags), tags)
	}
	for i, w := range wantTags {
		got := tags[i]
		if got.Type != w.typ || got.TS != w.ts || !bytes.Equal(got.Data, w.dat) {
			t.Fatalf("tag %d = type %d ts %d data %x, want type %d ts %d data %x", i, got.Type, got.TS, got.Data, w.typ, w.ts, w.dat)
		}
	}
}

func TestRecordHotStartWaitsForKeyframe(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	m := NewManager(hub, Options{Enabled: true, Dir: dir})
	defer m.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "hot-key", StreamKeyID: 3, UserID: 1}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)

	audio := []byte{0xAF, 0x01, 0x00, 0x00, 0x11}
	delta := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x22}
	key := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x33}
	later := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x44}
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: 4000, Payload: audio})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 4020, Payload: delta})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 4040, Payload: key, IsKeyFrame: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 4080, Payload: later})

	m.Stop(stream)
	m.CloseAll()
	flags, tags := parseFLVFile(t, onlyFile(t, dir))
	if flags != 0x05 {
		t.Fatalf("FLV flags = %#x, want audio+video 0x05", flags)
	}
	// The video delta before the first keyframe is skipped; the audio frame
	// becomes the timeline anchor (ts 0).
	if len(tags) != 3 {
		t.Fatalf("tags = %d, want 3 (audio, keyframe, delta): %+v", len(tags), tags)
	}
	if tags[0].Type != 8 || tags[0].TS != 0 || !bytes.Equal(tags[0].Data, audio) {
		t.Fatalf("tag 0 = %+v, want audio at ts 0", tags[0])
	}
	if tags[1].Type != 9 || tags[1].TS != 40 || !bytes.Equal(tags[1].Data, key) {
		t.Fatalf("tag 1 = type %d ts %d, want keyframe at ts 40", tags[1].Type, tags[1].TS)
	}
	if tags[2].Type != 9 || tags[2].TS != 80 || !bytes.Equal(tags[2].Data, later) {
		t.Fatalf("tag 2 = type %d ts %d, want delta at ts 80", tags[2].Type, tags[2].TS)
	}
}

func TestRecordSizeLimitStopsAndDoesNotBlockPublish(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	m := NewManager(hub, Options{Enabled: true, Dir: dir, MaxFileBytes: 100, slowWrite: 5 * time.Millisecond})
	defer m.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "limit-key", StreamKeyID: 4, UserID: 1}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)

	payload := bytes.Repeat([]byte{0xAB}, 30) // 45-byte FLV tag
	start := time.Now()
	for i := 0; i < 50; i++ {
		hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: uint32(i * 20), Payload: payload})
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("publishing 50 packets took %s; a slow recording must never block fan-out", elapsed)
	}
	deadline := time.Now().Add(3 * time.Second)
	var st Status
	for {
		st, _ = m.Status(stream.ID)
		if st.State == StateLimitReached {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %+v, want state %q", st, StateLimitReached)
		}
		time.Sleep(5 * time.Millisecond)
	}
	m.Stop(stream)
	m.CloseAll()
	path := onlyFile(t, dir)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat recording: %v", err)
	}
	if info.Size() > 100 {
		t.Fatalf("recording size = %d, exceeds MaxFileBytes 100", info.Size())
	}
	flags, tags := parseFLVFile(t, path)
	if flags != 0x04 {
		t.Fatalf("FLV flags = %#x, want audio-only 0x04", flags)
	}
	if len(tags) < 1 {
		t.Fatal("recording has no tags before the size limit")
	}
}

func TestRecordSlowDiskDropsInsteadOfBlocking(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	m := NewManager(hub, Options{Enabled: true, Dir: dir, slowWrite: 2 * time.Millisecond})
	defer m.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "slow-key", StreamKeyID: 5, UserID: 1}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)

	payload := bytes.Repeat([]byte{0xCD}, 40)
	start := time.Now()
	for i := 0; i < 1200; i++ {
		hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: uint32(i * 20), Payload: payload})
	}
	elapsed := time.Since(start)
	if elapsed > 200*time.Millisecond {
		t.Fatalf("publishing 1200 packets took %s; a slow disk must never block fan-out", elapsed)
	}

	m.mu.Lock()
	rec := m.active[stream.ID]
	m.mu.Unlock()
	if rec == nil {
		t.Fatal("recording session missing")
	}
	deadline := time.Now().Add(3 * time.Second)
	for rec.sub.Dropped() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if dropped := rec.sub.Dropped(); dropped == 0 {
		t.Fatal("expected the bounded recording queue to drop packets while the disk writer was slow")
	}
	m.Stop(stream)
	m.CloseAll()
	flags, tags := parseFLVFile(t, onlyFile(t, dir))
	if flags != 0x04 || len(tags) == 0 {
		t.Fatalf("recording flags=%#x tags=%d, want a valid audio-only FLV", flags, len(tags))
	}
}

func TestRecordTotalLimitSkipsAndRetentionSweeps(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "key1_old.flv")
	newPath := filepath.Join(dir, "key1_new.flv")
	otherPath := filepath.Join(dir, "notes.txt")
	for _, p := range []string{oldPath, newPath, otherPath} {
		if err := os.WriteFile(p, bytes.Repeat([]byte{0}, 100), 0o640); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	oldTime := time.Now().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	hub := rtmp.NewHub()
	m := NewManager(hub, Options{Enabled: true, Dir: dir, Retention: 7 * 24 * time.Hour, MaxTotalBytes: 150})
	defer m.Close()
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expired recording was not swept on startup: %v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("fresh recording was removed: %v", err)
	}
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatalf("non-FLV file was removed: %v", err)
	}
	// Remaining accounted bytes: newPath (100) + notes.txt is not counted.
	if got := m.totalBytes.Load(); got != 100 {
		t.Fatalf("total bytes after sweep = %d, want 100", got)
	}

	// 145 existing + a 13-byte FLV header would exceed MaxTotalBytes=150, so the
	// stream reports limit_reached without writing anything to its new file.
	if err := os.WriteFile(newPath, make([]byte, 145), 0o640); err != nil {
		t.Fatalf("grow new recording: %v", err)
	}
	m2 := NewManager(hub, Options{Enabled: true, Dir: dir, MaxTotalBytes: 150})
	defer m2.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "cap-key", StreamKeyID: 6, UserID: 1}, func() {})
	defer hub.Unregister(stream)
	m2.Start(stream)
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, ok := m2.Status(stream.ID)
		if ok && st.State == StateLimitReached {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %+v ok=%v, want %q when the total cap is exhausted", st, ok, StateLimitReached)
		}
		time.Sleep(5 * time.Millisecond)
	}
	m2.Stop(stream)
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("existing recording disturbed: %v", err)
	}
}

func TestRecordDisabledDoesNothing(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	m := NewManager(hub, Options{Enabled: false, Dir: dir})
	defer m.Close()
	if m.Enabled() {
		t.Fatal("disabled manager reports enabled")
	}
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "k", StreamKeyID: 1}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)
	if _, ok := m.Status(stream.ID); ok {
		t.Fatal("disabled manager started a recording")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("disabled manager created files: %v", entries)
	}
}

func TestRecordHotStartPrimesFromHubCache(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	m := NewManager(hub, Options{Enabled: true, Dir: dir})
	defer m.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "cached-key", StreamKeyID: 8, UserID: 1}, func() {})
	defer hub.Unregister(stream)

	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(640)})
	vseq := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}
	aseq := []byte{0xAF, 0x00, 0x12, 0x10}
	key := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11}
	delta := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x22}
	live := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x33}
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: vseq, IsSeqHeader: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Payload: aseq, IsSeqHeader: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 1000, Payload: key, IsKeyFrame: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 1040, Payload: delta})

	// Hot-enable recording mid-GOP: the recording is primed with the cached
	// metadata, sequence headers and decodable GOP before live packets.
	m.Start(stream)
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 1080, Payload: live})
	deadline := time.Now().Add(2 * time.Second)
	for {
		if st, ok := m.Status(stream.ID); ok && st.Bytes > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recording did not start writing")
		}
		time.Sleep(5 * time.Millisecond)
	}
	m.Stop(stream)
	m.CloseAll()

	flags, tags := parseFLVFile(t, onlyFile(t, dir))
	if flags != 0x05 {
		t.Fatalf("FLV flags = %#x, want audio+video 0x05", flags)
	}
	wantTypes := []uint8{18, 9, 8, 9, 9, 9}
	wantTS := []uint32{0, 0, 0, 0, 40, 80}
	wantData := [][]byte{meta, vseq, aseq, key, delta, live}
	if len(tags) != len(wantTypes) {
		t.Fatalf("tags = %d, want %d: %+v", len(tags), len(wantTypes), tags)
	}
	for i := range wantTypes {
		if tags[i].Type != wantTypes[i] || tags[i].TS != wantTS[i] || !bytes.Equal(tags[i].Data, wantData[i]) {
			t.Fatalf("tag %d = type %d ts %d, want type %d ts %d", i, tags[i].Type, tags[i].TS, wantTypes[i], wantTS[i])
		}
	}
}

func TestRecordStopIsNonBlockingAndCloseWaitsForFlush(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	m := NewManager(hub, Options{Enabled: true, Dir: dir, slowWrite: 5 * time.Millisecond})
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "flush-key", StreamKeyID: 9, UserID: 1}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)
	payload := bytes.Repeat([]byte{0xEE}, 20)
	for i := 0; i < 200; i++ {
		hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: uint32(i * 20), Payload: payload})
	}
	// Let the writer start and queue packets behind the slow disk.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if st, ok := m.Status(stream.ID); ok && st.Bytes > 13 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recording did not start writing")
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Stop must return immediately even though hundreds of milliseconds of
	// buffered writes are still pending.
	start := time.Now()
	m.Stop(stream)
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("Stop blocked for %s; it must only signal the writer", elapsed)
	}
	// Close waits for the in-flight flush (bounded), leaving a complete file.
	m.Close()
	flags, tags := parseFLVFile(t, onlyFile(t, dir))
	if flags != 0x04 || len(tags) == 0 {
		t.Fatalf("recording flags=%#x tags=%d, want a finalized audio-only FLV", flags, len(tags))
	}
	// After Close, new recordings must not start.
	m.Start(stream)
	if _, ok := m.Status(stream.ID); ok {
		t.Fatal("Start after Close began a recording")
	}
}

func TestRecordDirectoryErrorReportsErrorState(t *testing.T) {
	hub := rtmp.NewHub()
	parent := t.TempDir()
	dir := filepath.Join(parent, "not-a-dir")
	if err := os.WriteFile(dir, []byte("x"), 0o640); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	m := NewManager(hub, Options{Enabled: true, Dir: dir})
	defer m.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "err-key", StreamKeyID: 10, UserID: 1}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)
	deadline := time.Now().Add(2 * time.Second)
	var st Status
	for {
		var ok bool
		st, ok = m.Status(stream.ID)
		if ok && st.State == StateError {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %+v ok=%v, want state %q", st, ok, StateError)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st.Filename != "" {
		t.Fatalf("error status filename = %q, want empty", st.Filename)
	}
	if got := m.totalBytes.Load(); got != 0 {
		t.Fatalf("total bytes after directory error = %d, want 0", got)
	}
	m.Stop(stream)
	if _, ok := m.Status(stream.ID); ok {
		t.Fatal("status still present after Stop following error state")
	}
}

func TestRecordRetentionSweepKeepsActiveFile(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	m := NewManager(hub, Options{Enabled: true, Dir: dir, Retention: 24 * time.Hour})
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "sweep-key", StreamKeyID: 11, UserID: 1}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: 0, Payload: []byte{0xAF, 0x01, 0x00}})
	deadline := time.Now().Add(2 * time.Second)
	var path string
	for {
		if st, ok := m.Status(stream.ID); ok && st.Bytes > 0 && st.Filename != "" {
			path = filepath.Join(dir, st.Filename)
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recording did not start writing")
		}
		time.Sleep(5 * time.Millisecond)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("chtimes active recording: %v", err)
	}
	if removed := m.sweepExpired(time.Now()); removed != 0 {
		t.Fatalf("sweepExpired removed %d file(s), want 0 (active recording must be kept)", removed)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("active recording deleted by retention sweep: %v", err)
	}
	m.Stop(stream)
	m.CloseAll()
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("chtimes finished recording: %v", err)
	}
	if removed := m.sweepExpired(time.Now()); removed != 1 {
		t.Fatalf("sweepExpired removed %d file(s), want 1 after the recording ended", removed)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expired finished recording still present: %v", err)
	}
}

func waitForRecord(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for recording condition")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRecordRotatesSegmentsOnDuration(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	var evMu sync.Mutex
	var events []Finalized
	m := NewManager(hub, Options{
		Enabled:         true,
		Dir:             dir,
		SegmentDuration: 10 * time.Minute,
		OnFinalized: func(ev Finalized) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		},
		now: nowFn,
	})
	defer m.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{
		App: "live", StreamKey: "sk_secret_segment_key", StreamKeyID: 7, UserID: 3, Username: "alice", Title: "Show",
	}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)

	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(1280), "height": float64(720)})
	vseq := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}
	aseq := []byte{0xAF, 0x00, 0x12, 0x10}
	key1 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11, 0x22}
	audio1 := []byte{0xAF, 0x01, 0x00, 0x00, 0x55}
	key2 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x77, 0x88}
	delta2 := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x99, 0xAA}
	audio2 := []byte{0xAF, 0x01, 0x00, 0x00, 0x66}

	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: vseq, IsSeqHeader: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Payload: aseq, IsSeqHeader: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 1000, Payload: key1, IsKeyFrame: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: 1040, Payload: audio1})
	waitForRecord(t, 2*time.Second, func() bool {
		st, ok := m.Status(stream.ID)
		return ok && st.Filename != "" && st.Bytes > 40
	})

	advance(11 * time.Minute)
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 2000, Payload: key2, IsKeyFrame: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 2040, Payload: delta2})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: 2040, Payload: audio2})
	waitForRecord(t, 2*time.Second, func() bool {
		evMu.Lock()
		n := len(events)
		var first string
		if n > 0 {
			first = events[0].Filename
		}
		evMu.Unlock()
		st, ok := m.Status(stream.ID)
		return n == 1 && ok && st.Filename != "" && st.Filename != first
	})

	m.Stop(stream)
	m.CloseAll()
	evMu.Lock()
	evs := append([]Finalized(nil), events...)
	evMu.Unlock()
	if len(evs) != 2 {
		t.Fatalf("finalized events = %d, want 2: %+v", len(evs), evs)
	}
	if evs[0].Filename == evs[1].Filename {
		t.Fatalf("rotated segments share filename %q", evs[0].Filename)
	}
	for i, ev := range evs {
		if ev.StreamKeyID != 7 || ev.UserID != 3 || ev.Username != "alice" || ev.StreamKeyTitle != "Show" || ev.AppName != "live" {
			t.Fatalf("event %d identity = %+v", i, ev)
		}
		if strings.Contains(ev.Filename, "secret") || strings.ContainsAny(ev.Filename, `/\`) || !strings.HasSuffix(ev.Filename, ".flv") {
			t.Fatalf("event %d unsafe filename %q", i, ev.Filename)
		}
		info, err := os.Stat(filepath.Join(dir, ev.Filename))
		if err != nil {
			t.Fatalf("stat segment %d: %v", i, err)
		}
		if ev.Size != info.Size() || ev.State != StateRecording {
			t.Fatalf("event %d size/state = %d/%s, file size %d", i, ev.Size, ev.State, info.Size())
		}
	}
	if !evs[1].StartedAt.Equal(evs[0].EndedAt) || !evs[0].EndedAt.After(evs[0].StartedAt) {
		t.Fatalf("segment timing: seg0 %+v seg1 %+v", evs[0], evs[1])
	}

	// Each segment is a standalone FLV: metadata, sequence headers, then media
	// rebased to start at 0.
	flags0, tags0 := parseFLVFile(t, filepath.Join(dir, evs[0].Filename))
	if flags0 != 0x05 || len(tags0) != 5 {
		t.Fatalf("segment 0 flags=%#x tags=%d, want 0x05/5", flags0, len(tags0))
	}
	if tags0[0].Type != 18 || !bytes.Equal(tags0[0].Data, meta) || tags0[1].Type != 9 || !bytes.Equal(tags0[1].Data, vseq) ||
		tags0[2].Type != 8 || !bytes.Equal(tags0[2].Data, aseq) {
		t.Fatalf("segment 0 priming tags wrong: %+v", tags0[:3])
	}
	if tags0[3].Type != 9 || tags0[3].TS != 0 || !bytes.Equal(tags0[3].Data, key1) ||
		tags0[4].Type != 8 || tags0[4].TS != 40 || !bytes.Equal(tags0[4].Data, audio1) {
		t.Fatalf("segment 0 media tags wrong: %+v", tags0[3:])
	}
	flags1, tags1 := parseFLVFile(t, filepath.Join(dir, evs[1].Filename))
	if flags1 != 0x05 || len(tags1) != 6 {
		t.Fatalf("segment 1 flags=%#x tags=%d, want 0x05/6", flags1, len(tags1))
	}
	if tags1[0].Type != 18 || !bytes.Equal(tags1[0].Data, meta) || tags1[1].Type != 9 || !bytes.Equal(tags1[1].Data, vseq) ||
		tags1[2].Type != 8 || !bytes.Equal(tags1[2].Data, aseq) {
		t.Fatalf("segment 1 priming tags wrong: %+v", tags1[:3])
	}
	if tags1[3].Type != 9 || tags1[3].TS != 0 || !bytes.Equal(tags1[3].Data, key2) {
		t.Fatalf("segment 1 keyframe = %+v, want ts 0", tags1[3])
	}
	if tags1[4].Type != 9 || tags1[4].TS != 40 || !bytes.Equal(tags1[4].Data, delta2) {
		t.Fatalf("segment 1 delta = %+v, want ts 40", tags1[4])
	}
	if tags1[5].Type != 8 || tags1[5].TS != 40 || !bytes.Equal(tags1[5].Data, audio2) {
		t.Fatalf("segment 1 audio = %+v, want ts 40", tags1[5])
	}
}

func TestRecordDiscardsEmptyRotatedSegment(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	var evMu sync.Mutex
	var events []Finalized
	m := NewManager(hub, Options{
		Enabled:         true,
		Dir:             dir,
		SegmentDuration: time.Minute,
		OnFinalized: func(ev Finalized) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		},
		now: nowFn,
	})
	defer m.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "sk_empty", StreamKeyID: 2, UserID: 1, Username: "bob"}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)

	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(640)})
	vseq := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}
	key1 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11, 0x22}
	delta := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x33, 0x44}
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: vseq, IsSeqHeader: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 100, Payload: key1, IsKeyFrame: true})
	waitForRecord(t, 2*time.Second, func() bool {
		st, ok := m.Status(stream.ID)
		return ok && st.Bytes > 40
	})
	clockMu.Lock()
	now = now.Add(2 * time.Minute)
	clockMu.Unlock()
	// The next packet triggers the rotation; as a video delta it is skipped
	// while the new segment waits for a keyframe, so the rotated segment has
	// no media at all.
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 140, Payload: delta})
	waitForRecord(t, 2*time.Second, func() bool {
		evMu.Lock()
		n := len(events)
		evMu.Unlock()
		return n == 1
	})
	m.Stop(stream)
	m.CloseAll()
	evMu.Lock()
	evs := append([]Finalized(nil), events...)
	evMu.Unlock()
	if len(evs) != 1 {
		t.Fatalf("finalized events = %d, want 1 (empty rotated segment must be discarded): %+v", len(evs), evs)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != evs[0].Filename {
		t.Fatalf("remaining files = %v, want only %s", entries, evs[0].Filename)
	}
}

func TestRecordSizeRotationPreemptsFileSizeLimit(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	var mu sync.Mutex
	var events []Finalized
	m := NewManager(hub, Options{
		Enabled:      true,
		Dir:          dir,
		SegmentBytes: 120,
		MaxFileBytes: 120, // equal to the segment size: must rotate, not stop
		OnFinalized: func(ev Finalized) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	defer m.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "sk_rotate_limit", StreamKeyID: 9, UserID: 2, Username: "bob"}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)

	key := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	audio := []byte{0xAF, 0x01, 0x00, 0x00, 0x00, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x01, 0x02, 0x03, 0x04}
	base := uint32(1000)
	for seg := 0; seg < 4; seg++ {
		hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: base, Payload: key, IsKeyFrame: true})
		for j := 0; j < 5; j++ {
			base += 40
			hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: base, Payload: audio})
		}
		base += 40
	}
	waitForRecord(t, 2*time.Second, func() bool {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		return n >= 2
	})
	st, ok := m.Status(stream.ID)
	if !ok {
		t.Fatalf("status missing for stream %d", stream.ID)
	}
	if st.State != StateRecording {
		t.Fatalf("state = %q, want %q (size rotation must not stop the recording)", st.State, StateRecording)
	}
	m.Stop(stream)
	m.CloseAll()
	mu.Lock()
	evs := append([]Finalized(nil), events...)
	mu.Unlock()
	if len(evs) < 3 {
		t.Fatalf("finalized events = %d, want at least 3 rotated segments", len(evs))
	}
	seen := map[string]bool{}
	for _, ev := range evs {
		if ev.Size > 120 {
			t.Fatalf("segment %s size = %d, exceeds MaxFileBytes 120", ev.Filename, ev.Size)
		}
		if seen[ev.Filename] {
			t.Fatalf("duplicate segment filename %q", ev.Filename)
		}
		seen[ev.Filename] = true
		if _, err := os.Stat(filepath.Join(dir, ev.Filename)); err != nil {
			t.Fatalf("segment file missing: %v", err)
		}
	}
}

func TestRecordSegmentNamesStayUniqueAfterLocalDelete(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	fixed := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var events []Finalized
	var m *Manager
	m = NewManager(hub, Options{
		Enabled:      true,
		Dir:          dir,
		SegmentBytes: 1, // rotate before every packet after the first media tag
		OnFinalized: func(ev Finalized) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			// Simulate the cloud uploader deleting the local file right after
			// finalization; the next segment must still get a distinct name
			// even though the clock has not advanced.
			if err := os.Remove(ev.FullPath); err == nil {
				m.ForgetLocalFile(ev.Size)
			}
		},
		now: func() time.Time { return fixed },
	})
	defer m.Close()
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "sk_uniq", StreamKeyID: 5, UserID: 1, Username: "alice"}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)

	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(640)})
	vseq := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}
	key := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11, 0x22}
	audio := []byte{0xAF, 0x01, 0x00, 0x00, 0x33}
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: vseq, IsSeqHeader: true})
	for i := 0; i < 3; i++ {
		// Keyframe first (accepted by the new segment), then audio (starts a
		// new segment because SegmentBytes=1 is already exceeded).
		hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: uint32(1000 + i*1000), Payload: key, IsKeyFrame: true})
		hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: uint32(1020 + i*1000), Payload: audio})
	}
	waitForRecord(t, 2*time.Second, func() bool {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		return n >= 5
	})
	m.Stop(stream)
	m.CloseAll()
	mu.Lock()
	evs := append([]Finalized(nil), events...)
	mu.Unlock()
	if len(evs) < 5 {
		t.Fatalf("finalized events = %d, want at least 5", len(evs))
	}
	seen := map[string]bool{}
	for i, ev := range evs {
		if seen[ev.Filename] {
			t.Fatalf("event %d reused segment filename %q (events=%v)", i, ev.Filename, evs)
		}
		seen[ev.Filename] = true
		if strings.Contains(ev.Filename, "sk_uniq") {
			t.Fatalf("filename leaks stream key: %q", ev.Filename)
		}
	}
}

func TestRecordSweepSkipsProtectedAndForgetsBytes(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	base := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	writeOld := func(name string, age time.Duration, size int) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, bytes.Repeat([]byte{0xAB}, size), 0o640); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		ts := base.Add(-age)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatalf("chtimes %s: %v", name, err)
		}
	}
	writeOld("key1_protected.flv", 48*time.Hour, 120)
	writeOld("key1_expired.flv", 48*time.Hour, 80)
	m := NewManager(hub, Options{
		Enabled:     true,
		Dir:         dir,
		Retention:   24 * time.Hour,
		IsProtected: func(name string) bool { return name == "key1_protected.flv" },
		now:         func() time.Time { return base },
	})
	defer m.Close()
	if _, err := os.Stat(filepath.Join(dir, "key1_expired.flv")); !os.IsNotExist(err) {
		t.Fatalf("expired unprotected file still present: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "key1_protected.flv")); err != nil {
		t.Fatalf("protected file was removed: %v", err)
	}
	if got := m.totalBytes.Load(); got != 120 {
		t.Fatalf("totalBytes after sweep = %d, want 120", got)
	}
	m.ForgetLocalFile(120)
	if got := m.totalBytes.Load(); got != 0 {
		t.Fatalf("totalBytes after ForgetLocalFile = %d, want 0", got)
	}
	m.ForgetLocalFile(9999)
	if got := m.totalBytes.Load(); got != 0 {
		t.Fatalf("totalBytes went negative or changed: %d", got)
	}
}

func TestRecordApplySettingsHotEnableDisableAndRetention(t *testing.T) {
	hub := rtmp.NewHub()
	dir := t.TempDir()
	base := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	oldPath := filepath.Join(dir, "key1_expired_before_enable.flv")
	if err := os.WriteFile(oldPath, bytes.Repeat([]byte{0xAB}, 100), 0o640); err != nil {
		t.Fatalf("write old file: %v", err)
	}
	oldTS := base.Add(-48 * time.Hour)
	if err := os.Chtimes(oldPath, oldTS, oldTS); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	var mu sync.Mutex
	var events []Finalized
	m := NewManager(hub, Options{
		Enabled: false,
		Dir:     dir,
		OnFinalized: func(ev Finalized) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		now: func() time.Time { return base },
	})
	defer m.Close()
	if m.Enabled() {
		t.Fatal("recorder enabled before ApplySettings")
	}
	stream, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "sk_hot_settings", StreamKeyID: 4, UserID: 1, Username: "alice"}, func() {})
	defer hub.Unregister(stream)
	m.Start(stream)
	if _, ok := m.Status(stream.ID); ok {
		t.Fatal("disabled recorder started a recording")
	}

	// Enabling at runtime starts recording and applies retention immediately.
	m.ApplySettings(LiveSettings{Enabled: true, Retention: 24 * time.Hour})
	if !m.Enabled() {
		t.Fatal("recorder not enabled after ApplySettings")
	}
	waitForRecord(t, 2*time.Second, func() bool {
		_, err := os.Stat(oldPath)
		return os.IsNotExist(err)
	})
	m.Start(stream)
	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(640)})
	vseq := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}
	key := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11, 0x22}
	audio := []byte{0xAF, 0x01, 0x00, 0x00, 0x33}
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Payload: vseq, IsSeqHeader: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 100, Payload: key, IsKeyFrame: true})
	hub.Publish(stream, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: 120, Payload: audio})
	waitForRecord(t, 2*time.Second, func() bool {
		st, ok := m.Status(stream.ID)
		return ok && st.Filename != "" && st.Bytes > 40
	})
	if st, _ := m.Status(stream.ID); !m.IsRecordingFile(st.Filename) {
		t.Fatalf("IsRecordingFile(%q) = false for an active recording", st.Filename)
	}
	if m.IsRecordingFile("key1_not_active.flv") {
		t.Fatal("IsRecordingFile reported an unrelated file as active")
	}

	// Disabling at runtime finalizes the active recording through OnFinalized.
	m.ApplySettings(LiveSettings{Enabled: false, Retention: 24 * time.Hour})
	if m.Enabled() {
		t.Fatal("recorder still enabled after disabling ApplySettings")
	}
	waitForRecord(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(events) == 1 && events[0].State == StateRecording && events[0].Size > 0
	})
	if _, ok := m.Status(stream.ID); ok {
		t.Fatal("status still present after runtime disable")
	}
	mu.Lock()
	ev := events[0]
	mu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, ev.Filename)); err != nil {
		t.Fatalf("finalized segment missing: %v", err)
	}
	// Starting while disabled is a no-op.
	m.Start(stream)
	if _, ok := m.Status(stream.ID); ok {
		t.Fatal("disabled recorder restarted recording")
	}
}
