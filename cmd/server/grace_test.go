package main

import (
	"context"
	"testing"
	"time"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/rtmp"
)

func waitForCond(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestLifecycleGraceExpiryFinalizesStream(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)
	hub.SetGracePeriod(80 * time.Millisecond)
	hub.SetOnGraceExpired(lc.onPublishEnd)
	collector := &alertCollector{}
	lc.alertNotify = collector.notify

	s := registerTestStream(hub, keyID)
	lc.onPublishStart(s)
	if len(lc.relays.Snapshot(keyID)) == 0 {
		t.Fatal("relay session not started")
	}
	if _, ok := lc.startSecrets.Load(s); !ok {
		t.Fatal("one-time start secrets not recorded")
	}

	if !hub.BeginGrace(s) {
		t.Fatal("BeginGrace returned false")
	}
	// During the grace window the session, relay workers and secrets stay.
	time.Sleep(30 * time.Millisecond)
	if got := collector.snapshot(); len(got) != 0 {
		t.Fatalf("alert emitted during grace: %+v", got)
	}
	if len(lc.relays.Snapshot(keyID)) == 0 {
		t.Fatal("relay session stopped during grace")
	}
	if _, ok := lc.startSecrets.Load(s); !ok {
		t.Fatal("start secrets dropped during grace")
	}

	waitForCond(t, 2*time.Second, "grace expiry finalization", func() bool {
		return hub.Get("live", "key-1") == nil && len(collector.snapshot()) == 1
	})
	ev := collector.snapshot()[0]
	if ev.Type != alert.EventIngestDisconnected || ev.Data["stream_key_id"] != keyID {
		t.Fatalf("expiry alert = %+v", ev)
	}
	// The reported duration ends at the disconnect, not at grace expiry.
	if secs, ok := ev.Data["duration_seconds"].(int64); !ok || secs < 0 || secs > 1 {
		t.Fatalf("duration_seconds = %v, want 0..1 (disconnect time)", ev.Data["duration_seconds"])
	}
	if snaps := lc.relays.Snapshot(keyID); len(snaps) != 0 {
		t.Fatalf("relay session survived grace expiry: %+v", snaps)
	}
	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("one-time secret not cleared after grace expiry: %q", got.StreamSecret)
	}
	if _, ok := lc.startSecrets.Load(s); ok {
		t.Fatal("start secrets entry survived grace expiry")
	}
}

func TestLifecycleGraceResumeKeepsSessionAndSecret(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)
	const grace = 100 * time.Millisecond
	hub.SetGracePeriod(grace)
	hub.SetOnGraceExpired(lc.onPublishEnd)
	collector := &alertCollector{}
	lc.alertNotify = collector.notify

	first := registerTestStream(hub, keyID)
	lc.onPublishStart(first)
	if !hub.BeginGrace(first) {
		t.Fatal("BeginGrace returned false")
	}
	// The publisher reconnects inside the grace window.
	resumed, replaced := hub.Register(first.Info(), func() {})
	if resumed != first || replaced != nil {
		t.Fatalf("Register during grace = (%p, %p), want the same stream resumed", resumed, replaced)
	}
	lc.onPublishStart(resumed) // what the RTMP handler calls after a resumed publish

	if snaps := lc.relays.Snapshot(keyID); len(snaps) == 0 {
		t.Fatal("relay session missing after resume")
	}
	if _, ok := lc.startSecrets.Load(first); !ok {
		t.Fatal("start secrets lost after resume")
	}
	// Wait past the original grace deadline: nothing may be finalized.
	time.Sleep(grace + 80*time.Millisecond)
	if got := collector.snapshot(); len(got) != 0 {
		t.Fatalf("alert emitted for resumed stream: %+v", got)
	}
	if hub.Get("live", "key-1") != first || first.State() != rtmp.StreamStateLive {
		t.Fatal("resumed stream was finalized by the stale grace timer")
	}
	tgt, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil || tgt.StreamSecret != "secret-1" {
		t.Fatalf("one-time secret after resume = %q err=%v, want intact", tgt.StreamSecret, err)
	}

	// An intentional kick ends the resumed stream without an alert and clears
	// the one-time secret.
	hub.KickStreamKey(keyID)
	lc.onPublishEnd(first) // handler cleanup after the kicked connection closes
	if got := collector.snapshot(); len(got) != 0 {
		t.Fatalf("alert emitted for intentional kick: %+v", got)
	}
	if snaps := lc.relays.Snapshot(keyID); len(snaps) != 0 {
		t.Fatalf("relay session survived kick: %+v", snaps)
	}
	tgt, err = database.GetRelayTarget(ctx, target.ID)
	if err != nil || tgt.StreamSecret != "" {
		t.Fatalf("one-time secret after kick = %q err=%v, want cleared", tgt.StreamSecret, err)
	}
}

