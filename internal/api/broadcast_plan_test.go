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

func streamKeyPlanSummary(t *testing.T, e *testEnv, tok string, keyID int64) map[string]any {
	t.Helper()
	status, m, _ := e.do("GET", "/api/v1/stream-keys", tok, nil)
	if status != http.StatusOK {
		t.Fatalf("GET stream-keys: status %d body %v", status, m)
	}
	list, _ := m["stream_keys"].([]any)
	for _, kv := range list {
		km := kv.(map[string]any)
		if int64(num(t, km, "id")) == keyID {
			bp, ok := km["broadcast_plan"].(map[string]any)
			if !ok {
				t.Fatalf("stream key %d has no broadcast_plan summary: %v", keyID, km)
			}
			return bp
		}
	}
	t.Fatalf("stream key %d not found in list: %v", keyID, m)
	return nil
}

func TestBroadcastPlanCancelOfflineAndLive(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	mock := newMockTarget(t)

	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_cancel_1", "title": "Cancel One"})
	k1ID := numI(t, k1, "id")
	// Newly created keys carry a zeroed broadcast_plan summary.
	if bp, ok := k1["broadcast_plan"].(map[string]any); !ok || num(t, bp, "pending_overrides") != 0 || num(t, bp, "live_overrides") != 0 || num(t, bp, "revertible_defaults") != 0 {
		t.Fatalf("created key broadcast_plan = %v", k1["broadcast_plan"])
	}

	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Cancel YT", "rtmp_url": "rtmp://" + mock.addr + "/live",
		"stream_secret": "cancelTestSecret1", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create r1: status %d body %v", status, m)
	}
	r1 := numI(t, m["relay"].(map[string]any), "id")
	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "twitch", "name": "Cancel Twitch", "rtmp_url": "rtmp://" + mock.addr + "/live2",
		"stream_secret": "cancelTestSecret2", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create r2: status %d body %v", status, m)
	}
	r2 := numI(t, m["relay"].(map[string]any), "id")
	// r2 starts with its persistent per-key default off.
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(r2)+"/stream-keys/"+itoa(k1ID), e.aliceTok, map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatalf("set r2 default off: status %d", status)
	}

	planURL := "/api/v1/stream-keys/" + itoa(k1ID) + "/broadcast-plan"

	// --- Offline setup: r1 temporary off, r2 remembered on (default flips off->on). ---
	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": false},
		{"relay_id": r2, "enabled": true, "remember_default": true},
	}})
	if status != http.StatusOK {
		t.Fatalf("offline plan: status %d body %v", status, m)
	}
	bp := streamKeyPlanSummary(t, e, e.aliceTok, k1ID)
	if num(t, bp, "pending_overrides") != 1 || num(t, bp, "live_overrides") != 0 || num(t, bp, "revertible_defaults") != 1 {
		t.Fatalf("offline summary = %v, want pending=1 live=0 revertible=1", bp)
	}
	if pb, ok := m["broadcast_plan"].(map[string]any); !ok || num(t, pb, "pending_overrides") != 1 || num(t, pb, "live_overrides") != 0 || num(t, pb, "revertible_defaults") != 1 {
		t.Fatalf("offline plan response broadcast_plan = %v, want pending=1 live=0 revertible=1", m["broadcast_plan"])
	}
	pv1 := planRelaysByID(t, m, r1)
	pv2 := planRelaysByID(t, m, r2)
	if pv1["pending_override"] != false {
		t.Fatalf("r1 pending_override = %v, want false", pv1["pending_override"])
	}
	if _, has := pv1["revertible_default"]; has {
		t.Fatalf("r1 unexpectedly revertible after offline plan: %v", pv1)
	}
	if pv2["revertible_default"] != true || pv2["restore_default_to"] != false || pv2["pending_override"] != nil {
		t.Fatalf("r2 after offline plan = %v, want revertible_default=true restore_default_to=false no pending override", pv2)
	}
	if gv := keyRelaysByID(t, e, e.aliceTok, k1ID, r2); gv["revertible_default"] != true || gv["restore_default_to"] != false {
		t.Fatalf("GET key relays r2 revertible fields = %v", gv)
	}

	// Auth and id errors on cancel.
	if status, _, _ := e.do("DELETE", planURL, e.bobTok, nil); status != http.StatusNotFound {
		t.Fatalf("bob cancels alice key: status %d, want 404", status)
	}
	if status, _, _ := e.do("DELETE", planURL, "", nil); status != http.StatusUnauthorized {
		t.Fatalf("anonymous cancel: status %d, want 401", status)
	}
	if status, _, _ := e.do("DELETE", "/api/v1/stream-keys/abc/broadcast-plan", e.aliceTok, nil); status != http.StatusBadRequest {
		t.Fatalf("invalid key id cancel: status %d, want 400", status)
	}
	if status, _, _ := e.do("DELETE", "/api/v1/stream-keys/999999/broadcast-plan", e.aliceTok, nil); status != http.StatusNotFound {
		t.Fatalf("unknown key cancel: status %d, want 404", status)
	}
	// The rejected attempts left the setup intact.
	if bp := streamKeyPlanSummary(t, e, e.aliceTok, k1ID); num(t, bp, "pending_overrides") != 1 || num(t, bp, "revertible_defaults") != 1 {
		t.Fatalf("summary after rejected cancels = %v", bp)
	}

	status, m, _ = e.do("DELETE", planURL, e.aliceTok, nil)
	if status != http.StatusOK {
		t.Fatalf("offline cancel: status %d body %v", status, m)
	}
	if m["live"] != false || int64(num(t, m, "stream_key_id")) != k1ID || num(t, m, "overrides_cleared") != 1 || num(t, m, "defaults_restored") != 1 {
		t.Fatalf("offline cancel response = %v", m)
	}
	if cb, ok := m["broadcast_plan"].(map[string]any); !ok || num(t, cb, "pending_overrides") != 0 || num(t, cb, "live_overrides") != 0 || num(t, cb, "revertible_defaults") != 0 {
		t.Fatalf("offline cancel response broadcast_plan = %v, want zeros", m["broadcast_plan"])
	}
	v1 := planRelaysByID(t, m, r1)
	if v1["pending_override"] != nil || v1["live_override"] != nil || v1["binding_enabled"] != true || v1["state"] != rtmp.RelayStateOffline {
		t.Fatalf("r1 after offline cancel = %v", v1)
	}
	if _, has := v1["revertible_default"]; has {
		t.Fatalf("r1 revertible_default survived cancel: %v", v1)
	}
	v2 := planRelaysByID(t, m, r2)
	if v2["pending_override"] != nil || v2["live_override"] != nil || v2["binding_enabled"] != false || v2["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("r2 after offline cancel = %v (want default restored off)", v2)
	}
	if _, has := v2["revertible_default"]; has {
		t.Fatalf("r2 revertible_default survived cancel: %v", v2)
	}
	if _, has := v2["restore_default_to"]; has {
		t.Fatalf("r2 restore_default_to survived cancel: %v", v2)
	}
	if plans, _ := e.db.ListRelayPlanOverrides(ctx, k1ID); len(plans) != 0 {
		t.Fatalf("plan rows after offline cancel = %v", plans)
	}
	bp = streamKeyPlanSummary(t, e, e.aliceTok, k1ID)
	if num(t, bp, "pending_overrides") != 0 || num(t, bp, "live_overrides") != 0 || num(t, bp, "revertible_defaults") != 0 {
		t.Fatalf("summary after offline cancel = %v, want zeros", bp)
	}
	// Idempotent: cancelling again reports zero counts.
	status, m, _ = e.do("DELETE", planURL, e.aliceTok, nil)
	if status != http.StatusOK || m["live"] != false || num(t, m, "overrides_cleared") != 0 || num(t, m, "defaults_restored") != 0 {
		t.Fatalf("repeat offline cancel: status %d body %v", status, m)
	}

	// --- Live setup: r1 temporary off (default on), r2 remembered on (default off->on). ---
	s1, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k1ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_cancel_1", Title: "Cancel One", RemoteAddr: "127.0.0.1:6601"}, func() {})
	t.Cleanup(func() {
		e.relays.StopStream(s1)
		e.hub.KickAll()
	})
	e.relays.StartStream(s1, func() []rtmp.RelayTargetConfig { return relayTargetConfigs(t, e, k1ID) })
	waitUntil(t, 3*time.Second, "r1 connected on default", func() bool {
		return relaySnapState(e.relays, k1ID, r1) == rtmp.RelayStateConnected
	})
	if st := <-mock.starts; st.Info().App != "live" {
		t.Fatalf("initial publish app = %q, want live (r1)", st.Info().App)
	}

	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": false},
		{"relay_id": r2, "enabled": true, "remember_default": true},
	}})
	if status != http.StatusOK || m["live"] != true {
		t.Fatalf("live plan: status %d body %v", status, m)
	}
	if lb, ok := m["broadcast_plan"].(map[string]any); !ok || num(t, lb, "pending_overrides") != 0 || num(t, lb, "live_overrides") != 1 || num(t, lb, "revertible_defaults") != 1 {
		t.Fatalf("live plan response broadcast_plan = %v, want live=1 revertible=1", m["broadcast_plan"])
	}
	lv1 := planRelaysByID(t, m, r1)
	lv2 := planRelaysByID(t, m, r2)
	if lv1["live_override"] != false {
		t.Fatalf("live plan r1 live_override = %v, want false", lv1["live_override"])
	}
	if lv1["revertible_default"] != nil {
		t.Fatalf("live plan r1 unexpectedly revertible: %v", lv1)
	}
	if lv2["revertible_default"] != true || lv2["restore_default_to"] != false {
		t.Fatalf("live plan r2 revertible fields = %v, want revertible=true restore_default_to=false", lv2)
	}
	waitUntil(t, 3*time.Second, "r1 stopped by live override, r2 connected", func() bool {
		return relaySnapState(e.relays, k1ID, r1) == "" && relaySnapState(e.relays, k1ID, r2) == rtmp.RelayStateConnected
	})
	select {
	case st := <-mock.starts:
		if st.Info().App != "live2" {
			t.Fatalf("post-plan publish app = %q, want live2 (r2)", st.Info().App)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the live plan publish")
	}
	bp = streamKeyPlanSummary(t, e, e.aliceTok, k1ID)
	if num(t, bp, "live_overrides") != 1 || num(t, bp, "pending_overrides") != 0 || num(t, bp, "revertible_defaults") != 1 {
		t.Fatalf("live summary = %v, want live=1 pending=0 revertible=1", bp)
	}

	status, m, _ = e.do("DELETE", planURL, e.aliceTok, nil)
	if status != http.StatusOK {
		t.Fatalf("live cancel: status %d body %v", status, m)
	}
	if m["live"] != true || num(t, m, "overrides_cleared") != 1 || num(t, m, "defaults_restored") != 1 {
		t.Fatalf("live cancel response = %v", m)
	}
	if cb, ok := m["broadcast_plan"].(map[string]any); !ok || num(t, cb, "pending_overrides") != 0 || num(t, cb, "live_overrides") != 0 || num(t, cb, "revertible_defaults") != 0 {
		t.Fatalf("live cancel response broadcast_plan = %v, want zeros", m["broadcast_plan"])
	}
	v1 = planRelaysByID(t, m, r1)
	if _, present := v1["live_override"]; present {
		t.Fatalf("r1 live_override survived cancel: %v", v1)
	}
	if v1["binding_enabled"] != true || (v1["state"] != rtmp.RelayStateConnecting && v1["state"] != rtmp.RelayStateConnected) {
		t.Fatalf("r1 after live cancel = %v, want connecting/connected on restored default", v1)
	}
	v2 = planRelaysByID(t, m, r2)
	if _, present := v2["live_override"]; present {
		t.Fatalf("r2 live_override survived cancel: %v", v2)
	}
	if v2["binding_enabled"] != false || v2["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("r2 after live cancel = %v, want disabled on restored default", v2)
	}
	if ov := e.relays.LiveOverrides(k1ID); len(ov) != 0 {
		t.Fatalf("manager overrides after live cancel = %v", ov)
	}
	waitUntil(t, 3*time.Second, "r1 reconnected on default, r2 stopped", func() bool {
		return relaySnapState(e.relays, k1ID, r1) == rtmp.RelayStateConnected && relaySnapState(e.relays, k1ID, r2) == ""
	})
	select {
	case st := <-mock.starts:
		if st.Info().App != "live" {
			t.Fatalf("post-cancel publish app = %q, want live (r1)", st.Info().App)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the r1 publish after live cancel")
	}
	if v := liveRelayByID(t, e, k1ID, r1); v["live_override"] != nil || v["state"] != rtmp.RelayStateConnected {
		t.Fatalf("live stream view r1 after cancel = %v", v)
	}
	if v := keyRelaysByID(t, e, e.aliceTok, k1ID, r2); v["live_override"] != nil || v["binding_enabled"] != false || v["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("GET key relays r2 after cancel = %v", v)
	}
	bp = streamKeyPlanSummary(t, e, e.aliceTok, k1ID)
	if num(t, bp, "live_overrides") != 0 || num(t, bp, "pending_overrides") != 0 || num(t, bp, "revertible_defaults") != 0 {
		t.Fatalf("summary after live cancel = %v, want zeros", bp)
	}

	// Idempotent repeat while still live: zero counts, zeros summary, and the
	// audit entry is marked noop.
	status, m, _ = e.do("DELETE", planURL, e.aliceTok, nil)
	if status != http.StatusOK || m["live"] != true || num(t, m, "overrides_cleared") != 0 || num(t, m, "defaults_restored") != 0 {
		t.Fatalf("repeat live cancel: status %d body %v", status, m)
	}
	if rb, ok := m["broadcast_plan"].(map[string]any); !ok || num(t, rb, "pending_overrides") != 0 || num(t, rb, "live_overrides") != 0 || num(t, rb, "revertible_defaults") != 0 {
		t.Fatalf("repeat live cancel broadcast_plan = %v, want zeros", m["broadcast_plan"])
	}

	// Audit details carry counts only and never the relay secret. Both cancels
	// above (offline and live) and both no-op repeats must be recorded with their
	// own liveness flag.
	entries, _, _ := auditEntries(t, e, "?action=stream_key.broadcast_plan_cancel")
	var offlineHit, liveHit, noopOfflineHit, noopLiveHit map[string]any
	for _, entry := range entries {
		if entry["result"] != "success" || entry["target_id"] != itoa(k1ID) || entry["target_name"] != "Cancel One" {
			continue
		}
		detail, _ := entry["detail"].(map[string]any)
		if detail == nil {
			continue
		}
		isLive, ok := detail["live"].(bool)
		if !ok {
			t.Fatalf("cancel audit entry detail.live missing or not a bool: %v", detail)
		}
		cleared := num(t, detail, "overrides_cleared")
		restored := num(t, detail, "defaults_restored")
		if cleared == 0 && restored == 0 {
			if detail["noop"] != true {
				t.Fatalf("zero-change cancel audit entry lacks noop=true: %v", detail)
			}
			if isLive {
				if noopLiveHit == nil {
					noopLiveHit = entry
				}
			} else if noopOfflineHit == nil {
				noopOfflineHit = entry
			}
			continue
		}
		if cleared != 1 || restored != 1 {
			continue
		}
		if _, hasNoop := detail["noop"]; hasNoop {
			t.Fatalf("changing cancel audit entry carries noop flag: %v", detail)
		}
		if isLive {
			if liveHit == nil {
				liveHit = entry
			}
		} else if offlineHit == nil {
			offlineHit = entry
		}
	}
	if offlineHit == nil || liveHit == nil || noopOfflineHit == nil || noopLiveHit == nil {
		t.Fatalf("cancel audit entries: offline=%v live=%v noopOffline=%v noopLive=%v entries=%v",
			offlineHit != nil, liveHit != nil, noopOfflineHit != nil, noopLiveHit != nil, entries)
	}
	rawAudit, _ := json.Marshal(entries)
	if strings.Contains(string(rawAudit), "cancelTestSecret") {
		t.Fatalf("broadcast_plan_cancel audit leaked relay secret: %s", rawAudit)
	}
	// Admin may cancel any key too.
	if status, _, _ := e.do("DELETE", planURL, e.adminTok, nil); status != http.StatusOK {
		t.Fatalf("admin cancel: status %d, want 200", status)
	}
}

func TestConfigImportRollbackRestoresRelayPlanUndo(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_import_undo", "title": "Import Undo"})
	k1ID := numI(t, k1, "id")
	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Import YT", "rtmp_url": "rtmp://example.com/live",
		"stream_secret": "importUndoSecret", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay: status %d body %v", status, m)
	}
	r1 := numI(t, m["relay"].(map[string]any), "id")
	planURL := "/api/v1/stream-keys/" + itoa(k1ID) + "/broadcast-plan"
	// Wizard: remember off flips the default on->off and records the undo row.
	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": false, "remember_default": true},
	}})
	if status != http.StatusOK {
		t.Fatalf("apply plan: status %d body %v", status, m)
	}
	if bp := streamKeyPlanSummary(t, e, e.aliceTok, k1ID); num(t, bp, "revertible_defaults") != 1 {
		t.Fatalf("summary after apply = %v, want revertible=1", bp)
	}
	// A webhook whose imported update will fail deterministically after the
	// binding step (its snapshot id is tampered below), forcing a rollback.
	if _, err := e.db.CreateWebhook(ctx, &db.AlertWebhook{
		Name: "Rollback Hook", Kind: "generic", URL: "https://example.com/hook",
		Events: []string{"ingest.disconnected"}, IsEnabled: true,
	}); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}
	rawExport, resp := e.doRaw("GET", "/api/v1/config/export", e.adminTok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("export: status %d body %s", resp.status, rawExport)
	}
	var cfg configExport
	if err := json.Unmarshal(rawExport, &cfg); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if len(cfg.Bindings) != 1 || len(cfg.Webhooks) != 1 {
		t.Fatalf("unexpected export shape: bindings=%d webhooks=%d", len(cfg.Bindings), len(cfg.Webhooks))
	}
	// Import wants the binding back on (which consumes the undo row) and a
	// changed webhook.
	on := true
	cfg.Bindings[0].IsEnabled = &on
	cfg.Webhooks[0].IsEnabled = false

	var applyErr error
	func() {
		rt := e.router
		rt.relayMu.Lock()
		defer rt.relayMu.Unlock()
		rt.webhookMu.Lock()
		defer rt.webhookMu.Unlock()
		keys, err := rt.db.ListStreamKeys(ctx, nil)
		if err != nil {
			t.Fatalf("ListStreamKeys: %v", err)
		}
		ids := make([]int64, 0, len(keys))
		for _, k := range keys {
			ids = append(ids, k.ID)
		}
		unlock := rt.lockStreamKeys(ids)
		defer unlock()

		plan, msg := rt.planConfigImport(ctx, &cfg, false)
		if msg != "" {
			t.Fatalf("planConfigImport: %s", msg)
		}
		webhookIdx := -1
		for i, st := range plan.webhookStatus {
			if st == importStatusUpdate {
				webhookIdx = i
			}
		}
		if webhookIdx < 0 || plan.bindingStatus[0] != importStatusUpdate {
			t.Fatalf("unexpected plan: bindings=%v webhooks=%v", plan.bindingStatus, plan.webhookStatus)
		}
		// Force the webhook update step (which runs after bindings) to fail.
		plan.webhookExisting[webhookIdx].ID = 999999
		applyErr = rt.applyConfigImport(ctx, plan)
	}()
	if applyErr == nil {
		t.Fatal("applyConfigImport succeeded, want failure from the tampered webhook update")
	}
	// Rollback restored the binding value and the consumed undo record.
	if bp := streamKeyPlanSummary(t, e, e.aliceTok, k1ID); num(t, bp, "revertible_defaults") != 1 || num(t, bp, "pending_overrides") != 0 {
		t.Fatalf("summary after rollback = %v, want revertible=1 pending=0", bp)
	}
	if v := keyRelaysByID(t, e, e.aliceTok, k1ID, r1); v["binding_enabled"] != false {
		t.Fatalf("binding after rollback = %v, want restored off", v)
	}
	// Cancel still restores the default the wizard changed.
	status, m, _ = e.do("DELETE", planURL, e.aliceTok, nil)
	if status != http.StatusOK || num(t, m, "defaults_restored") != 1 {
		t.Fatalf("cancel after rollback: status %d body %v", status, m)
	}
	if v := keyRelaysByID(t, e, e.aliceTok, k1ID, r1); v["binding_enabled"] != true {
		t.Fatalf("binding after cancel = %v, want restored on", v)
	}
}

