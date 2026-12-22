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

func TestUpdateUserAtomicAndLastAdmin(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	admin, err := d.CreateUser(ctx, "root", "hash", RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	alice, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser alice: %v", err)
	}

	// A partial patch only touches the provided fields.
	newName := "alice2"
	updated, err := d.UpdateUserAtomic(ctx, alice.ID, admin.ID, UserPatch{Username: &newName})
	if err != nil {
		t.Fatalf("UpdateUserAtomic username: %v", err)
	}
	if updated.Username != "alice2" || updated.Role != RoleUser || !updated.IsActive || updated.PasswordHash != "hash" {
		t.Fatalf("partial update changed unrelated fields: %+v", updated)
	}
	if updated.TokenVersion != 0 {
		t.Fatalf("token version after username change = %d, want 0", updated.TokenVersion)
	}

	// Changing the password bumps token_version and leaves the new username intact.
	newHash := "newhash"
	updated, err = d.UpdateUserAtomic(ctx, alice.ID, admin.ID, UserPatch{PasswordHash: &newHash})
	if err != nil {
		t.Fatalf("UpdateUserAtomic password: %v", err)
	}
	if updated.PasswordHash != newHash || updated.Username != "alice2" || updated.TokenVersion != 1 {
		t.Fatalf("password update = %+v", updated)
	}

	// The last active admin can be neither demoted, deactivated nor deleted.
	userRole := RoleUser
	inactive := false
	if _, err := d.UpdateUserAtomic(ctx, admin.ID, 9999, UserPatch{Role: &userRole}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote last admin err = %v, want ErrLastAdmin", err)
	}
	if _, err := d.UpdateUserAtomic(ctx, admin.ID, 9999, UserPatch{IsActive: &inactive}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("deactivate last admin err = %v, want ErrLastAdmin", err)
	}
	if err := d.DeleteUserAtomic(ctx, admin.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete last admin err = %v, want ErrLastAdmin", err)
	}
	// Self-lockout is reported when an admin targets their own account.
	if _, err := d.UpdateUserAtomic(ctx, admin.ID, admin.ID, UserPatch{IsActive: &inactive}); !errors.Is(err, ErrSelfLockout) {
		t.Fatalf("self-deactivate err = %v, want ErrSelfLockout", err)
	}

	// With a second active admin the change is allowed, after which the guard
	// protects the remaining admin.
	admin2, err := d.CreateUser(ctx, "root2", "hash", RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser admin2: %v", err)
	}
	if _, err := d.UpdateUserAtomic(ctx, admin.ID, admin2.ID, UserPatch{IsActive: &inactive}); err != nil {
		t.Fatalf("deactivate admin with second admin present: %v", err)
	}
	if err := d.DeleteUserAtomic(ctx, admin2.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete remaining active admin err = %v, want ErrLastAdmin", err)
	}
	if _, err := d.UpdateUserAtomic(ctx, admin2.ID, admin2.ID, UserPatch{IsActive: &inactive}); !errors.Is(err, ErrSelfLockout) {
		t.Fatalf("admin2 self-deactivate err = %v, want ErrSelfLockout", err)
	}

	// Logout/password revocation helper.
	if err := d.BumpTokenVersion(ctx, alice.ID); err != nil {
		t.Fatalf("BumpTokenVersion: %v", err)
	}
	got, err := d.GetUserByID(ctx, alice.ID)
	if err != nil || got.TokenVersion != 2 {
		t.Fatalf("token version after bump = %+v (err %v), want 2", got, err)
	}
	if err := d.BumpTokenVersion(ctx, 99999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("BumpTokenVersion missing user err = %v, want ErrNotFound", err)
	}

	n, err := d.CountUsers(ctx)
	if err != nil || n != 3 {
		t.Fatalf("CountUsers = %d (err %v), want 3", n, err)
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
