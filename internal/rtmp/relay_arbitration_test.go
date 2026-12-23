package rtmp

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func newSharedTargetTestManager(t *testing.T) (*Hub, *RelayManager, *mockPlatform) {
	t.Helper()
	hub := NewHub()
	mgr := NewRelayManager(hub, RelayManagerOptions{
		BaseBackoff:          100 * time.Millisecond,
		MaxBackoff:           300 * time.Millisecond,
		DialTimeout:          2 * time.Second,
		QueueSize:            32,
		AllowPrivateNetworks: true,
	})
	plat := newMockPlatform(t)
	t.Cleanup(func() {
		mgr.StopAll()
		hub.KickAll()
	})
	return hub, mgr, plat
}

func sharedTargetCfg(id, keyID int64, plat *mockPlatform, candidateKeyID int64) RelayTargetConfig {
	return RelayTargetConfig{
		ID:                   id,
		StreamKeyID:          keyID,
		Platform:             "youtube",
		Name:                 "Shared",
		RTMPURL:              "rtmp://" + plat.addr + "/live",
		StreamSecret:         "shared-secret",
		Enabled:              true,
		CandidateStreamKeyID: candidateKeyID,
	}
}

func snapshotState(mgr *RelayManager, keyID, targetID int64) string {
	for _, rt := range mgr.Snapshot(keyID) {
		if rt.TargetID == targetID {
			return rt.State
		}
	}
	return ""
}

func expectNoPublish(t *testing.T, plat *mockPlatform, d time.Duration) {
	t.Helper()
	select {
	case s := <-plat.starts:
		t.Fatalf("unexpected platform publish from stream %d (key %d)", s.ID, s.Info().StreamKeyID)
	case <-time.After(d):
	}
}

func TestSharedTargetElectsOneOwnerAndFailsOver(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1, k2 int64 = 1, 11, 22

	s1, _ := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	s2, _ := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-two", Title: "Two"}, func() {})

	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, 0)} })
	waitFor(t, 3*time.Second, "first key connected", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	first := recvStream(t, plat.starts, 3*time.Second, "first platform publish")
	sub, err := plat.hub.Subscribe(first, "test", 256)
	if err != nil {
		t.Fatalf("subscribe platform stream: %v", err)
	}
	defer sub.Close()

	// The second live key bound to the same target must wait on standby and
	// must not open a second publish to the platform.
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, 0)} })
	waitFor(t, 2*time.Second, "second key on standby", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateStandby
	})
	if got := snapshotState(mgr, k1, targetID); got != RelayStateConnected {
		t.Fatalf("first key state while second is standby = %q, want connected", got)
	}
	if got := mgr.ActiveStreamKey(targetID); got != k1 {
		t.Fatalf("ActiveStreamKey = %d, want %d", got, k1)
	}
	expectNoPublish(t, plat, 300*time.Millisecond)

	// Stopping the standby key leaves the owner untouched.
	mgr.StopStream(s2)
	if got := snapshotState(mgr, k1, targetID); got != RelayStateConnected {
		t.Fatalf("owner state after standby stop = %q, want connected", got)
	}
	expectNoPublish(t, plat, 200*time.Millisecond)

	// Restart the standby session and stop the owner: the standby key is
	// promoted automatically and publishes to the platform.
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, 0)} })
	waitFor(t, 2*time.Second, "second key standby again", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateStandby
	})
	mgr.StopStream(s1)
	waitFor(t, 3*time.Second, "second key promoted and connected", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected
	})
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey after failover = %d, want %d", got, k2)
	}
	second := recvStream(t, plat.starts, 3*time.Second, "platform publish after failover")
	if second.ID == first.ID {
		t.Fatal("failover did not establish a new platform publish")
	}
	if snap := mgr.Snapshot(k1); len(snap) != 0 {
		t.Fatalf("stopped key snapshot = %+v, want empty", snap)
	}

	// Stopping the last live key clears ownership entirely.
	mgr.StopStream(s2)
	if got := mgr.ActiveStreamKey(targetID); got != 0 {
		t.Fatalf("ActiveStreamKey after last stop = %d, want 0", got)
	}
}

