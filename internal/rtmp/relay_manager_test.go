package rtmp

import (
	"bytes"
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func recvStream(t *testing.T, ch <-chan *Stream, timeout time.Duration, desc string) *Stream {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", desc)
		return nil
	}
}

func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func closedChan() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func TestRelayWorkerDropFramePolicy(t *testing.T) {
	opts := RelayManagerOptions{QueueSize: 4}.withDefaults()
	w := newRelayWorker(&relaySession{}, RelayTargetConfig{ID: 1}, nil, opts)
	done := closedChan()

	// Prime with a keyframe: until one is seen, a worker ignores video delta
	// frames (it has no complete GOP to start from). Drain it so the queue is empty.
	w.enqueue(Packet{TypeID: msgVideo, Timestamp: 0, Payload: keyFrame(0), IsKeyFrame: true})
	if _, ok := w.nextPacket(done); !ok {
		t.Fatal("failed to drain priming keyframe")
	}

	// Fill the queue with non-critical audio frames.
	for i := byte(1); i <= 4; i++ {
		w.enqueue(Packet{TypeID: msgAudio, Timestamp: uint32(i), Payload: audioFrame(i)})
	}
	if got := w.status(); got.QueueLen != 4 || got.DroppedFrames != 0 {
		t.Fatalf("after fill: queue=%d dropped=%d, want 4/0", got.QueueLen, got.DroppedFrames)
	}

	// A non-IDR frame arriving at a full queue is dropped immediately.
	w.enqueue(Packet{TypeID: msgVideo, Timestamp: 5, Payload: interFrame(5)})
	if got := w.status(); got.QueueLen != 4 || got.DroppedFrames != 1 {
		t.Fatalf("after non-IDR overflow: queue=%d dropped=%d, want 4/1", got.QueueLen, got.DroppedFrames)
	}

	// A keyframe is critical: it evicts the oldest non-critical packet instead of being dropped.
	w.enqueue(Packet{TypeID: msgVideo, Timestamp: 6, Payload: keyFrame(6), IsKeyFrame: true})
	if got := w.status(); got.QueueLen != 4 || got.DroppedFrames != 2 {
		t.Fatalf("after keyframe overflow: queue=%d dropped=%d, want 4/2", got.QueueLen, got.DroppedFrames)
	}

	// A sequence header is critical too; it evicts the next-oldest non-critical packet.
	w.enqueue(Packet{TypeID: msgVideo, Timestamp: 7, Payload: videoSeqH264(), IsSeqHeader: true})
	if got := w.status(); got.QueueLen != 4 || got.DroppedFrames != 3 {
		t.Fatalf("after seq overflow: queue=%d dropped=%d, want 4/3", got.QueueLen, got.DroppedFrames)
	}

	// Drain and verify order and contents: audio(3), audio(4), keyframe(6), video seq.
	var got []Packet
	for i := 0; i < 4; i++ {
		pkt, ok := w.nextPacket(done)
		if !ok {
			t.Fatalf("nextPacket %d failed", i)
		}
		got = append(got, pkt)
	}
	if got[0].Timestamp != 3 || got[1].Timestamp != 4 || got[2].Timestamp != 6 || !got[2].IsKeyFrame || got[3].Timestamp != 7 || !got[3].IsSeqHeader {
		t.Fatalf("drained packets out of order: %+v", []uint32{got[0].Timestamp, got[1].Timestamp, got[2].Timestamp, got[3].Timestamp})
	}

	// A fresh worker (no cached GOP) drops video delta frames until a keyframe.
	wKey := newRelayWorker(&relaySession{}, RelayTargetConfig{ID: 9}, nil, opts)
	wKey.enqueue(Packet{TypeID: msgVideo, Timestamp: 1, Payload: interFrame(1)})
	wKey.enqueue(Packet{TypeID: msgAudio, Timestamp: 2, Payload: audioFrame(2)})
	wKey.enqueue(Packet{TypeID: msgVideo, Timestamp: 3, Payload: keyFrame(3), IsKeyFrame: true})
	wKey.enqueue(Packet{TypeID: msgVideo, Timestamp: 4, Payload: interFrame(4)})
	if p, ok := wKey.nextPacket(done); !ok || p.TypeID != msgAudio || p.Timestamp != 2 {
		t.Fatalf("first queued packet after drop-filtering = %+v ok=%v, want audio@2", p, ok)
	}
	if p, ok := wKey.nextPacket(done); !ok || !p.IsKeyFrame || p.Timestamp != 3 {
		t.Fatalf("second queued packet = %+v ok=%v, want keyframe@3", p, ok)
	}
	if p, ok := wKey.nextPacket(done); !ok || p.IsKeyFrame || p.Timestamp != 4 {
		t.Fatalf("third queued packet = %+v ok=%v, want inter@4", p, ok)
	}

	// Evicting a non-critical packet from the middle must preserve the order of critical packets.
	w2 := newRelayWorker(&relaySession{}, RelayTargetConfig{ID: 2}, nil, RelayManagerOptions{QueueSize: 3}.withDefaults())
	w2.enqueue(Packet{TypeID: msgVideo, Timestamp: 10, Payload: keyFrame(10), IsKeyFrame: true})
	w2.enqueue(Packet{TypeID: msgAudio, Timestamp: 11, Payload: audioFrame(11)})
	w2.enqueue(Packet{TypeID: msgAudio, Timestamp: 12, Payload: audioFrame(12)})
	meta := metadataPacket()
	meta.Timestamp = 13
	w2.enqueue(meta)
	var got2 []Packet
	for i := 0; i < 3; i++ {
		pkt, _ := w2.nextPacket(done)
		got2 = append(got2, pkt)
	}
	if got2[0].Timestamp != 10 || got2[1].Timestamp != 12 || got2[2].TypeID != msgDataAMF0 || got2[2].Timestamp != 13 {
		t.Fatalf("middle eviction broke order: ts=%d,%d,%d types=%d,%d,%d", got2[0].Timestamp, got2[1].Timestamp, got2[2].Timestamp, got2[0].TypeID, got2[1].TypeID, got2[2].TypeID)
	}

	// A stopped/empty worker with a closed client channel returns false instead of blocking.
	w3 := newRelayWorker(&relaySession{}, RelayTargetConfig{ID: 3}, nil, opts)
	if _, ok := w3.nextPacket(done); ok {
		t.Fatal("nextPacket on empty queue with closed client channel should return false")
	}
}

