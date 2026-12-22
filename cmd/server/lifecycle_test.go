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
	k, err := database.CreateStreamKey(ctx, u.ID, "live", "key-1", "Lifecycle", true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	target, err := database.CreateRelayTarget(ctx, &db.RelayTarget{
		StreamKeyID: k.ID, Platform: "custom", Name: "One-time",
		RTMPURL: "rtmp://127.0.0.1:1/live", StreamSecret: "secret-1",
		IsEnabled: true, IsOneTime: true,
	})
	if err != nil {
		t.Fatalf("CreateRelayTarget: %v", err)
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
