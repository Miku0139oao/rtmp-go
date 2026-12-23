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

func relayTargetConfigs(t *testing.T, e *testEnv, keyID int64) []rtmp.RelayTargetConfig {
	t.Helper()
	targets, err := e.db.ListRelayTargetsByStreamKey(context.Background(), keyID)
	if err != nil {
		t.Fatalf("ListRelayTargetsByStreamKey(%d): %v", keyID, err)
	}
	cfgs := make([]rtmp.RelayTargetConfig, 0, len(targets))
	for _, t := range targets {
		cfg := rtmp.RelayTargetConfig{
			ID: t.ID, StreamKeyID: keyID, Platform: t.Platform, Name: t.Name,
			RTMPURL: t.RTMPURL, StreamSecret: t.StreamSecret, Enabled: t.IsEnabled,
			IsOneTime: t.IsOneTime, BindingDisabled: t.BindingDisabled,
		}
		if t.PreferredStreamKeyID != nil {
			cfg.CandidateStreamKeyID = *t.PreferredStreamKeyID
		}
		cfgs = append(cfgs, cfg)
	}
	return cfgs
}

func TestSharedRelayBindingSwitchAndLiveOverrideAPI(t *testing.T) {
	e := newTestEnv(t)
	mock := newMockTarget(t)

	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_sw_1", "title": "Alpha"})
	k2 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_sw_2", "title": "Beta"})
	k3 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_sw_3", "title": "Gamma"})
	k1ID, k2ID, k3ID := numI(t, k1, "id"), numI(t, k2, "id"), numI(t, k3, "id")

	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Shared YT", "rtmp_url": "rtmp://" + mock.addr + "/live",
		"stream_secret": "switchTestSecret", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create shared relay: status %d body %v", status, m)
	}
	relayID := numI(t, m["relay"].(map[string]any), "id")
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("bind k2: status %d", status)
	}

	s1, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k1ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_sw_1", Title: "Alpha", RemoteAddr: "127.0.0.1:6201"}, func() {})
	s2, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k2ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_sw_2", Title: "Beta", RemoteAddr: "127.0.0.1:6202"}, func() {})
	t.Cleanup(func() {
		e.relays.StopStream(s1)
		e.relays.StopStream(s2)
		e.hub.KickAll()
	})
	e.relays.StartStream(s1, func() []rtmp.RelayTargetConfig { return relayTargetConfigs(t, e, k1ID) })
	e.relays.StartStream(s2, func() []rtmp.RelayTargetConfig { return relayTargetConfigs(t, e, k2ID) })
	waitUntil(t, 3*time.Second, "k1 owner, k2 standby", func() bool {
		return relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateConnected &&
			relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateStandby
	})
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the initial publish")
	}

	// Binding views expose both the ids and each persistent switch state; a
	// live per-key view reports binding_enabled and omits live_override when
	// none is set.
	v1 := liveRelayByID(t, e, k1ID, relayID)
	if v1["binding_enabled"] != true {
		t.Fatalf("k1 binding_enabled = %v, want true", v1["binding_enabled"])
	}
	if _, present := v1["live_override"]; present {
		t.Fatalf("k1 live_override = %v, want omitted", v1["live_override"])
	}
	lib := relayViewByID(t, e, relayID)
	bindings, _ := lib["bindings"].([]any)
	if len(bindings) != 2 {
		t.Fatalf("library bindings = %v", lib["bindings"])
	}
	for _, bv := range bindings {
		bm := bv.(map[string]any)
		if bm["is_enabled"] != true {
			t.Fatalf("initial binding view = %v, want is_enabled true", bm)
		}
	}
	if _, present := lib["binding_enabled"]; present {
		t.Fatalf("target-level view unexpectedly has binding_enabled: %v", lib["binding_enabled"])
	}

	// Permission and validation errors.
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys/"+itoa(k1ID), e.bobTok, map[string]any{"enabled": false}); status != http.StatusNotFound {
		t.Fatalf("bob toggles binding: status %d, want 404", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys/"+itoa(k1ID), e.aliceTok, map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("binding toggle without enabled: status %d, want 400", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys/"+itoa(k3ID), e.aliceTok, map[string]any{"enabled": false}); status != http.StatusNotFound {
		t.Fatalf("binding toggle for unbound key: status %d, want 404", status)
	}

	// Persistent switch off for the owner key: the standby key takes over, the
	// target stays globally enabled and the other binding is untouched.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys/"+itoa(k1ID), e.aliceTok, map[string]any{"enabled": false})
	if status != http.StatusOK {
		t.Fatalf("switch k1 binding off: status %d body %v", status, m)
	}
	rel := m["relay"].(map[string]any)
	if rel["is_enabled"] != true {
		t.Fatalf("target global switch changed by binding toggle: %v", rel["is_enabled"])
	}
	if active, ok := rel["active_stream_key_id"].(float64); !ok || int64(active) != k2ID {
		t.Fatalf("active after binding switch = %v, want %d", rel["active_stream_key_id"], k2ID)
	}
	for _, bv := range rel["bindings"].([]any) {
		bm := bv.(map[string]any)
		want := int64(num(t, bm, "stream_key_id")) != k1ID
		if bm["is_enabled"] != want {
			t.Fatalf("binding view after switch = %v, want is_enabled %v", bm, want)
		}
	}
	waitUntil(t, 3*time.Second, "k2 promoted, k1 has no worker or standby", func() bool {
		return relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateConnected &&
			len(e.relays.Snapshot(k1ID)) == 0
	})
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the promoted publish")
	}
	v1 = liveRelayByID(t, e, k1ID, relayID)
	if v1["state"] != rtmp.RelayStateDisabled || v1["binding_enabled"] != false {
		t.Fatalf("k1 view after binding off = state %v binding_enabled %v", v1["state"], v1["binding_enabled"])
	}
	if v2 := liveRelayByID(t, e, k2ID, relayID); v2["state"] != rtmp.RelayStateConnected || v2["binding_enabled"] != true {
		t.Fatalf("k2 view after promotion = state %v binding_enabled %v", v2["state"], v2["binding_enabled"])
	}

	// Live override endpoint errors: non-owner, unbound key, offline key.
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID)+"/live", e.bobTok, map[string]any{"enabled": true}); status != http.StatusNotFound {
		t.Fatalf("bob live override: status %d, want 404", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k3ID)+"/relays/"+itoa(relayID)+"/live", e.aliceTok, map[string]any{"enabled": true}); status != http.StatusNotFound {
		t.Fatalf("live override for unbound key: status %d, want 404", status)
	}

	// Temporary override on for k1 (persistent binding still off): k1 becomes
	// eligible but the current owner k2 stays sticky, so k1 is on standby.
	status, m, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID)+"/live", e.aliceTok, map[string]any{"enabled": true})
	if status != http.StatusOK {
		t.Fatalf("live override k1 on: status %d body %v", status, m)
	}
	ov1 := m["relay"].(map[string]any)
	if ov1["live_override"] != true || ov1["binding_enabled"] != false {
		t.Fatalf("k1 override view = live_override %v binding_enabled %v", ov1["live_override"], ov1["binding_enabled"])
	}
	if ov1["state"] != rtmp.RelayStateStandby {
		t.Fatalf("k1 override view state = %v, want standby", ov1["state"])
	}
	if v := relayViewByID(t, e, relayID); int64(num(t, v, "active_stream_key_id")) != k2ID {
		t.Fatalf("active after k1 override on = %v, want %d", v["active_stream_key_id"], k2ID)
	}

	// Temporary override off for the owner k2: k1 is promoted through its
	// temporary override; k2 reports disabled with live_override false while
	// its persistent binding stays enabled.
	status, m, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays/"+itoa(relayID)+"/live", e.aliceTok, map[string]any{"enabled": false})
	if status != http.StatusOK {
		t.Fatalf("live override k2 off: status %d body %v", status, m)
	}
	ov2 := m["relay"].(map[string]any)
	if ov2["live_override"] != false || ov2["binding_enabled"] != true || ov2["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("k2 override off view = state %v live_override %v binding_enabled %v", ov2["state"], ov2["live_override"], ov2["binding_enabled"])
	}
	waitUntil(t, 3*time.Second, "k1 pushes through temporary override", func() bool {
		return relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateConnected &&
			len(e.relays.Snapshot(k2ID)) == 0
	})
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the publish from k1 override")
	}
	v1 = liveRelayByID(t, e, k1ID, relayID)
	if v1["state"] != rtmp.RelayStateConnected || v1["live_override"] != true || v1["binding_enabled"] != false {
		t.Fatalf("k1 override view = state %v live_override %v binding_enabled %v", v1["state"], v1["live_override"], v1["binding_enabled"])
	}

	// Clearing k1's override (empty body) returns it to its persistent off
	// binding; with k2's override off too nothing publishes.
	status, m, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID)+"/live", e.aliceTok, nil)
	if status != http.StatusOK {
		t.Fatalf("clear k1 override: status %d body %v", status, m)
	}
	cleared := m["relay"].(map[string]any)
	if _, present := cleared["live_override"]; present {
		t.Fatalf("cleared k1 live_override = %v, want omitted", cleared["live_override"])
	}
	if cleared["binding_enabled"] != false || cleared["state"] != rtmp.RelayStateDisabled {
		t.Fatalf("cleared k1 view = binding_enabled %v state %v", cleared["binding_enabled"], cleared["state"])
	}
	waitUntil(t, 2*time.Second, "no owner while both effective switches are off", func() bool {
		return len(e.relays.Snapshot(k1ID)) == 0 && len(e.relays.Snapshot(k2ID)) == 0 && e.relays.ActiveStreamKey(relayID) == 0
	})
	select {
	case s := <-mock.starts:
		t.Fatalf("unexpected publish from %s while both overrides/bindings off", s.Info().StreamKey)
	case <-time.After(250 * time.Millisecond):
	}

	// Explicit null clears k2's override: back to its persistent on binding and
	// it is promoted again.
	status, m, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays/"+itoa(relayID)+"/live", e.aliceTok, map[string]any{"enabled": nil})
	if status != http.StatusOK {
		t.Fatalf("clear k2 override: status %d body %v", status, m)
	}
	if _, present := m["relay"].(map[string]any)["live_override"]; present {
		t.Fatalf("cleared k2 live_override = %v, want omitted", m["relay"].(map[string]any)["live_override"])
	}
	waitUntil(t, 3*time.Second, "k2 promoted after clearing override", func() bool {
		return relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateConnected
	})
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the publish after clearing k2 override")
	}

	// Switching k1's persistent binding back on while k2 owns makes k1 standby.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys/"+itoa(k1ID), e.aliceTok, map[string]any{"enabled": true})
	if status != http.StatusOK {
		t.Fatalf("switch k1 binding on: status %d body %v", status, m)
	}
	waitUntil(t, 2*time.Second, "k1 standby after binding re-enabled", func() bool {
		return relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateStandby &&
			relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateConnected
	})
	v1 = liveRelayByID(t, e, k1ID, relayID)
	if v1["state"] != rtmp.RelayStateStandby || v1["binding_enabled"] != true {
		t.Fatalf("k1 view after binding re-enabled = state %v binding_enabled %v", v1["state"], v1["binding_enabled"])
	}

	// Offline key: live override reports 409 once the key is no longer live.
	mgrState := e.relays
	mgrState.StopStream(s1)
	mgrState.StopStream(s2)
	// Re-register nothing: the keys now have no relay sessions, so the override
	// endpoint refuses them as not live.
	status, m, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays/"+itoa(relayID)+"/live", e.aliceTok, map[string]any{"enabled": true})
	if status != http.StatusConflict {
		t.Fatalf("live override for offline key: status %d body %v, want 409", status, m)
	}

	// Audit entries exist for both kinds of switch and never contain the secret.
	bindingEntries, _, _ := auditEntries(t, e, "?action=relay.binding_toggle")
	var bindingHit map[string]any
	for _, entry := range bindingEntries {
		if entry["result"] == "success" && entry["target_id"] == itoa(relayID) {
			bindingHit = entry
			break
		}
	}
	if bindingHit == nil {
		t.Fatalf("missing relay.binding_toggle audit entry: %v", bindingEntries)
	}
	if detail, _ := bindingHit["detail"].(map[string]any); detail == nil || detail["bound_key_id"] == nil || detail["enabled"] == nil {
		t.Fatalf("binding_toggle audit detail = %v", bindingHit["detail"])
	}
	liveEntries, _, _ := auditEntries(t, e, "?action=relay.live_toggle")
	var liveHit map[string]any
	for _, entry := range liveEntries {
		if entry["result"] == "success" && entry["target_id"] == itoa(relayID) {
			liveHit = entry
			break
		}
	}
	if liveHit == nil {
		t.Fatalf("missing relay.live_toggle audit entry: %v", liveEntries)
	}
	rawAudit, _ := json.Marshal([]any{bindingEntries, liveEntries})
	if strings.Contains(string(rawAudit), "switchTestSecret") {
		t.Fatalf("audit entries leaked relay secret: %s", rawAudit)
	}
}