// --- mock RTMP publish platform built from the same server engine ---

type mockPlatform struct {
	srv    *Server
	hub    *Hub
	addr   string
	starts chan *Stream
}

func newMockPlatform(t *testing.T) *mockPlatform {
	t.Helper()
	hub := NewHub()
	srv := NewServer(hub)
	srv.Authorize = func(ctx context.Context, app, key string) (*PublishCredentials, error) {
		return &PublishCredentials{StreamKeyID: 1, UserID: 1, Username: "mock-platform", Allowed: true}, nil
	}
	starts := make(chan *Stream, 16)
	srv.OnPublishStart = func(s *Stream) { starts <- s }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock platform: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		hub.KickAll()
	})
	return &mockPlatform{srv: srv, hub: hub, addr: ln.Addr().String(), starts: starts}
}

type packetSink struct {
	mu     sync.Mutex
	counts map[string]int
}

func classifyPacket(p Packet) string {
	switch p.TypeID {
	case msgDataAMF0:
		return "meta"
	case msgAudio:
		if len(p.Payload) > 1 && p.Payload[1] == 0 {
			return "aseq"
		}
		return "audio"
	case msgVideo:
		if len(p.Payload) > 1 && p.Payload[1] == 0 {
			return "vseq"
		}
		if len(p.Payload) > 0 && p.Payload[0] == 0x17 {
			return "key"
		}
		return "inter"
	}
	return "other"
}

func startSink(sub *Subscriber) *packetSink {
	s := &packetSink{counts: make(map[string]int)}
	add := func(p Packet) {
		k := classifyPacket(p)
		s.mu.Lock()
		s.counts[k]++
		s.mu.Unlock()
	}
	go func() {
		for _, p := range sub.Init() {
			add(p)
		}
		for p := range sub.C {
			add(p)
		}
	}()
	return s
}

func (s *packetSink) count(kind string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[kind]
}

func (s *packetSink) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, v := range s.counts {
		n += v
	}
	return n
}

