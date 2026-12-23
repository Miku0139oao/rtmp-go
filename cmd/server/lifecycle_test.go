package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

func newLifecycleTest(t *testing.T) (*relayLifecycle, *db.DB, *rtmp.Hub, int64, *db.RelayTarget) {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(filepath.Join(t.TempDir(), "lifecycle.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	u, err := database.CreateUser(ctx, "alice", "hash", db.RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k, err := database.CreateStreamKey(ctx, u.ID, "live", "key-1", "Lifecycle", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	target, err := database.CreateRelayTargetBound(ctx, &db.RelayTarget{
		UserID: u.ID, Platform: "custom", Name: "One-time",
		RTMPURL: "rtmp://127.0.0.1:1/live", StreamSecret: "secret-1",
		IsEnabled: true, IsOneTime: true,
	}, k.ID)
	if err != nil {
		t.Fatalf("CreateRelayTargetBound: %v", err)
	}
	hub := rtmp.NewHub()
	relays := rtmp.NewRelayManager(hub, rtmp.RelayManagerOptions{
		AllowPrivateNetworks: true,
		DialTimeout:          200 * time.Millisecond,
		BaseBackoff:          20 * time.Millisecond,
		MaxBackoff:           50 * time.Millisecond,
		QueueSize:            16,
	})
	t.Cleanup(func() {
		relays.StopAll()
		hub.KickAll()
	})
	lc := newRelayLifecycle(hub, database, relays, nil)
	lc.logf = t.Logf
	return lc, database, hub, k.ID, target
}

func registerTestStream(hub *rtmp.Hub, keyID int64) *rtmp.Stream {
	s, _ := hub.Register(rtmp.PublishInfo{
		StreamKeyID: keyID, UserID: 1, Username: "alice",
		App: "live", StreamKey: "key-1", Title: "Lifecycle", RemoteAddr: "127.0.0.1:5555",
	}, func() {})
	return s
}

func TestRelayLifecycleClearsOneTimeSecretAtBroadcastEnd(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	s := registerTestStream(hub, keyID)
	lc.onPublishStart(s)
	if _, ok := lc.startSecrets.Load(s); !ok {
		t.Fatal("start secrets were not captured")
	}
	hub.Unregister(s)
	lc.onPublishEnd(s)

	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("one-time secret after broadcast end = %q, want empty", got.StreamSecret)
	}
	if _, ok := lc.startSecrets.Load(s); ok {
		t.Fatal("start secrets entry survived broadcast end")
	}
}

func TestRelayLifecycleReplacementStreamKeepsItsSecret(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	first := registerTestStream(hub, keyID)
	lc.onPublishStart(first)

	// The next broadcast uses a new key.
	target.StreamSecret = "secret-2"
	if _, err := database.UpdateRelayTarget(ctx, target); err != nil {
		t.Fatalf("UpdateRelayTarget: %v", err)
	}
	second := registerTestStream(hub, keyID)
	lc.onPublishStart(second)

	// The old connection is kicked and ends after the replacement is live.
	hub.Unregister(first)
	lc.onPublishEnd(first)
	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "secret-2" {
		t.Fatalf("replacement stream secret cleared by old stream end: %q", got.StreamSecret)
	}

	hub.Unregister(second)
	lc.onPublishEnd(second)
	got, err = database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("replacement stream secret after its own end = %q, want empty", got.StreamSecret)
	}
}

func TestRelayLifecycleShutdownKeepsSecret(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	lc.shuttingDown.Store(true)
	s := registerTestStream(hub, keyID)
	lc.onPublishStart(s)
	hub.Unregister(s)
	lc.onPublishEnd(s)

	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "secret-1" {
		t.Fatalf("shutdown consumed one-time secret: %q", got.StreamSecret)
	}
}

func registerTestStreamKey(hub *rtmp.Hub, keyID int64, streamKey string) *rtmp.Stream {
	s, _ := hub.Register(rtmp.PublishInfo{
		StreamKeyID: keyID, UserID: 1, Username: "alice",
		App: "live", StreamKey: streamKey, Title: "Lifecycle", RemoteAddr: "127.0.0.1:5555",
	}, func() {})
	return s
}