func TestSharedTargetCandidateWinsAndHotSwitches(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1, k2 int64 = 7, 31, 32

	s1, _ := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-a", Title: "A"}, func() {})
	s2, _ := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-b", Title: "B"}, func() {})

	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, 0)} })
	waitFor(t, 3*time.Second, "k1 connected", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "initial platform publish")
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, 0)} })
	waitFor(t, 2*time.Second, "k2 standby", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateStandby
	})

	// Candidate preference for k2: the live k2 takes over immediately (hot
	// switch) and k1 becomes standby, without restarting either session.
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {sharedTargetCfg(targetID, k1, plat, k2)},
		k2: {sharedTargetCfg(targetID, k2, plat, k2)},
	})
	waitFor(t, 3*time.Second, "k2 takes over as candidate", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected &&
			snapshotState(mgr, k1, targetID) == RelayStateStandby
	})
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey with k2 candidate = %d, want %d", got, k2)
	}
	recvStream(t, plat.starts, 3*time.Second, "platform publish from candidate k2")
	expectNoPublish(t, plat, 200*time.Millisecond)

	// RestartTarget only restarts the elected owner's worker; the standby key
	// stays on standby.
	if !mgr.RestartTarget(targetID) {
		t.Fatal("RestartTarget returned false with a live owner")
	}
	recvStream(t, plat.starts, 3*time.Second, "platform publish after owner restart")
	waitFor(t, 3*time.Second, "k2 reconnected after restart", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected &&
			snapshotState(mgr, k1, targetID) == RelayStateStandby
	})
	if mgr.RestartWorker(k1, targetID) {
		t.Fatal("RestartWorker on a standby key unexpectedly restarted a worker")
	}

	// Clearing the candidate keeps the current owner until it ends.
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {sharedTargetCfg(targetID, k1, plat, 0)},
		k2: {sharedTargetCfg(targetID, k2, plat, 0)},
	})
	time.Sleep(150 * time.Millisecond)
	if got := snapshotState(mgr, k2, targetID); got != RelayStateConnected {
		t.Fatalf("owner after clearing candidate = %q, want connected (sticky owner)", got)
	}
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey after clearing candidate = %d, want %d", got, k2)
	}

	// When the owner ends the other live key takes over.
	mgr.StopStream(s2)
	waitFor(t, 3*time.Second, "k1 promoted after k2 stops", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from promoted k1")

	// A live candidate preempts the current owner even when it starts later.
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, k2)} })
	mgr.SyncTargets(k1, []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, k2)})
	waitFor(t, 3*time.Second, "candidate k2 preempts k1", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected &&
			snapshotState(mgr, k1, targetID) == RelayStateStandby
	})
}

func TestSharedTargetReplacementKeepsOwnership(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1, k2 int64 = 3, 41, 42

	s1, _ := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	s2, _ := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-two", Title: "Two"}, func() {})
	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, 0)} })
	waitFor(t, 3*time.Second, "k1 connected", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, 0)} })
	waitFor(t, 2*time.Second, "k2 standby", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateStandby
	})

	// A replacement publisher on the owner's key installs a new stream object
	// (new id and start time). The owner key must keep the target: the standby
	// key started earlier but was not the owner.
	replacement, replaced := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	if replaced != s1 || replacement == s1 {
		t.Fatalf("Register replacement = (%p, %p), want a new stream replacing %p", replacement, replaced, s1)
	}
	mgr.StartStream(replacement, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, 0)} })
	waitFor(t, 3*time.Second, "replacement session connected for k1", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	time.Sleep(150 * time.Millisecond)
	if got := snapshotState(mgr, k2, targetID); got != RelayStateStandby {
		t.Fatalf("standby key state after replacement = %q, want standby", got)
	}
	if got := mgr.ActiveStreamKey(targetID); got != k1 {
		t.Fatalf("ActiveStreamKey after replacement = %d, want %d", got, k1)
	}

	// The replaced stream's cleanup arriving afterwards must not evict the
	// replacement session or hand the target to the standby key.
	mgr.StopStream(s1)
	time.Sleep(150 * time.Millisecond)
	if got := snapshotState(mgr, k1, targetID); got != RelayStateConnected {
		t.Fatalf("replacement state after old stream cleanup = %q, want connected", got)
	}
	if got := snapshotState(mgr, k2, targetID); got != RelayStateStandby {
		t.Fatalf("standby state after old stream cleanup = %q, want standby", got)
	}

	// Ending the replacement promotes the standby key.
	mgr.StopStream(replacement)
	waitFor(t, 3*time.Second, "k2 promoted after replacement ends", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected
	})
}