// TestRelayManagerMockPlatforms is the local dual-port mock relay acceptance
// test: a main publisher feeds the ingest server, which fans out to two mock
// RTMP platforms; one platform is interrupted and must reconnect automatically
// without affecting the publisher or the other platform. Hot add / disable and
// forced restart are exercised while live.
func TestRelayManagerMockPlatforms(t *testing.T) {
	mainHub := NewHub()
	mgr := NewRelayManager(mainHub, RelayManagerOptions{
		BaseBackoff:          120 * time.Millisecond,
		MaxBackoff:           400 * time.Millisecond,
		DialTimeout:          2 * time.Second,
		QueueSize:            64,
		AllowPrivateNetworks: true, // mock platforms listen on 127.0.0.1
	})
	platA := newMockPlatform(t)
	platB := newMockPlatform(t)
	platC := newMockPlatform(t)

	const keyID int64 = 42
	cfgA := RelayTargetConfig{ID: 1, StreamKeyID: keyID, Platform: "youtube", Name: "Mock A", RTMPURL: "rtmp://" + platA.addr + "/live", StreamSecret: "keyA", Enabled: true}
	cfgB := RelayTargetConfig{ID: 2, StreamKeyID: keyID, Platform: "twitch", Name: "Mock B", RTMPURL: "rtmp://" + platB.addr + "/live", StreamSecret: "keyB", Enabled: true}
	cfgC := RelayTargetConfig{ID: 3, StreamKeyID: keyID, Platform: "custom", Name: "Mock C", RTMPURL: "rtmp://" + platC.addr + "/live", StreamSecret: "keyC", Enabled: true}

	var targetsMu sync.Mutex
	currentTargets := []RelayTargetConfig{cfgA, cfgB}
	getTargets := func() []RelayTargetConfig {
		targetsMu.Lock()
		defer targetsMu.Unlock()
		return append([]RelayTargetConfig(nil), currentTargets...)
	}
	setTargets := func(ts []RelayTargetConfig) {
		targetsMu.Lock()
		currentTargets = append([]RelayTargetConfig(nil), ts...)
		targetsMu.Unlock()
		mgr.SyncTargets(keyID, ts)
	}

	ingest := NewServer(mainHub)
	ingest.Authorize = func(ctx context.Context, app, key string) (*PublishCredentials, error) {
		if app == "live" && key == "main" {
			return &PublishCredentials{StreamKeyID: keyID, UserID: 7, Username: "tester", Title: "Dual mock", Allowed: true}, nil
		}
		return &PublishCredentials{Allowed: false, Reason: "Invalid stream key"}, nil
	}
	ingest.OnPublishStart = func(s *Stream) {
		mgr.StartStream(s, getTargets)
	}
	ingest.OnPublishEnd = func(s *Stream) { mgr.StopStream(s) }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ingest: %v", err)
	}
	go func() { _ = ingest.Serve(ln) }()
	t.Cleanup(func() {
		ingest.Close()
		mgr.StopAll()
		mainHub.KickAll()
	})

	// An unauthorized publish must be rejected with NetStream.Publish.BadName.
	localPub := func(rawURL string, timeout time.Duration) (*Client, error) {
		return PublishWithOptions(context.Background(), rawURL, timeout, PublishOptions{AllowPrivateNetworks: true})
	}
	if _, err := localPub("rtmp://"+ln.Addr().String()+"/live/wrong-key", 2*time.Second); err == nil {
		t.Fatal("publishing with a wrong key unexpectedly succeeded")
	}

	pub, err := localPub("rtmp://"+ln.Addr().String()+"/live/main", 3*time.Second)
	if err != nil {
		t.Fatalf("main publisher connect: %v", err)
	}
	defer pub.Close()

	var mainStream *Stream
	waitFor(t, time.Second, "main stream registration", func() bool {
		mainStream = mainHub.Get("live", "main")
		return mainStream != nil
	})

	// Both mock platforms receive the relayed publish.
	streamA1 := recvStream(t, platA.starts, 3*time.Second, "platform A first publish")
	streamB := recvStream(t, platB.starts, 3*time.Second, "platform B first publish")
	if streamA1.Info().StreamKey != "keyA" || streamB.Info().StreamKey != "keyB" {
		t.Fatalf("unexpected mock stream names: %q / %q", streamA1.Info().StreamKey, streamB.Info().StreamKey)
	}
	subA1, err := platA.hub.Subscribe(streamA1, "test", 1024)
	if err != nil {
		t.Fatalf("subscribe mock A: %v", err)
	}
	sinkA1 := startSink(subA1)
	subB, err := platB.hub.Subscribe(streamB, "test", 1024)
	if err != nil {
		t.Fatalf("subscribe mock B: %v", err)
	}
	defer subB.Close()
	sinkB := startSink(subB)

	// Feed the main stream in the background: headers first, then ~60fps of
	// keyframes (every 20 video frames), inter frames and audio frames.
	metaPayload, _ := EncodeAMF0("onMetaData", ECMAArray{
		"width": float64(1920), "height": float64(1080), "videocodecid": float64(7), "audiocodecid": float64(10),
	})
	var sentVideo, sentAudio atomic.Int64
	stopFeed := make(chan struct{})
	feedDone := make(chan struct{})
	go func() {
		defer close(feedDone)
		send := func(fn func(uint32, []byte) error, ts uint32, payload []byte) bool {
			select {
			case <-stopFeed:
				return false
			default:
			}
			if err := fn(ts, payload); err != nil {
				return false
			}
			return true
		}
		if !send(pub.WriteData, 0, metaPayload) {
			return
		}
		if !send(pub.WriteVideo, 0, videoSeqH264()) {
			return
		}
		if !send(pub.WriteAudio, 0, audioSeqAAC()) {
			return
		}
		var ts uint32
		for i := 0; ; i++ {
			select {
			case <-stopFeed:
				return
			default:
			}
			var vp []byte
			if i%20 == 0 {
				vp = keyFrame(byte(i))
			} else {
				vp = interFrame(byte(i))
			}
			if !send(pub.WriteVideo, ts, vp) {
				return
			}
			if !send(pub.WriteAudio, ts, audioFrame(byte(i))) {
				return
			}
			sentVideo.Add(1)
			sentAudio.Add(1)
			ts += 16
			time.Sleep(8 * time.Millisecond)
		}
	}()
	stopFeedAndWait := func() {
		select {
		case <-stopFeed:
		default:
			close(stopFeed)
		}
		select {
		case <-feedDone:
		case <-time.After(2 * time.Second):
			t.Fatal("feed goroutine did not stop")
		}
	}
	defer stopFeedAndWait()

	// Phase 1: both platforms receive media and headers.
	waitFor(t, 3*time.Second, "platform A to receive frames", func() bool { return sinkA1.count("inter") >= 3 && sinkA1.count("key") >= 1 })
	waitFor(t, 3*time.Second, "platform B to receive frames", func() bool { return sinkB.count("inter") >= 3 && sinkB.count("key") >= 1 })
	if sinkA1.count("vseq") < 1 || sinkA1.count("aseq") < 1 || sinkA1.count("meta") < 1 {
		t.Fatalf("platform A missing headers: vseq=%d aseq=%d meta=%d", sinkA1.count("vseq"), sinkA1.count("aseq"), sinkA1.count("meta"))
	}
	if sinkB.count("audio") < 1 {
		t.Fatalf("platform B received no audio frames")
	}
	snapMain := mainStream.Snapshot()
	if snapMain.VideoCodec != CodecH264 || snapMain.AudioCodec != CodecAAC || snapMain.Width != 1920 || snapMain.Height != 1080 {
		t.Fatalf("main stream codec info = %+v", snapMain)
	}
	waitFor(t, 2*time.Second, "both relay workers connected", func() bool {
		snaps := mgr.Snapshot(keyID)
		if len(snaps) != 2 {
			return false
		}
		return snaps[0].State == RelayStateConnected && snaps[1].State == RelayStateConnected
	})

	// Phase 2: interrupt platform A only (kick its publisher connection).
	beforeOutageB := sinkB.total()
	beforeOutageSent := sentVideo.Load()
	streamA1.Kick()
	streamA2 := recvStream(t, platA.starts, 4*time.Second, "platform A reconnect publish")
	if streamA2.ID == streamA1.ID {
		t.Fatalf("platform A reconnect reused stream id %d", streamA2.ID)
	}
	subA2, err := platA.hub.Subscribe(streamA2, "test", 1024)
	if err != nil {
		t.Fatalf("subscribe mock A (reconnected): %v", err)
	}
	defer subA2.Close()
	sinkA2 := startSink(subA2)
	waitFor(t, 4*time.Second, "platform A to relay again after reconnect", func() bool {
		return sinkA2.count("inter")+sinkA2.count("key") >= 2
	})
	waitFor(t, 3*time.Second, "platform A worker connected with reconnect count", func() bool {
		for _, s := range mgr.Snapshot(keyID) {
			if s.TargetID == cfgA.ID {
				return s.State == RelayStateConnected && s.ReconnectCount >= 1 && s.LastError == ""
			}
		}
		return false
	})
	if sinkA2.count("vseq") < 1 || sinkA2.count("aseq") < 1 {
		t.Fatalf("platform A did not receive sequence headers after reconnect: vseq=%d aseq=%d", sinkA2.count("vseq"), sinkA2.count("aseq"))
	}

	// Main publisher and platform B must have been unaffected by A's outage.
	if got := mainHub.Get("live", "main"); got != mainStream {
		t.Fatal("main stream was replaced during platform A outage")
	}
	if got := platB.hub.Get("live", "keyB"); got != streamB {
		t.Fatal("platform B stream was interrupted during platform A outage")
	}
	waitFor(t, 2*time.Second, "platform B to keep receiving after A outage", func() bool { return sinkB.total() > beforeOutageB+5 })
	if sentVideo.Load() <= beforeOutageSent {
		t.Fatal("main publisher stopped making progress during outage")
	}
	// The B worker never reconnected.
	for _, s := range mgr.Snapshot(keyID) {
		if s.TargetID == cfgB.ID && s.ReconnectCount != 0 {
			t.Fatalf("platform B reconnect count = %d after A-only outage, want 0", s.ReconnectCount)
		}
	}

	// Phase 3: hot-add target C during the live broadcast.
	setTargets([]RelayTargetConfig{cfgA, cfgB, cfgC})
	streamC := recvStream(t, platC.starts, 3*time.Second, "hot-added platform C publish")
	subC, err := platC.hub.Subscribe(streamC, "test", 1024)
	if err != nil {
		t.Fatalf("subscribe mock C: %v", err)
	}
	defer subC.Close()
	sinkC := startSink(subC)
	waitFor(t, 3*time.Second, "hot-added platform C to receive frames", func() bool {
		return sinkC.count("inter")+sinkC.count("key") >= 2
	})
	if sinkC.count("vseq") < 1 || sinkC.count("aseq") < 1 {
		t.Fatalf("hot-added platform C missing seq headers: vseq=%d aseq=%d", sinkC.count("vseq"), sinkC.count("aseq"))
	}
	waitFor(t, 2*time.Second, "three relay workers", func() bool { return len(mgr.Snapshot(keyID)) == 3 })

	// Phase 4: hot-disable target B while keeping A and C running.
	cfgBDisabled := cfgB
	cfgBDisabled.Enabled = false
	setTargets([]RelayTargetConfig{cfgA, cfgBDisabled, cfgC})
	waitFor(t, 2*time.Second, "worker B to be removed", func() bool {
		snaps := mgr.Snapshot(keyID)
		if len(snaps) != 2 {
			return false
		}
		for _, s := range snaps {
			if s.TargetID == cfgB.ID {
				return false
			}
		}
		return true
	})
	waitFor(t, 3*time.Second, "platform B connection to close", func() bool { return platB.hub.Get("live", "keyB") == nil })
	beforeC := sinkC.total()
	waitFor(t, 2*time.Second, "platform C unaffected by disabling B", func() bool { return sinkC.total() > beforeC+5 })

	// Phase 5: manual forced reconnect of target C.
	if !mgr.RestartWorker(keyID, cfgC.ID) {
		t.Fatal("RestartWorker(C) returned false")
	}
	streamC2 := recvStream(t, platC.starts, 3*time.Second, "platform C republish after forced restart")
	if streamC2.ID == streamC.ID {
		t.Fatal("forced restart did not establish a new publish")
	}
	subC2, err := platC.hub.Subscribe(streamC2, "test", 1024)
	if err != nil {
		t.Fatalf("subscribe mock C after restart: %v", err)
	}
	defer subC2.Close()
	sinkC2 := startSink(subC2)
	waitFor(t, 3*time.Second, "platform C to receive frames after forced restart", func() bool {
		return sinkC2.count("inter")+sinkC2.count("key") >= 2
	})
	if mgr.RestartWorker(keyID, 999) {
		t.Fatal("RestartWorker for unknown target should return false")
	}

	// Phase 6: stop publishing; all relay workers stop and mock streams end.
	stopFeedAndWait()
	if err := pub.Close(); err != nil {
		t.Fatalf("pub.Close: %v", err)
	}
	waitFor(t, 3*time.Second, "main stream unregistered", func() bool { return mainHub.Get("live", "main") == nil })
	waitFor(t, 3*time.Second, "relay session removed", func() bool {
		return mgr.ActiveSessionCount() == 0 && mgr.Snapshot(keyID) == nil
	})
	waitFor(t, 4*time.Second, "mock platforms disconnected", func() bool {
		return platA.hub.Get("live", "keyA") == nil && platB.hub.Get("live", "keyB") == nil && platC.hub.Get("live", "keyC") == nil
	})
}

