package rtmp

import (
	"testing"
	"time"
)

func boolPtr(v bool) *bool { return &v }

func TestSharedTargetBindingSwitchAndLiveOverride(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1, k2 int64 = 61, 201, 202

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

	// Persistent per-key switch off for the owner: the standby key is promoted.
	off1 := sharedTargetCfg(targetID, k1, plat, 0)
	off1.BindingDisabled = true
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {off1},
		k2: {sharedTargetCfg(targetID, k2, plat, 0)},
	})
	waitFor(t, 3*time.Second, "k2 promoted when k1 binding switches off", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected && len(mgr.Snapshot(k1)) == 0
	})
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey = %d, want %d", got, k2)
	}
	recvStream(t, plat.starts, 3*time.Second, "platform publish from promoted k2")
	expectNoPublish(t, plat, 200*time.Millisecond)

	// Switching the other key off and the first back on elects k1 again.
	off2 := sharedTargetCfg(targetID, k2, plat, 0)
	off2.BindingDisabled = true
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {sharedTargetCfg(targetID, k1, plat, 0)},
		k2: {off2},
	})
	waitFor(t, 3*time.Second, "k1 elected after switching k2 off", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected && len(mgr.Snapshot(k2)) == 0
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from k1 after switches")

	// Live override off on the owner makes it ineligible; when the other key is
	// also persistently off nothing publishes at all.
	if !mgr.SetLiveOverride(k1, targetID, boolPtr(false)) {
		t.Fatal("SetLiveOverride(k1, false) returned false for a live bound session")
	}
	waitFor(t, 2*time.Second, "no owner with k1 override off and k2 binding off", func() bool {
		return len(mgr.Snapshot(k1)) == 0 && len(mgr.Snapshot(k2)) == 0 && mgr.ActiveStreamKey(targetID) == 0
	})
	expectNoPublish(t, plat, 300*time.Millisecond)
	if v, ok := mgr.LiveOverride(k1, targetID); !ok || v {
		t.Fatalf("LiveOverride(k1) = (%v, %v), want (false, true)", v, ok)
	}
	if ov := mgr.LiveOverrides(k1); len(ov) != 1 || ov[targetID] {
		t.Fatalf("LiveOverrides(k1) = %v, want {%d:false}", ov, targetID)
	}

	// Temporary override on for a persistently-off standby key lets it push
	// for this broadcast without touching the binding.
	if !mgr.SetLiveOverride(k2, targetID, boolPtr(true)) {
		t.Fatal("SetLiveOverride(k2, true) returned false for a live bound session")
	}
	waitFor(t, 3*time.Second, "k2 connected through live override on", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected && len(mgr.Snapshot(k1)) == 0
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from k2 override on")
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey with override on = %d, want %d", got, k2)
	}

	// Clearing the override returns k2 to its persistent (off) binding state.
	if !mgr.SetLiveOverride(k2, targetID, nil) {
		t.Fatal("SetLiveOverride(k2, nil) returned false")
	}
	waitFor(t, 2*time.Second, "no owner after clearing k2 override", func() bool {
		return len(mgr.Snapshot(k1)) == 0 && len(mgr.Snapshot(k2)) == 0 && mgr.ActiveStreamKey(targetID) == 0
	})
	if _, ok := mgr.LiveOverride(k2, targetID); ok {
		t.Fatal("LiveOverride(k2) still set after clearing")
	}
	expectNoPublish(t, plat, 250*time.Millisecond)

	// Clear k1's override, switch k2's persistent binding back on, then turn
	// the owner k1 off just for this broadcast: k2 is promoted (hot failover
	// through a temporary switch) and k1 has no worker or standby entry.
	mgr.SetLiveOverride(k1, targetID, nil)
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {sharedTargetCfg(targetID, k1, plat, 0)},
		k2: {sharedTargetCfg(targetID, k2, plat, 0)},
	})
	waitFor(t, 3*time.Second, "k1 owner again, k2 standby", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected &&
			snapshotState(mgr, k2, targetID) == RelayStateStandby
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from k1")
	mgr.SetLiveOverride(k1, targetID, boolPtr(false))
	waitFor(t, 3*time.Second, "k2 promoted when k1 temporarily switched off", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected && len(mgr.Snapshot(k1)) == 0
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from k2 after temporary failover")

	// Clearing k1's override makes it eligible again, but the current owner k2
	// stays sticky; k1 returns to standby.
	mgr.SetLiveOverride(k1, targetID, nil)
	waitFor(t, 2*time.Second, "k1 standby under sticky owner k2", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateStandby &&
			snapshotState(mgr, k2, targetID) == RelayStateConnected
	})
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey after clearing k1 override = %d, want %d", got, k2)
	}

	// The target's global master switch still wins over temporary overrides.
	disabled := sharedTargetCfg(targetID, k1, plat, 0)
	disabled.Enabled = false
	disabled2 := sharedTargetCfg(targetID, k2, plat, 0)
	disabled2.Enabled = false
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: {disabled}, k2: {disabled2}})
	waitFor(t, 2*time.Second, "no owner while globally disabled", func() bool {
		return len(mgr.Snapshot(k1)) == 0 && len(mgr.Snapshot(k2)) == 0 && mgr.ActiveStreamKey(targetID) == 0
	})
	expectNoPublish(t, plat, 200*time.Millisecond)
	mgr.SetLiveOverride(k2, targetID, boolPtr(true))
	time.Sleep(150 * time.Millisecond)
	if got := mgr.ActiveStreamKey(targetID); got != 0 {
		t.Fatalf("ActiveStreamKey with override on but target globally disabled = %d, want 0", got)
	}
	expectNoPublish(t, plat, 250*time.Millisecond)

	// Re-enabling globally elects the earliest-started eligible key (k1); an
	// override only replaces the persistent binding switch, it is not a
	// candidate preference.
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{
		k1: {sharedTargetCfg(targetID, k1, plat, 0)},
		k2: {sharedTargetCfg(targetID, k2, plat, 0)},
	})
	waitFor(t, 3*time.Second, "k1 elected after global re-enable", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected &&
			snapshotState(mgr, k2, targetID) == RelayStateStandby
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish after global re-enable")
	mgr.SetLiveOverride(k2, targetID, nil)

	// A replacement publish of the same key carries its temporary switch over
	// (like ownership), while ending the broadcast clears it.
	mgr.SetLiveOverride(k2, targetID, boolPtr(false))
	if got := snapshotState(mgr, k2, targetID); got != "" {
		t.Fatalf("k2 snapshot with override off = %q, want none", got)
	}
	replacement, replaced := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-two", Title: "Two"}, func() {})
	if replaced != s2 {
		t.Fatalf("Register replacement replaced %p, want %p", replaced, s2)
	}
	mgr.StartStream(replacement, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, 0)} })
	if v, ok := mgr.LiveOverride(k2, targetID); !ok || v {
		t.Fatalf("override after replacement = (%v, %v), want (false, true)", v, ok)
	}
	time.Sleep(150 * time.Millisecond)
	if got := snapshotState(mgr, k2, targetID); got != "" {
		t.Fatalf("k2 snapshot after replacement with override off = %q, want none", got)
	}
	if got := snapshotState(mgr, k1, targetID); got != RelayStateConnected {
		t.Fatalf("k1 state after k2 replacement = %q, want connected", got)
	}
	mgr.StopStream(replacement)
	if _, ok := mgr.LiveOverride(k2, targetID); ok {
		t.Fatal("override survived the end of the broadcast")
	}
	// Unknown target and offline key are rejected.
	if mgr.SetLiveOverride(k2, targetID, boolPtr(true)) {
		t.Fatal("SetLiveOverride succeeded for an offline key")
	}
	if mgr.SetLiveOverride(k1, targetID+999, boolPtr(true)) {
		t.Fatal("SetLiveOverride succeeded for an unbound target")
	}
}