func TestSharedTargetDisabledAndMissingSecretHaveNoOwner(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1, k2 int64 = 5, 51, 52

	s1, _ := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	s2, _ := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-two", Title: "Two"}, func() {})

	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, 0)} })
	waitFor(t, 3*time.Second, "k1 connected", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "initial platform publish")
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, 0)} })
	waitFor(t, 2*time.Second, "k2 standby", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateStandby
	})

	// Disabling the shared target for every bound key in one pass stops the
	// owner worker and clears the standby marker, without transiently promoting
	// the standby key against another session's stale enabled config.
	disabled := sharedTargetCfg(targetID, k1, plat, 0)
	disabled.Enabled = false
	disabled2 := sharedTargetCfg(targetID, k2, plat, 0)
	disabled2.Enabled = false
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {disabled},
		k2: {disabled2},
	})
	waitFor(t, 2*time.Second, "no workers or standby while disabled", func() bool {
		return len(mgr.Snapshot(k1)) == 0 && len(mgr.Snapshot(k2)) == 0 && mgr.ActiveStreamKey(targetID) == 0
	})
	expectNoPublish(t, plat, 300*time.Millisecond)

	// Re-enabling elects the earlier-started key again and puts the other on
	// standby.
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {sharedTargetCfg(targetID, k1, plat, 0)},
		k2: {sharedTargetCfg(targetID, k2, plat, 0)},
	})
	waitFor(t, 3*time.Second, "re-elected owner k1 and standby k2", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected &&
			snapshotState(mgr, k2, targetID) == RelayStateStandby
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish after re-enable")

	// A one-time target whose secret was cleared (awaiting_secret) is not
	// eligible: no worker and no standby entry for any bound key.
	noSecret := sharedTargetCfg(targetID, k1, plat, 0)
	noSecret.StreamSecret = ""
	noSecret2 := sharedTargetCfg(targetID, k2, plat, 0)
	noSecret2.StreamSecret = ""
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {noSecret},
		k2: {noSecret2},
	})
	waitFor(t, 2*time.Second, "awaiting secret clears workers and standby", func() bool {
		return len(mgr.Snapshot(k1)) == 0 && len(mgr.Snapshot(k2)) == 0 && mgr.ActiveStreamKey(targetID) == 0
	})
	expectNoPublish(t, plat, 300*time.Millisecond)
}

// workerFor returns the relay worker a live key currently runs for targetID.
func workerFor(mgr *RelayManager, keyID, targetID int64) *relayWorker {
	mgr.mu.Lock()
	sess := mgr.sessions[keyID]
	mgr.mu.Unlock()
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.workers[targetID]
}