func TestSameConnectionTargetAndConfigUpdate(t *testing.T) {
	base := RelayTargetConfig{
		ID: 1, StreamKeyID: 2, Platform: "youtube", Name: "Main",
		RTMPURL: "rtmp://a.rtmp.youtube.com/live2", StreamSecret: "sec", Enabled: true,
	}
	if !sameConnectionTarget(base, base) {
		t.Fatal("identical configs must compare equal")
	}
	displayOnly := base
	displayOnly.Name = "Renamed"
	displayOnly.Platform = "custom"
	if !sameConnectionTarget(base, displayOnly) {
		t.Fatal("display-only change (name/platform) must not reconnect the worker")
	}
	for _, mutate := range []func(*RelayTargetConfig){
		func(c *RelayTargetConfig) { c.RTMPURL = "rtmp://b.rtmp.youtube.com/live2" },
		func(c *RelayTargetConfig) { c.StreamSecret = "other" },
		func(c *RelayTargetConfig) { c.Enabled = false },
		func(c *RelayTargetConfig) { c.ID = 9 },
		func(c *RelayTargetConfig) { c.StreamKeyID = 9 },
	} {
		changed := base
		mutate(&changed)
		if sameConnectionTarget(base, changed) {
			t.Fatalf("connection-affecting change compared equal: %+v", changed)
		}
	}

	// setConfig updates the metadata a worker reads on its next (re)connect.
	w := newRelayWorker(&relaySession{}, base, nil, RelayManagerOptions{QueueSize: 4}.withDefaults())
	w.setConfig(displayOnly)
	if got := w.config(); got.Name != "Renamed" || got.Platform != "custom" || got.RTMPURL != base.RTMPURL {
		t.Fatalf("worker config after setConfig = %+v", got)
	}
}