func TestLifecycleKickDuringGraceFinalizesWithoutAlert(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)
	hub.SetGracePeriod(5 * time.Second)
	hub.SetOnGraceExpired(lc.onPublishEnd)
	collector := &alertCollector{}
	lc.alertNotify = collector.notify

	s := registerTestStream(hub, keyID)
	lc.onPublishStart(s)
	if !hub.BeginGrace(s) {
		t.Fatal("BeginGrace returned false")
	}
	// An operator kick (e.g. disabling the key) during grace must finalize
	// promptly instead of waiting for the long grace timer, and must not alert.
	if n := hub.KickStreamKey(keyID); n != 1 {
		t.Fatalf("KickStreamKey during grace = %d, want 1", n)
	}
	waitForCond(t, 2*time.Second, "kick during grace finalization", func() bool {
		tgt, err := database.GetRelayTarget(ctx, target.ID)
		return err == nil && tgt.StreamSecret == ""
	})
	waitForCond(t, 2*time.Second, "relay session stop", func() bool {
		return len(lc.relays.Snapshot(keyID)) == 0
	})
	if got := collector.snapshot(); len(got) != 0 {
		t.Fatalf("alert emitted for kick during grace: %+v", got)
	}
	if !s.IntentionalStop() {
		t.Fatal("kick during grace did not mark the stream intentional")
	}
	waitForCond(t, time.Second, "stream key entry released", func() bool {
		_, ok := lc.startSecrets.Load(s)
		return !ok
	})
}

func TestStallMonitorSkipsGraceStreamsAndResumesFresh(t *testing.T) {
	hub := rtmp.NewHub()
	hub.SetGracePeriod(time.Hour)
	t.Cleanup(func() { hub.KickStreamKey(7) })

	s, _ := hub.Register(rtmp.PublishInfo{
		StreamKeyID: 7, UserID: 1, Username: "alice", App: "live", StreamKey: "stall-key", Title: "Stall Stream",
	}, func() {})
	clock := s.StartedAt()
	nowFn := func() time.Time { return clock }
	collector := &alertCollector{}
	mon := newStallMonitor(hub, 15*time.Second, nowFn, collector.notify)

	// Enter the grace window before any media packet: no stalled alert while
	// the publisher is simply reconnecting.
	if !hub.BeginGrace(s) {
		t.Fatal("BeginGrace returned false")
	}
	clock = s.StartedAt().Add(20 * time.Second)
	mon.check()
	if got := collector.snapshot(); len(got) != 0 {
		t.Fatalf("stall alert emitted during grace: %+v", got)
	}

	// Resume: the media clock restarts at the reconnect time, so there is no
	// immediate stall alert for the gap.
	clock = time.Now().UTC()
	resumed, _ := hub.Register(s.Info(), func() {})
	if resumed != s || s.State() != rtmp.StreamStateLive {
		t.Fatal("stream did not resume")
	}
	mon.check()
	if got := collector.snapshot(); len(got) != 0 {
		t.Fatalf("stall alert emitted right after resume: %+v", got)
	}

	// A stalled resumed publisher alerts again once the threshold elapses.
	clock = clock.Add(20 * time.Second)
	mon.check()
	if got := collector.snapshot(); len(got) != 1 || got[0].Type != alert.EventIngestStalled {
		t.Fatalf("stall alerts after resume = %+v, want one ingest.stalled", got)
	}
}
