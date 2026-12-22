package db

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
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

func TestPasskeysCRUDAndCascade(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, _ := d.CreateUser(ctx, "alice", "hash", RoleUser)
	p := &Passkey{UserID: u.ID, RPID: "stream.test", CredentialID: []byte{1, 2, 3}, PublicKey: []byte{4, 5}, Transports: []string{"internal", "hybrid"}, Flags: 0x45, SignCount: 3, Name: "Laptop"}
	got, err := d.CreatePasskey(ctx, p)
	if err != nil {
		t.Fatalf("CreatePasskey: %v", err)
	}
	if got.ID == 0 || got.Name != "Laptop" || len(got.Transports) != 2 || got.SignCount != 3 || got.Flags != 0x45 || got.CreatedAt.IsZero() || got.LastUsedAt != nil {
		t.Fatalf("unexpected passkey: %+v", got)
	}
	if _, err := d.CreatePasskey(ctx, &Passkey{UserID: u.ID, RPID: "stream.test", CredentialID: []byte{1, 2, 3}, PublicKey: []byte{9}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate credential err = %v, want ErrConflict", err)
	}
	// The same credential ID under a different relying party is a distinct row.
	other, err := d.CreatePasskey(ctx, &Passkey{UserID: u.ID, RPID: "other.test", CredentialID: []byte{1, 2, 3}, PublicKey: []byte{9}})
	if err != nil {
		t.Fatalf("same credential under other rp: %v", err)
	}
	if _, err := d.GetPasskeyByCredentialID(ctx, "stream.test", []byte{1, 2, 3}); err != nil {
		t.Fatalf("GetPasskeyByCredentialID: %v", err)
	}
	if _, err := d.GetPasskeyByCredentialID(ctx, "stream.test", []byte{9, 9}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing credential err = %v, want ErrNotFound", err)
	}
	byRP, err := d.ListPasskeysByUserRP(ctx, u.ID, "stream.test")
	if err != nil || len(byRP) != 1 || byRP[0].ID != got.ID {
		t.Fatalf("ListPasskeysByUserRP = %+v err=%v", byRP, err)
	}
	all, err := d.ListPasskeysByUser(ctx, u.ID)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListPasskeysByUser = %d rows err=%v, want 2", len(all), err)
	}
	used := time.Now().UTC().Truncate(time.Second)
	if err := d.UpdatePasskeyUsage(ctx, got.ID, 7, false, 0x41, used); err != nil {
		t.Fatalf("UpdatePasskeyUsage: %v", err)
	}
	got2, err := d.GetPasskeyByID(ctx, got.ID)
	if err != nil || got2.SignCount != 7 || got2.Flags != 0x41 || got2.LastUsedAt == nil || !got2.LastUsedAt.Equal(used) {
		t.Fatalf("after usage update: %+v err=%v", got2, err)
	}
	if err := d.UpdatePasskeyUsage(ctx, 99999, 1, false, 0, used); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdatePasskeyUsage missing err = %v, want ErrNotFound", err)
	}
	if n, err := d.CountPasskeysByUser(ctx, u.ID); err != nil || n != 2 {
		t.Fatalf("CountPasskeysByUser = %d err=%v, want 2", n, err)
	}
	// Another user cannot delete the passkey.
	if err := d.DeletePasskey(ctx, got.ID, u.ID+100); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeletePasskey wrong owner err = %v, want ErrNotFound", err)
	}
	if err := d.DeletePasskey(ctx, got.ID, u.ID); err != nil {
		t.Fatalf("DeletePasskey: %v", err)
	}
	if _, err := d.GetPasskeyByID(ctx, got.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted passkey still readable: %v", err)
	}
	// Deleting the user cascades to the remaining passkeys.
	if err := d.DeleteUser(ctx, u.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if _, err := d.GetPasskeyByID(ctx, other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("passkey survived user delete: %v", err)
	}
}

