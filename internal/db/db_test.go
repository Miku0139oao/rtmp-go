package db

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func openTest(t *testing.T) *DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "sub", "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestUsersAndCascade(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if u.CreatedAt.IsZero() {
		t.Fatal("created_at not populated")
	}
	if _, err := d.CreateUser(ctx, "alice", "hash", RoleUser); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate username err = %v, want ErrConflict", err)
	}
	created, err := d.EnsureAdmin(ctx, "root", "hash")
	if err != nil || created {
		t.Fatalf("EnsureAdmin on non-empty db = (%v,%v), want (false,nil)", created, err)
	}

	k, err := d.CreateStreamKey(ctx, u.ID, "live", "key-1", "Title", true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	if k.Username != "alice" || k.RelayCount != 0 {
		t.Fatalf("unexpected stream key: %+v", k)
	}
	rt, err := d.CreateRelayTarget(ctx, &RelayTarget{StreamKeyID: k.ID, Platform: "youtube", Name: "YT", RTMPURL: "rtmp://a/live2", StreamSecret: "sec", IsEnabled: true})
	if err != nil {
		t.Fatalf("CreateRelayTarget: %v", err)
	}
	k2, _ := d.GetStreamKey(ctx, k.ID)
	if k2.RelayCount != 1 || k2.EnabledRelayCount != 1 {
		t.Fatalf("relay counts = %d/%d, want 1/1", k2.RelayCount, k2.EnabledRelayCount)
	}

	// Disabled relay not counted as enabled.
	rt.IsEnabled = false
	if _, err := d.UpdateRelayTarget(ctx, rt); err != nil {
		t.Fatalf("UpdateRelayTarget: %v", err)
	}
	k3, _ := d.GetStreamKey(ctx, k.ID)
	if k3.RelayCount != 1 || k3.EnabledRelayCount != 0 {
		t.Fatalf("relay counts after disable = %d/%d, want 1/0", k3.RelayCount, k3.EnabledRelayCount)
	}

	if err := d.DeleteUser(ctx, u.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if _, err := d.GetStreamKey(ctx, k.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stream key survived user delete: %v", err)
	}
	if _, err := d.GetRelayTarget(ctx, rt.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("relay survived cascade delete: %v", err)
	}
}

func TestLookupPublish(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, _ := d.CreateUser(ctx, "bob", "hash", RoleUser)
	k, _ := d.CreateStreamKey(ctx, u.ID, "live", "secret-key", "Live", true)

	p, err := d.LookupPublish(ctx, "live", "secret-key")
	if err != nil {
		t.Fatalf("LookupPublish: %v", err)
	}
	if p.StreamKeyID != k.ID || p.UserID != u.ID || !p.KeyEnabled || !p.UserActive {
		t.Fatalf("unexpected auth row: %+v", p)
	}
	if _, err := d.LookupPublish(ctx, "other", "secret-key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong app err = %v, want ErrNotFound", err)
	}
	if _, err := d.LookupPublish(ctx, "live", "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong key err = %v, want ErrNotFound", err)
	}
}
