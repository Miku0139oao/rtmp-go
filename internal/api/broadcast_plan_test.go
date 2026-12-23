package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

func keyRelaysByID(t *testing.T, e *testEnv, tok string, keyID, relayID int64) map[string]any {
	t.Helper()
	status, m, _ := e.do("GET", "/api/v1/stream-keys/"+itoa(keyID)+"/relays", tok, nil)
	if status != http.StatusOK {
		t.Fatalf("GET stream-keys/%d/relays: status %d body %v", keyID, status, m)
	}
	list, _ := m["relays"].([]any)
	for _, rv := range list {
		rm := rv.(map[string]any)
		if int64(num(t, rm, "id")) == relayID {
			return rm
		}
	}
	t.Fatalf("relay %d not found for stream key %d: %v", relayID, keyID, m)
	return nil
}

func planRelaysByID(t *testing.T, m map[string]any, relayID int64) map[string]any {
	t.Helper()
	list, _ := m["relays"].([]any)
	for _, rv := range list {
		rm := rv.(map[string]any)
		if int64(num(t, rm, "id")) == relayID {
			return rm
		}
	}
	t.Fatalf("relay %d not found in plan response: %v", relayID, m)
	return nil
}

func TestBroadcastPlanOfflineScheduleAndLiveApply(t *testing.T) {
	e := newTestEnv(t)
	mock := newMockTarget(t)

	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_plan_1", "title": "Plan One"})
	k2 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_plan_2", "title": "Plan Two"})
	k3 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_plan_3", "title": "Plan Three"})
	k1ID, k2ID, k3ID := numI(t, k1, "id"), numI(t, k2, "id"), numI(t, k3, "id")

	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Shared Plan", "rtmp_url": "rtmp://" + mock.addr + "/live",
		"stream_secret": "planTestSecret", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create r1: status %d body %v", status, m)
	}
	r1 := numI(t, m["relay"].(map[string]any), "id")
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays/"+itoa(r1), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("bind k2 r1: status %d", status)
	}
	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "twitch", "name": "Second Plan", "rtmp_url": "rtmp://" + mock.addr + "/live2",
		"stream_secret": "planTestSecret2", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create r2: status %d body %v", status, m)
	}
	r2 := numI(t, m["relay"].(map[string]any), "id")

	planURL := "/api/v1/stream-keys/" + itoa(k1ID) + "/broadcast-plan"

	// --- Offline plan: r1 temporary off, r2 remembered on (already default). ---
	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": false},
		{"relay_id": r2, "enabled": true, "remember_default": true},
	}})
	if status != http.StatusOK {
		t.Fatalf("offline plan: status %d body %v", status, m)
	}
	if m["live"] != false || int64(num(t, m, "stream_key_id")) != k1ID {
		t.Fatalf("offline plan response = %v", m)
	}
	v1 := planRelaysByID(t, m, r1)
	if v1["pending_override"] != false || v1["binding_enabled"] != true || v1["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("r1 offline plan view = %v", v1)
	}
	if _, present := v1["live_override"]; present {
		t.Fatalf("offline view unexpectedly has live_override: %v", v1)
	}
	v2 := planRelaysByID(t, m, r2)
	if _, present := v2["pending_override"]; present {
		t.Fatalf("r2 equal-to-default view has pending_override: %v", v2)
	}
	if v2["binding_enabled"] != true || v2["state"] != rtmp.RelayStateOffline {
		t.Fatalf("r2 offline plan view = %v", v2)
	}
	// Per-key GET reflects the scheduled override; the target-level library view
	// omits pending_override.
	g1 := keyRelaysByID(t, e, e.aliceTok, k1ID, r1)
	if g1["pending_override"] != false || g1["binding_enabled"] != true {
		t.Fatalf("GET key relays r1 = %v", g1)
	}
	lib := relayViewByID(t, e, r1)
	if _, present := lib["pending_override"]; present {
		t.Fatalf("target-level view has pending_override: %v", lib)
	}
	// k2's view of the shared target is untouched.
	if gk2 := keyRelaysByID(t, e, e.aliceTok, k2ID, r1); gk2["state"] != rtmp.RelayStateOffline {
		t.Fatalf("k2 view affected by k1 plan: %v", gk2)
	}
	plans, err := e.db.ListRelayPlanOverrides(context.Background(), k1ID)
	if err != nil || len(plans) != 1 || plans[r1] {
		t.Fatalf("DB plans = %v err=%v, want {%d:false}", plans, err, r1)
	}

	// Remembering the choice as default flips the persistent switch and clears
	// the now redundant plan row.
	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": false, "remember_default": true},
	}})
	if status != http.StatusOK {
		t.Fatalf("offline plan remember off: status %d body %v", status, m)
	}
	v1 = planRelaysByID(t, m, r1)
	if _, present := v1["pending_override"]; present {
		t.Fatalf("remembered default view has pending_override: %v", v1)
	}
	if v1["binding_enabled"] != false || v1["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("r1 remembered off view = %v", v1)
	}
	if plans, _ := e.db.ListRelayPlanOverrides(context.Background(), k1ID); len(plans) != 0 {
		t.Fatalf("plan row survived remember: %v", plans)
	}

	// Temporary on while persistently off; switching the persistent default back
	// on drops the redundant pending row.
	status, _, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": true},
	}})
	if status != http.StatusOK {
		t.Fatalf("schedule pending on: status %d", status)
	}
	if v := keyRelaysByID(t, e, e.aliceTok, k1ID, r1); v["pending_override"] != true || v["binding_enabled"] != false || v["state"] != rtmp.RelayStateOffline {
		t.Fatalf("pending-on view = %v", v)
	}
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(r1)+"/stream-keys/"+itoa(k1ID), e.aliceTok, map[string]any{"enabled": true}); status != http.StatusOK {
		t.Fatalf("flip default back on: status %d", status)
	}
	if v := keyRelaysByID(t, e, e.aliceTok, k1ID, r1); v["pending_override"] != nil || v["binding_enabled"] != true {
		t.Fatalf("view after default flip = %v", v)
	}
	// Applying the choice that already equals the default clears any override.
	if status, _, _ := e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{{"relay_id": r1, "enabled": false}}}); status != http.StatusOK {
		t.Fatalf("schedule pending off: status %d", status)
	}
	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{{"relay_id": r1, "enabled": true}}})
	if status != http.StatusOK {
		t.Fatalf("clear pending via equal default: status %d body %v", status, m)
	}
	if v := planRelaysByID(t, m, r1); v["pending_override"] != nil || v["binding_enabled"] != true || v["state"] != rtmp.RelayStateOffline {
		t.Fatalf("view after equal-default clear = %v", v)
	}
	if plans, _ := e.db.ListRelayPlanOverrides(context.Background(), k1ID); len(plans) != 0 {
		t.Fatalf("plan rows after equal-default clear = %v", plans)
	}

	// --- Live plan: immediate per-broadcast override and hot election. ---
	s1, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k1ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_plan_1", Title: "Plan One", RemoteAddr: "127.0.0.1:6501"}, func() {})
	s2, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k2ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_plan_2", Title: "Plan Two", RemoteAddr: "127.0.0.1:6502"}, func() {})
	t.Cleanup(func() {
		e.relays.StopStream(s1)
		e.relays.StopStream(s2)
		e.hub.KickAll()
	})
	e.relays.StartStream(s1, func() []rtmp.RelayTargetConfig { return relayTargetConfigs(t, e, k1ID) })
	e.relays.StartStream(s2, func() []rtmp.RelayTargetConfig { return relayTargetConfigs(t, e, k2ID) })
	waitUntil(t, 3*time.Second, "k1 owns r1/r2, k2 standby", func() bool {
		return relaySnapState(e.relays, k1ID, r1) == rtmp.RelayStateConnected &&
			relaySnapState(e.relays, k1ID, r2) == rtmp.RelayStateConnected &&
			relaySnapState(e.relays, k2ID, r1) == rtmp.RelayStateStandby
	})
	// Drain both of k1's initial publishes (r1 on app "live", r2 on "live2") so
	// the later failover assertion cannot match a stale event.
	initialApps := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case st := <-mock.starts:
			initialApps[st.Info().App] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("mock platform did not receive initial publish %d", i+1)
		}
	}
	if !initialApps["live"] || !initialApps["live2"] {
		t.Fatalf("initial publishes = %v, want both r1 and r2", initialApps)
	}

	// Live: k1 temporarily off for this broadcast; k2 is hot-promoted and the
	// key's persistent switches and DB plan table stay untouched.
	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": false},
		{"relay_id": r2, "enabled": true},
	}})
	if status != http.StatusOK {
		t.Fatalf("live plan: status %d body %v", status, m)
	}
	if m["live"] != true {
		t.Fatalf("live plan response live = %v, want true", m["live"])
	}
	v1 = planRelaysByID(t, m, r1)
	if v1["live_override"] != false || v1["binding_enabled"] != true || v1["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("k1 live plan view r1 = %v", v1)
	}
	if _, present := v1["pending_override"]; present {
		t.Fatalf("live view has pending_override: %v", v1)
	}
	if v2 := planRelaysByID(t, m, r2); v2["state"] != rtmp.RelayStateConnected || v2["binding_enabled"] != true {
		t.Fatalf("k1 live plan view r2 = %v", v2)
	}
	if v, ok := e.relays.LiveOverride(k1ID, r1); !ok || v {
		t.Fatalf("manager live override r1 = (%v, %v), want (false, true)", v, ok)
	}
	if _, ok := e.relays.LiveOverride(k1ID, r2); ok {
		t.Fatal("equal-to-default live choice stored an override for r2")
	}
	if plans, _ := e.db.ListRelayPlanOverrides(context.Background(), k1ID); len(plans) != 0 {
		t.Fatalf("live plan persisted rows: %v", plans)
	}
	waitUntil(t, 3*time.Second, "k2 promoted after k1 live plan off", func() bool {
		return relaySnapState(e.relays, k2ID, r1) == rtmp.RelayStateConnected &&
			relaySnapState(e.relays, k1ID, r2) == rtmp.RelayStateConnected &&
			len(e.relays.Snapshot(k1ID)) == 1 // r2 still connected, r1 stopped
	})
	select {
	case st := <-mock.starts:
		if st.Info().App != "live" {
			t.Fatalf("promoted publish app = %q, want r1 app \"live\"", st.Info().App)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the promoted publish from k2")
	}
	if got := e.relays.ActiveStreamKey(r1); got != k2ID {
		t.Fatalf("ActiveStreamKey(r1) = %d, want %d", got, k2ID)
	}
	if v := keyRelaysByID(t, e, e.aliceTok, k1ID, r1); v["live_override"] != false || v["binding_enabled"] != true {
		t.Fatalf("GET key relays k1 r1 after live plan = %v", v)
	}
	// The live stream view reflects the override too.
	if sv := liveRelayByID(t, e, k1ID, r1); sv["live_override"] != false || sv["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("live stream view r1 = %v", sv)
	}

	// Remembering the live choice as default flips k1's persistent switch and
	// clears the override; k1 stays ineligible for r1 until the default returns.
	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": false, "remember_default": true},
	}})
	if status != http.StatusOK {
		t.Fatalf("live plan remember off: status %d body %v", status, m)
	}
	v1 = planRelaysByID(t, m, r1)
	if v1["live_override"] != nil || v1["binding_enabled"] != false || v1["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("k1 live remembered off view = %v", v1)
	}
	if _, ok := e.relays.LiveOverride(k1ID, r1); ok {
		t.Fatal("live override survived remember-default normalization")
	}

	// Restoring the persistent default on and choosing on removes the override:
	// k1 becomes eligible again but k2 keeps ownership as the sticky current owner.
	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": true, "remember_default": true},
	}})
	if status != http.StatusOK {
		t.Fatalf("live plan remember on: status %d body %v", status, m)
	}
	v1 = planRelaysByID(t, m, r1)
	if v1["live_override"] != nil || v1["binding_enabled"] != true || v1["state"] != rtmp.RelayStateStandby {
		t.Fatalf("k1 live remembered on view = %v", v1)
	}
	waitUntil(t, 2*time.Second, "k1 standby, k2 still owner", func() bool {
		return relaySnapState(e.relays, k1ID, r1) == rtmp.RelayStateStandby &&
			relaySnapState(e.relays, k2ID, r1) == rtmp.RelayStateConnected
	})

	// Audit entries for broadcast plans never contain the relay secret.
	entries, _, _ := auditEntries(t, e, "?action=stream_key.broadcast_plan")
	if hit := findAudit(entries, "stream_key.broadcast_plan"); hit == nil {
		t.Fatalf("missing stream_key.broadcast_plan audit entry: %v", entries)
	} else {
		detail, _ := hit["detail"].(map[string]any)
		if detail == nil || detail["live"] == nil || detail["targets"] == nil {
			t.Fatalf("broadcast_plan audit detail = %v", hit["detail"])
		}
	}
	rawAudit, _ := json.Marshal(entries)
	if strings.Contains(string(rawAudit), "planTestSecret") {
		t.Fatalf("broadcast_plan audit leaked relay secret: %s", rawAudit)
	}

	// --- Validation and ownership errors. ---
	bad := []struct {
		name string
		body map[string]any
		code int
	}{
		{"missing targets", map[string]any{}, http.StatusBadRequest},
		{"null targets", map[string]any{"targets": nil}, http.StatusBadRequest},
		{"missing enabled", map[string]any{"targets": []map[string]any{{"relay_id": r1}}}, http.StatusBadRequest},
		{"duplicate relay", map[string]any{"targets": []map[string]any{{"relay_id": r1, "enabled": true}, {"relay_id": r1, "enabled": false}}}, http.StatusBadRequest},
		{"invalid relay id", map[string]any{"targets": []map[string]any{{"relay_id": 0, "enabled": true}}}, http.StatusBadRequest},
		{"unknown field", map[string]any{"targets": []map[string]any{{"relay_id": r1, "enabled": true, "bogus": 1}}}, http.StatusBadRequest},
		{"unbound relay", map[string]any{"targets": []map[string]any{{"relay_id": r2, "enabled": true}}}, http.StatusNotFound},
	}
	for _, tc := range bad {
		url := planURL
		if tc.name == "unbound relay" {
			url = "/api/v1/stream-keys/" + itoa(k2ID) + "/broadcast-plan"
		}
		if status, body, _ := e.do("PUT", url, e.aliceTok, tc.body); status != tc.code {
			t.Fatalf("%s: status %d body %v, want %d", tc.name, status, body, tc.code)
		}
	}
	// Distinct relay ids so the length limit (not the duplicate check) rejects
	// the request; without the limit the unknown first id would yield 404.
	tooMany := make([]map[string]any, 101)
	for i := range tooMany {
		tooMany[i] = map[string]any{"relay_id": 1_000_000 + i, "enabled": true}
	}
	if status, body, _ := e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": tooMany}); status != http.StatusBadRequest {
		t.Fatalf("too many targets: status %d body %v, want 400", status, body)
	} else if msg, _ := body["error"].(string); !strings.Contains(msg, "too many targets") {
		t.Fatalf("too many targets error = %v, want length-limit message", body)
	}
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/999999/broadcast-plan", e.aliceTok, map[string]any{"targets": []any{}}); status != http.StatusNotFound {
		t.Fatalf("unknown stream key: status %d, want 404", status)
	}
	if status, _, _ := e.do("PUT", planURL, e.bobTok, map[string]any{"targets": []any{}}); status != http.StatusNotFound {
		t.Fatalf("bob plans on alice key: status %d, want 404", status)
	}
	if status, _, _ := e.do("PUT", planURL, "", map[string]any{"targets": []any{}}); status != http.StatusUnauthorized {
		t.Fatalf("anonymous broadcast plan: status %d, want 401", status)
	}
	_ = k3ID
}