func TestSharedTargetSubscriberClosePromotesStandby(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1, k2 int64 = 21, 71, 72

	s1, _ := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	s2, _ := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-two", Title: "Two"}, func() {})
	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, 0)} })
	waitFor(t, 3*time.Second, "k1 connected", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "initial platform publish")
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, 0)} })
	waitFor(t, 2*time.Second, "k2 standby", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateStandby
	})

	// Production always closes the hub's subscriber channels before onPublishEnd
	// runs; the relay session must still tear down, re-elect and promote the
	// standby key even when StopStream never gets to act on the old session.
	hub.Unregister(s1)
	waitFor(t, 3*time.Second, "standby promoted after subscriber close", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected
	})
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey after subscriber close = %d, want %d", got, k2)
	}
	recvStream(t, plat.starts, 3*time.Second, "platform publish from promoted standby")

	// A late StopStream for the already torn-down session is a harmless no-op.
	mgr.StopStream(s1)
	time.Sleep(100 * time.Millisecond)
	if got := snapshotState(mgr, k2, targetID); got != RelayStateConnected {
		t.Fatalf("promoted key state after late StopStream = %q, want connected", got)
	}
}

func TestSharedTargetReplacementAfterTeardownReclaims(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1, k2 int64 = 23, 81, 82

	s1, _ := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	s2, _ := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-two", Title: "Two"}, func() {})
	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, 0)} })
	waitFor(t, 3*time.Second, "k1 connected", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "initial platform publish")
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, 0)} })
	waitFor(t, 2*time.Second, "k2 standby", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateStandby
	})

	// Replacement publish with the old stream's teardown running first: the hub
	// already holds the replacement stream, the old session is stopped (the
	// standby key is promoted in the gap) and only then does the replacement's
	// StartStream run. The replacing key must reclaim ownership.
	replacement, replaced := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	if replaced != s1 || replacement == s1 {
		t.Fatalf("Register replacement = (%p, %p), want a new stream replacing %p", replacement, replaced, s1)
	}
	mgr.StopStream(s1)
	waitFor(t, 3*time.Second, "standby k2 promoted in the gap", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from gap promotion")
	mgr.StartStream(replacement, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, 0)} })
	waitFor(t, 3*time.Second, "replacement key reclaims ownership", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected &&
			snapshotState(mgr, k2, targetID) == RelayStateStandby
	})
	if got := mgr.ActiveStreamKey(targetID); got != k1 {
		t.Fatalf("ActiveStreamKey after replacement reclaim = %d, want %d", got, k1)
	}
	recvStream(t, plat.starts, 3*time.Second, "platform publish from reclaimed owner")
	expectNoPublish(t, plat, 200*time.Millisecond)

	// A replacement that arrives after the reclaim window no longer preempts the
	// current owner: the standby key stays in charge.
	mgr.StopStream(replacement)
	waitFor(t, 3*time.Second, "k2 promoted after replacement ends", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish after replacement ends")
	late, replaced2 := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	if replaced2 != replacement {
		t.Fatalf("late Register replaced = %p, want %p", replaced2, replacement)
	}
	mgr.mu.Lock()
	if rec, ok := mgr.recent[targetID]; ok {
		rec.at = time.Now().Add(-2 * relayOwnerReclaimWindow)
		mgr.recent[targetID] = rec
	}
	mgr.mu.Unlock()
	mgr.StartStream(late, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k1, plat, 0)} })
	waitFor(t, 2*time.Second, "late k1 on standby", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateStandby
	})
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey after expired reclaim window = %d, want %d", got, k2)
	}
	expectNoPublish(t, plat, 200*time.Millisecond)
}