func TestRelayLifecycleSharedOneTimeKeepsSecretWhileOtherKeyLive(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, key1, target := newLifecycleTest(t)

	k1, err := database.GetStreamKey(ctx, key1)
	if err != nil {
		t.Fatalf("GetStreamKey: %v", err)
	}
	k2, err := database.CreateStreamKey(ctx, k1.UserID, "live", "key-2", "Second", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	if err := database.BindRelayToStreamKey(ctx, k2.ID, target.ID); err != nil {
		t.Fatalf("BindRelayToStreamKey: %v", err)
	}

	s1 := registerTestStreamKey(hub, key1, "key-1")
	s2 := registerTestStreamKey(hub, k2.ID, "key-2")
	lc.onPublishStart(s1)
	lc.onPublishStart(s2)

	// Key 1 ends while key 2 is still live: the shared one-time secret must
	// stay so key 2's running relay keeps working.
	hub.Unregister(s1)
	lc.onPublishEnd(s1)
	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "secret-1" {
		t.Fatalf("secret cleared while another bound key is live: %q", got.StreamSecret)
	}

	// When the last live bound key ends, the secret is consumed.
	hub.Unregister(s2)
	lc.onPublishEnd(s2)
	got, err = database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("secret after last live bound key ended = %q, want empty", got.StreamSecret)
	}
}

func TestRelayLifecycleFailedReplacementStillClearsSecret(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	first := registerTestStream(hub, keyID)
	lc.onPublishStart(first)

	// A second publisher replaces first in the hub but fails its recheck and
	// ends without ever running onPublishStart.
	replacement := registerTestStream(hub, keyID)
	lc.onPublishEnd(first)
	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "secret-1" {
		t.Fatalf("secret cleared while replacement stream might still start: %q", got.StreamSecret)
	}
	hub.Unregister(replacement)
	lc.onPublishEnd(replacement)
	got, err = database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("secret after failed replacement ended = %q, want empty", got.StreamSecret)
	}
	if _, ok := lc.pendingSecrets.Load(keyID); ok {
		t.Fatal("pending secrets entry survived cleanup")
	}
}

func TestRelayLifecycleLateReplacementStartSupersedesPending(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	first := registerTestStream(hub, keyID)
	lc.onPublishStart(first)

	// Replacement registers and the old broadcast ends before the replacement
	// takes the stripe: the snapshot is kept pending...
	replacement := registerTestStream(hub, keyID)
	lc.onPublishEnd(first)
	if _, ok := lc.pendingSecrets.Load(keyID); !ok {
		t.Fatal("old broadcast snapshot was not kept pending for the replacement")
	}
	// ...and discarded once the replacement actually starts its broadcast (the
	// replacement's own snapshot then owns cleanup at its end).
	lc.onPublishStart(replacement)
	if _, ok := lc.pendingSecrets.Load(keyID); ok {
		t.Fatal("pending snapshot survived replacement start")
	}
	hub.Unregister(replacement)
	lc.onPublishEnd(replacement)
	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("replacement secret after its own end = %q, want empty", got.StreamSecret)
	}
}

func TestRelayLifecycleSharedTargetConsumedByBoundKey(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, key1, target := newLifecycleTest(t)

	k1, err := database.GetStreamKey(ctx, key1)
	if err != nil {
		t.Fatalf("GetStreamKey: %v", err)
	}
	k2, err := database.CreateStreamKey(ctx, k1.UserID, "live", "key-2", "Second", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	// Bind the same one-time target (owned by the first key's owner) to key 2.
	if err := database.BindRelayToStreamKey(ctx, k2.ID, target.ID); err != nil {
		t.Fatalf("BindRelayToStreamKey: %v", err)
	}

	// Broadcast on key 2 consumes the shared one-time secret even though the
	// target was created through key 1.
	s := registerTestStream(hub, k2.ID)
	lc.onPublishStart(s)
	hub.Unregister(s)
	lc.onPublishEnd(s)

	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("shared one-time secret after key2 broadcast end = %q, want empty", got.StreamSecret)
	}
	ids, err := database.ListStreamKeyIDsByRelayTarget(ctx, target.ID)
	if err != nil || len(ids) != 2 {
		t.Fatalf("shared target bindings after cleanup = %v err=%v", ids, err)
	}
}