func TestBroadcastPlanCrossOwnerPermissions(t *testing.T) {
	e := newTestEnv(t)
	mock := newMockTarget(t)

	bobKey := createKey(t, e, e.bobTok, map[string]any{"app_name": "live", "stream_key": "bob_plan_1", "title": "Bob Plan"})
	aliceKey := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_plan_x", "title": "Alice Plan"})
	bobKeyID, aliceKeyID := numI(t, bobKey, "id"), numI(t, aliceKey, "id")

	// Admin creates a relay target owned by bob and binds alice's key to it.
	status, m, _ := e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"user_id": e.bob.ID, "platform": "youtube", "name": "Bob Target",
		"rtmp_url": "rtmp://" + mock.addr + "/live", "stream_secret": "crossPlanSecret",
		"stream_key_ids": []int64{aliceKeyID}, "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("admin create bob target: status %d body %v", status, m)
	}
	relayID := numI(t, m["relay"].(map[string]any), "id")

	// Alice owns the key but not the target: her plan is rejected entirely.
	aliceURL := "/api/v1/stream-keys/" + itoa(aliceKeyID) + "/broadcast-plan"
	if status, body, _ := e.do("PUT", aliceURL, e.aliceTok, map[string]any{"targets": []map[string]any{{"relay_id": relayID, "enabled": false}}}); status != http.StatusNotFound {
		t.Fatalf("alice plans bob target: status %d body %v, want 404", status, body)
	}
	if plans, _ := e.db.ListRelayPlanOverrides(context.Background(), aliceKeyID); len(plans) != 0 {
		t.Fatalf("unauthorized plan persisted: %v", plans)
	}
	// Bob owns the target but not alice's key.
	if status, _, _ := e.do("PUT", aliceURL, e.bobTok, map[string]any{"targets": []map[string]any{{"relay_id": relayID, "enabled": false}}}); status != http.StatusNotFound {
		t.Fatalf("bob plans on alice key: status %d, want 404", status)
	}
	// Bob cannot plan alice's key at all, even with an empty target list.
	if status, _, _ := e.do("PUT", aliceURL, e.bobTok, map[string]any{"targets": []any{}}); status != http.StatusNotFound {
		t.Fatalf("bob plans alice key with empty list: status %d, want 404", status)
	}
	// Admin may manage any key and target.
	status, m, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(aliceKeyID)+"/broadcast-plan", e.adminTok, map[string]any{"targets": []map[string]any{{"relay_id": relayID, "enabled": false}}})
	if status != http.StatusOK {
		t.Fatalf("admin plan: status %d body %v", status, m)
	}
	if v := planRelaysByID(t, m, relayID); v["pending_override"] != false {
		t.Fatalf("admin plan view = %v", v)
	}
	// Bob's own key is untouched and an empty plan for bob's unbound key works.
	if status, m, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(bobKeyID)+"/broadcast-plan", e.bobTok, map[string]any{"targets": []any{}}); status != http.StatusOK || m["live"] != false {
		t.Fatalf("empty plan for bob key: status %d body %v", status, m)
	}
}