func TestStartStreamIgnoresReplacedPublisher(t *testing.T) {
	hub := NewHub()
	mgr := NewRelayManager(hub, RelayManagerOptions{QueueSize: 8, AllowPrivateNetworks: true})
	info := PublishInfo{App: "live", StreamKey: "k", StreamKeyID: 1, UserID: 1, Username: "u"}
	first, _ := hub.Register(info, nil)
	second, replaced := hub.Register(info, nil)
	if replaced != first {
		t.Fatal("Register did not return the replaced stream")
	}
	defer hub.Unregister(second)

	loaded := false
	mgr.StartStream(first, func() []RelayTargetConfig {
		loaded = true
		return []RelayTargetConfig{{ID: 1, StreamKeyID: 1, RTMPURL: "rtmp://127.0.0.1:1/live", StreamSecret: "x", Enabled: true}}
	})
	if loaded || mgr.ActiveSessionCount() != 0 {
		t.Fatalf("late StartStream for a replaced publisher was accepted (loaded=%v sessions=%d)", loaded, mgr.ActiveSessionCount())
	}

	mgr.StartStream(second, func() []RelayTargetConfig { return nil })
	defer mgr.StopStream(second)
	if mgr.ActiveSessionCount() != 1 {
		t.Fatalf("accepted StartStream did not install a session: %d", mgr.ActiveSessionCount())
	}
	if hub.Get("live", "k") != second {
		t.Fatal("hub current stream mismatch")
	}
}