func TestOneTimeRelayTargetsAndSecretCleanup(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k, err := d.CreateStreamKey(ctx, u.ID, "live", "key-1", "One time", true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	k2, err := d.CreateStreamKey(ctx, u.ID, "live", "key-2", "Other", true)
	if err != nil {
		t.Fatalf("CreateStreamKey 2: %v", err)
	}
	mk := func(keyID int64, name, secret string, oneTime, enabled bool) *RelayTarget {
		t.Helper()
		rt, err := d.CreateRelayTarget(ctx, &RelayTarget{
			StreamKeyID: keyID, Platform: "facebook", Name: name,
			RTMPURL: "rtmps://live-api-s.facebook.com:443/rtmp", StreamSecret: secret,
			IsEnabled: enabled, IsOneTime: oneTime,
		})
		if err != nil {
			t.Fatalf("CreateRelayTarget %s: %v", name, err)
		}
		return rt
	}
	// A one-time target can be created empty and keeps IsOneTime.
	waiting := mk(k.ID, "waiting", "", true, true)
	if !waiting.IsOneTime || waiting.StreamSecret != "" {
		t.Fatalf("waiting one-time target = %+v", waiting)
	}
	regular := mk(k.ID, "regular", "keep-secret", false, true)
	used := mk(k.ID, "used", "key-one", true, true)
	rotated := mk(k.ID, "rotated", "old-key", true, true)
	late := mk(k.ID, "late", "", true, true)
	otherKey := mk(k2.ID, "other", "other-key", true, true)

	// During the broadcast the user fills the late target and rotates the
	// rotated one for the next broadcast.
	late.StreamSecret = "late-key"
	if _, err := d.UpdateRelayTarget(ctx, late); err != nil {
		t.Fatalf("UpdateRelayTarget late: %v", err)
	}
	rotated.StreamSecret = "new-key"
	if _, err := d.UpdateRelayTarget(ctx, rotated); err != nil {
		t.Fatalf("UpdateRelayTarget rotated: %v", err)
	}

	cleared, err := d.ClearOneTimeSecrets(ctx, k.ID, map[int64]string{
		used.ID:    "key-one",
		rotated.ID: "old-key",
	})
	if err != nil {
		t.Fatalf("ClearOneTimeSecrets: %v", err)
	}
	if cleared != 2 {
		t.Fatalf("cleared = %d, want 2", cleared)
	}
	check := func(id int64, want string) {
		t.Helper()
		got, err := d.GetRelayTarget(ctx, id)
		if err != nil {
			t.Fatalf("GetRelayTarget %d: %v", id, err)
		}
		if got.StreamSecret != want {
			t.Errorf("relay %d secret = %q, want %q", id, got.StreamSecret, want)
		}
	}
	check(waiting.ID, "")
	check(regular.ID, "keep-secret")
	check(used.ID, "")
	check(rotated.ID, "new-key")
	check(late.ID, "")
	check(otherKey.ID, "other-key")

	// Next broadcast: the rotated target's new secret was in use at start, so
	// the end-of-broadcast cleanup consumes it.
	cleared, err = d.ClearOneTimeSecrets(ctx, k.ID, map[int64]string{rotated.ID: "new-key"})
	if err != nil || cleared != 1 {
		t.Fatalf("second ClearOneTimeSecrets = %d err=%v, want 1", cleared, err)
	}
	check(rotated.ID, "")
	check(regular.ID, "keep-secret")
	check(otherKey.ID, "other-key")

	// A disabled one-time target with a secret is consumed as well; a nil
	// start map treats every stored one-time secret as entered during the broadcast.
	disabled := mk(k.ID, "disabled", "disabled-key", true, false)
	cleared, err = d.ClearOneTimeSecrets(ctx, k.ID, nil)
	if err != nil || cleared != 1 {
		t.Fatalf("nil-map ClearOneTimeSecrets = %d err=%v, want 1", cleared, err)
	}
	check(disabled.ID, "")
	_ = disabled
}