func TestRelayLifecycleTrackMidBroadcastBindingConsumesSecret(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	// The target is not bound when the broadcast starts.
	if err := database.UnbindRelayFromStreamKey(ctx, keyID, target.ID); err != nil {
		t.Fatalf("UnbindRelayFromStreamKey: %v", err)
	}
	s := registerTestStream(hub, keyID)
	lc.onPublishStart(s)

	// It is bound mid-broadcast (API notifies the tracker) and unbound again
	// before the broadcast ends.
	if err := database.BindRelayToStreamKey(ctx, keyID, target.ID); err != nil {
		t.Fatalf("BindRelayToStreamKey: %v", err)
	}
	lc.TrackLiveOneTimeSecret(keyID, target.ID, target.StreamSecret)
	if err := database.UnbindRelayFromStreamKey(ctx, keyID, target.ID); err != nil {
		t.Fatalf("UnbindRelayFromStreamKey: %v", err)
	}

	hub.Unregister(s)
	lc.onPublishEnd(s)

	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("mid-broadcast one-time secret after end = %q, want empty", got.StreamSecret)
	}
}

func TestRelayLifecycleTrackMidBroadcastRotationKeepsNewSecret(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	s := registerTestStream(hub, keyID)
	lc.onPublishStart(s)

	// The secret is rotated during the broadcast; the tracker must keep the
	// original snapshot so ClearOneTimeSecrets preserves the new secret.
	target.StreamSecret = "secret-2"
	if _, err := database.UpdateRelayTarget(ctx, target); err != nil {
		t.Fatalf("UpdateRelayTarget: %v", err)
	}
	lc.TrackLiveOneTimeSecret(keyID, target.ID, "secret-1")
	lc.TrackLiveOneTimeSecret(keyID, target.ID, "secret-2")

	hub.Unregister(s)
	lc.onPublishEnd(s)

	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "secret-2" {
		t.Fatalf("rotated one-time secret after end = %q, want secret-2", got.StreamSecret)
	}
}

func TestRelayLifecycleTrackIgnoresNonLiveStream(t *testing.T) {
	lc, _, _, keyID, target := newLifecycleTest(t)
	// No live stream registered for the key: must be a no-op.
	lc.TrackLiveOneTimeSecret(keyID, target.ID, target.StreamSecret)
	if _, ok := lc.startSecrets.Load(nil); ok {
		t.Fatal("unexpected snapshot for non-live stream")
	}
}

func TestRelayLifecycleReplacementMergesSnapshotAfterUnbind(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	first := registerTestStream(hub, keyID)
	lc.onPublishStart(first)
	// The target is unbound mid-broadcast after its secret was captured.
	if err := database.UnbindRelayFromStreamKey(ctx, keyID, target.ID); err != nil {
		t.Fatalf("UnbindRelayFromStreamKey: %v", err)
	}

	// The replacement starts before the old broadcast's end runs: the old
	// snapshot must be merged into the replacement's snapshot.
	replacement := registerTestStream(hub, keyID)
	lc.onPublishStart(replacement)
	hub.Unregister(first)
	lc.onPublishEnd(first)

	hub.Unregister(replacement)
	lc.onPublishEnd(replacement)
	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("unbound one-time secret after replacement end = %q, want empty", got.StreamSecret)
	}
}

func TestRelayLifecycleReplacementMergesPendingSnapshotAtStart(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	first := registerTestStream(hub, keyID)
	lc.onPublishStart(first)
	if err := database.UnbindRelayFromStreamKey(ctx, keyID, target.ID); err != nil {
		t.Fatalf("UnbindRelayFromStreamKey: %v", err)
	}

	// The old broadcast ends before the replacement starts: its snapshot is
	// parked pending and must be carried into the replacement's snapshot.
	hub.Unregister(first)
	replacement := registerTestStream(hub, keyID)
	lc.onPublishEnd(first)
	if _, ok := lc.pendingSecrets.Load(keyID); !ok {
		t.Fatal("old snapshot was not parked pending")
	}
	lc.onPublishStart(replacement)
	if _, ok := lc.pendingSecrets.Load(keyID); ok {
		t.Fatal("pending snapshot survived replacement start")
	}
	hub.Unregister(replacement)
	lc.onPublishEnd(replacement)
	got, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("pending one-time secret after replacement end = %q, want empty", got.StreamSecret)
	}
}

