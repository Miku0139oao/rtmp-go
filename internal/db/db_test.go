package db

import (
	"context"
	"database/sql"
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

	k, err := d.CreateStreamKey(ctx, u.ID, "live", "key-1", "Title", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	if k.Username != "alice" || k.RelayCount != 0 {
		t.Fatalf("unexpected stream key: %+v", k)
	}
	rt, err := d.CreateRelayTargetBound(ctx, &RelayTarget{UserID: u.ID, Platform: "youtube", Name: "YT", RTMPURL: "rtmp://a/live2", StreamSecret: "sec", IsEnabled: true}, k.ID)
	if err != nil {
		t.Fatalf("CreateRelayTargetBound: %v", err)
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
	k, _ := d.CreateStreamKey(ctx, u.ID, "live", "secret-key", "Live", true, true)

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
	k, err := d.CreateStreamKey(ctx, u.ID, "live", "key-1", "One time", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	k2, err := d.CreateStreamKey(ctx, u.ID, "live", "key-2", "Other", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey 2: %v", err)
	}
	mk := func(keyID int64, name, secret string, oneTime, enabled bool) *RelayTarget {
		t.Helper()
		rt, err := d.CreateRelayTargetBound(ctx, &RelayTarget{
			UserID: u.ID, Platform: "facebook", Name: name,
			RTMPURL: "rtmps://live-api-s.facebook.com:443/rtmp", StreamSecret: secret,
			IsEnabled: enabled, IsOneTime: oneTime,
		}, keyID)
		if err != nil {
			t.Fatalf("CreateRelayTargetBound %s: %v", name, err)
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
	}, nil)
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
	cleared, err = d.ClearOneTimeSecrets(ctx, k.ID, map[int64]string{rotated.ID: "new-key"}, nil)
	if err != nil || cleared != 1 {
		t.Fatalf("second ClearOneTimeSecrets = %d err=%v, want 1", cleared, err)
	}
	check(rotated.ID, "")
	check(regular.ID, "keep-secret")
	check(otherKey.ID, "other-key")

	// A disabled one-time target with a secret is consumed as well; a nil
	// start map treats every stored one-time secret as entered during the broadcast.
	disabled := mk(k.ID, "disabled", "disabled-key", true, false)
	cleared, err = d.ClearOneTimeSecrets(ctx, k.ID, nil, nil)
	if err != nil || cleared != 1 {
		t.Fatalf("nil-map ClearOneTimeSecrets = %d err=%v, want 1", cleared, err)
	}
	check(disabled.ID, "")
	_ = disabled

	// Shared one-time target bound to both keys: while k2 is still live the
	// secret is kept; once no other bound key is live, a broadcast ending on k
	// consumes it.
	shared := mk(k.ID, "shared", "shared-key", true, true)
	if err := d.BindRelayToStreamKey(ctx, k2.ID, shared.ID); err != nil {
		t.Fatalf("BindRelayToStreamKey: %v", err)
	}
	cleared, err = d.ClearOneTimeSecrets(ctx, k.ID, map[int64]string{shared.ID: "shared-key"}, []int64{k2.ID})
	if err != nil || cleared != 0 {
		t.Fatalf("shared keep-live ClearOneTimeSecrets = %d err=%v, want 0", cleared, err)
	}
	check(shared.ID, "shared-key")
	cleared, err = d.ClearOneTimeSecrets(ctx, k.ID, map[int64]string{shared.ID: "shared-key"}, nil)
	if err != nil || cleared != 1 {
		t.Fatalf("shared ClearOneTimeSecrets = %d err=%v, want 1", cleared, err)
	}
	check(shared.ID, "")

	// A target unbound during the broadcast is still consumed when it was in
	// the start-secrets snapshot (it was used by this broadcast).
	unbound := mk(k.ID, "unbound", "unbound-key", true, true)
	if err := d.UnbindRelayFromStreamKey(ctx, k.ID, unbound.ID); err != nil {
		t.Fatalf("UnbindRelayFromStreamKey: %v", err)
	}
	cleared, err = d.ClearOneTimeSecrets(ctx, k.ID, map[int64]string{unbound.ID: "unbound-key"}, nil)
	if err != nil || cleared != 1 {
		t.Fatalf("unbound ClearOneTimeSecrets = %d err=%v, want 1", cleared, err)
	}
	check(unbound.ID, "")

	// A target bound only to another key is not touched by k's cleanup.
	onlyOther := mk(k2.ID, "only-other", "other-new", true, true)
	cleared, err = d.ClearOneTimeSecrets(ctx, k.ID, nil, nil)
	if err != nil || cleared != 0 {
		t.Fatalf("other-key ClearOneTimeSecrets = %d err=%v, want 0", cleared, err)
	}
	check(onlyOther.ID, "other-new")

	// Field-scoped helpers never rewrite an existing secret unless a non-empty
	// new secret is supplied.
	fields := mk(k.ID, "fields", "fields-key", true, true)
	updated, err := d.UpdateRelayTargetFields(ctx, &RelayTarget{
		ID: fields.ID, Platform: "facebook", Name: "fields renamed",
		RTMPURL: fields.RTMPURL, IsEnabled: true, IsOneTime: true,
	}, "")
	if err != nil {
		t.Fatalf("UpdateRelayTargetFields: %v", err)
	}
	if updated.Name != "fields renamed" || updated.StreamSecret != "fields-key" {
		t.Fatalf("UpdateRelayTargetFields without secret = %+v", updated)
	}
	updated, err = d.SetRelayEnabled(ctx, fields.ID, false)
	if err != nil {
		t.Fatalf("SetRelayEnabled: %v", err)
	}
	if updated.IsEnabled || updated.Name != "fields renamed" || updated.StreamSecret != "fields-key" {
		t.Fatalf("SetRelayEnabled = %+v", updated)
	}
	updated, err = d.UpdateRelayTargetFields(ctx, &RelayTarget{
		ID: fields.ID, Platform: "facebook", Name: "fields renamed",
		RTMPURL: fields.RTMPURL, IsEnabled: true, IsOneTime: true,
	}, "fields-rotated")
	if err != nil {
		t.Fatalf("UpdateRelayTargetFields rotate: %v", err)
	}
	if updated.StreamSecret != "fields-rotated" {
		t.Fatalf("UpdateRelayTargetFields rotate = %+v", updated)
	}
	// Deleting a user: the affected-key query covers both the user's own keys
	// and stream keys of other users bound to the user's relay targets.
	otherOwner, err := d.CreateUser(ctx, "carol", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser carol: %v", err)
	}
	carolKey, err := d.CreateStreamKey(ctx, otherOwner.ID, "live", "carol-key", "Carol", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey carol: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, carolKey.ID, fields.ID); err != nil {
		t.Fatalf("bind carol key: %v", err)
	}
	affected, err := d.ListStreamKeyIDsAffectedByUserDelete(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListStreamKeyIDsAffectedByUserDelete: %v", err)
	}
	want := map[int64]bool{k.ID: true, k2.ID: true, carolKey.ID: true}
	if len(affected) != len(want) {
		t.Fatalf("affected keys = %v, want %v", affected, want)
	}
	for _, id := range affected {
		if !want[id] {
			t.Fatalf("affected keys = %v, want %v", affected, want)
		}
	}
}

func TestSharedRelayTargetsBindings(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k1, err := d.CreateStreamKey(ctx, u.ID, "live", "key-1", "One", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	k2, err := d.CreateStreamKey(ctx, u.ID, "live", "key-2", "Two", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey 2: %v", err)
	}

	t1, err := d.CreateRelayTargetBound(ctx, &RelayTarget{
		UserID: u.ID, Platform: "youtube", Name: "Shared YT",
		RTMPURL: "rtmp://a/live2", StreamSecret: "secret", IsEnabled: true,
	}, k1.ID)
	if err != nil {
		t.Fatalf("CreateRelayTargetBound: %v", err)
	}
	if t1.UserID != u.ID {
		t.Fatalf("target owner = %d, want %d", t1.UserID, u.ID)
	}
	// Binding is idempotent.
	if err := d.BindRelayToStreamKey(ctx, k1.ID, t1.ID); err != nil {
		t.Fatalf("re-bind: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k2.ID, t1.ID); err != nil {
		t.Fatalf("bind k2: %v", err)
	}
	// Binding a non-existent key/target fails via FK.
	if err := d.BindRelayToStreamKey(ctx, 9999, t1.ID); err == nil {
		t.Fatal("bind to missing stream key succeeded")
	}

	bound1, err := d.ListRelayTargetsByStreamKey(ctx, k1.ID)
	if err != nil || len(bound1) != 1 || bound1[0].ID != t1.ID {
		t.Fatalf("k1 targets = %+v err=%v", bound1, err)
	}
	bound2, err := d.ListRelayTargetsByStreamKey(ctx, k2.ID)
	if err != nil || len(bound2) != 1 || bound2[0].ID != t1.ID {
		t.Fatalf("k2 targets = %+v err=%v", bound2, err)
	}
	ids, err := d.ListStreamKeyIDsByRelayTarget(ctx, t1.ID)
	if err != nil || len(ids) != 2 || ids[0] != k1.ID || ids[1] != k2.ID {
		t.Fatalf("bound key ids = %v err=%v", ids, err)
	}
	bindings, err := d.ListRelayBindings(ctx)
	if err != nil || len(bindings[t1.ID]) != 2 {
		t.Fatalf("bindings = %v err=%v", bindings, err)
	}
	got1, _ := d.GetStreamKey(ctx, k1.ID)
	got2, _ := d.GetStreamKey(ctx, k2.ID)
	if got1.RelayCount != 1 || got1.EnabledRelayCount != 1 || got2.RelayCount != 1 || got2.EnabledRelayCount != 1 {
		t.Fatalf("relay counts k1=%d/%d k2=%d/%d", got1.RelayCount, got1.EnabledRelayCount, got2.RelayCount, got2.EnabledRelayCount)
	}
	all, err := d.ListRelayTargets(ctx, &u.ID)
	if err != nil || len(all) != 1 || all[0].ID != t1.ID {
		t.Fatalf("library = %+v err=%v", all, err)
	}

	// Unbinding removes only that key's binding; the shared target remains.
	if err := d.UnbindRelayFromStreamKey(ctx, k1.ID, t1.ID); err != nil {
		t.Fatalf("unbind k1: %v", err)
	}
	if err := d.UnbindRelayFromStreamKey(ctx, k1.ID, t1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second unbind err = %v, want ErrNotFound", err)
	}
	bound1, _ = d.ListRelayTargetsByStreamKey(ctx, k1.ID)
	bound2, _ = d.ListRelayTargetsByStreamKey(ctx, k2.ID)
	if len(bound1) != 0 || len(bound2) != 1 {
		t.Fatalf("after unbind k1=%d k2=%d", len(bound1), len(bound2))
	}
	got1, _ = d.GetStreamKey(ctx, k1.ID)
	if got1.RelayCount != 0 {
		t.Fatalf("k1 relay count after unbind = %d", got1.RelayCount)
	}

	// Deleting a stream key removes its bindings but keeps the shared target.
	if err := d.DeleteStreamKey(ctx, k2.ID); err != nil {
		t.Fatalf("DeleteStreamKey: %v", err)
	}
	if _, err := d.GetRelayTarget(ctx, t1.ID); err != nil {
		t.Fatalf("shared target removed with stream key: %v", err)
	}
	ids, _ = d.ListStreamKeyIDsByRelayTarget(ctx, t1.ID)
	if len(ids) != 0 {
		t.Fatalf("bindings survived stream key delete: %v", ids)
	}

	// Deleting the owner removes the shared target.
	if err := d.DeleteUser(ctx, u.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if _, err := d.GetRelayTarget(ctx, t1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("target survived user delete: %v", err)
	}
}

func TestMigrationV4ToV5SharedRelays(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v4.db")

	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	for i := 0; i < 4; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			t.Fatalf("apply v%d migration: %v", i+1, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 4`); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	seed := `
INSERT INTO users (id, username, password_hash, role, is_active) VALUES
  (1, 'alice', 'h', 'user', 1),
  (2, 'bob', 'h', 'user', 1);
INSERT INTO stream_keys (id, user_id, app_name, stream_key, title, is_enabled) VALUES
  (1, 1, 'live', 'sk_alice', 'Alice', 1),
  (2, 2, 'live', 'sk_bob', 'Bob', 1);
INSERT INTO relay_targets (id, stream_key_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time) VALUES
  (10, 1, 'youtube', 'YT', 'rtmp://a.rtmp.youtube.com/live2', 'yt-secret', 1, 0),
  (11, 2, 'facebook', 'FB', 'rtmps://live-api-s.facebook.com:443/rtmp/', '', 1, 1),
  (12, 2, 'twitch', 'Deleted', 'rtmp://live.twitch.tv/app', 'gone', 1, 0);
DELETE FROM relay_targets WHERE id = 12;
`
	if _, err := raw.Exec(seed); err != nil {
		t.Fatalf("seed v4 rows: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer d.Close()
	var version int
	wantVersion := len(migrations)
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != wantVersion {
		t.Fatalf("user_version = %d err=%v, want %d", version, err, wantVersion)
	}

	yt, err := d.GetRelayTarget(ctx, 10)
	if err != nil {
		t.Fatalf("GetRelayTarget 10: %v", err)
	}
	if yt.UserID != 1 || yt.Platform != "youtube" || yt.Name != "YT" || yt.StreamSecret != "yt-secret" || !yt.IsEnabled || yt.IsOneTime {
		t.Fatalf("migrated yt target = %+v", yt)
	}
	fb, err := d.GetRelayTarget(ctx, 11)
	if err != nil {
		t.Fatalf("GetRelayTarget 11: %v", err)
	}
	if fb.UserID != 2 || fb.Platform != "facebook" || fb.StreamSecret != "" || !fb.IsOneTime {
		t.Fatalf("migrated fb target = %+v", fb)
	}
	k1Targets, err := d.ListRelayTargetsByStreamKey(ctx, 1)
	if err != nil || len(k1Targets) != 1 || k1Targets[0].ID != 10 {
		t.Fatalf("migrated k1 bindings = %+v err=%v", k1Targets, err)
	}
	k2Targets, err := d.ListRelayTargetsByStreamKey(ctx, 2)
	if err != nil || len(k2Targets) != 1 || k2Targets[0].ID != 11 {
		t.Fatalf("migrated k2 bindings = %+v err=%v", k2Targets, err)
	}
	// The migrated schema supports new shared bindings.
	if err := d.BindRelayToStreamKey(ctx, 2, 10); err != nil {
		t.Fatalf("bind after migration: %v", err)
	}
	ids, _ := d.ListStreamKeyIDsByRelayTarget(ctx, 10)
	if len(ids) != 2 || ids[0] != 1 || ids[1] != 2 {
		t.Fatalf("bindings after migration = %v", ids)
	}
	// The old stream_key_id column must be gone (rebuilt table).
	if _, err := d.sql.Exec(`SELECT stream_key_id FROM relay_targets LIMIT 1`); err == nil {
		t.Fatal("legacy stream_key_id column still present after migration")
	}
	// The AUTOINCREMENT high-water mark survives the table rebuild: id 12 was
	// deleted before the upgrade, so the next target must not reuse it.
	next, err := d.CreateRelayTarget(ctx, &RelayTarget{
		UserID: 1, Platform: "custom", Name: "After", RTMPURL: "rtmp://example.com/live",
		StreamSecret: "s", IsEnabled: true,
	})
	if err != nil {
		t.Fatalf("CreateRelayTarget after migration: %v", err)
	}
	if next.ID <= 12 {
		t.Fatalf("next relay id = %d, want > 12 (high-water mark lost)", next.ID)
	}
}

func TestMigrationV4ToV5SkipsOrphanRelayRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v4-orphan.db")

	// Open without foreign_keys so an orphan row (a relay target whose stream
	// key no longer exists, e.g. from an out-of-band edit with FK off) can be
	// seeded, mimicking a restored/hand-edited v4 database.
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	raw.SetMaxOpenConns(1)
	for i := 0; i < 4; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			t.Fatalf("apply v%d migration: %v", i+1, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 4`); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	seed := `
INSERT INTO users (id, username, password_hash, role, is_active) VALUES (1, 'alice', 'h', 'user', 1);
INSERT INTO stream_keys (id, user_id, app_name, stream_key, title, is_enabled) VALUES (1, 1, 'live', 'sk_alice', 'Alice', 1);
INSERT INTO relay_targets (id, stream_key_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time) VALUES
  (1, 1, 'youtube', 'YT', 'rtmp://a.rtmp.youtube.com/live2', 'yt-secret', 1, 0),
  (2, 999, 'custom', 'Orphan', 'rtmp://example.com/live', 'orphan-secret', 1, 0);
`
	if _, err := raw.Exec(seed); err != nil {
		t.Fatalf("seed v4 rows: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated db with orphan relay row: %v", err)
	}
	defer d.Close()

	list, err := d.ListRelayTargets(ctx, nil)
	if err != nil || len(list) != 1 || list[0].ID != 1 {
		t.Fatalf("migrated targets = %+v err=%v, want only id 1", list, err)
	}
	bindings, err := d.ListRelayBindings(ctx)
	if err != nil || len(bindings) != 1 || len(bindings[1]) != 1 || bindings[1][0] != 1 {
		t.Fatalf("migrated bindings = %v err=%v", bindings, err)
	}
	got, err := d.GetStreamKey(ctx, 1)
	if err != nil || got.RelayCount != 1 {
		t.Fatalf("stream key after orphan migration = %+v err=%v", got, err)
	}
	// The deleted/skipped id 2 keeps its sequence slot: the next target is 3.
	next, err := d.CreateRelayTarget(ctx, &RelayTarget{
		UserID: 1, Platform: "custom", Name: "After", RTMPURL: "rtmp://example.com/live",
		StreamSecret: "s", IsEnabled: true,
	})
	if err != nil {
		t.Fatalf("CreateRelayTarget after orphan migration: %v", err)
	}
	if next.ID <= 2 {
		t.Fatalf("next relay id = %d, want > 2", next.ID)
	}
}

func TestVisibleRelayTargetsAndBindingHelpers(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	alice, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser alice: %v", err)
	}
	bob, err := d.CreateUser(ctx, "bob", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	a1, _ := d.CreateStreamKey(ctx, alice.ID, "live", "alice-1", "A1", true, true)
	a2, _ := d.CreateStreamKey(ctx, alice.ID, "live", "alice-2", "A2", true, true)
	b1, _ := d.CreateStreamKey(ctx, bob.ID, "live", "bob-1", "B1", true, true)
	mk := func(owner, keyID int64, name string, keys []int64) *RelayTarget {
		t.Helper()
		rt, err := d.CreateRelayTargetWithBindings(ctx, &RelayTarget{
			UserID: owner, Platform: "custom", Name: name,
			RTMPURL: "rtmp://example.com/live", StreamSecret: "s", IsEnabled: true,
		}, keys)
		if err != nil {
			t.Fatalf("CreateRelayTargetWithBindings %s: %v", name, err)
		}
		return rt
	}
	t1 := mk(alice.ID, a1.ID, "T1", []int64{a1.ID})
	t2 := mk(alice.ID, a1.ID, "T2", nil)
	mk(bob.ID, b1.ID, "T3", []int64{b1.ID})
	bound, err := d.ListStreamKeyIDsByRelayTarget(ctx, t1.ID)
	if err != nil || len(bound) != 1 || bound[0] != a1.ID {
		t.Fatalf("t1 bindings = %v err=%v", bound, err)
	}
	if bound, _ := d.ListStreamKeyIDsByRelayTarget(ctx, t2.ID); len(bound) != 0 {
		t.Fatalf("t2 bindings = %v, want none", bound)
	}

	// Admin shares Alice's T1 with Bob's key (cross-owner binding).
	if err := d.BindRelayToStreamKey(ctx, b1.ID, t1.ID); err != nil {
		t.Fatalf("BindRelayToStreamKey: %v", err)
	}
	names := func(targets []RelayTarget) []string {
		out := make([]string, len(targets))
		for i, rt := range targets {
			out[i] = rt.Name
		}
		return out
	}
	aliceVisible, err := d.ListRelayTargetsVisibleToUser(ctx, alice.ID)
	if err != nil || len(aliceVisible) != 2 || names(aliceVisible)[0] != "T1" || names(aliceVisible)[1] != "T2" {
		t.Fatalf("alice visible = %v err=%v", names(aliceVisible), err)
	}
	bobVisible, err := d.ListRelayTargetsVisibleToUser(ctx, bob.ID)
	if err != nil || len(bobVisible) != 2 || names(bobVisible)[0] != "T1" || names(bobVisible)[1] != "T3" {
		t.Fatalf("bob visible = %v err=%v", names(bobVisible), err)
	}

	// ReplaceRelayBindings applies additions/removals atomically.
	if err := d.ReplaceRelayBindings(ctx, t1.ID, []int64{a2.ID}, []int64{a1.ID}); err != nil {
		t.Fatalf("ReplaceRelayBindings: %v", err)
	}
	bound, _ = d.ListStreamKeyIDsByRelayTarget(ctx, t1.ID)
	if len(bound) != 2 || bound[0] != a2.ID || bound[1] != b1.ID {
		t.Fatalf("t1 bindings after replace = %v, want [%d %d]", bound, a2.ID, b1.ID)
	}
	if err := d.ReplaceRelayBindings(ctx, t1.ID, nil, []int64{a2.ID, b1.ID}); err != nil {
		t.Fatalf("ReplaceRelayBindings remove: %v", err)
	}
	if bound, _ = d.ListStreamKeyIDsByRelayTarget(ctx, t1.ID); len(bound) != 0 {
		t.Fatalf("t1 bindings after remove = %v", bound)
	}
	// No-op replace succeeds.
	if err := d.ReplaceRelayBindings(ctx, t1.ID, nil, nil); err != nil {
		t.Fatalf("ReplaceRelayBindings noop: %v", err)
	}
}

func TestUpdateRelayTargetFieldsGuardsSecretInvariant(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k, err := d.CreateStreamKey(ctx, u.ID, "live", "key-ot", "OT", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	tgt, err := d.CreateRelayTargetWithBindings(ctx, &RelayTarget{
		UserID: u.ID, Platform: "facebook", Name: "OT",
		RTMPURL:      "rtmps://live-api-s.facebook.com:443/rtmp/",
		StreamSecret: "s1", IsEnabled: true, IsOneTime: true,
	}, []int64{k.ID})
	if err != nil {
		t.Fatalf("CreateRelayTargetWithBindings: %v", err)
	}
	// Simulate end-of-broadcast cleanup clearing the secret while a caller
	// still holds the older row snapshot (secret "s1", one-time).
	cleared, err := d.ClearOneTimeSecrets(ctx, k.ID, map[int64]string{tgt.ID: "s1"}, nil)
	if err != nil || cleared != 1 {
		t.Fatalf("ClearOneTimeSecrets = %d err=%v, want 1", cleared, err)
	}
	stale := *tgt
	stale.IsOneTime = false
	stale.Name = "switched off"
	if _, err := d.UpdateRelayTargetFields(ctx, &stale, ""); !errors.Is(err, ErrRelaySecretRequired) {
		t.Fatalf("switch one_time off with cleared secret: err = %v, want ErrRelaySecretRequired", err)
	}
	got, err := d.GetRelayTarget(ctx, tgt.ID)
	if err != nil {
		t.Fatalf("GetRelayTarget: %v", err)
	}
	if !got.IsOneTime || got.StreamSecret != "" || got.Name != "OT" {
		t.Fatalf("row changed by rejected update: %+v", got)
	}

	// Renaming a one-time target that is waiting for a secret stays allowed.
	waiting := *got
	waiting.Name = "waiting renamed"
	renamed, err := d.UpdateRelayTargetFields(ctx, &waiting, "")
	if err != nil {
		t.Fatalf("rename awaiting one-time target: %v", err)
	}
	if renamed.Name != "waiting renamed" || !renamed.IsOneTime || renamed.StreamSecret != "" {
		t.Fatalf("renamed awaiting target = %+v", renamed)
	}

	// Switching one_time off is allowed when a new secret is supplied.
	stale.Name = "switched off"
	updated, err := d.UpdateRelayTargetFields(ctx, &stale, "s2")
	if err != nil {
		t.Fatalf("switch off with new secret: %v", err)
	}
	if updated.IsOneTime || updated.StreamSecret != "s2" || updated.Name != "switched off" {
		t.Fatalf("updated target = %+v", updated)
	}

	// SetRelayEnabled returns the fresh row from the same transaction.
	disabled, err := d.SetRelayEnabled(ctx, tgt.ID, false)
	if err != nil {
		t.Fatalf("SetRelayEnabled: %v", err)
	}
	if disabled.IsEnabled || disabled.StreamSecret != "s2" {
		t.Fatalf("disabled target = %+v", disabled)
	}
	if _, err := d.SetRelayEnabled(ctx, 99999, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetRelayEnabled missing id err = %v, want ErrNotFound", err)
	}
}

func TestStreamKeyRecordEnabled(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k, err := d.CreateStreamKey(ctx, u.ID, "live", "rec-key", "Rec", true, false)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	if k.RecordEnabled {
		t.Fatalf("created key RecordEnabled = true, want false")
	}
	k.RecordEnabled = true
	updated, err := d.UpdateStreamKey(ctx, k)
	if err != nil {
		t.Fatalf("UpdateStreamKey: %v", err)
	}
	if !updated.RecordEnabled {
		t.Fatalf("updated key RecordEnabled = false, want true")
	}
	got, err := d.GetStreamKey(ctx, k.ID)
	if err != nil || !got.RecordEnabled {
		t.Fatalf("GetStreamKey RecordEnabled = %v err=%v, want true", got != nil && got.RecordEnabled, err)
	}
	listed, err := d.ListStreamKeys(ctx, &u.ID)
	if err != nil || len(listed) != 1 || !listed[0].RecordEnabled {
		t.Fatalf("ListStreamKeys record_enabled not persisted: %+v err=%v", listed, err)
	}
}

func TestMigrationV6ToV7RecordEnabledDefaultsTrue(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v6.db")

	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	for i := 0; i < 6; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			t.Fatalf("apply v%d migration: %v", i+1, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 6`); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	seed := `
INSERT INTO users (id, username, password_hash, role, is_active) VALUES (1, 'alice', 'h', 'user', 1);
INSERT INTO stream_keys (id, user_id, app_name, stream_key, title, is_enabled) VALUES
  (1, 1, 'live', 'sk_alice', 'Alice', 1),
  (2, 1, 'live', 'sk_bob', 'Bob', 0);
`
	if _, err := raw.Exec(seed); err != nil {
		t.Fatalf("seed v6 rows: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer d.Close()
	var version int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d err=%v, want %d", version, err, len(migrations))
	}
	for _, id := range []int64{1, 2} {
		got, err := d.GetStreamKey(ctx, id)
		if err != nil {
			t.Fatalf("GetStreamKey %d: %v", id, err)
		}
		if !got.RecordEnabled {
			t.Fatalf("migrated stream key %d record_enabled = false, want true", id)
		}
	}
	// New keys without an explicit flag also default to recording enabled.
	created, err := d.CreateStreamKey(ctx, 1, "live", "sk_carol", "Carol", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	if !created.RecordEnabled {
		t.Fatal("new stream key record_enabled = false, want true")
	}
}

func TestAuditLogInsertListFilterAndPrune(t *testing.T) {
	ctx := context.Background()
	d, err := Open(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	entries := []*AuditLog{
		{ActorID: 1, ActorUsername: "admin", ActorRole: "admin", Action: "user.create", TargetType: "user", TargetID: "2", TargetName: "alice", IP: "203.0.113.1", Result: AuditResultSuccess, StatusCode: 201, Detail: map[string]any{"role": "user"}},
		{ActorID: 1, ActorUsername: "admin", ActorRole: "admin", Action: "stream_key.regenerate", TargetType: "stream_key", TargetID: "7", TargetName: "Main", IP: "203.0.113.1", Result: AuditResultSuccess, StatusCode: 200, Detail: map[string]any{"fields": []string{"regenerated"}}},
		{ActorID: 2, ActorUsername: "alice", ActorRole: "user", Action: "relay.toggle", TargetType: "relay", TargetID: "3", TargetName: "YT", IP: "198.51.100.9", Result: AuditResultFailure, StatusCode: 403},
	}
	for _, e := range entries {
		if err := d.InsertAuditLog(ctx, e); err != nil {
			t.Fatalf("InsertAuditLog: %v", err)
		}
	}
	got, total, err := d.ListAuditLogs(ctx, AuditQuery{Limit: 2})
	if err != nil {
		t.Fatalf("ListAuditLogs: %v", err)
	}
	if total != 3 || len(got) != 2 {
		t.Fatalf("list = %d total %d, want 2 of 3", len(got), total)
	}
	// Newest first.
	if got[0].Action != "relay.toggle" || got[1].Action != "stream_key.regenerate" {
		t.Fatalf("order = %s, %s", got[0].Action, got[1].Action)
	}
	if got[0].Detail != nil {
		t.Fatalf("empty detail decoded as %v, want nil", got[0].Detail)
	}
	if got[1].Detail == nil || got[1].Detail["fields"] == nil {
		t.Fatalf("detail = %v, want fields", got[1].Detail)
	}

	page2, total, err := d.ListAuditLogs(ctx, AuditQuery{Limit: 2, Offset: 2})
	if err != nil || total != 3 || len(page2) != 1 || page2[0].Action != "user.create" {
		t.Fatalf("page2 = %+v total=%d err=%v", page2, total, err)
	}
	// Filters.
	byAction, total, err := d.ListAuditLogs(ctx, AuditQuery{Action: "relay.toggle"})
	if err != nil || total != 1 || len(byAction) != 1 || byAction[0].ActorUsername != "alice" {
		t.Fatalf("filter action = %+v total=%d err=%v", byAction, total, err)
	}
	byResult, total, err := d.ListAuditLogs(ctx, AuditQuery{Result: AuditResultFailure, TargetType: "relay"})
	if err != nil || total != 1 || byResult[0].TargetName != "YT" {
		t.Fatalf("filter result = %+v total=%d err=%v", byResult, total, err)
	}
	byActor, total, err := d.ListAuditLogs(ctx, AuditQuery{Actor: "admin"})
	if err != nil || total != 2 || len(byActor) != 2 {
		t.Fatalf("filter actor = %+v total=%d err=%v", byActor, total, err)
	}
	bySearch, total, err := d.ListAuditLogs(ctx, AuditQuery{Search: "203.0.113.1"})
	if err != nil || total != 2 {
		t.Fatalf("search ip = %+v total=%d err=%v", bySearch, total, err)
	}
	// LIKE wildcards in search are escaped, not treated as patterns.
	if _, total, err = d.ListAuditLogs(ctx, AuditQuery{Search: "%"}); err != nil || total != 0 {
		t.Fatalf("search wildcard total = %d err=%v, want 0", total, err)
	}

	// Retention by count keeps the newest entries.
	if removed, err := d.PruneAuditLogs(ctx, 0, 2); err != nil || removed != 1 {
		t.Fatalf("PruneAuditLogs max=2 removed=%d err=%v, want 1", removed, err)
	}
	got, total, _ = d.ListAuditLogs(ctx, AuditQuery{Limit: 10})
	if total != 2 || got[0].Action != "relay.toggle" || got[1].Action != "stream_key.regenerate" {
		t.Fatalf("after count prune = %+v total=%d", got, total)
	}
	// Age prune.
	if _, err := d.sql.ExecContext(ctx, `UPDATE audit_logs SET created_at = ? WHERE action = ?`, time.Now().UTC().AddDate(0, 0, -100), "stream_key.regenerate"); err != nil {
		t.Fatalf("age seeding: %v", err)
	}
	if removed, err := d.PruneAuditLogs(ctx, 30, 0); err != nil || removed != 1 {
		t.Fatalf("PruneAuditLogs age removed=%d err=%v, want 1", removed, err)
	}
	got, total, _ = d.ListAuditLogs(ctx, AuditQuery{Limit: 10})
	if total != 1 || got[0].Action != "relay.toggle" {
		t.Fatalf("after age prune = %+v total=%d", got, total)
	}
	// No-op prune with both disabled.
	if removed, err := d.PruneAuditLogs(ctx, 0, 0); err != nil || removed != 0 {
		t.Fatalf("disabled prune removed=%d err=%v, want 0", removed, err)
	}
}

func TestMigrationV7ToV8AuditLogs(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v7.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	for i := 0; i < 7; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			t.Fatalf("apply v%d migration: %v", i+1, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 7`); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	seed := `
INSERT INTO users (id, username, password_hash, role, is_active) VALUES (1, 'admin', 'h', 'admin', 1);
INSERT INTO stream_keys (id, user_id, app_name, stream_key, title, is_enabled, record_enabled) VALUES (1, 1, 'live', 'sk_old', 'Old Key', 1, 1);
`
	if _, err := raw.Exec(seed); err != nil {
		t.Fatalf("seed v7 rows: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer d.Close()
	var version int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d err=%v, want %d", version, err, len(migrations))
	}
	if k, err := d.GetStreamKey(ctx, 1); err != nil || !k.RecordEnabled || k.StreamKey != "sk_old" {
		t.Fatalf("existing stream key after migration = %+v err=%v", k, err)
	}
	if err := d.InsertAuditLog(ctx, &AuditLog{ActorID: 1, ActorUsername: "admin", ActorRole: "admin", Action: "user.create", TargetType: "user", TargetID: "2", IP: "127.0.0.1", Result: AuditResultSuccess, StatusCode: 201}); err != nil {
		t.Fatalf("InsertAuditLog after migration: %v", err)
	}
	got, total, err := d.ListAuditLogs(ctx, AuditQuery{})
	if err != nil || total != 1 || len(got) != 1 || got[0].Action != "user.create" {
		t.Fatalf("audit log after migration = %+v total=%d err=%v", got, total, err)
	}
}

func TestRelayPreferredStreamKeyLifecycle(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k1, err := d.CreateStreamKey(ctx, u.ID, "live", "key-preferred-1", "One", true, false)
	if err != nil {
		t.Fatalf("CreateStreamKey k1: %v", err)
	}
	k2, err := d.CreateStreamKey(ctx, u.ID, "live", "key-preferred-2", "Two", true, false)
	if err != nil {
		t.Fatalf("CreateStreamKey k2: %v", err)
	}
	relay, err := d.CreateRelayTarget(ctx, &RelayTarget{
		UserID: u.ID, Platform: "youtube", Name: "Shared", RTMPURL: "rtmp://a.rtmp.youtube.com/live2",
		StreamSecret: "secret", IsEnabled: true,
	})
	if err != nil {
		t.Fatalf("CreateRelayTarget: %v", err)
	}
	if relay.PreferredStreamKeyID != nil {
		t.Fatalf("new relay preferred = %v, want nil", *relay.PreferredStreamKeyID)
	}
	if err := d.BindRelayToStreamKey(ctx, k1.ID, relay.ID); err != nil {
		t.Fatalf("bind k1: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k2.ID, relay.ID); err != nil {
		t.Fatalf("bind k2: %v", err)
	}

	// Setting, reading back and clearing the candidate key.
	got, err := d.SetRelayPreferredStreamKey(ctx, relay.ID, &k1.ID)
	if err != nil || got.PreferredStreamKeyID == nil || *got.PreferredStreamKeyID != k1.ID {
		t.Fatalf("set preferred k1 = %+v err=%v", got, err)
	}
	fetched, err := d.GetRelayTarget(ctx, relay.ID)
	if err != nil || fetched.PreferredStreamKeyID == nil || *fetched.PreferredStreamKeyID != k1.ID {
		t.Fatalf("GetRelayTarget preferred = %+v err=%v", fetched, err)
	}
	list, err := d.ListRelayTargetsByStreamKey(ctx, k2.ID)
	if err != nil || len(list) != 1 || list[0].PreferredStreamKeyID == nil || *list[0].PreferredStreamKeyID != k1.ID {
		t.Fatalf("ListRelayTargetsByStreamKey preferred = %+v err=%v", list, err)
	}
	if got, err := d.SetRelayPreferredStreamKey(ctx, relay.ID, nil); err != nil || got.PreferredStreamKeyID != nil {
		t.Fatalf("clear preferred = %+v err=%v", got, err)
	}

	// Unbinding the candidate key clears the preference in the same operation.
	if _, err := d.SetRelayPreferredStreamKey(ctx, relay.ID, &k1.ID); err != nil {
		t.Fatalf("re-set preferred k1: %v", err)
	}
	if err := d.UnbindRelayFromStreamKey(ctx, k1.ID, relay.ID); err != nil {
		t.Fatalf("unbind k1: %v", err)
	}
	fetched, _ = d.GetRelayTarget(ctx, relay.ID)
	if fetched.PreferredStreamKeyID != nil {
		t.Fatalf("preferred after unbinding candidate = %v, want nil", *fetched.PreferredStreamKeyID)
	}

	// Replacing bindings to remove the candidate key also clears it.
	if err := d.BindRelayToStreamKey(ctx, k1.ID, relay.ID); err != nil {
		t.Fatalf("re-bind k1: %v", err)
	}
	if _, err := d.SetRelayPreferredStreamKey(ctx, relay.ID, &k2.ID); err != nil {
		t.Fatalf("set preferred k2: %v", err)
	}
	if err := d.ReplaceRelayBindings(ctx, relay.ID, nil, []int64{k2.ID}); err != nil {
		t.Fatalf("ReplaceRelayBindings remove k2: %v", err)
	}
	fetched, _ = d.GetRelayTarget(ctx, relay.ID)
	if fetched.PreferredStreamKeyID != nil {
		t.Fatalf("preferred after bulk removal = %v, want nil", *fetched.PreferredStreamKeyID)
	}

	// Removing another bound key keeps the candidate intact (exercises the
	// real removal path, not just the no-op early return).
	k3, err := d.CreateStreamKey(ctx, u.ID, "live", "key-preferred-3", "Three", true, false)
	if err != nil {
		t.Fatalf("CreateStreamKey k3: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k3.ID, relay.ID); err != nil {
		t.Fatalf("bind k3: %v", err)
	}
	if _, err := d.SetRelayPreferredStreamKey(ctx, relay.ID, &k1.ID); err != nil {
		t.Fatalf("set preferred k1: %v", err)
	}
	if err := d.ReplaceRelayBindings(ctx, relay.ID, nil, []int64{k3.ID}); err != nil {
		t.Fatalf("ReplaceRelayBindings remove k3: %v", err)
	}
	remaining, err := d.ListStreamKeyIDsByRelayTarget(ctx, relay.ID)
	if err != nil || len(remaining) != 1 || remaining[0] != k1.ID {
		t.Fatalf("bindings after removing k3 = %v err=%v, want [%d]", remaining, err, k1.ID)
	}
	fetched, _ = d.GetRelayTarget(ctx, relay.ID)
	if fetched.PreferredStreamKeyID == nil || *fetched.PreferredStreamKeyID != k1.ID {
		t.Fatalf("preferred after removing non-candidate k3 = %+v, want %d", fetched.PreferredStreamKeyID, k1.ID)
	}
	if err := d.ReplaceRelayBindings(ctx, relay.ID, nil, nil); err != nil {
		t.Fatalf("no-op ReplaceRelayBindings: %v", err)
	}
	fetched, _ = d.GetRelayTarget(ctx, relay.ID)
	if fetched.PreferredStreamKeyID == nil || *fetched.PreferredStreamKeyID != k1.ID {
		t.Fatalf("preferred after no-op binding update = %+v", fetched.PreferredStreamKeyID)
	}

	// Deleting the candidate stream key clears the preference via
	// ON DELETE SET NULL.
	if err := d.DeleteStreamKey(ctx, k1.ID); err != nil {
		t.Fatalf("DeleteStreamKey k1: %v", err)
	}
	fetched, err = d.GetRelayTarget(ctx, relay.ID)
	if err != nil || fetched.PreferredStreamKeyID != nil {
		t.Fatalf("preferred after deleting candidate key = %+v err=%v", fetched, err)
	}

	// Unknown key and unknown relay errors.
	if _, err := d.SetRelayPreferredStreamKey(ctx, relay.ID, &k1.ID); err == nil {
		t.Fatal("SetRelayPreferredStreamKey with deleted key unexpectedly succeeded")
	}
	if _, err := d.SetRelayPreferredStreamKey(ctx, 999999, &k2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetRelayPreferredStreamKey unknown relay err = %v, want ErrNotFound", err)
	}
}

func TestMigrationV8ToV9PreferredStreamKey(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v8.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	for i := 0; i < 8; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			t.Fatalf("apply v%d migration: %v", i+1, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 8`); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	seed := `
INSERT INTO users (id, username, password_hash, role, is_active) VALUES (1, 'admin', 'h', 'admin', 1);
INSERT INTO stream_keys (id, user_id, app_name, stream_key, title, is_enabled, record_enabled) VALUES
  (1, 1, 'live', 'sk_one', 'One', 1, 1),
  (2, 1, 'live', 'sk_two', 'Two', 1, 1);
INSERT INTO relay_targets (id, user_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time) VALUES
  (10, 1, 'youtube', 'Shared', 'rtmp://a.rtmp.youtube.com/live2', 'sec', 1, 0);
INSERT INTO stream_key_relays (stream_key_id, relay_target_id) VALUES (1, 10), (2, 10);
`
	if _, err := raw.Exec(seed); err != nil {
		t.Fatalf("seed v8 rows: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer d.Close()
	var version int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d err=%v, want %d", version, err, len(migrations))
	}
	got, err := d.GetRelayTarget(ctx, 10)
	if err != nil || got.PreferredStreamKeyID != nil || got.Name != "Shared" {
		t.Fatalf("migrated relay = %+v err=%v", got, err)
	}
	if _, err := d.SetRelayPreferredStreamKey(ctx, 10, ptrInt64(2)); err != nil {
		t.Fatalf("set preferred after migration: %v", err)
	}
	got, _ = d.GetRelayTarget(ctx, 10)
	if got.PreferredStreamKeyID == nil || *got.PreferredStreamKeyID != 2 {
		t.Fatalf("preferred after migration = %+v", got.PreferredStreamKeyID)
	}
	if _, err := d.SetRelayPreferredStreamKey(ctx, 10, ptrInt64(999)); err == nil {
		t.Fatal("migration FK did not reject unknown stream key")
	}
	if _, err := d.SetRelayPreferredStreamKey(ctx, 10, nil); err != nil {
		t.Fatalf("clear preferred after migration: %v", err)
	}
}

func ptrInt64(v int64) *int64 { return &v }

func TestRelayBindingEnabledLifecycle(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k1, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-binding-1", "One", true, false)
	k2, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-binding-2", "Two", true, false)
	k3, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-binding-3", "Three", true, false)
	relay, err := d.CreateRelayTarget(ctx, &RelayTarget{
		UserID: u.ID, Platform: "youtube", Name: "Shared", RTMPURL: "rtmp://a.rtmp.youtube.com/live2",
		StreamSecret: "secret", IsEnabled: true,
	})
	if err != nil {
		t.Fatalf("CreateRelayTarget: %v", err)
	}
	for _, k := range []*StreamKey{k1, k2} {
		if err := d.BindRelayToStreamKey(ctx, k.ID, relay.ID); err != nil {
			t.Fatalf("bind %d: %v", k.ID, err)
		}
	}

	// New bindings default to the per-key switch enabled, both in the detailed
	// binding list and on ListRelayTargetsByStreamKey.
	states, err := d.ListRelayBindingStates(ctx)
	if err != nil {
		t.Fatalf("ListRelayBindingStates: %v", err)
	}
	list := states[relay.ID]
	if len(list) != 2 || list[0].StreamKeyID != k1.ID || !list[0].IsEnabled || list[1].StreamKeyID != k2.ID || !list[1].IsEnabled {
		t.Fatalf("initial binding states = %+v", list)
	}
	if err := d.SetRelayBindingEnabled(ctx, relay.ID, k1.ID, false); err != nil {
		t.Fatalf("SetRelayBindingEnabled off: %v", err)
	}
	targets, err := d.ListRelayTargetsByStreamKey(ctx, k1.ID)
	if err != nil || len(targets) != 1 || !targets[0].BindingDisabled {
		t.Fatalf("k1 targets after switching off = %+v err=%v", targets, err)
	}
	targets, err = d.ListRelayTargetsByStreamKey(ctx, k2.ID)
	if err != nil || len(targets) != 1 || targets[0].BindingDisabled {
		t.Fatalf("k2 targets after k1 switch-off = %+v err=%v", targets, err)
	}
	// enabled_relay_count reflects the per-key binding switch, not only the
	// target's global switch.
	gotK1, _ := d.GetStreamKey(ctx, k1.ID)
	gotK2, _ := d.GetStreamKey(ctx, k2.ID)
	if gotK1.RelayCount != 1 || gotK1.EnabledRelayCount != 0 {
		t.Fatalf("k1 relay counts after switch-off = %d/%d, want 1/0", gotK1.RelayCount, gotK1.EnabledRelayCount)
	}
	if gotK2.RelayCount != 1 || gotK2.EnabledRelayCount != 1 {
		t.Fatalf("k2 relay counts = %d/%d, want 1/1", gotK2.RelayCount, gotK2.EnabledRelayCount)
	}
	byRelay, err := d.ListRelayBindingsByRelay(ctx, relay.ID)
	if err != nil || len(byRelay) != 2 || byRelay[0].IsEnabled || !byRelay[1].IsEnabled {
		t.Fatalf("ListRelayBindingsByRelay = %+v err=%v", byRelay, err)
	}

	// Setting the same value again is a no-op success; re-binding an existing
	// pair keeps the stored switch state; unbound pairs return ErrNotFound.
	if err := d.SetRelayBindingEnabled(ctx, relay.ID, k1.ID, false); err != nil {
		t.Fatalf("idempotent SetRelayBindingEnabled: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k1.ID, relay.ID); err != nil {
		t.Fatalf("re-bind k1: %v", err)
	}
	byRelay, _ = d.ListRelayBindingsByRelay(ctx, relay.ID)
	if byRelay[0].IsEnabled {
		t.Fatalf("re-binding reset the stored per-key switch: %+v", byRelay)
	}
	if err := d.SetRelayBindingEnabled(ctx, relay.ID, k3.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetRelayBindingEnabled unbound err = %v, want ErrNotFound", err)
	}

	// Binding with an explicit disabled state keeps it; ReplaceRelayBindings
	// additions always start enabled.
	if err := d.BindRelayToStreamKeyEnabled(ctx, k3.ID, relay.ID, false); err != nil {
		t.Fatalf("BindRelayToStreamKeyEnabled: %v", err)
	}
	targets, _ = d.ListRelayTargetsByStreamKey(ctx, k3.ID)
	if len(targets) != 1 || !targets[0].BindingDisabled {
		t.Fatalf("k3 bound disabled = %+v", targets)
	}
	k4, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-binding-4", "Four", true, false)
	if err := d.ReplaceRelayBindings(ctx, relay.ID, []int64{k4.ID}, []int64{k3.ID}); err != nil {
		t.Fatalf("ReplaceRelayBindings: %v", err)
	}
	targets, _ = d.ListRelayTargetsByStreamKey(ctx, k4.ID)
	if len(targets) != 1 || targets[0].BindingDisabled {
		t.Fatalf("ReplaceRelayBindings addition = %+v, want enabled", targets)
	}
	// Unbinding and re-binding resets to the default enabled state.
	if err := d.UnbindRelayFromStreamKey(ctx, k1.ID, relay.ID); err != nil {
		t.Fatalf("unbind k1: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k1.ID, relay.ID); err != nil {
		t.Fatalf("rebind k1: %v", err)
	}
	targets, _ = d.ListRelayTargetsByStreamKey(ctx, k1.ID)
	if len(targets) != 1 || targets[0].BindingDisabled {
		t.Fatalf("rebound k1 = %+v, want enabled default", targets)
	}
}

func TestMigrationV9ToV10BindingEnabled(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v9.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	for i := 0; i < 9; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			t.Fatalf("apply v%d migration: %v", i+1, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 9`); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	seed := `
INSERT INTO users (id, username, password_hash, role, is_active) VALUES (1, 'admin', 'h', 'admin', 1);
INSERT INTO stream_keys (id, user_id, app_name, stream_key, title, is_enabled, record_enabled) VALUES
  (1, 1, 'live', 'sk_one', 'One', 1, 1),
  (2, 1, 'live', 'sk_two', 'Two', 1, 1);
INSERT INTO relay_targets (id, user_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time) VALUES
  (10, 1, 'youtube', 'Shared', 'rtmp://a.rtmp.youtube.com/live2', 'sec', 1, 0);
INSERT INTO stream_key_relays (stream_key_id, relay_target_id) VALUES (1, 10), (2, 10);
`
	if _, err := raw.Exec(seed); err != nil {
		t.Fatalf("seed v9 rows: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer d.Close()
	var version int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d err=%v, want %d", version, err, len(migrations))
	}
	states, err := d.ListRelayBindingStates(ctx)
	if err != nil {
		t.Fatalf("ListRelayBindingStates: %v", err)
	}
	list := states[10]
	if len(list) != 2 || !list[0].IsEnabled || !list[1].IsEnabled {
		t.Fatalf("existing bindings after v10 migration = %+v, want both enabled", list)
	}
	if err := d.SetRelayBindingEnabled(ctx, 10, 1, false); err != nil {
		t.Fatalf("SetRelayBindingEnabled after migration: %v", err)
	}
	targets, err := d.ListRelayTargetsByStreamKey(ctx, 1)
	if err != nil || len(targets) != 1 || !targets[0].BindingDisabled {
		t.Fatalf("targets after migration switch-off = %+v err=%v", targets, err)
	}
}

func TestRelayBroadcastPlanLifecycle(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k1, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-plan-1", "One", true, false)
	k2, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-plan-2", "Two", true, false)
	r1, err := d.CreateRelayTarget(ctx, &RelayTarget{UserID: u.ID, Platform: "youtube", Name: "One", RTMPURL: "rtmp://a.rtmp.youtube.com/live2", StreamSecret: "s1", IsEnabled: true})
	if err != nil {
		t.Fatalf("CreateRelayTarget r1: %v", err)
	}
	r2, err := d.CreateRelayTarget(ctx, &RelayTarget{UserID: u.ID, Platform: "twitch", Name: "Two", RTMPURL: "rtmp://live.twitch.tv/app", StreamSecret: "s2", IsEnabled: true})
	if err != nil {
		t.Fatalf("CreateRelayTarget r2: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k1.ID, r1.ID); err != nil {
		t.Fatalf("bind k1 r1: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k1.ID, r2.ID); err != nil {
		t.Fatalf("bind k1 r2: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k2.ID, r1.ID); err != nil {
		t.Fatalf("bind k2 r1: %v", err)
	}

	// Empty plan is a no-op success.
	if applied, err := d.ApplyRelayPlan(ctx, k1.ID, nil, false); err != nil || len(applied) != 0 {
		t.Fatalf("empty plan = %+v err=%v", applied, err)
	}

	// Offline plan: r1 temporarily off (default stays on), r2 remembered on
	// (default already on, so no override). Only r1 is scheduled.
	applied, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{
		{RelayID: r1.ID, Enabled: false, RememberDefault: false},
		{RelayID: r2.ID, Enabled: true, RememberDefault: true},
	}, false)
	if err != nil {
		t.Fatalf("ApplyRelayPlan offline: %v", err)
	}
	if len(applied) != 2 {
		t.Fatalf("applied = %+v", applied)
	}
	if a := applied[0]; !a.Default || a.DefaultChanged || a.Override == nil || *a.Override {
		t.Fatalf("r1 applied = %+v, want default=true unchanged override=false", a)
	}
	if a := applied[1]; !a.Default || a.DefaultChanged || a.Override != nil {
		t.Fatalf("r2 applied = %+v, want default=true unchanged override=nil", a)
	}
	plans, err := d.ListRelayPlanOverrides(ctx, k1.ID)
	if err != nil || len(plans) != 1 || plans[r1.ID] {
		t.Fatalf("plans after offline apply = %v err=%v, want {%d:false}", plans, err, r1.ID)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k2.ID); len(plans) != 0 {
		t.Fatalf("k2 plans = %v, want empty", plans)
	}

	// Remembering the override as default makes the plan row redundant and
	// clears it while flipping the persistent switch.
	applied, err = d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{
		{RelayID: r1.ID, Enabled: false, RememberDefault: true},
	}, false)
	if err != nil {
		t.Fatalf("ApplyRelayPlan remember off: %v", err)
	}
	if a := applied[0]; a.Default || !a.DefaultChanged || a.Override != nil {
		t.Fatalf("r1 remembered off = %+v", a)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k1.ID); len(plans) != 0 {
		t.Fatalf("plans after remember = %v, want empty", plans)
	}
	targets, _ := d.ListRelayTargetsByStreamKey(ctx, k1.ID)
	for _, tg := range targets {
		if tg.ID == r1.ID && !tg.BindingDisabled {
			t.Fatalf("r1 binding not disabled after remember: %+v", tg)
		}
	}

	// A plan override on a persistently-off binding (temporary on), then the
	// persistent switch is toggled to the value the plan already forces: the
	// redundant plan row is dropped by SetRelayBindingEnabled.
	applied, err = d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{
		{RelayID: r1.ID, Enabled: true, RememberDefault: false},
	}, true) // live apply never persists a plan
	if err != nil {
		t.Fatalf("ApplyRelayPlan live: %v", err)
	}
	if a := applied[0]; a.Override == nil || !*a.Override || a.Default {
		t.Fatalf("live override on = %+v, want override=true default=false", a)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k1.ID); len(plans) != 0 {
		t.Fatalf("live plan persisted rows: %v", plans)
	}
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{
		{RelayID: r1.ID, Enabled: true, RememberDefault: false},
	}, false); err != nil {
		t.Fatalf("schedule override on: %v", err)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k1.ID); len(plans) != 1 || !plans[r1.ID] {
		t.Fatalf("scheduled override on = %v", plans)
	}
	if err := d.SetRelayBindingEnabled(ctx, r1.ID, k1.ID, true); err != nil {
		t.Fatalf("SetRelayBindingEnabled on: %v", err)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k1.ID); len(plans) != 0 {
		t.Fatalf("redundant plan kept after default flip: %v", plans)
	}
	// Toggling to a value different from the plan keeps the plan row.
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{
		{RelayID: r1.ID, Enabled: false, RememberDefault: false},
	}, false); err != nil {
		t.Fatalf("schedule override off: %v", err)
	}
	if err := d.SetRelayBindingEnabled(ctx, r1.ID, k1.ID, true); err != nil {
		t.Fatalf("SetRelayBindingEnabled same on: %v", err)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k1.ID); len(plans) != 1 || plans[r1.ID] {
		t.Fatalf("plan row after non-conflicting toggle = %v", plans)
	}

	// A plan containing an unbound target fails atomically: earlier entries are
	// rolled back and no plan row is written.
	if _, err := d.ApplyRelayPlan(ctx, k2.ID, []RelayPlanEntry{
		{RelayID: r1.ID, Enabled: false, RememberDefault: true},
		{RelayID: r2.ID, Enabled: false, RememberDefault: false},
	}, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ApplyRelayPlan unbound err = %v, want ErrNotFound", err)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k2.ID); len(plans) != 0 {
		t.Fatalf("partial plan committed: %v", plans)
	}
	byRelay, _ := d.ListRelayBindingsByRelay(ctx, r1.ID)
	for _, b := range byRelay {
		if b.StreamKeyID == k2.ID && !b.IsEnabled {
			t.Fatalf("k2 default changed by failed plan: %+v", b)
		}
	}

	// ClearRelayPlanOverrides removes every scheduled row of the key only.
	if err := d.ClearRelayPlanOverrides(ctx, k1.ID); err != nil {
		t.Fatalf("ClearRelayPlanOverrides: %v", err)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k1.ID); len(plans) != 0 {
		t.Fatalf("plans after clear = %v", plans)
	}

	// Unbinding cascades to the plan row; targets not listed keep their rows.
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{
		{RelayID: r1.ID, Enabled: false}, {RelayID: r2.ID, Enabled: false},
	}, false); err != nil {
		t.Fatalf("schedule both: %v", err)
	}
	if err := d.UnbindRelayFromStreamKey(ctx, k1.ID, r1.ID); err != nil {
		t.Fatalf("unbind k1 r1: %v", err)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k1.ID); len(plans) != 1 || plans[r2.ID] {
		t.Fatalf("plans after unbind r1 = %v, want only r2", plans)
	}
	if err := d.DeleteRelayTarget(ctx, r2.ID); err != nil {
		t.Fatalf("DeleteRelayTarget r2: %v", err)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k1.ID); len(plans) != 0 {
		t.Fatalf("plans after relay delete = %v", plans)
	}
}

func TestMigrationV10ToV11RelayPlans(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v10.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	for i := 0; i < 10; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			t.Fatalf("apply v%d migration: %v", i+1, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 10`); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	seed := `
INSERT INTO users (id, username, password_hash, role, is_active) VALUES (1, 'admin', 'h', 'admin', 1);
INSERT INTO stream_keys (id, user_id, app_name, stream_key, title, is_enabled, record_enabled) VALUES
  (1, 1, 'live', 'sk_one', 'One', 1, 1);
INSERT INTO relay_targets (id, user_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time) VALUES
  (10, 1, 'youtube', 'Shared', 'rtmp://a.rtmp.youtube.com/live2', 'sec', 1, 0);
INSERT INTO stream_key_relays (stream_key_id, relay_target_id, is_enabled) VALUES (1, 10, 1);
`
	if _, err := raw.Exec(seed); err != nil {
		t.Fatalf("seed v10 rows: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer d.Close()
	var version int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d err=%v, want %d", version, err, len(migrations))
	}
	if plans, err := d.ListRelayPlanOverrides(ctx, 1); err != nil || len(plans) != 0 {
		t.Fatalf("plans on migrated db = %v err=%v", plans, err)
	}
	if _, err := d.ApplyRelayPlan(ctx, 1, []RelayPlanEntry{{RelayID: 10, Enabled: false}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan after migration: %v", err)
	}
	plans, err := d.ListRelayPlanOverrides(ctx, 1)
	if err != nil || len(plans) != 1 || plans[10] {
		t.Fatalf("plans after apply = %v err=%v", plans, err)
	}
	// The composite foreign key targets the primary key of stream_key_relays
	// and cascades on unbind.
	if _, err := d.sql.Exec(`DELETE FROM stream_key_relays WHERE stream_key_id = 1 AND relay_target_id = 10`); err != nil {
		t.Fatalf("delete binding: %v", err)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, 1); len(plans) != 0 {
		t.Fatalf("plans after cascade = %v", plans)
	}
}

func TestRelayPlanOverrideSnapshotRestore(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k1, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-snap-1", "One", true, false)
	k2, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-snap-2", "Two", true, false)
	relay, err := d.CreateRelayTarget(ctx, &RelayTarget{UserID: u.ID, Platform: "youtube", Name: "Snap", RTMPURL: "rtmp://a.rtmp.youtube.com/live2", StreamSecret: "s", IsEnabled: true})
	if err != nil {
		t.Fatalf("CreateRelayTarget: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k1.ID, relay.ID); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if _, ok, err := d.GetRelayPlanOverride(ctx, k1.ID, relay.ID); err != nil || ok {
		t.Fatalf("initial GetRelayPlanOverride = ok %v err %v, want none", ok, err)
	}
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{{RelayID: relay.ID, Enabled: false}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan: %v", err)
	}
	if v, ok, err := d.GetRelayPlanOverride(ctx, k1.ID, relay.ID); err != nil || !ok || v {
		t.Fatalf("GetRelayPlanOverride = (%v, %v, %v), want (false, true, nil)", v, ok, err)
	}
	// Switching the persistent default to the plan's value removes the redundant
	// row; the snapshot helpers restore it for a config-import rollback.
	if err := d.SetRelayBindingEnabled(ctx, relay.ID, k1.ID, false); err != nil {
		t.Fatalf("SetRelayBindingEnabled: %v", err)
	}
	if _, ok, _ := d.GetRelayPlanOverride(ctx, k1.ID, relay.ID); ok {
		t.Fatal("redundant plan row survived default switch")
	}
	if err := d.RestoreRelayPlanOverride(ctx, k1.ID, relay.ID, false); err != nil {
		t.Fatalf("RestoreRelayPlanOverride: %v", err)
	}
	if v, ok, err := d.GetRelayPlanOverride(ctx, k1.ID, relay.ID); err != nil || !ok || v {
		t.Fatalf("restored GetRelayPlanOverride = (%v, %v, %v), want (false, true, nil)", v, ok, err)
	}
	// The k2 binding is untouched by the restore.
	if _, ok, _ := d.GetRelayPlanOverride(ctx, k2.ID, relay.ID); ok {
		t.Fatal("plan override leaked into another key")
	}
}

func TestCancelRelayPlanLifecycle(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k1, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-cancel-1", "One", true, false)
	k2, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-cancel-2", "Two", true, false)
	r1, err := d.CreateRelayTarget(ctx, &RelayTarget{UserID: u.ID, Platform: "youtube", Name: "One", RTMPURL: "rtmp://a.rtmp.youtube.com/live2", StreamSecret: "s1", IsEnabled: true})
	if err != nil {
		t.Fatalf("CreateRelayTarget r1: %v", err)
	}
	r2, err := d.CreateRelayTarget(ctx, &RelayTarget{UserID: u.ID, Platform: "twitch", Name: "Two", RTMPURL: "rtmp://live.twitch.tv/app", StreamSecret: "s2", IsEnabled: true})
	if err != nil {
		t.Fatalf("CreateRelayTarget r2: %v", err)
	}
	for _, pair := range [][2]int64{{k1.ID, r1.ID}, {k1.ID, r2.ID}, {k2.ID, r2.ID}} {
		if err := d.BindRelayToStreamKey(ctx, pair[0], pair[1]); err != nil {
			t.Fatalf("bind %v: %v", pair, err)
		}
	}
	bindingEnabled := func(keyID, relayID int64) bool {
		t.Helper()
		bindings, err := d.ListRelayBindingsByRelay(ctx, relayID)
		if err != nil {
			t.Fatalf("ListRelayBindingsByRelay %d: %v", relayID, err)
		}
		for _, b := range bindings {
			if b.StreamKeyID == keyID {
				return b.IsEnabled
			}
		}
		t.Fatalf("binding %d->%d not found", keyID, relayID)
		return false
	}
	counts := func(keyID int64) RelayPlanCounts {
		t.Helper()
		m, err := d.ListRelayPlanCounts(ctx)
		if err != nil {
			t.Fatalf("ListRelayPlanCounts: %v", err)
		}
		return m[keyID]
	}

	// Nothing to cancel yet: idempotent zeros.
	if res, err := d.CancelRelayPlan(ctx, k1.ID); err != nil || res.OverridesCleared != 0 || res.DefaultsRestored != 0 {
		t.Fatalf("empty cancel = %+v err=%v", res, err)
	}

	// r1: temporary off against a default-on binding. r2: remembered on against
	// a default-off binding (flips the persistent default, no override).
	if err := d.SetRelayBindingEnabled(ctx, r2.ID, k1.ID, false); err != nil {
		t.Fatalf("SetRelayBindingEnabled r2 off: %v", err)
	}
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{
		{RelayID: r1.ID, Enabled: false},
		{RelayID: r2.ID, Enabled: true, RememberDefault: true},
	}, false); err != nil {
		t.Fatalf("ApplyRelayPlan: %v", err)
	}
	if !bindingEnabled(k1.ID, r2.ID) {
		t.Fatal("remember_default did not flip r2 default on")
	}
	if c := counts(k1.ID); c.PendingOverrides != 1 || c.RevertibleDefaults != 1 {
		t.Fatalf("counts after apply = %+v, want pending=1 revertible=1", c)
	}
	if c := counts(k2.ID); c.PendingOverrides != 0 || c.RevertibleDefaults != 0 {
		t.Fatalf("k2 counts = %+v, want zero", c)
	}

	res, err := d.CancelRelayPlan(ctx, k1.ID)
	if err != nil {
		t.Fatalf("CancelRelayPlan: %v", err)
	}
	if res.OverridesCleared != 1 || res.DefaultsRestored != 1 {
		t.Fatalf("cancel result = %+v, want cleared=1 restored=1", res)
	}
	if plans, _ := d.ListRelayPlanOverrides(ctx, k1.ID); len(plans) != 0 {
		t.Fatalf("pending overrides after cancel = %v", plans)
	}
	if !bindingEnabled(k1.ID, r1.ID) {
		t.Fatal("r1 default changed by cancel")
	}
	if bindingEnabled(k1.ID, r2.ID) {
		t.Fatal("r2 default was not restored to off")
	}
	if c := counts(k1.ID); c.PendingOverrides != 0 || c.RevertibleDefaults != 0 {
		t.Fatalf("counts after cancel = %+v, want zero", c)
	}
	if res, err := d.CancelRelayPlan(ctx, k1.ID); err != nil || res.OverridesCleared != 0 || res.DefaultsRestored != 0 {
		t.Fatalf("second cancel = %+v err=%v, want zeros", res, err)
	}

	// An apply that does not change the default keeps an existing undo record:
	// remember on flips r2 off->on; repeating the same choice leaves the record
	// so cancel still restores off.
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{{RelayID: r2.ID, Enabled: true, RememberDefault: true}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan first flip: %v", err)
	}
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{{RelayID: r2.ID, Enabled: true, RememberDefault: true}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan same default: %v", err)
	}
	if c := counts(k1.ID); c.RevertibleDefaults != 1 {
		t.Fatalf("revertible after repeated remember = %+v, want 1", c)
	}
	if res, err := d.CancelRelayPlan(ctx, k1.ID); err != nil || res.DefaultsRestored != 1 || bindingEnabled(k1.ID, r2.ID) {
		t.Fatalf("cancel after repeated remember = %+v err=%v binding=%v", res, err, bindingEnabled(k1.ID, r2.ID))
	}

	// A later apply that changes the default again replaces the record (cancel
	// reverts the last change only).
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{{RelayID: r2.ID, Enabled: true, RememberDefault: true}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan flip on: %v", err)
	}
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{{RelayID: r2.ID, Enabled: false, RememberDefault: true}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan flip off: %v", err)
	}
	if bindingEnabled(k1.ID, r2.ID) {
		t.Fatal("second flip did not set r2 default off")
	}
	if res, err := d.CancelRelayPlan(ctx, k1.ID); err != nil || res.DefaultsRestored != 1 || !bindingEnabled(k1.ID, r2.ID) {
		t.Fatalf("cancel after second flip = %+v err=%v binding=%v, want restored on", res, err, bindingEnabled(k1.ID, r2.ID))
	}

	// A manual default change owns the default: the undo record is dropped and
	// cancel leaves the manual value alone.
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{{RelayID: r2.ID, Enabled: false, RememberDefault: true}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan remember off: %v", err)
	}
	if c := counts(k1.ID); c.RevertibleDefaults != 1 {
		t.Fatalf("revertible before manual toggle = %+v, want 1", c)
	}
	// An idempotent PUT writing the value already stored is not a manual change:
	// it must keep the undo record.
	if err := d.SetRelayBindingEnabled(ctx, r2.ID, k1.ID, false); err != nil {
		t.Fatalf("idempotent SetRelayBindingEnabled: %v", err)
	}
	if c := counts(k1.ID); c.RevertibleDefaults != 1 {
		t.Fatalf("revertible after idempotent PUT = %+v, want 1", c)
	}
	if err := d.SetRelayBindingEnabled(ctx, r2.ID, k1.ID, true); err != nil {
		t.Fatalf("manual SetRelayBindingEnabled: %v", err)
	}
	if c := counts(k1.ID); c.RevertibleDefaults != 0 {
		t.Fatalf("revertible after manual toggle = %+v, want 0", c)
	}
	if res, err := d.CancelRelayPlan(ctx, k1.ID); err != nil || res.DefaultsRestored != 0 || !bindingEnabled(k1.ID, r2.ID) {
		t.Fatalf("cancel after manual toggle = %+v err=%v binding=%v", res, err, bindingEnabled(k1.ID, r2.ID))
	}

	// A default changed outside SetRelayBindingEnabled (e.g. a raw update) no
	// longer equals the applied value, so cancel must not overwrite it.
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{{RelayID: r2.ID, Enabled: false, RememberDefault: true}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan remember off again: %v", err)
	}
	if _, err := d.sql.Exec(`UPDATE stream_key_relays SET is_enabled = 1 WHERE stream_key_id = ? AND relay_target_id = ?`, k1.ID, r2.ID); err != nil {
		t.Fatalf("raw default update: %v", err)
	}
	if c := counts(k1.ID); c.RevertibleDefaults != 0 {
		t.Fatalf("revertible after raw default change = %+v, want 0", c)
	}
	if res, err := d.CancelRelayPlan(ctx, k1.ID); err != nil || res.DefaultsRestored != 0 || !bindingEnabled(k1.ID, r2.ID) {
		t.Fatalf("cancel after raw default change = %+v err=%v binding=%v", res, err, bindingEnabled(k1.ID, r2.ID))
	}

	// Unbinding cascades the undo record; cancel reports nothing to restore.
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{{RelayID: r2.ID, Enabled: false, RememberDefault: true}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan before unbind: %v", err)
	}
	if c := counts(k1.ID); c.RevertibleDefaults != 1 {
		t.Fatalf("revertible before unbind = %+v, want 1", c)
	}
	if err := d.UnbindRelayFromStreamKey(ctx, k1.ID, r2.ID); err != nil {
		t.Fatalf("unbind: %v", err)
	}
	if c := counts(k1.ID); c.RevertibleDefaults != 0 {
		t.Fatalf("revertible after unbind = %+v, want 0", c)
	}
	// k2's binding on r2 is unaffected.
	if !bindingEnabled(k2.ID, r2.ID) {
		t.Fatal("k2 default changed by k1 plan cancel lifecycle")
	}
}

func TestMigrationV11ToV12RelayPlanUndo(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v11.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	for i := 0; i < 11; i++ {
		if _, err := raw.Exec(migrations[i]); err != nil {
			t.Fatalf("apply v%d migration: %v", i+1, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 11`); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	seed := `
INSERT INTO users (id, username, password_hash, role, is_active) VALUES (1, 'admin', 'h', 'admin', 1);
INSERT INTO stream_keys (id, user_id, app_name, stream_key, title, is_enabled, record_enabled) VALUES
  (1, 1, 'live', 'sk_one', 'One', 1, 1);
INSERT INTO relay_targets (id, user_id, platform, name, rtmp_url, stream_secret, is_enabled, is_one_time) VALUES
  (10, 1, 'youtube', 'Shared', 'rtmp://a.rtmp.youtube.com/live2', 'sec', 1, 0);
INSERT INTO stream_key_relays (stream_key_id, relay_target_id, is_enabled) VALUES (1, 10, 1);
`
	if _, err := raw.Exec(seed); err != nil {
		t.Fatalf("seed v11 rows: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer d.Close()
	var version int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d err=%v, want %d", version, err, len(migrations))
	}
	if _, err := d.ApplyRelayPlan(ctx, 1, []RelayPlanEntry{{RelayID: 10, Enabled: false, RememberDefault: true}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan after migration: %v", err)
	}
	counts, err := d.ListRelayPlanCounts(ctx)
	if err != nil || counts[1].RevertibleDefaults != 1 {
		t.Fatalf("counts on migrated db = %+v err=%v, want revertible=1", counts, err)
	}
	res, err := d.CancelRelayPlan(ctx, 1)
	if err != nil || res.DefaultsRestored != 1 {
		t.Fatalf("CancelRelayPlan after migration = %+v err=%v, want restored=1", res, err)
	}
	bindings, err := d.ListRelayBindingsByRelay(ctx, 10)
	if err != nil || len(bindings) != 1 || !bindings[0].IsEnabled {
		t.Fatalf("bindings after cancel = %+v err=%v, want enabled", bindings, err)
	}
}

func TestRelayPlanUndoSnapshotRestore(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-undo-1", "Undo", true, false)
	r, err := d.CreateRelayTarget(ctx, &RelayTarget{UserID: u.ID, Platform: "youtube", Name: "YT", RTMPURL: "rtmp://a.rtmp.youtube.com/live2", StreamSecret: "s", IsEnabled: true})
	if err != nil {
		t.Fatalf("CreateRelayTarget: %v", err)
	}
	if err := d.BindRelayToStreamKey(ctx, k.ID, r.ID); err != nil {
		t.Fatalf("bind: %v", err)
	}
	counts := func() RelayPlanCounts {
		t.Helper()
		m, err := d.ListRelayPlanCounts(ctx)
		if err != nil {
			t.Fatalf("ListRelayPlanCounts: %v", err)
		}
		return m[k.ID]
	}
	// Wizard applies remember_default on->off: undo record {prev:on,new:off}.
	if _, err := d.ApplyRelayPlan(ctx, k.ID, []RelayPlanEntry{{RelayID: r.ID, Enabled: false, RememberDefault: true}}, false); err != nil {
		t.Fatalf("ApplyRelayPlan: %v", err)
	}
	if c := counts(); c.RevertibleDefaults != 1 {
		t.Fatalf("revertible after apply = %+v, want 1", c)
	}
	rec, ok, err := d.GetRelayPlanUndo(ctx, k.ID, r.ID)
	if err != nil || !ok || !rec.PrevDefault || rec.NewDefault {
		t.Fatalf("GetRelayPlanUndo = (%+v, %v, %v), want {prev:true,new:false}, true", rec, ok, err)
	}
	if _, ok, err := d.GetRelayPlanUndo(context.Background(), k.ID, 999999); err != nil || ok {
		t.Fatalf("GetRelayPlanUndo missing binding = (%v, %v), want (false, nil)", ok, err)
	}
	// Manual change consumes the record; a rollback rebuilds it from the snapshot.
	if err := d.SetRelayBindingEnabled(ctx, r.ID, k.ID, true); err != nil {
		t.Fatalf("SetRelayBindingEnabled: %v", err)
	}
	if c := counts(); c.RevertibleDefaults != 0 {
		t.Fatalf("revertible after manual change = %+v, want 0", c)
	}
	// Rollback sequence: put the binding value back to the applied value, then
	// rebuild the consumed record; the default is revertible again.
	if err := d.SetRelayBindingEnabled(ctx, r.ID, k.ID, false); err != nil {
		t.Fatalf("SetRelayBindingEnabled restore default: %v", err)
	}
	if err := d.RestoreRelayPlanUndo(ctx, k.ID, r.ID, rec); err != nil {
		t.Fatalf("RestoreRelayPlanUndo: %v", err)
	}
	if c := counts(); c.RevertibleDefaults != 1 {
		t.Fatalf("revertible after restore = %+v, want 1", c)
	}
	res, err := d.CancelRelayPlan(ctx, k.ID)
	if err != nil || res.DefaultsRestored != 1 {
		t.Fatalf("CancelRelayPlan after restore = %+v err=%v, want restored=1", res, err)
	}
	bindings, err := d.ListRelayBindingsByRelay(ctx, r.ID)
	if err != nil || len(bindings) != 1 || !bindings[0].IsEnabled {
		t.Fatalf("binding after cancel = %+v err=%v, want enabled", bindings, err)
	}
}

func TestListRelayPlanUndoAndCounts(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	k1, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-undo-1", "One", true, false)
	k2, _ := d.CreateStreamKey(ctx, u.ID, "live", "key-undo-2", "Two", true, false)
	mkRelay := func(name, platform, url string) *RelayTarget {
		t.Helper()
		r, err := d.CreateRelayTarget(ctx, &RelayTarget{UserID: u.ID, Platform: platform, Name: name, RTMPURL: url, StreamSecret: "s", IsEnabled: true})
		if err != nil {
			t.Fatalf("CreateRelayTarget %s: %v", name, err)
		}
		return r
	}
	r1 := mkRelay("One", "youtube", "rtmp://a.rtmp.youtube.com/live2")
	r2 := mkRelay("Two", "twitch", "rtmp://live.twitch.tv/app")
	r3 := mkRelay("Three", "bilibili", "rtmp://live.bilibili.com/live")
	for _, r := range []*RelayTarget{r1, r2, r3} {
		if err := d.BindRelayToStreamKey(ctx, k1.ID, r.ID); err != nil {
			t.Fatalf("bind %d: %v", r.ID, err)
		}
	}

	// Nothing applied yet: empty undo map and zero counts.
	if undo, err := d.ListRelayPlanUndo(ctx, k1.ID); err != nil || len(undo) != 0 {
		t.Fatalf("ListRelayPlanUndo empty = %v err=%v", undo, err)
	}
	if c, err := d.GetRelayPlanCounts(ctx, k1.ID); err != nil || c.PendingOverrides != 0 || c.RevertibleDefaults != 0 {
		t.Fatalf("GetRelayPlanCounts empty = %+v err=%v", c, err)
	}

	// r1: temporary off override (default stays on, no undo row).
	// r2: remembered off (default flips on->off, revertible to on).
	// r3: remembered off, then manually switched back on (undo row consumed).
	if _, err := d.ApplyRelayPlan(ctx, k1.ID, []RelayPlanEntry{
		{RelayID: r1.ID, Enabled: false},
		{RelayID: r2.ID, Enabled: false, RememberDefault: true},
		{RelayID: r3.ID, Enabled: false, RememberDefault: true},
	}, false); err != nil {
		t.Fatalf("ApplyRelayPlan: %v", err)
	}
	if err := d.SetRelayBindingEnabled(ctx, r3.ID, k1.ID, true); err != nil {
		t.Fatalf("manual toggle r3: %v", err)
	}

	undo, err := d.ListRelayPlanUndo(ctx, k1.ID)
	if err != nil {
		t.Fatalf("ListRelayPlanUndo: %v", err)
	}
	if len(undo) != 1 || !undo[r2.ID] {
		t.Fatalf("ListRelayPlanUndo = %v, want {%d:true}", undo, r2.ID)
	}
	if _, ok := undo[r1.ID]; ok {
		t.Fatalf("r1 has no undo row but appeared in undo map: %v", undo)
	}
	if got, err := d.GetRelayPlanCounts(ctx, k1.ID); err != nil || got.PendingOverrides != 1 || got.RevertibleDefaults != 1 {
		t.Fatalf("GetRelayPlanCounts = %+v err=%v, want pending=1 revertible=1", got, err)
	}
	if got, err := d.GetRelayPlanCounts(ctx, k2.ID); err != nil || got.PendingOverrides != 0 || got.RevertibleDefaults != 0 {
		t.Fatalf("GetRelayPlanCounts(k2) = %+v err=%v, want zero", got, err)
	}
	if undo2, err := d.ListRelayPlanUndo(ctx, k2.ID); err != nil || len(undo2) != 0 {
		t.Fatalf("ListRelayPlanUndo(k2) = %v err=%v, want empty", undo2, err)
	}

	// A raw default change makes the record non-revertible: both helpers agree.
	if _, err := d.sql.Exec(`UPDATE stream_key_relays SET is_enabled = 1 WHERE stream_key_id = ? AND relay_target_id = ?`, k1.ID, r2.ID); err != nil {
		t.Fatalf("raw default update: %v", err)
	}
	if undo, err := d.ListRelayPlanUndo(ctx, k1.ID); err != nil || len(undo) != 0 {
		t.Fatalf("ListRelayPlanUndo after raw change = %v err=%v, want empty", undo, err)
	}
	if got, err := d.GetRelayPlanCounts(ctx, k1.ID); err != nil || got.PendingOverrides != 1 || got.RevertibleDefaults != 0 {
		t.Fatalf("GetRelayPlanCounts after raw change = %+v err=%v, want pending=1 revertible=0", got, err)
	}
}