func TestSharedTargetHotSwitchClosesOldConnectionFirst(t *testing.T) {
	hub := NewHub()
	mgr := NewRelayManager(hub, RelayManagerOptions{
		BaseBackoff:          100 * time.Millisecond,
		MaxBackoff:           300 * time.Millisecond,
		DialTimeout:          2 * time.Second,
		QueueSize:            32,
		AllowPrivateNetworks: true,
	})
	platHub := NewHub()
	srv := NewServer(platHub)
	srv.Authorize = func(ctx context.Context, app, key string) (*PublishCredentials, error) {
		return &PublishCredentials{StreamKeyID: 1, UserID: 1, Username: "mock-platform", Allowed: true}, nil
	}
	starts := make(chan *Stream, 16)
	var watched atomic.Pointer[relayWorker]
	var overlap atomic.Bool
	srv.OnPublishStart = func(s *Stream) {
		if w := watched.Load(); w != nil {
			select {
			case <-w.done:
			default:
				overlap.Store(true)
			}
		}
		starts <- s
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen hooked platform: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		mgr.StopAll()
		hub.KickAll()
		srv.Close()
		platHub.KickAll()
	})
	addr := ln.Addr().String()
	cfg := func(keyID, candidate int64) RelayTargetConfig {
		return RelayTargetConfig{
			ID: 31, StreamKeyID: keyID, Platform: "youtube", Name: "Shared",
			RTMPURL: "rtmp://" + addr + "/live", StreamSecret: "shared-secret",
			Enabled: true, CandidateStreamKeyID: candidate,
		}
	}
	const targetID, k1, k2 int64 = 31, 91, 92
	s1, _ := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	s2, _ := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-two", Title: "Two"}, func() {})
	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{cfg(k1, 0)} })
	waitFor(t, 3*time.Second, "k1 connected", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	recvStream(t, starts, 3*time.Second, "initial platform publish")
	old := workerFor(mgr, k1, targetID)
	if old == nil {
		t.Fatal("no worker for k1 after connecting")
	}
	watched.Store(old)
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{cfg(k2, 0)} })
	waitFor(t, 2*time.Second, "k2 standby", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateStandby
	})

	// Hot switch to k2: the new worker must not dial the platform until k1's
	// worker has closed its outbound publish connection.
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {cfg(k1, k2)},
		k2: {cfg(k2, k2)},
	})
	waitFor(t, 3*time.Second, "k2 connected after hot switch", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected &&
			snapshotState(mgr, k1, targetID) == RelayStateStandby
	})
	recvStream(t, starts, 3*time.Second, "platform publish from k2 after hot switch")
	if overlap.Load() {
		t.Fatal("new owner connected before the previous worker closed its publish connection")
	}
	select {
	case <-old.done:
	default:
		t.Fatal("previous worker still running after the hot switch completed")
	}
	watched.Store(nil)
	select {
	case s := <-starts:
		t.Fatalf("unexpected extra platform publish from stream %d", s.ID)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestSharedTargetBatchSyncElectsEarliestStarted(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1, k2 int64 = 41, 101, 102

	// k2 registers first, so it is the earliest-started live stream (and has the
	// lower stream id) even though its key id is higher than k1's.
	s2, _ := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-two", Title: "Two"}, func() {})
	s1, _ := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	disabled1 := sharedTargetCfg(targetID, k1, plat, 0)
	disabled1.Enabled = false
	disabled2 := sharedTargetCfg(targetID, k2, plat, 0)
	disabled2.Enabled = false
	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{disabled1} })
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{disabled2} })
	waitFor(t, 2*time.Second, "both keys live with target disabled", func() bool {
		return len(mgr.Snapshot(k1)) == 0 && len(mgr.Snapshot(k2)) == 0 && mgr.ActiveStreamKey(targetID) == 0
	})

	// Enabling the target for both keys in one election pass elects the
	// earliest-started key (k2), not the lowest key id (k1).
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {sharedTargetCfg(targetID, k1, plat, 0)},
		k2: {sharedTargetCfg(targetID, k2, plat, 0)},
	})
	waitFor(t, 3*time.Second, "earliest-started k2 elected", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected &&
			snapshotState(mgr, k1, targetID) == RelayStateStandby
	})
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey = %d, want earliest-started %d", got, k2)
	}
	recvStream(t, plat.starts, 3*time.Second, "platform publish from earliest-started k2")
	expectNoPublish(t, plat, 200*time.Millisecond)
}