func TestSharedTargetTeardownFirstReplacementKeepsOverride(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1 int64 = 64, 221
	pub := PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}

	// Persistent switch off; the broadcast relays only through a temporary
	// override on.
	offCfg := sharedTargetCfg(targetID, k1, plat, 0)
	offCfg.BindingDisabled = true
	s1, _ := hub.Register(pub, func() {})
	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{offCfg} })
	waitFor(t, 2*time.Second, "k1 ineligible with binding off", func() bool {
		return len(mgr.Snapshot(k1)) == 0 && mgr.ActiveStreamKey(targetID) == 0
	})
	if !mgr.SetLiveOverride(k1, targetID, boolPtr(true)) {
		t.Fatal("SetLiveOverride(k1, true) returned false")
	}
	waitFor(t, 3*time.Second, "k1 connected through override", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish through override")

	// Production replacement ordering: the hub already holds the replacement
	// stream, the old publisher's onPublishEnd tears its session down first and
	// only then does the replacement's StartStream run. The override must be
	// carried over so the replacement keeps relaying.
	replacement, replaced := hub.Register(pub, func() {})
	if replaced != s1 || replacement == s1 {
		t.Fatalf("Register replacement = (%p, %p), want a new stream replacing %p", replacement, replaced, s1)
	}
	mgr.StopStream(s1)
	waitFor(t, 2*time.Second, "no owner in teardown gap", func() bool {
		return len(mgr.Snapshot(k1)) == 0 && mgr.ActiveStreamKey(targetID) == 0
	})
	expectNoPublish(t, plat, 150*time.Millisecond)
	mgr.StartStream(replacement, func() []RelayTargetConfig { return []RelayTargetConfig{offCfg} })
	if v, ok := mgr.LiveOverride(k1, targetID); !ok || !v {
		t.Fatalf("override after teardown-first replacement = (%v, %v), want (true, true)", v, ok)
	}
	waitFor(t, 3*time.Second, "replacement connected via carried override", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected && mgr.ActiveStreamKey(targetID) == k1
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from replacement override")

	// A real end of the broadcast clears the override.
	mgr.StopStream(replacement)
	if _, ok := mgr.LiveOverride(k1, targetID); ok {
		t.Fatal("override survived the end of the broadcast")
	}

	// Inverse: a temporary mute on a persistently enabled key also survives a
	// teardown-first replacement, keeping the target unrouted.
	onCfg := sharedTargetCfg(targetID, k1, plat, 0)
	r2, _ := hub.Register(pub, func() {})
	mgr.StartStream(r2, func() []RelayTargetConfig { return []RelayTargetConfig{onCfg} })
	waitFor(t, 3*time.Second, "fresh broadcast connected", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from fresh broadcast")
	mgr.SetLiveOverride(k1, targetID, boolPtr(false))
	waitFor(t, 2*time.Second, "temporary mute stops the worker", func() bool {
		return len(mgr.Snapshot(k1)) == 0
	})
	r3, replaced2 := hub.Register(pub, func() {})
	if replaced2 != r2 {
		t.Fatalf("Register second replacement replaced %p, want %p", replaced2, r2)
	}
	mgr.StopStream(r2)
	mgr.StartStream(r3, func() []RelayTargetConfig { return []RelayTargetConfig{onCfg} })
	if v, ok := mgr.LiveOverride(k1, targetID); !ok || v {
		t.Fatalf("mute after teardown-first replacement = (%v, %v), want (false, true)", v, ok)
	}
	time.Sleep(200 * time.Millisecond)
	if len(mgr.Snapshot(k1)) != 0 || mgr.ActiveStreamKey(targetID) != 0 {
		t.Fatalf("temporarily muted replacement started a worker: snap=%v active=%d", mgr.Snapshot(k1), mgr.ActiveStreamKey(targetID))
	}
	expectNoPublish(t, plat, 200*time.Millisecond)
	mgr.StopStream(r3)
	if _, ok := mgr.LiveOverride(k1, targetID); ok {
		t.Fatal("override survived the end of the second broadcast")
	}
	hub.KickAll()
}

func TestSharedTargetCandidateRespectsBindingAndOverride(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const targetID, k1, k2 int64 = 63, 211, 212

	s1, _ := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}, func() {})
	s2, _ := hub.Register(PublishInfo{StreamKeyID: k2, UserID: 1, Username: "u", App: "live", StreamKey: "key-two", Title: "Two"}, func() {})
	off1 := sharedTargetCfg(targetID, k1, plat, k1) // k1 is the candidate but bound off
	off1.BindingDisabled = true
	mgr.StartStream(s1, func() []RelayTargetConfig { return []RelayTargetConfig{off1} })
	waitFor(t, 2*time.Second, "k1 live but ineligible", func() bool {
		return len(mgr.Snapshot(k1)) == 0 && mgr.ActiveStreamKey(targetID) == 0
	})
	mgr.StartStream(s2, func() []RelayTargetConfig { return []RelayTargetConfig{sharedTargetCfg(targetID, k2, plat, k1)} })
	waitFor(t, 3*time.Second, "candidate k1 ineligible so k2 owns", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from k2")

	// A temporary override on makes the candidate eligible and it preempts the
	// owner immediately; switching the override off hands the target back.
	mgr.SetLiveOverride(k1, targetID, boolPtr(true))
	waitFor(t, 3*time.Second, "candidate k1 preempts through override", func() bool {
		return snapshotState(mgr, k1, targetID) == RelayStateConnected &&
			snapshotState(mgr, k2, targetID) == RelayStateStandby
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from candidate override")
	if got := mgr.ActiveStreamKey(targetID); got != k1 {
		t.Fatalf("ActiveStreamKey = %d, want candidate %d", got, k1)
	}
	mgr.SetLiveOverride(k1, targetID, boolPtr(false))
	waitFor(t, 3*time.Second, "k2 takes over after candidate override off", func() bool {
		return snapshotState(mgr, k2, targetID) == RelayStateConnected &&
			len(mgr.Snapshot(k1)) == 0
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from k2 after candidate override off")
	if got := mgr.ActiveStreamKey(targetID); got != k2 {
		t.Fatalf("ActiveStreamKey after override off = %d, want %d", got, k2)
	}
}

func TestStartStreamWithPlanAppliesBeforeFirstElection(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const mutedID, forcedID, k1 int64 = 71, 72, 301
	pub := PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}

	// mutedID: persistently enabled but the plan turns it off for this broadcast.
	// forcedID: persistently off but the plan turns it on for this broadcast.
	muted := sharedTargetCfg(mutedID, k1, plat, 0)
	forced := sharedTargetCfg(forcedID, k1, plat, 0)
	forced.BindingDisabled = true
	load := func() []RelayTargetConfig { return []RelayTargetConfig{muted, forced} }

	if mgr.HasSession(k1) {
		t.Fatal("HasSession true before any StartStream")
	}
	s1, _ := hub.Register(pub, func() {})
	started := mgr.StartStreamWithPlan(s1, load, map[int64]bool{mutedID: false, forcedID: true})
	if !started {
		t.Fatal("StartStreamWithPlan returned false for a fresh stream")
	}
	if !mgr.HasSession(k1) {
		t.Fatal("HasSession false after StartStreamWithPlan")
	}
	if v, ok := mgr.LiveOverride(k1, mutedID); !ok || v {
		t.Fatalf("muted override = (%v, %v), want (false, true)", v, ok)
	}
	if v, ok := mgr.LiveOverride(k1, forcedID); !ok || !v {
		t.Fatalf("forced override = (%v, %v), want (true, true)", v, ok)
	}
	// Only the forced target ever publishes; the muted target must not connect
	// even briefly (the plan is merged before the first election).
	waitFor(t, 3*time.Second, "forced target connected", func() bool {
		return snapshotState(mgr, k1, forcedID) == RelayStateConnected && mgr.ActiveStreamKey(forcedID) == k1
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish for the forced target")
	time.Sleep(200 * time.Millisecond)
	if got := snapshotState(mgr, k1, mutedID); got != "" {
		t.Fatalf("muted target snapshot = %q, want none", got)
	}
	if got := mgr.ActiveStreamKey(mutedID); got != 0 {
		t.Fatalf("muted target active key = %d, want 0", got)
	}
	expectNoPublish(t, plat, 250*time.Millisecond)

	// A second StartStream call for the same live stream is a no-op and reports
	// false so the caller does not treat the plan as consumed again.
	if mgr.StartStreamWithPlan(s1, load, map[int64]bool{forcedID: false}) {
		t.Fatal("StartStreamWithPlan on existing session returned true")
	}
	if v, ok := mgr.LiveOverride(k1, forcedID); !ok || !v {
		t.Fatalf("existing session override mutated by second StartStreamWithPlan: (%v, %v)", v, ok)
	}

	// A stale stream (already replaced in the hub) is rejected and reports false.
	stale, _ := hub.Register(PublishInfo{StreamKeyID: 302, UserID: 1, Username: "u", App: "live", StreamKey: "key-stale", Title: "Stale"}, func() {})
	current, _ := hub.Register(PublishInfo{StreamKeyID: 302, UserID: 1, Username: "u", App: "live", StreamKey: "key-stale", Title: "Stale"}, func() {})
	if mgr.StartStreamWithPlan(stale, nil, nil) {
		t.Fatal("StartStreamWithPlan installed a stale stream")
	}
	if mgr.HasSession(302) {
		t.Fatal("HasSession true for the rejected stale stream")
	}
	mgr.StopStream(s1)
	waitFor(t, 2*time.Second, "session cleared after StopStream", func() bool { return !mgr.HasSession(k1) })
	_ = current

	// Replacement ordering: the teardown-first stash carries a live override
	// over and it wins over the plan for the same target.
	const carriedID, plannedID, k3 int64 = 73, 74, 303
	pub3 := PublishInfo{StreamKeyID: k3, UserID: 1, Username: "u", App: "live", StreamKey: "key-three", Title: "Three"}
	offCfg := sharedTargetCfg(carriedID, k3, plat, 0)
	offCfg.BindingDisabled = true
	onCfg := sharedTargetCfg(plannedID, k3, plat, 0)
	r1, _ := hub.Register(pub3, func() {})
	if !mgr.StartStreamWithPlan(r1, func() []RelayTargetConfig { return []RelayTargetConfig{offCfg} }, nil) {
		t.Fatal("StartStreamWithPlan r1 returned false")
	}
	if !mgr.SetLiveOverrides(k3, map[int64]*bool{carriedID: boolPtr(true)}) {
		t.Fatal("SetLiveOverrides returned false")
	}
	// SetLiveOverrides only updates the map; the caller follows with a sync
	// (the API handler does this via syncRelaysForKeys).
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k3: {offCfg}})
	waitFor(t, 3*time.Second, "r1 connected through live override", func() bool {
		return snapshotState(mgr, k3, carriedID) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from r1")
	r2, replaced3 := hub.Register(pub3, func() {})
	if replaced3 != r1 {
		t.Fatalf("Register replacement replaced %p, want %p", replaced3, r1)
	}
	mgr.StopStream(r1)
	// Even if a plan says the carried target is off, the carried live override
	// from the same broadcast wins.
	if !mgr.StartStreamWithPlan(r2, func() []RelayTargetConfig { return []RelayTargetConfig{offCfg, onCfg} }, map[int64]bool{carriedID: false, plannedID: true}) {
		t.Fatal("StartStreamWithPlan r2 returned false")
	}
	if v, ok := mgr.LiveOverride(k3, carriedID); !ok || !v {
		t.Fatalf("carried override after replacement = (%v, %v), want (true, true)", v, ok)
	}
	if v, ok := mgr.LiveOverride(k3, plannedID); !ok || !v {
		t.Fatalf("plan override on replacement = (%v, %v), want (true, true)", v, ok)
	}
	mgr.StopStream(r2)
	hub.KickAll()
}

func TestSetLiveOverridesAndHasSession(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const t1, t2, t3, k1, k2 int64 = 81, 82, 83, 311, 312
	pub := PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-one", Title: "One"}
	s1, _ := hub.Register(pub, func() {})
	load := func() []RelayTargetConfig {
		a := sharedTargetCfg(t1, k1, plat, 0)
		b := sharedTargetCfg(t2, k1, plat, 0)
		b.BindingDisabled = true
		return []RelayTargetConfig{a, b}
	}
	mgr.StartStream(s1, load)
	waitFor(t, 3*time.Second, "t1 connected", func() bool { return snapshotState(mgr, k1, t1) == RelayStateConnected })
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t1")

	// Batch set: one target muted, one target forced on (hot switch), in one
	// call and without reconciling by itself until the caller syncs.
	if !mgr.SetLiveOverrides(k1, map[int64]*bool{t1: boolPtr(false), t2: boolPtr(true)}) {
		t.Fatal("SetLiveOverrides returned false for bound targets")
	}
	if v, ok := mgr.LiveOverride(k1, t1); !ok || v {
		t.Fatalf("LiveOverride(t1) = (%v, %v), want (false, true)", v, ok)
	}
	if v, ok := mgr.LiveOverride(k1, t2); !ok || !v {
		t.Fatalf("LiveOverride(t2) = (%v, %v), want (true, true)", v, ok)
	}
	// SetLiveOverrides does not reconcile on its own (the handler follows with
	// one batch sync); the previous worker keeps running until then.
	time.Sleep(150 * time.Millisecond)
	if got := snapshotState(mgr, k1, t1); got != RelayStateConnected {
		t.Fatalf("t1 state before sync = %q, want connected (no reconcile in SetLiveOverrides)", got)
	}
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: load()})
	waitFor(t, 3*time.Second, "t1 stopped and t2 connected after sync", func() bool {
		return snapshotState(mgr, k1, t1) == "" && snapshotState(mgr, k1, t2) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t2")
	expectNoPublish(t, plat, 200*time.Millisecond)

	// Clearing overrides with nil restores the persistent switches after sync.
	if !mgr.SetLiveOverrides(k1, map[int64]*bool{t1: nil, t2: nil}) {
		t.Fatal("SetLiveOverrides clear returned false")
	}
	if ov := mgr.LiveOverrides(k1); len(ov) != 0 {
		t.Fatalf("LiveOverrides after clear = %v, want empty", ov)
	}
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: load()})
	waitFor(t, 3*time.Second, "t1 back on default, t2 off by default", func() bool {
		return snapshotState(mgr, k1, t1) == RelayStateConnected && snapshotState(mgr, k1, t2) == ""
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t1 after clear")

	// Unknown target rejects the whole batch without partial application.
	if mgr.SetLiveOverrides(k1, map[int64]*bool{t1: boolPtr(false), t3: boolPtr(true)}) {
		t.Fatal("SetLiveOverrides accepted an unbound target")
	}
	if v, ok := mgr.LiveOverride(k1, t1); ok && !v {
		t.Fatalf("partial SetLiveOverrides applied to t1: (%v, %v)", v, ok)
	}
	if _, ok := mgr.LiveOverride(k1, t3); ok {
		t.Fatal("unbound target override stored")
	}
	// Offline key rejected.
	if mgr.SetLiveOverrides(k2, map[int64]*bool{t1: boolPtr(true)}) {
		t.Fatal("SetLiveOverrides succeeded for an offline key")
	}
	if mgr.HasSession(k2) {
		t.Fatal("HasSession true for an offline key")
	}

	mgr.StopStream(s1)
	if mgr.HasSession(k1) {
		t.Fatal("HasSession true after StopStream")
	}
	hub.KickAll()
}

func TestClearLiveOverrides(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const t1, t2, k1, k2 int64 = 91, 92, 321, 322
	pub := PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-clear", Title: "Clear"}
	s1, _ := hub.Register(pub, func() {})
	// t1 default off (temporary on), t2 default on (temporary off).
	load := func() []RelayTargetConfig {
		a := sharedTargetCfg(t1, k1, plat, 0)
		a.BindingDisabled = true
		b := sharedTargetCfg(t2, k1, plat, 0)
		return []RelayTargetConfig{a, b}
	}
	mgr.StartStream(s1, load)
	waitFor(t, 3*time.Second, "t2 connected on default", func() bool {
		return snapshotState(mgr, k1, t2) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t2")

	// Offline key has nothing to clear.
	if n, ok := mgr.ClearLiveOverrides(k2); n != 0 || ok {
		t.Fatalf("ClearLiveOverrides offline = (%d, %v), want (0, false)", n, ok)
	}
	if !mgr.SetLiveOverrides(k1, map[int64]*bool{t1: boolPtr(true), t2: boolPtr(false)}) {
		t.Fatal("SetLiveOverrides returned false for bound targets")
	}
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: load()})
	waitFor(t, 3*time.Second, "t1 forced on, t2 forced off", func() bool {
		return snapshotState(mgr, k1, t1) == RelayStateConnected && snapshotState(mgr, k1, t2) == ""
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t1")

	// Clearing removes every override without reconciling on its own; the
	// previous workers keep running until the caller syncs.
	n, ok := mgr.ClearLiveOverrides(k1)
	if !ok || n != 2 {
		t.Fatalf("ClearLiveOverrides = (%d, %v), want (2, true)", n, ok)
	}
	if ov := mgr.LiveOverrides(k1); len(ov) != 0 {
		t.Fatalf("LiveOverrides after clear = %v, want empty", ov)
	}
	time.Sleep(150 * time.Millisecond)
	if got := snapshotState(mgr, k1, t1); got != RelayStateConnected {
		t.Fatalf("t1 state before sync = %q, want connected (no reconcile in ClearLiveOverrides)", got)
	}
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: load()})
	waitFor(t, 3*time.Second, "t1 back off on default, t2 back on default", func() bool {
		return snapshotState(mgr, k1, t1) == "" && snapshotState(mgr, k1, t2) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t2 after clear")
	if n, ok := mgr.ClearLiveOverrides(k1); n != 0 || !ok {
		t.Fatalf("second ClearLiveOverrides = (%d, %v), want (0, true)", n, ok)
	}

	// Overrides parked for a replacement publish are cleared too: a replacement
	// stream registered before the old session stops must not resurrect them.
	if !mgr.SetLiveOverrides(k1, map[int64]*bool{t1: boolPtr(true), t2: boolPtr(false)}) {
		t.Fatal("SetLiveOverrides before replacement returned false")
	}
	replacement, replaced := hub.Register(PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-clear", Title: "Clear"}, func() {})
	if replaced != s1 || replacement == s1 {
		t.Fatalf("Register replacement = (%p, %p), want a new stream replacing %p", replacement, replaced, s1)
	}
	mgr.StopStream(s1) // parks the old session's overrides for the replacement
	// While the replacement stream is registered in the hub and the reclaim
	// window is open, the parked switches are still reported as live overrides.
	if ov := mgr.LiveOverrides(k1); len(ov) != 2 || !ov[t1] || ov[t2] {
		t.Fatalf("LiveOverrides parked for replacement = %v, want {%d:true %d:false}", ov, t1, t2)
	}
	if n, ok := mgr.ClearLiveOverrides(k1); n != 2 || ok {
		t.Fatalf("ClearLiveOverrides parked = (%d, %v), want (2, false)", n, ok)
	}
	mgr.StartStream(replacement, load)
	waitFor(t, 3*time.Second, "replacement follows persistent defaults", func() bool {
		return snapshotState(mgr, k1, t1) == "" && snapshotState(mgr, k1, t2) == RelayStateConnected
	})
	if ov := mgr.LiveOverrides(k1); len(ov) != 0 {
		t.Fatalf("replacement inherited parked overrides: %v", ov)
	}
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t2 after replacement")
	mgr.StopStream(replacement)
	hub.KickAll()
}

func TestClearLiveOverridesParkedReclaimability(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const t1, t2, k1 int64 = 101, 102, 331
	pub := PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-parked", Title: "Parked"}
	s1, _ := hub.Register(pub, func() {})
	load := func() []RelayTargetConfig {
		a := sharedTargetCfg(t1, k1, plat, 0)
		a.BindingDisabled = true // default off: temporary on
		b := sharedTargetCfg(t2, k1, plat, 0)
		return []RelayTargetConfig{a, b}
	}
	mgr.StartStream(s1, load)
	waitFor(t, 3*time.Second, "t2 connected on default", func() bool {
		return snapshotState(mgr, k1, t2) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t2")
	if !mgr.SetLiveOverrides(k1, map[int64]*bool{t1: boolPtr(true), t2: boolPtr(false)}) {
		t.Fatal("SetLiveOverrides returned false for bound targets")
	}
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: load()})
	waitFor(t, 3*time.Second, "t1 forced on, t2 forced off", func() bool {
		return snapshotState(mgr, k1, t1) == RelayStateConnected && snapshotState(mgr, k1, t2) == ""
	})

	// Parked switches older than the reclaim window are no longer in effect:
	// LiveOverrides ignores them and ClearLiveOverrides must not count them, but
	// it still discards the stale entry.
	replacement, _ := hub.Register(pub, func() {})
	mgr.StopStream(s1)
	mgr.mu.Lock()
	parked := mgr.pendingOverrides[k1]
	parked.at = time.Now().Add(-2 * time.Hour)
	mgr.pendingOverrides[k1] = parked
	mgr.mu.Unlock()
	if ov := mgr.LiveOverrides(k1); len(ov) != 0 {
		t.Fatalf("LiveOverrides expired parked = %v, want empty", ov)
	}
	if n, ok := mgr.ClearLiveOverrides(k1); n != 0 || ok {
		t.Fatalf("ClearLiveOverrides expired parked = (%d, %v), want (0, false)", n, ok)
	}
	if _, has := mgr.pendingOverrides[k1]; has {
		t.Fatal("expired parked overrides were not discarded")
	}
	mgr.StartStream(replacement, load)
	waitFor(t, 3*time.Second, "replacement follows persistent defaults", func() bool {
		return snapshotState(mgr, k1, t1) == "" && snapshotState(mgr, k1, t2) == RelayStateConnected
	})
	if ov := mgr.LiveOverrides(k1); len(ov) != 0 {
		t.Fatalf("replacement inherited expired parked overrides: %v", ov)
	}
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t2 after replacement")

	// Parked switches whose replacement stream already left the hub are not in
	// effect either (the hub holds no stream for the key).
	if !mgr.SetLiveOverrides(k1, map[int64]*bool{t1: boolPtr(true)}) {
		t.Fatal("SetLiveOverrides before second replacement returned false")
	}
	replacement2, _ := hub.Register(pub, func() {})
	_ = replacement2
	mgr.StopStream(replacement)
	hub.KickAll()
	if n, ok := mgr.ClearLiveOverrides(k1); n != 0 || ok {
		t.Fatalf("ClearLiveOverrides parked without hub stream = (%d, %v), want (0, false)", n, ok)
	}
	if _, has := mgr.pendingOverrides[k1]; has {
		t.Fatal("parked overrides without hub stream were not discarded")
	}
	mgr.StopAll()
}

func TestClearLiveOverridesForSelective(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const t1, t2, t3, k1 int64 = 111, 112, 113, 341
	pub := PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-for", Title: "For"}
	s1, _ := hub.Register(pub, func() {})
	load := func() []RelayTargetConfig {
		// Distinct secrets keep the three targets on distinct mock-platform
		// streams so all of them can be connected at the same time.
		a := sharedTargetCfg(t1, k1, plat, 0)
		a.StreamSecret = "secret-t1"
		b := sharedTargetCfg(t2, k1, plat, 0)
		b.StreamSecret = "secret-t2"
		c := sharedTargetCfg(t3, k1, plat, 0)
		c.StreamSecret = "secret-t3"
		return []RelayTargetConfig{a, b, c}
	}
	mgr.StartStream(s1, load)
	waitFor(t, 3*time.Second, "t1 and t2 connected", func() bool {
		return snapshotState(mgr, k1, t1) == RelayStateConnected && snapshotState(mgr, k1, t2) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish t1")
	recvStream(t, plat.starts, 3*time.Second, "platform publish t2")

	if !mgr.SetLiveOverrides(k1, map[int64]*bool{t1: boolPtr(false), t2: boolPtr(false)}) {
		t.Fatal("SetLiveOverrides returned false")
	}
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: load()})
	waitFor(t, 3*time.Second, "t1 and t2 temporarily off", func() bool {
		return snapshotState(mgr, k1, t1) == "" && snapshotState(mgr, k1, t2) == "" && snapshotState(mgr, k1, t3) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish t3")

	// Clearing only t1 leaves t2's live override untouched.
	if n := mgr.ClearLiveOverridesFor(k1, []int64{t1}); n != 1 {
		t.Fatalf("ClearLiveOverridesFor(t1) = %d, want 1", n)
	}
	if ov := mgr.LiveOverrides(k1); len(ov) != 1 || ov[t2] {
		t.Fatalf("LiveOverrides after selective clear = %v, want {%d:false}", ov, t2)
	}
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: load()})
	waitFor(t, 3*time.Second, "t1 back on default, t2 still off", func() bool {
		return snapshotState(mgr, k1, t1) == RelayStateConnected && snapshotState(mgr, k1, t2) == ""
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish t1 after selective clear")

	// Parked switches: clearing t1 only keeps t2's parked override for the
	// replacement publish.
	if !mgr.SetLiveOverrides(k1, map[int64]*bool{t1: boolPtr(false), t2: boolPtr(false)}) {
		t.Fatal("SetLiveOverrides before replacement returned false")
	}
	replacement, _ := hub.Register(pub, func() {})
	mgr.StopStream(s1)
	if ov := mgr.LiveOverrides(k1); len(ov) != 2 {
		t.Fatalf("LiveOverrides parked = %v, want 2 entries", ov)
	}
	if n := mgr.ClearLiveOverridesFor(k1, []int64{t1}); n != 1 {
		t.Fatalf("ClearLiveOverridesFor parked t1 = %d, want 1", n)
	}
	if ov := mgr.LiveOverrides(k1); len(ov) != 1 || ov[t2] {
		t.Fatalf("LiveOverrides parked after selective clear = %v, want {%d:false}", ov, t2)
	}
	mgr.StartStream(replacement, load)
	waitFor(t, 3*time.Second, "replacement: t1 default on, t2 parked off", func() bool {
		return snapshotState(mgr, k1, t1) == RelayStateConnected && snapshotState(mgr, k1, t2) == ""
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish t1 after replacement")
	if ov := mgr.LiveOverrides(k1); len(ov) != 1 || ov[t2] {
		t.Fatalf("LiveOverrides on replacement = %v, want {%d:false}", ov, t2)
	}
	// Clearing the remaining t2 override from the live session returns 1.
	if n := mgr.ClearLiveOverridesFor(k1, []int64{t2}); n != 1 {
		t.Fatalf("ClearLiveOverridesFor live t2 = %d, want 1", n)
	}
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: load()})
	waitFor(t, 3*time.Second, "t2 back on default", func() bool {
		return snapshotState(mgr, k1, t2) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish t2 after clear")
	if n := mgr.ClearLiveOverridesFor(k1, nil); n != 0 {
		t.Fatalf("ClearLiveOverridesFor(nil) = %d, want 0", n)
	}
}

func TestSetLiveOverridesAndTargets(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const t1, t2, t3, k1 int64 = 121, 122, 123, 351
	pub := PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-stale", Title: "Stale"}
	s1, _ := hub.Register(pub, func() {})
	staleLoad := func() []RelayTargetConfig {
		// Session started with only t1 (simulates a stale/partial target list).
		a := sharedTargetCfg(t1, k1, plat, 0)
		a.BindingDisabled = true // default off
		return []RelayTargetConfig{a}
	}
	mgr.StartStream(s1, staleLoad)
	waitFor(t, 3*time.Second, "stale session installed", func() bool {
		return mgr.HasSession(k1)
	})
	time.Sleep(100 * time.Millisecond)
	if snaps := mgr.Snapshot(k1); len(snaps) != 0 {
		t.Fatalf("stale session snapshot = %v, want no workers (t1 off by default)", snaps)
	}

	// Applying a live override for a target the stale session does not know yet
	// fails atomically...
	if mgr.SetLiveOverrides(k1, map[int64]*bool{t2: boolPtr(true)}) {
		t.Fatal("SetLiveOverrides accepted a target missing from the stale session")
	}
	// ...but the combined recovery installs the fresh target list and overrides
	// together, so the new target connects through the override and t1 stays off.
	full := []RelayTargetConfig{
		sharedTargetCfg(t1, k1, plat, 0),
		sharedTargetCfg(t2, k1, plat, 0),
	}
	full[1].StreamSecret = "secret-t2"
	if ok := mgr.SetLiveOverridesAndTargets(k1, full, map[int64]*bool{t1: boolPtr(false), t2: boolPtr(true)}); !ok {
		t.Fatal("SetLiveOverridesAndTargets returned false for a live session")
	}
	waitFor(t, 3*time.Second, "t2 connected via override on, t1 switched off", func() bool {
		return snapshotState(mgr, k1, t2) == RelayStateConnected && snapshotState(mgr, k1, t1) == ""
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish from t2")
	if ov := mgr.LiveOverrides(k1); len(ov) != 2 || ov[t1] || !ov[t2] {
		t.Fatalf("LiveOverrides after recovery = %v, want {%d:false %d:true}", ov, t1, t2)
	}

	// An override for a target absent from the new list rejects the whole call
	// without touching the session.
	if mgr.SetLiveOverridesAndTargets(k1, full, map[int64]*bool{t3: boolPtr(true)}) {
		t.Fatal("SetLiveOverridesAndTargets accepted a target absent from targets")
	}
	if ov := mgr.LiveOverrides(k1); len(ov) != 2 || ov[t1] || !ov[t2] {
		t.Fatalf("LiveOverrides changed by rejected recovery = %v", ov)
	}
	// Offline key rejected.
	if mgr.SetLiveOverridesAndTargets(k1+1000, full, nil) {
		t.Fatal("SetLiveOverridesAndTargets succeeded for an offline key")
	}
	mgr.StopStream(s1)
	if mgr.SetLiveOverridesAndTargets(k1, full, map[int64]*bool{t2: boolPtr(true)}) {
		t.Fatal("SetLiveOverridesAndTargets succeeded for a stopped session")
	}
	hub.KickAll()
}

func TestClearLiveOverridesForParkedReclaimability(t *testing.T) {
	hub, mgr, plat := newSharedTargetTestManager(t)
	const t1, t2, k1 int64 = 121, 122, 342
	pub := PublishInfo{StreamKeyID: k1, UserID: 1, Username: "u", App: "live", StreamKey: "key-parked-selective", Title: "Parked Selective"}
	s1, _ := hub.Register(pub, func() {})
	load := func() []RelayTargetConfig {
		a := sharedTargetCfg(t1, k1, plat, 0)
		a.StreamSecret = "secret-p1"
		b := sharedTargetCfg(t2, k1, plat, 0)
		b.StreamSecret = "secret-p2"
		return []RelayTargetConfig{a, b}
	}
	mgr.StartStream(s1, load)
	waitFor(t, 3*time.Second, "t1 and t2 connected", func() bool {
		return snapshotState(mgr, k1, t1) == RelayStateConnected && snapshotState(mgr, k1, t2) == RelayStateConnected
	})
	recvStream(t, plat.starts, 3*time.Second, "platform publish t1")
	recvStream(t, plat.starts, 3*time.Second, "platform publish t2")

	if !mgr.SetLiveOverrides(k1, map[int64]*bool{t1: boolPtr(false), t2: boolPtr(false)}) {
		t.Fatal("SetLiveOverrides returned false")
	}
	mgr.SyncTargetsBatch(map[int64][]RelayTargetConfig{k1: load()})
	waitFor(t, 3*time.Second, "t1 and t2 forced off", func() bool {
		return snapshotState(mgr, k1, t1) == "" && snapshotState(mgr, k1, t2) == ""
	})

	// Parked switches older than the reclaim window are no longer in effect:
	// ClearLiveOverridesFor deletes the listed entry without counting it.
	replacement, _ := hub.Register(pub, func() {})
	_ = replacement
	mgr.StopStream(s1)
	mgr.mu.Lock()
	parked := mgr.pendingOverrides[k1]
	parked.at = time.Now().Add(-2 * time.Hour)
	mgr.pendingOverrides[k1] = parked
	mgr.mu.Unlock()
	if n := mgr.ClearLiveOverridesFor(k1, []int64{t1}); n != 0 {
		t.Fatalf("ClearLiveOverridesFor expired parked t1 = %d, want 0", n)
	}
	mgr.mu.Lock()
	parked = mgr.pendingOverrides[k1]
	_, hasT1 := parked.overrides[t1]
	_, hasT2 := parked.overrides[t2]
	mgr.mu.Unlock()
	if hasT1 || !hasT2 {
		t.Fatalf("parked switches after expired selective clear: t1=%v t2=%v, want t1 removed and t2 kept", hasT1, hasT2)
	}

	// Parked switches without a hub stream for the key are unreclaimable too.
	hub.KickAll()
	if n := mgr.ClearLiveOverridesFor(k1, []int64{t2}); n != 0 {
		t.Fatalf("ClearLiveOverridesFor parked without hub stream = %d, want 0", n)
	}
	if _, has := mgr.pendingOverrides[k1]; has {
		t.Fatal("parked overrides without hub stream were not discarded")
	}
	mgr.StopAll()
}