func TestBroadcastPlanAuditTruncatesTargets(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	key := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_many_1", "title": "Many Targets"})
	keyID := numI(t, key, "id")

	const n = 33
	targets := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		relay, err := e.db.CreateRelayTargetBound(ctx, &db.RelayTarget{
			UserID: e.alice.ID, Platform: "custom", Name: "T" + itoa(int64(i)),
			RTMPURL: "rtmp://192.0.2.10/live" + itoa(int64(i)), StreamSecret: "manySecret" + itoa(int64(i)),
			IsEnabled: true,
		}, keyID)
		if err != nil {
			t.Fatalf("CreateRelayTargetBound %d: %v", i, err)
		}
		targets = append(targets, map[string]any{"relay_id": relay.ID, "enabled": false})
	}
	status, m, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(keyID)+"/broadcast-plan", e.aliceTok, map[string]any{"targets": targets})
	if status != http.StatusOK {
		t.Fatalf("plan 33 targets: status %d body %v", status, m)
	}
	if list, _ := m["relays"].([]any); len(list) != n {
		t.Fatalf("plan response relays = %d, want %d", len(list), n)
	}

	entries, _, _ := auditEntries(t, e, "?action=stream_key.broadcast_plan")
	var hit map[string]any
	for _, entry := range entries {
		if entry["result"] == "success" && entry["target_id"] == itoa(keyID) {
			hit = entry
			break
		}
	}
	if hit == nil {
		t.Fatalf("missing broadcast_plan audit entry for key %d: %v", keyID, entries)
	}
	detail, _ := hit["detail"].(map[string]any)
	if detail == nil {
		t.Fatalf("audit detail missing: %v", hit)
	}
	if int64(num(t, detail, "targets_total")) != n {
		t.Fatalf("audit targets_total = %v, want %d", detail["targets_total"], n)
	}
	if detail["targets_truncated"] != true {
		t.Fatalf("audit targets_truncated = %v, want true", detail["targets_truncated"])
	}
	if tl, _ := detail["targets"].([]any); len(tl) != 32 {
		t.Fatalf("audit targets len = %d, want 32", len(tl))
	}
	if int64(num(t, detail, "overrides")) != n {
		t.Fatalf("audit overrides = %v, want %d", detail["overrides"], n)
	}
	rawAudit, _ := json.Marshal(entries)
	if strings.Contains(string(rawAudit), "manySecret") {
		t.Fatalf("audit leaked relay secret: %s", rawAudit)
	}
}