func TestRelaySwitchRequiresKeyAndTargetOwnership(t *testing.T) {
	e := newTestEnv(t)
	mock := newMockTarget(t)
	bobKey := createKey(t, e, e.bobTok, map[string]any{"app_name": "bobapp", "stream_key": "bob_auth_1", "title": "Bob Key"})
	bobKeyID := numI(t, bobKey, "id")

	// Admin creates a target owned by alice and binds bob's key to it.
	status, m, _ := e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"user_id": e.alice.ID, "platform": "youtube", "name": "Alice Target",
		"rtmp_url": "rtmp://" + mock.addr + "/live", "stream_secret": "authTestSecret",
		"stream_key_ids": []int64{bobKeyID}, "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("admin create relay for alice: status %d body %v", status, m)
	}
	relayID := numI(t, m["relay"].(map[string]any), "id")

	bobStream, _ := e.hub.Register(rtmp.PublishInfo{
		StreamKeyID: bobKeyID, UserID: e.bob.ID, Username: "bob",
		App: "bobapp", StreamKey: "bob_auth_1", Title: "Bob Key", RemoteAddr: "127.0.0.1:6401",
	}, func() {})
	t.Cleanup(func() {
		e.relays.StopStream(bobStream)
		e.hub.KickAll()
	})
	e.relays.StartStream(bobStream, func() []rtmp.RelayTargetConfig { return relayTargetConfigs(t, e, bobKeyID) })
	waitUntil(t, 3*time.Second, "bob publishes to alice target", func() bool {
		return relaySnapState(e.relays, bobKeyID, relayID) == rtmp.RelayStateConnected
	})

	// Alice owns the target but not bob's key: she may neither flip bob's
	// persistent binding switch nor toggle his live override.
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys/"+itoa(bobKeyID), e.aliceTok, map[string]any{"enabled": false}); status != http.StatusNotFound {
		t.Fatalf("alice toggles bob binding: status %d, want 404", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(bobKeyID)+"/relays/"+itoa(relayID)+"/live", e.aliceTok, map[string]any{"enabled": false}); status != http.StatusNotFound {
		t.Fatalf("alice overrides bob live session: status %d, want 404", status)
	}
	// Bob owns the key but not the target.
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys/"+itoa(bobKeyID), e.bobTok, map[string]any{"enabled": false}); status != http.StatusNotFound {
		t.Fatalf("bob toggles binding on alice target: status %d, want 404", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(bobKeyID)+"/relays/"+itoa(relayID)+"/live", e.bobTok, map[string]any{"enabled": false}); status != http.StatusNotFound {
		t.Fatalf("bob overrides live session on alice target: status %d, want 404", status)
	}
	// Inspect bob's stream through the admin session (non-admins only list
	// their own streams).
	_, streamsResp, _ := e.do("GET", "/api/v1/streams", e.adminTok, nil)
	var bobRelay map[string]any
	for _, sv := range streamsResp["streams"].([]any) {
		sm := sv.(map[string]any)
		if int64(num(t, sm, "stream_key_id")) != bobKeyID {
			continue
		}
		for _, rv := range sm["relays"].([]any) {
			rm := rv.(map[string]any)
			if int64(num(t, rm, "id")) == relayID {
				bobRelay = rm
			}
		}
	}
	if bobRelay == nil {
		t.Fatalf("relay %d not found on bob's live stream", relayID)
	}
	if bobRelay["state"] != rtmp.RelayStateConnected || bobRelay["binding_enabled"] != true {
		t.Fatalf("unauthorized calls changed bob relay = state %v binding_enabled %v", bobRelay["state"], bobRelay["binding_enabled"])
	}
	if _, ok := e.relays.LiveOverride(bobKeyID, relayID); ok {
		t.Fatal("unauthorized live override was stored")
	}

	// Admins may manage any bound key; the binding switch and live override
	// still work for them.
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys/"+itoa(bobKeyID), e.adminTok, map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatalf("admin toggles bob binding: status %d", status)
	}
	waitUntil(t, 2*time.Second, "admin switch-off stops bob relay", func() bool {
		return len(e.relays.Snapshot(bobKeyID)) == 0
	})
	status, _, _ = e.do("PUT", "/api/v1/stream-keys/"+itoa(bobKeyID)+"/relays/"+itoa(relayID)+"/live", e.adminTok, map[string]any{"enabled": true})
	if status != http.StatusOK {
		t.Fatalf("admin live override on bob: status %d, want 200", status)
	}
	if v, ok := e.relays.LiveOverride(bobKeyID, relayID); !ok || !v {
		t.Fatalf("admin override = (%v, %v), want (true, true)", v, ok)
	}
}