func TestRelayLifecycleTrackMergesIntoPendingSnapshot(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	u, err := database.GetUserByID(ctx, 1)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	late, err := database.CreateRelayTarget(ctx, &db.RelayTarget{
		UserID: u.ID, Platform: "custom", Name: "Late mid-broadcast",
		RTMPURL: "rtmp://127.0.0.1:1/live", StreamSecret: "late-secret",
		IsEnabled: true, IsOneTime: true,
	})
	if err != nil {
		t.Fatalf("CreateRelayTarget: %v", err)
	}

	first := registerTestStream(hub, keyID)
	lc.onPublishStart(first)
	hub.Unregister(first)
	replacement := registerTestStream(hub, keyID)
	lc.onPublishEnd(first)
	if _, ok := lc.pendingSecrets.Load(keyID); !ok {
		t.Fatal("old snapshot was not parked pending")
	}
	// A target bound while the replacement is registered but not yet started
	// is recorded in the pending snapshot and merged at replacement start.
	lc.TrackLiveOneTimeSecret(keyID, late.ID, late.StreamSecret)
	lc.onPublishStart(replacement)
	hub.Unregister(replacement)
	lc.onPublishEnd(replacement)

	got, err := database.GetRelayTarget(ctx, late.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if got.StreamSecret != "" {
		t.Fatalf("late mid-broadcast secret after end = %q, want empty", got.StreamSecret)
	}
	// The original target's secret was in the pending snapshot too.
	orig, err := database.GetRelayTarget(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if orig.StreamSecret != "" {
		t.Fatalf("original one-time secret after end = %q, want empty", orig.StreamSecret)
	}
}

func TestRelayLifecycleAppliesAndConsumesBroadcastPlan(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, target := newLifecycleTest(t)

	schedule := func(enabled bool) {
		t.Helper()
		if _, err := database.ApplyRelayPlan(ctx, keyID, []db.RelayPlanEntry{{RelayID: target.ID, Enabled: enabled}}, false); err != nil {
			t.Fatalf("ApplyRelayPlan: %v", err)
		}
	}
	plans, err := database.ListRelayPlanOverrides(ctx, keyID)
	if err != nil || len(plans) != 0 {
		t.Fatalf("initial plans = %v err=%v", plans, err)
	}

	// First broadcast: the scheduled plan turns the target off for exactly this
	// broadcast; the plan rows are consumed (cleared) as soon as it starts.
	schedule(false)
	s := registerTestStream(hub, keyID)
	lc.onPublishStart(s)
	if v, ok := lc.relays.LiveOverride(keyID, target.ID); !ok || v {
		t.Fatalf("live override after planned start = (%v, %v), want (false, true)", v, ok)
	}
	if got := lc.relays.Snapshot(keyID); len(got) != 0 {
		t.Fatalf("snapshot after planned-off start = %+v, want no workers", got)
	}
	plans, err = database.ListRelayPlanOverrides(ctx, keyID)
	if err != nil || len(plans) != 0 {
		t.Fatalf("plans after broadcast start = %v err=%v, want consumed", plans, err)
	}

	// Ending the broadcast clears the temporary override.
	hub.Unregister(s)
	lc.onPublishEnd(s)
	if _, ok := lc.relays.LiveOverride(keyID, target.ID); ok {
		t.Fatal("plan override survived the end of the broadcast")
	}

	// Second broadcast without a new plan follows the persistent default: the
	// override is no longer carried from the first broadcast.
	s2 := registerTestStream(hub, keyID)
	lc.onPublishStart(s2)
	if _, ok := lc.relays.LiveOverride(keyID, target.ID); ok {
		t.Fatal("override from the previous broadcast applied to the next one")
	}
	hub.Unregister(s2)
	lc.onPublishEnd(s2)

	// A fresh plan is picked up again and consumed on the following broadcast.
	schedule(false)
	s3 := registerTestStream(hub, keyID)
	lc.onPublishStart(s3)
	if v, ok := lc.relays.LiveOverride(keyID, target.ID); !ok || v {
		t.Fatalf("live override after second planned start = (%v, %v), want (false, true)", v, ok)
	}
	if plans, _ := database.ListRelayPlanOverrides(ctx, keyID); len(plans) != 0 {
		t.Fatalf("plans after second planned start = %v, want consumed", plans)
	}
	hub.Unregister(s3)
	lc.onPublishEnd(s3)
}