func TestApplyBroadcastPlanRecoversStaleLiveSessionTargets(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	mock := newMockTarget(t)

	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_stale_targets", "title": "Stale Targets"})
	k1ID := numI(t, k1, "id")
	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Stale YT", "rtmp_url": "rtmp://" + mock.addr + "/live",
		"stream_secret": "staleTestSecret1", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create r1: status %d body %v", status, m)
	}
	r1 := numI(t, m["relay"].(map[string]any), "id")
	status, m, _ = e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "twitch", "name": "Stale Twitch", "rtmp_url": "rtmp://" + mock.addr + "/live2",
		"stream_secret": "staleTestSecret2", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create r2: status %d body %v", status, m)
	}
	r2 := numI(t, m["relay"].(map[string]any), "id")
	// r2 is persistently off so only the live override can connect it.
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(r2)+"/stream-keys/"+itoa(k1ID), e.aliceTok, map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatalf("set r2 default off: status %d", status)
	}

	// Start the live relay session with a stale target list that only knows r1
	// (as a transient target-load error at publish start would leave it).
	all := relayTargetConfigs(t, e, k1ID)
	stale := make([]rtmp.RelayTargetConfig, 0, 1)
	for _, c := range all {
		if c.ID == r1 {
			stale = append(stale, c)
		}
	}
	if len(stale) != 1 {
		t.Fatalf("relayTargetConfigs = %+v, want r1 present", all)
	}
	s1, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k1ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_stale_targets", Title: "Stale Targets", RemoteAddr: "127.0.0.1:6611"}, func() {})
	t.Cleanup(func() {
		e.relays.StopStream(s1)
		e.hub.KickAll()
	})
	e.relays.StartStream(s1, func() []rtmp.RelayTargetConfig { return stale })
	waitUntil(t, 3*time.Second, "r1 connected on default", func() bool {
		return relaySnapState(e.relays, k1ID, r1) == rtmp.RelayStateConnected
	})
	select {
	case st := <-mock.starts:
		if st.Info().App != "live" {
			t.Fatalf("initial publish app = %q, want live (r1)", st.Info().App)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the initial publish")
	}

	// The first SetLiveOverrides attempt fails (r2 unknown to the stale session);
	// the handler must refresh the target list and install the overrides instead
	// of falling back to an offline plan.
	planURL := "/api/v1/stream-keys/" + itoa(k1ID) + "/broadcast-plan"
	status, m, _ = e.do("PUT", planURL, e.aliceTok, map[string]any{"targets": []map[string]any{
		{"relay_id": r1, "enabled": false},
		{"relay_id": r2, "enabled": true},
	}})
	if status != http.StatusOK || m["live"] != true {
		t.Fatalf("plan on stale session: status %d body %v", status, m)
	}
	if bp, ok := m["broadcast_plan"].(map[string]any); !ok || num(t, bp, "live_overrides") != 2 || num(t, bp, "pending_overrides") != 0 || num(t, bp, "revertible_defaults") != 0 {
		t.Fatalf("response broadcast_plan = %v, want live=2 pending=0 revertible=0", m["broadcast_plan"])
	}
	if v1 := planRelaysByID(t, m, r1); v1["live_override"] != false {
		t.Fatalf("r1 live_override = %v, want false", v1["live_override"])
	}
	if v2 := planRelaysByID(t, m, r2); v2["live_override"] != true {
		t.Fatalf("r2 live_override = %v, want true", v2["live_override"])
	}
	if plans, _ := e.db.ListRelayPlanOverrides(ctx, k1ID); len(plans) != 0 {
		t.Fatalf("recovery stored offline plan rows: %v", plans)
	}
	waitUntil(t, 3*time.Second, "r1 stopped, r2 connected through the override", func() bool {
		return relaySnapState(e.relays, k1ID, r1) == "" && relaySnapState(e.relays, k1ID, r2) == rtmp.RelayStateConnected
	})
	select {
	case st := <-mock.starts:
		if st.Info().App != "live2" {
			t.Fatalf("recovery publish app = %q, want live2 (r2)", st.Info().App)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the recovery publish")
	}
}