func TestRelayManagerSkipsEnabledTargetWithoutSecret(t *testing.T) {
	hub := NewHub()
	mgr := NewRelayManager(hub, RelayManagerOptions{AllowPrivateNetworks: true})
	const keyID int64 = 7
	stream, err := hub.Register(PublishInfo{
		StreamKeyID: keyID, UserID: 1, Username: "u", App: "live", StreamKey: "k", Title: "t",
	}, func() {})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	defer hub.Unregister(stream)

	mgr.StartStream(stream, func() []RelayTargetConfig {
		return []RelayTargetConfig{{
			ID: 1, StreamKeyID: keyID, Platform: "facebook", Name: "FB One-time",
			RTMPURL: "rtmps://live-api-s.facebook.com:443/rtmp/", StreamSecret: "", Enabled: true,
		}}
	})
	defer mgr.StopStream(stream)

	if rt := mgr.Snapshot(keyID); len(rt) != 0 {
		t.Fatalf("empty-secret target started a worker: %+v", rt)
	}
	if mgr.RestartWorker(keyID, 1) {
		t.Fatal("restart succeeded for an empty-secret target")
	}
	if n := mgr.ActiveSessionCount(); n != 1 {
		t.Fatalf("active sessions = %d, want 1", n)
	}
}

func TestRelayWorkerResetsHeadersAndQueueOnEpochChange(t *testing.T) {
	opts := RelayManagerOptions{QueueSize: 8}.withDefaults()
	w := newRelayWorker(&relaySession{}, RelayTargetConfig{ID: 1}, nil, opts)

	meta0, _ := EncodeAMF0("onMetaData", ECMAArray{"width": float64(640), "height": float64(360)})
	vseq0 := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}
	aseq0 := []byte{0xAF, 0x00, 0x12, 0x10}
	key0 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0xAA}
	// Epoch 0: metadata, sequence headers and a keyframe are cached and queued.
	w.enqueue(Packet{TypeID: msgDataAMF0, Payload: meta0})
	w.enqueue(Packet{TypeID: msgVideo, Payload: vseq0, IsSeqHeader: true})
	w.enqueue(Packet{TypeID: msgAudio, Payload: aseq0, IsSeqHeader: true})
	w.enqueue(Packet{TypeID: msgVideo, Payload: key0, IsKeyFrame: true})
	if got := w.status(); got.QueueLen != 4 || got.DroppedFrames != 0 {
		t.Fatalf("epoch 0 queue = %d dropped = %d, want 4/0", got.QueueLen, got.DroppedFrames)
	}

	// The publisher resumed during grace (epoch 1) with a different track
	// layout and no audio. Old cached headers and queued frames must be dropped.
	meta1, _ := EncodeAMF0("onMetaData", ECMAArray{"width": float64(1920), "height": float64(1080)})
	vseq1 := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x42, 0x00, 0x1e}
	key1 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0xBB}
	delta1 := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0xCC}
	w.enqueue(Packet{TypeID: msgDataAMF0, Epoch: 1, Payload: meta1})
	w.enqueue(Packet{TypeID: msgVideo, Epoch: 1, Payload: vseq1, IsSeqHeader: true})
	w.enqueue(Packet{TypeID: msgVideo, Epoch: 1, Payload: delta1}) // before keyframe: dropped
	w.enqueue(Packet{TypeID: msgVideo, Epoch: 1, Payload: key1, IsKeyFrame: true})

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.meta == nil || !bytes.Equal(w.meta.Payload, meta1) || w.meta.Epoch != 1 {
		t.Fatalf("cached metadata after epoch change = %+v, want epoch-1 metadata", w.meta)
	}
	if w.videoSeq == nil || !bytes.Equal(w.videoSeq.Payload, vseq1) || w.videoSeq.Epoch != 1 {
		t.Fatalf("cached video sequence header after epoch change = %+v, want epoch-1 header", w.videoSeq)
	}
	if w.audioSeq != nil {
		t.Fatal("epoch-0 audio sequence header survived the epoch change")
	}
	if len(w.queue) != 3 {
		t.Fatalf("queue after epoch change = %d packets, want 3 (metadata, video seq, keyframe)", len(w.queue))
	}
	for i, pkt := range w.queue {
		if pkt.Epoch != 1 {
			t.Fatalf("queue[%d] epoch = %d, want 1 (old-epoch packets must be discarded)", i, pkt.Epoch)
		}
	}
	// 4 discarded old-epoch packets (the pre-keyframe video delta is dropped
	// without being counted, like the initial awaitingKey drops).
	if got := w.dropped.Load(); got != 4 {
		t.Fatalf("dropped frames = %d, want 4", got)
	}
}
