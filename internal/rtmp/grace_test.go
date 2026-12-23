package rtmp

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// recvPayload reads platform packets until one with the wanted payload arrives
// and returns its timestamp.
func recvPayload(t *testing.T, sub *Subscriber, want []byte, desc string) uint32 {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case pkt, ok := <-sub.C:
			if !ok {
				t.Fatalf("platform subscriber closed while waiting for %s", desc)
			}
			if bytes.Equal(pkt.Payload, want) {
				return pkt.Timestamp
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s on the platform", desc)
		}
	}
}

func TestIngestGracePeriodResumesRelayWithoutRebuild(t *testing.T) {
	hub := NewHub()
	const grace = 1200 * time.Millisecond
	hub.SetGracePeriod(grace)

	plat := newMockPlatform(t)
	mgr := NewRelayManager(hub, RelayManagerOptions{
		AllowPrivateNetworks: true,
		BaseBackoff:          10 * time.Millisecond,
		MaxBackoff:           20 * time.Millisecond,
		DialTimeout:          time.Second,
		QueueSize:            64,
	})
	t.Cleanup(func() { mgr.StopAll() })

	srv := NewServer(hub)
	srv.Authorize = func(ctx context.Context, app, key string) (*PublishCredentials, error) {
		return &PublishCredentials{StreamKeyID: 1, UserID: 1, Username: "u", Title: "Grace", Allowed: true}, nil
	}
	var mu sync.Mutex
	var started []*Stream
	ended := make(chan *Stream, 4)
	srv.OnPublishStart = func(s *Stream) {
		mu.Lock()
		started = append(started, s)
		mu.Unlock()
		mgr.StartStream(s, func() []RelayTargetConfig {
			return []RelayTargetConfig{{
				ID: 2, StreamKeyID: 1, Platform: "custom", Name: "Mock",
				RTMPURL: "rtmp://" + plat.addr + "/live", StreamSecret: "relay-secret-xyz", Enabled: true,
			}}
		})
	}
	srv.OnPublishEnd = func(s *Stream) {
		mgr.StopStream(s)
		ended <- s
	}
	hub.SetOnGraceExpired(srv.OnPublishEnd)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		hub.KickAll()
		srv.Close()
	})
	url := "rtmp://" + ln.Addr().String() + "/live/ingest-key"
	publish := func() *Client {
		t.Helper()
		c, err := PublishWithOptions(context.Background(), url, 3*time.Second, PublishOptions{AllowPrivateNetworks: true})
		if err != nil {
			t.Fatalf("PublishWithOptions: %v", err)
		}
		return c
	}

	meta, _ := EncodeAMF0("onMetaData", ECMAArray{"width": float64(1280), "height": float64(720)})
	vseq := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}
	aseq := []byte{0xAF, 0x00, 0x12, 0x10}
	key1 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11, 0x22}
	delta1 := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x33, 0x44}
	key2 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x77, 0x88}
	delta2 := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x99, 0xAA}

	pub1 := publish()
	if err := pub1.WriteData(0, meta); err != nil {
		t.Fatalf("WriteData: %v", err)
	}
	_ = pub1.WriteVideo(0, vseq)
	_ = pub1.WriteAudio(0, aseq)
	_ = pub1.WriteVideo(1000, key1)
	_ = pub1.WriteVideo(2000, delta1)

	platStream := recvStream(t, plat.starts, 3*time.Second, "initial platform publish")
	platSub, err := plat.hub.Subscribe(platStream, "test", 256)
	if err != nil {
		t.Fatalf("subscribe platform stream: %v", err)
	}
	defer platSub.Close()
	if ts := recvPayload(t, platSub, key1, "first keyframe"); ts != 0 {
		t.Fatalf("first relayed keyframe timestamp = %d, want 0", ts)
	}
	if ts := recvPayload(t, platSub, delta1, "first delta frame"); ts != 1000 {
		t.Fatalf("first relayed delta timestamp = %d, want 1000", ts)
	}
	waitFor(t, 3*time.Second, "relay worker connected", func() bool {
		snaps := mgr.Snapshot(1)
		return len(snaps) == 1 && snaps[0].State == RelayStateConnected
	})

	mu.Lock()
	stream0 := started[0]
	startCount := len(started)
	mu.Unlock()

	// Drop the publisher's TCP connection without FCUnpublish.
	_ = pub1.conn.Close()
	waitFor(t, 2*time.Second, "stream to enter grace", func() bool {
		s := hub.Get("live", "ingest-key")
		return s == stream0 && s.State() == StreamStateReconnecting
	})
	snap := stream0.Snapshot()
	if snap.State != StreamStateReconnecting || snap.GraceUntil.IsZero() || snap.GraceUntil.Before(snap.StartedAt) {
		t.Fatalf("grace snapshot = %+v", snap)
	}
	if stream0.DisconnectedAt().IsZero() {
		t.Fatal("DisconnectedAt is zero during grace")
	}
	select {
	case s := <-ended:
		t.Fatalf("OnPublishEnd ran before the grace period elapsed (stream %d)", s.ID)
	default:
	}
	// Relay session and platform connection must survive the grace period.
	if got := plat.hub.Get("live", "relay-secret-xyz"); got != platStream {
		t.Fatalf("platform relay connection was rebuilt or closed during grace: %v", got)
	}
	if snaps := mgr.Snapshot(1); len(snaps) != 1 || snaps[0].ReconnectCount != 0 || snaps[0].State != RelayStateConnected {
		t.Fatalf("relay workers during grace = %+v, want untouched connected worker", snaps)
	}
	select {
	case s := <-plat.starts:
		t.Fatalf("relay worker re-published to the platform during grace (stream %d)", s.ID)
	default:
	}

	// Reconnect within the grace period: the same Hub stream resumes.
	pub2 := publish()
	waitFor(t, 2*time.Second, "stream to resume live", func() bool {
		s := hub.Get("live", "ingest-key")
		return s == stream0 && s.State() == StreamStateLive
	})
	if !stream0.DisconnectedAt().IsZero() {
		t.Fatal("DisconnectedAt not cleared on resume")
	}
	if snap := stream0.Snapshot(); !snap.GraceUntil.IsZero() {
		t.Fatalf("GraceUntil not cleared on resume: %v", snap.GraceUntil)
	}
	mu.Lock()
	startCount = len(started)
	lastStarted := started[len(started)-1]
	mu.Unlock()
	if startCount != 2 || lastStarted != stream0 {
		t.Fatalf("OnPublishStart calls for the stream = %d (last same=%v), want 2 and the same stream", startCount, lastStarted == stream0)
	}
	if got := plat.hub.Get("live", "relay-secret-xyz"); got != platStream {
		t.Fatalf("platform relay connection changed on resume: %v", got)
	}
	if snaps := mgr.Snapshot(1); len(snaps) != 1 || snaps[0].ReconnectCount != 0 {
		t.Fatalf("relay workers after resume = %+v, want the original worker", snaps)
	}

	// The resumed publisher restarts its clock at 0. Its metadata and sequence
	// headers are forwarded and downstream timestamps continue monotonically.
	if err := pub2.WriteData(0, meta); err != nil {
		t.Fatalf("WriteData 2: %v", err)
	}
	_ = pub2.WriteVideo(0, vseq)
	_ = pub2.WriteAudio(0, aseq)
	_ = pub2.WriteVideo(0, key2)
	_ = pub2.WriteVideo(40, delta2)
	tsKey2 := recvPayload(t, platSub, key2, "second keyframe")
	tsDelta2 := recvPayload(t, platSub, delta2, "second delta frame")
	if tsKey2 < 1000 {
		t.Fatalf("timestamp after resume jumped backwards: keyframe %d, want >= 1000", tsKey2)
	}
	if tsDelta2 != tsKey2+40 {
		t.Fatalf("second delta timestamp = %d, want keyframe+40 = %d", tsDelta2, tsKey2+40)
	}

	// The cancelled grace timer from the first disconnect must not finalize the
	// resumed stream.
	time.Sleep(grace + 200*time.Millisecond)
	select {
	case s := <-ended:
		t.Fatalf("stale grace timer finalized the resumed stream %d", s.ID)
	default:
	}
	if hub.Get("live", "ingest-key") != stream0 {
		t.Fatal("resumed stream disappeared from the hub")
	}

	// A second disconnect without a reconnect expires after the grace period
	// and finalizes the stream, closing subscribers and the relay session.
	viewerSub, err := hub.Subscribe(stream0, "test", 16)
	if err != nil {
		t.Fatalf("subscribe during second life: %v", err)
	}
	defer viewerSub.Close()
	_ = pub2.conn.Close()
	waitFor(t, 2*time.Second, "stream to enter second grace", func() bool {
		return stream0.State() == StreamStateReconnecting
	})
	select {
	case s := <-ended:
		if s != stream0 {
			t.Fatalf("finalized stream = %d, want %d", s.ID, stream0.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("grace expiry did not finalize the stream")
	}
	if hub.Get("live", "ingest-key") != nil {
		t.Fatal("expired grace stream still registered in the hub")
	}
	select {
	case _, ok := <-viewerSub.C:
		if ok {
			// A packet may have been queued before expiry; drain until closed.
			deadline := time.After(time.Second)
			for {
				select {
				case _, ok := <-viewerSub.C:
					if !ok {
						goto closed
					}
				case <-deadline:
					t.Fatal("viewer subscriber was not closed on grace expiry")
				}
			}
		}
	case <-time.After(time.Second):
		t.Fatal("viewer subscriber was not closed on grace expiry")
	}
closed:
	waitFor(t, 3*time.Second, "platform relay connection to close after expiry", func() bool {
		return plat.hub.Get("live", "relay-secret-xyz") == nil
	})
}

func TestHubGraceResumeKickAndExpiry(t *testing.T) {
	// Grace is disabled by default.
	plain := NewHub()
	s0, _ := plain.Register(PublishInfo{App: "live", StreamKey: "k0", StreamKeyID: 10}, func() {})
	if plain.BeginGrace(s0) {
		t.Fatal("BeginGrace succeeded with the default (disabled) grace period")
	}

	hub := NewHub()
	hub.SetGracePeriod(80 * time.Millisecond)
	expired := make(chan *Stream, 4)
	hub.SetOnGraceExpired(func(s *Stream) { expired <- s })

	s, _ := hub.Register(PublishInfo{App: "live", StreamKey: "k", StreamKeyID: 1}, func() {})
	sub, err := hub.Subscribe(s, "flv", 8)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if !hub.BeginGrace(s) {
		t.Fatal("BeginGrace returned false")
	}
	if hub.BeginGrace(s) {
		t.Fatal("second BeginGrace succeeded while already in grace")
	}
	if s.State() != StreamStateReconnecting {
		t.Fatalf("state = %q, want reconnecting", s.State())
	}
	if snap := s.Snapshot(); snap.State != StreamStateReconnecting || snap.GraceUntil.IsZero() {
		t.Fatalf("snapshot = %+v, want reconnecting with grace deadline", snap)
	}
	if hub.Get("live", "k") != s {
		t.Fatal("grace stream removed from the hub before expiry")
	}
	select {
	case _, ok := <-sub.C:
		if !ok {
			t.Fatal("subscriber closed before grace expiry")
		}
	default:
	}
	select {
	case got := <-expired:
		if got != s {
			t.Fatalf("expired stream = %d, want %d", got.ID, s.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("grace timer did not fire")
	}
	if hub.Get("live", "k") != nil {
		t.Fatal("expired stream still registered")
	}
	select {
	case _, ok := <-sub.C:
		if ok {
			t.Fatal("subscriber channel not closed on expiry")
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber channel not closed on expiry")
	}
	if s.State() != StreamStateEnded {
		t.Fatalf("expired stream state = %q, want ended", s.State())
	}

	// A kick during a long grace period finalizes the stream promptly.
	long := NewHub()
	long.SetGracePeriod(5 * time.Second)
	kicked := make(chan *Stream, 1)
	long.SetOnGraceExpired(func(s *Stream) { kicked <- s })
	s2, _ := long.Register(PublishInfo{App: "live", StreamKey: "k2", StreamKeyID: 2}, func() {})
	if !long.BeginGrace(s2) {
		t.Fatal("BeginGrace (kick test) returned false")
	}
	if n := long.KickStreamKey(2); n != 1 {
		t.Fatalf("KickStreamKey during grace = %d, want 1", n)
	}
	select {
	case got := <-kicked:
		if got != s2 {
			t.Fatalf("kicked grace stream = %d, want %d", got.ID, s2.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("kick during grace did not finalize the stream promptly")
	}
	if !s2.IntentionalStop() {
		t.Fatal("kick during grace did not mark the stream intentional")
	}
	if long.Get("live", "k2") != nil {
		t.Fatal("kicked grace stream still registered")
	}
	select {
	case got := <-kicked:
		t.Fatalf("finalized twice: stream %d", got.ID)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestHubGraceResumeReplacesCloseFnAndKeepsSubscribers(t *testing.T) {
	hub := NewHub()
	hub.SetGracePeriod(120 * time.Millisecond)
	expired := make(chan *Stream, 1)
	hub.SetOnGraceExpired(func(s *Stream) { expired <- s })

	var oldClosed, newClosed atomic.Bool
	info := PublishInfo{App: "live", StreamKey: "k", StreamKeyID: 1}
	s, _ := hub.Register(info, func() { oldClosed.Store(true) })
	if !hub.BeginGrace(s) {
		t.Fatal("BeginGrace returned false")
	}
	time.Sleep(15 * time.Millisecond)

	s2, replaced := hub.Register(info, func() { newClosed.Store(true) })
	if s2 != s || replaced != nil {
		t.Fatalf("Register during grace = (%p, %p), want (resumed %p, nil)", s2, replaced, s)
	}
	if s.State() != StreamStateLive {
		t.Fatalf("state after resume = %q, want live", s.State())
	}
	sub, err := hub.Subscribe(s, "relay", 8)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()
	hub.Publish(s, Packet{TypeID: msgVideo, Timestamp: 40, Payload: []byte{0x17, 0x01, 0, 0, 0, 1}})
	pkt := <-sub.C
	if pkt.Epoch != 1 {
		t.Fatalf("packet epoch after resume = %d, want 1", pkt.Epoch)
	}
	// Kick now closes the resumed connection, not the old one.
	s.Kick()
	if !newClosed.Load() || oldClosed.Load() {
		t.Fatalf("Kick after resume closed new=%v old=%v, want new only", newClosed.Load(), oldClosed.Load())
	}
	time.Sleep(200 * time.Millisecond)
	select {
	case got := <-expired:
		t.Fatalf("stale grace timer fired for resumed stream %d", got.ID)
	default:
	}
	if hub.Get("live", "k") != s || s.State() != StreamStateLive {
		t.Fatal("resumed stream was not kept alive past the old grace deadline")
	}
}

func TestHubKickStreamAtomicWithResume(t *testing.T) {
	hub := NewHub()
	hub.SetGracePeriod(time.Minute)
	hub.SetOnGraceExpired(func(*Stream) {})
	info := PublishInfo{App: "live", StreamKey: "race", StreamKeyID: 5, UserID: 1, Username: "u"}

	// Kicking a grace stream removes it and hands back the grace finalizer; a
	// reconnect right after starts a fresh stream instead of resuming the
	// kicked one.
	var oldClosed, resumedClosed, freshClosed atomic.Bool
	s1, _ := hub.Register(info, func() { oldClosed.Store(true) })
	if !hub.BeginGrace(s1) {
		t.Fatal("BeginGrace returned false")
	}
	wasGrace, fin := hub.KickStream(s1)
	if !wasGrace || fin == nil {
		t.Fatalf("KickStream on a grace stream = (wasGrace=%v, finalizer nil=%v), want true and a finalizer", wasGrace, fin == nil)
	}
	if !oldClosed.Load() {
		t.Fatal("KickStream did not close the stored publisher connection")
	}
	if hub.Get("live", "race") != nil || s1.State() != StreamStateEnded || !s1.IntentionalStop() {
		t.Fatalf("kicked grace stream: inHub=%v state=%s intentional=%v", hub.Get("live", "race") != nil, s1.State(), s1.IntentionalStop())
	}
	fresh, replaced := hub.Register(info, func() { resumedClosed.Store(true) })
	if fresh == s1 || replaced != nil || hub.Get("live", "race") != fresh {
		t.Fatalf("Register after kick resumed the removed stream (fresh==old=%v replaced=%v)", fresh == s1, replaced)
	}

	// Kicking a live stream closes the current connection and returns no grace
	// finalizer: its handler reports the end through OnPublishEnd.
	s2, _ := hub.Register(info, func() { freshClosed.Store(true) })
	if replaced := hub.Get("live", "race"); replaced != s2 {
		t.Fatalf("unexpected stream registered: %p want %p", replaced, s2)
	}
	if wasGrace, fin := hub.KickStream(s2); wasGrace || fin != nil {
		t.Fatal("KickStream on a live stream reported a grace stream")
	}
	if !freshClosed.Load() || hub.Get("live", "race") != nil || s2.State() != StreamStateEnded {
		t.Fatalf("live kick: closed=%v inHub=%v state=%s", freshClosed.Load(), hub.Get("live", "race") != nil, s2.State())
	}
	// The freshly registered stream never got kicked; clean it up.
	hub.Unregister(fresh)
}

func TestHubKickAndReconnectRaceNeverLeavesZombie(t *testing.T) {
	hub := NewHub()
	hub.SetGracePeriod(time.Minute)
	info := PublishInfo{App: "live", StreamKey: "fish", StreamKeyID: 9, UserID: 1}
	for i := 0; i < 100; i++ {
		var closedOld, closedNew atomic.Bool
		s, _ := hub.Register(info, func() { closedOld.Store(true) })
		if !hub.BeginGrace(s) {
			t.Fatalf("iteration %d: BeginGrace returned false", i)
		}
		var got, replaced *Stream
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			// A grace finalizer is never needed here: whichever path wins is
			// checked below.
			hub.KickStream(s)
		}()
		go func() {
			defer wg.Done()
			<-start
			got, replaced = hub.Register(info, func() { closedNew.Store(true) })
		}()
		close(start)
		wg.Wait()
		if got == s {
			// The reconnect resumed the stream and the kick then closed the new
			// connection: nothing may remain registered and the stream is ended.
			if replaced != nil || !closedNew.Load() || hub.Get("live", "fish") != nil || s.State() != StreamStateEnded {
				t.Fatalf("iteration %d: resumed-then-kicked left stream behind: closedNew=%v replaced=%v state=%s inHub=%v",
					i, closedNew.Load(), replaced, s.State(), hub.Get("live", "fish") != nil)
			}
			continue
		}
		// The kick won: the old connection was closed and the new stream is
		// registered and live (its handler is the only one that can end it).
		if !closedOld.Load() || hub.Get("live", "fish") != got || got.State() != StreamStateLive {
			t.Fatalf("iteration %d: kick-then-fresh wrong state: closedOld=%v inHub=%v state=%s",
				i, closedOld.Load(), hub.Get("live", "fish") == got, got.State())
		}
		hub.Unregister(got)
	}
}

func TestHubIntentionalGraceStreamIsNotResumed(t *testing.T) {
	hub := NewHub()
	hub.SetGracePeriod(time.Minute)
	expired := make(chan *Stream, 1)
	hub.SetOnGraceExpired(func(s *Stream) { expired <- s })
	var oldClosed atomic.Bool
	info := PublishInfo{App: "live", StreamKey: "ik", StreamKeyID: 3}
	s, _ := hub.Register(info, func() { oldClosed.Store(true) })
	if !hub.BeginGrace(s) {
		t.Fatal("BeginGrace returned false")
	}
	// Simulate a stop marked just before the hub removes the stream.
	s.MarkIntentionalStop()
	fresh, replaced := hub.Register(info, func() {})
	if fresh == s || replaced != nil {
		t.Fatalf("intentional grace stream was resumed: fresh==old=%v replaced=%v", fresh == s, replaced)
	}
	if !oldClosed.Load() {
		t.Fatal("the stale stream's connection was not closed")
	}
	if s.State() != StreamStateEnded || hub.Get("live", "ik") != fresh {
		t.Fatalf("stale stream state=%s freshInHub=%v", s.State(), hub.Get("live", "ik") == fresh)
	}
	select {
	case got := <-expired:
		if got != s {
			t.Fatalf("finalized stream = %d, want %d", got.ID, s.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stale grace stream was not finalized")
	}
	hub.Unregister(fresh)
}

func TestHubResumeRefreshesPublisherInfo(t *testing.T) {
	hub := NewHub()
	hub.SetGracePeriod(time.Minute)
	first := PublishInfo{App: "live", StreamKey: "ik", StreamKeyID: 3, UserID: 1, Username: "u", Title: "Old", RemoteAddr: "10.0.0.1:1111"}
	s, _ := hub.Register(first, func() {})
	if !hub.BeginGrace(s) {
		t.Fatal("BeginGrace returned false")
	}
	second := first
	second.Title = "New"
	second.RemoteAddr = "10.0.0.2:2222"
	resumed, replaced := hub.Register(second, func() {})
	if resumed != s || replaced != nil {
		t.Fatalf("Register during grace = (%p, %p), want the same stream resumed", resumed, replaced)
	}
	snap := s.Snapshot()
	if snap.Title != "New" || snap.RemoteAddr != "10.0.0.2:2222" {
		t.Fatalf("snapshot after resume = %+v, want refreshed title/remote_addr", snap)
	}
	if got := s.Info(); got.Title != "New" || got.RemoteAddr != "10.0.0.2:2222" {
		t.Fatalf("Info after resume = %+v, want refreshed title/remote_addr", got)
	}
	hub.Unregister(s)
}

func TestHubUnregisterMarksStreamEnded(t *testing.T) {
	hub := NewHub()
	s, _ := hub.Register(PublishInfo{App: "live", StreamKey: "uk", StreamKeyID: 4}, func() {})
	hub.Unregister(s)
	if s.State() != StreamStateEnded {
		t.Fatalf("state after Unregister = %q, want ended", s.State())
	}
	if snap := s.Snapshot(); snap.State != StreamStateEnded {
		t.Fatalf("snapshot state after Unregister = %q, want ended", snap.State)
	}
}

func TestHubSnapshotsNeverReportEndedState(t *testing.T) {
	hub := NewHub()
	hub.SetGracePeriod(time.Millisecond)
	for round := 0; round < 20; round++ {
		info := PublishInfo{App: "live", StreamKey: fmt.Sprintf("snap-%d", round), StreamKeyID: int64(round + 1)}
		s, _ := hub.Register(info, func() {})
		if !hub.BeginGrace(s) {
			t.Fatalf("round %d: BeginGrace returned false", round)
		}
		deadline := time.Now().Add(2 * time.Second)
		done := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				for _, snap := range hub.Snapshots() {
					if snap.State == StreamStateEnded {
						t.Errorf("round %d: Snapshots returned an ended stream %+v", round, snap)
						return
					}
					if snap.ID == s.ID && snap.State != StreamStateReconnecting && snap.State != StreamStateLive {
						t.Errorf("round %d: unexpected state %q for live stream", round, snap.State)
						return
					}
				}
				runtime.Gosched()
			}
		}()
		for hub.Get("live", info.StreamKey) != nil {
			if time.Now().After(deadline) {
				close(done)
				wg.Wait()
				t.Fatalf("round %d: grace timer did not fire", round)
			}
			runtime.Gosched()
		}
		close(done)
		wg.Wait()
	}
}

func TestServerShutdownRejectsLatePublisherWithoutGrace(t *testing.T) {
	hub := NewHub()
	hub.SetGracePeriod(time.Minute)
	var graceExpired atomic.Int32
	hub.SetOnGraceExpired(func(*Stream) { graceExpired.Add(1) })
	srv := NewServer(hub)
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	srv.Authorize = func(ctx context.Context, app, key string) (*PublishCredentials, error) {
		enterOnce.Do(func() { close(entered) })
		<-release
		return &PublishCredentials{StreamKeyID: 1, UserID: 1, Username: "u", Title: "Late", Allowed: true}, nil
	}
	var started atomic.Int32
	srv.OnPublishStart = func(*Stream) { started.Add(1) }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	url := "rtmp://" + ln.Addr().String() + "/live/late-key"
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		c, err := PublishWithOptions(context.Background(), url, 3*time.Second, PublishOptions{AllowPrivateNetworks: true})
		if err == nil {
			c.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("publisher never reached Authorize")
	}
	srv.Close()
	close(release)
	select {
	case <-clientDone:
	case <-time.After(4 * time.Second):
		t.Fatal("publisher client did not finish after server close")
	}
	// Give the handler goroutine time to run its post-authorize checks.
	time.Sleep(150 * time.Millisecond)
	if n := len(hub.ActiveStreams()); n != 0 {
		t.Fatalf("active streams after shutdown-racing publish = %d, want 0", n)
	}
	if started.Load() != 0 {
		t.Fatalf("OnPublishStart called %d time(s) during shutdown", started.Load())
	}
	if graceExpired.Load() != 0 {
		t.Fatalf("grace finalized %d stream(s) after shutdown", graceExpired.Load())
	}
}