func TestConfigExportImportBindingEnabled(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	mock := newMockTarget(t)
	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_bind_1", "title": "Alpha"})
	k2 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_bind_2", "title": "Beta"})
	k1ID, k2ID := numI(t, k1, "id"), numI(t, k2, "id")
	status, m, _ := e.do("POST", "/api/v1/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Shared", "rtmp_url": "rtmp://" + mock.addr + "/live",
		"stream_secret": "bindingExportSecret", "stream_key_ids": []int64{k1ID, k2ID}, "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay: status %d body %v", status, m)
	}
	relayID := numI(t, m["relay"].(map[string]any), "id")
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/stream-keys/"+itoa(k2ID), e.aliceTok, map[string]any{"enabled": false}); status != http.StatusOK {
		t.Fatalf("switch Beta binding off: status %d", status)
	}

	rawExport, resp := e.doRaw("GET", "/api/v1/config/export", e.adminTok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("export: status %d body %s", resp.status, rawExport)
	}
	if strings.Contains(string(rawExport), "bindingExportSecret") {
		t.Fatal("config export leaked relay secret")
	}
	var exported map[string]any
	if err := json.Unmarshal(rawExport, &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	exportedEnabled := map[string]bool{}
	for _, bv := range exported["bindings"].([]any) {
		bm := bv.(map[string]any)
		title := bm["stream_key"].(map[string]any)["title"].(string)
		enabled, ok := bm["is_enabled"].(bool)
		if !ok {
			t.Fatalf("exported binding missing is_enabled: %v", bm)
		}
		exportedEnabled[title] = enabled
	}
	if !exportedEnabled["Alpha"] || exportedEnabled["Beta"] {
		t.Fatalf("exported binding switches = %v, want Alpha=true Beta=false", exportedEnabled)
	}

	// Import into a fresh instance: Alpha stays enabled, Beta is created off.
	e2 := newTestEnv(t)
	rawApply, resp := e2.doRaw("POST", "/api/v1/config/import", e2.adminTok, string(rawExport))
	if resp.status != http.StatusOK {
		t.Fatalf("import: status %d body %s", resp.status, rawApply)
	}
	applied, _ := decodeImportResult(t, rawApply)
	if !applied.Applied {
		t.Fatalf("import not applied: %+v", applied)
	}
	keysByTitle := func(en *testEnv) map[string]db.StreamKey {
		keys, err := en.db.ListStreamKeys(ctx, nil)
		if err != nil {
			t.Fatalf("ListStreamKeys: %v", err)
		}
		out := make(map[string]db.StreamKey, len(keys))
		for _, k := range keys {
			out[k.Title] = k
		}
		return out
	}
	relayByName := func(en *testEnv) db.RelayTarget {
		relays, err := en.db.ListRelayTargets(ctx, nil)
		if err != nil {
			t.Fatalf("ListRelayTargets: %v", err)
		}
		for _, r := range relays {
			if r.Name == "Shared" {
				return r
			}
		}
		t.Fatal("imported relay Shared not found")
		return db.RelayTarget{}
	}
	bindingStates := func(en *testEnv) map[string]bool {
		keys := keysByTitle(en)
		relay := relayByName(en)
		states, err := en.db.ListRelayBindingStates(ctx)
		if err != nil {
			t.Fatalf("ListRelayBindingStates: %v", err)
		}
		out := map[string]bool{}
		for _, b := range states[relay.ID] {
			for title, k := range keys {
				if k.ID == b.StreamKeyID {
					out[title] = b.IsEnabled
				}
			}
		}
		return out
	}
	got := bindingStates(e2)
	if !got["Alpha"] || got["Beta"] {
		t.Fatalf("imported binding switches = %v, want Alpha=true Beta=false", got)
	}

	// Older exports without is_enabled keep every binding enabled.
	var legacy map[string]any
	if err := json.Unmarshal(rawExport, &legacy); err != nil {
		t.Fatalf("clone export: %v", err)
	}
	for _, bv := range legacy["bindings"].([]any) {
		delete(bv.(map[string]any), "is_enabled")
	}
	legacyRaw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy export: %v", err)
	}
	e3 := newTestEnv(t)
	rawLegacy, resp := e3.doRaw("POST", "/api/v1/config/import", e3.adminTok, string(legacyRaw))
	if resp.status != http.StatusOK {
		t.Fatalf("legacy import: status %d body %s", resp.status, rawLegacy)
	}
	got = bindingStates(e3)
	if !got["Alpha"] || !got["Beta"] {
		t.Fatalf("legacy import binding switches = %v, want both enabled", got)
	}

	// Importing changed switches updates the existing bindings and hot-applies
	// to live sessions: swap Alpha off / Beta on while both keys are live.
	relay := relayByName(e2)
	relay.StreamSecret = "switchImportSecret"
	relay.IsEnabled = true
	if _, err := e2.db.UpdateRelayTargetFields(ctx, &relay, "switchImportSecret"); err != nil {
		t.Fatalf("prepare imported relay: %v", err)
	}
	keys := keysByTitle(e2)
	alpha, beta := keys["Alpha"], keys["Beta"]
	s1, _ := e2.hub.Register(rtmp.PublishInfo{StreamKeyID: alpha.ID, UserID: e2.alice.ID, Username: "alice", App: alpha.AppName, StreamKey: alpha.StreamKey, Title: alpha.Title, RemoteAddr: "127.0.0.1:6301"}, func() {})
	s2, _ := e2.hub.Register(rtmp.PublishInfo{StreamKeyID: beta.ID, UserID: e2.alice.ID, Username: "alice", App: beta.AppName, StreamKey: beta.StreamKey, Title: beta.Title, RemoteAddr: "127.0.0.1:6302"}, func() {})
	t.Cleanup(func() {
		e2.relays.StopStream(s1)
		e2.relays.StopStream(s2)
		e2.hub.KickAll()
	})
	e2.relays.StartStream(s1, func() []rtmp.RelayTargetConfig { return relayTargetConfigs(t, e2, alpha.ID) })
	e2.relays.StartStream(s2, func() []rtmp.RelayTargetConfig { return relayTargetConfigs(t, e2, beta.ID) })
	waitUntil(t, 3*time.Second, "Alpha owns while Beta binding is off", func() bool {
		return relaySnapState(e2.relays, alpha.ID, relay.ID) == rtmp.RelayStateConnected &&
			len(e2.relays.Snapshot(beta.ID)) == 0
	})
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the Alpha publish")
	}
	for _, bv := range exported["bindings"].([]any) {
		bm := bv.(map[string]any)
		bm["is_enabled"] = bm["stream_key"].(map[string]any)["title"] == "Beta"
	}
	swappedRaw, err := json.Marshal(exported)
	if err != nil {
		t.Fatalf("marshal swapped export: %v", err)
	}
	rawSwapped, resp := e2.doRaw("POST", "/api/v1/config/import", e2.adminTok, string(swappedRaw))
	if resp.status != http.StatusOK {
		t.Fatalf("swapped import: status %d body %s", resp.status, rawSwapped)
	}
	swapped, _ := decodeImportResult(t, rawSwapped)
	if swapped.Sections["bindings"].Updated != 2 || swapped.Sections["bindings"].Added != 0 || swapped.Sections["bindings"].Skipped != 0 {
		t.Fatalf("swapped import binding section = %+v", swapped.Sections["bindings"])
	}
	got = bindingStates(e2)
	if got["Alpha"] || !got["Beta"] {
		t.Fatalf("swapped binding switches = %v, want Alpha=false Beta=true", got)
	}
	waitUntil(t, 3*time.Second, "Beta takes over after swapped import", func() bool {
		return relaySnapState(e2.relays, beta.ID, relay.ID) == rtmp.RelayStateConnected &&
			len(e2.relays.Snapshot(alpha.ID)) == 0
	})
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the Beta publish after swapped import")
	}

	// Re-importing the same file is a no-op.
	rawDry, resp := e2.doRaw("POST", "/api/v1/config/import?dry_run=true", e2.adminTok, string(swappedRaw))
	if resp.status != http.StatusOK {
		t.Fatalf("dry-run re-import: status %d body %s", resp.status, rawDry)
	}
	dry, _ := decodeImportResult(t, rawDry)
	if dry.Sections["bindings"].Skipped != 2 || dry.Sections["bindings"].Updated != 0 {
		t.Fatalf("dry-run re-import binding section = %+v", dry.Sections["bindings"])
	}

	// Importing a legacy export (no is_enabled) onto existing bindings must not
	// re-enable a binding that is currently switched off: the missing field
	// carries no switch intent, so existing bindings are left untouched.
	rawLegacyExisting, resp := e2.doRaw("POST", "/api/v1/config/import", e2.adminTok, string(legacyRaw))
	if resp.status != http.StatusOK {
		t.Fatalf("legacy import onto existing: status %d body %s", resp.status, rawLegacyExisting)
	}
	legacyExisting, _ := decodeImportResult(t, rawLegacyExisting)
	if legacyExisting.Sections["bindings"].Skipped != 2 || legacyExisting.Sections["bindings"].Updated != 0 || legacyExisting.Sections["bindings"].Added != 0 {
		t.Fatalf("legacy import onto existing binding section = %+v", legacyExisting.Sections["bindings"])
	}
	got = bindingStates(e2)
	if got["Alpha"] || !got["Beta"] {
		t.Fatalf("legacy import changed stored switches: %v, want Alpha=false Beta=true", got)
	}
}
