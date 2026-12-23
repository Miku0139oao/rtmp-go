package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"rtmp-relay/internal/rtmp"
)

func liveRelayByID(t *testing.T, e *testEnv, keyID, relayID int64) map[string]any {
	t.Helper()
	_, m, _ := e.do("GET", "/api/v1/streams", e.aliceTok, nil)
	for _, sv := range m["streams"].([]any) {
		sm := sv.(map[string]any)
		if int64(num(t, sm, "stream_key_id")) != keyID {
			continue
		}
		for _, rv := range sm["relays"].([]any) {
			rm := rv.(map[string]any)
			if int64(num(t, rm, "id")) == relayID {
				return rm
			}
		}
	}
	t.Fatalf("relay %d not found on live stream key %d", relayID, keyID)
	return nil
}

func relayViewByID(t *testing.T, e *testEnv, relayID int64) map[string]any {
	t.Helper()
	_, m, _ := e.do("GET", "/api/v1/relays", e.adminTok, nil)
	for _, rv := range m["relays"].([]any) {
		rm := rv.(map[string]any)
		if int64(num(t, rm, "id")) == relayID {
			return rm
		}
	}
	t.Fatalf("relay %d not found in library", relayID)
	return nil
}

func relaySnapState(mgr *rtmp.RelayManager, keyID, targetID int64) string {
	for _, rt := range mgr.Snapshot(keyID) {
		if rt.TargetID == targetID {
			return rt.State
		}
	}
	return ""
}

func TestSharedRelayCandidateAPIAndHotSwitch(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	mock := newMockTarget(t)

	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_cand_1", "title": "Alpha"})
	k2 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_cand_2", "title": "Beta"})
	k3 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_cand_3", "title": "Gamma"})
	k1ID, k2ID, k3ID := numI(t, k1, "id"), numI(t, k2, "id"), numI(t, k3, "id")

	status, m, _ := e.do("POST", "/api/v1/stream-keys/"+itoa(k1ID)+"/relays", e.aliceTok, map[string]any{
		"platform": "youtube", "name": "Shared YT", "rtmp_url": "rtmp://" + mock.addr + "/live",
		"stream_secret": "sharedCandidateSecret", "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create shared relay: status %d body %v", status, m)
	}
	relayID := numI(t, m["relay"].(map[string]any), "id")
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("bind k2: status %d", status)
	}

	s1, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k1ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_cand_1", Title: "Alpha", RemoteAddr: "127.0.0.1:6101"}, func() {})
	s2, _ := e.hub.Register(rtmp.PublishInfo{StreamKeyID: k2ID, UserID: e.alice.ID, Username: "alice", App: "live", StreamKey: "alice_cand_2", Title: "Beta", RemoteAddr: "127.0.0.1:6102"}, func() {})
	t.Cleanup(func() {
		e.relays.StopStream(s1)
		e.relays.StopStream(s2)
		e.hub.KickAll()
	})
	startSession := func(s *rtmp.Stream, keyID int64) {
		tgt, err := e.db.GetRelayTarget(ctx, relayID)
		if err != nil {
			t.Fatalf("GetRelayTarget: %v", err)
		}
		cfg := rtmp.RelayTargetConfig{
			ID: tgt.ID, StreamKeyID: keyID, Platform: tgt.Platform, Name: tgt.Name,
			RTMPURL: tgt.RTMPURL, StreamSecret: tgt.StreamSecret, Enabled: tgt.IsEnabled, IsOneTime: tgt.IsOneTime,
		}
		if tgt.PreferredStreamKeyID != nil {
			cfg.CandidateStreamKeyID = *tgt.PreferredStreamKeyID
		}
		e.relays.StartStream(s, func() []rtmp.RelayTargetConfig { return []rtmp.RelayTargetConfig{cfg} })
	}
	startSession(s1, k1ID)
	startSession(s2, k2ID)
	waitUntil(t, 3*time.Second, "k1 elected owner, k2 on standby", func() bool {
		return relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateConnected &&
			relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateStandby
	})

	// Per-stream views: the owner publishes, the other bound live key reports
	// standby and never opens a second publish connection.
	ownerView := liveRelayByID(t, e, k1ID, relayID)
	if ownerView["state"] != rtmp.RelayStateConnected {
		t.Fatalf("owner relay state = %v", ownerView["state"])
	}
	if active, ok := ownerView["active_stream_key_id"].(float64); !ok || int64(active) != k1ID {
		t.Fatalf("owner view active_stream_key_id = %v, want %d", ownerView["active_stream_key_id"], k1ID)
	}
	if pref, present := ownerView["preferred_stream_key_id"]; !present || pref != nil {
		t.Fatalf("owner view preferred_stream_key_id = %v (present=%v), want null", pref, present)
	}
	standbyView := liveRelayByID(t, e, k2ID, relayID)
	if standbyView["state"] != rtmp.RelayStateStandby {
		t.Fatalf("standby relay state = %v, want standby", standbyView["state"])
	}
	if active, ok := standbyView["active_stream_key_id"].(float64); !ok || int64(active) != k1ID {
		t.Fatalf("standby view active_stream_key_id = %v, want %d", standbyView["active_stream_key_id"], k1ID)
	}
	// Target-level view merges the owner runtime, not the first bound key.
	libView := relayViewByID(t, e, relayID)
	if libView["state"] != rtmp.RelayStateConnected && libView["state"] != rtmp.RelayStateConnecting {
		t.Fatalf("library relay state = %v", libView["state"])
	}
	if active, ok := libView["active_stream_key_id"].(float64); !ok || int64(active) != k1ID {
		t.Fatalf("library active_stream_key_id = %v, want %d", libView["active_stream_key_id"], k1ID)
	}
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the owner publish")
	}
	select {
	case s := <-mock.starts:
		t.Fatalf("unexpected second publish (app=%s key=%s) from standby key", s.Info().App, s.Info().StreamKey)
	case <-time.After(250 * time.Millisecond):
	}

	// Permission and validation errors.
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/candidate", e.bobTok, map[string]any{"stream_key_id": k2ID}); status != http.StatusNotFound {
		t.Fatalf("bob selects candidate: status %d, want 404", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/candidate", e.aliceTok, map[string]any{"stream_key_id": k3ID}); status != http.StatusBadRequest {
		t.Fatalf("candidate not bound: status %d, want 400", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/candidate", e.aliceTok, map[string]any{"stream_key_id": 0}); status != http.StatusBadRequest {
		t.Fatalf("invalid candidate id: status %d, want 400", status)
	}
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/candidate", e.aliceTok, map[string]any{}); status != http.StatusOK {
		t.Fatalf("empty candidate body (clear): status %d, want 200", status)
	}

	// Selecting k2 as candidate hot-switches ownership immediately.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/candidate", e.aliceTok, map[string]any{"stream_key_id": k2ID})
	if status != http.StatusOK {
		t.Fatalf("select candidate k2: status %d body %v", status, m)
	}
	rel := m["relay"].(map[string]any)
	if pref, ok := rel["preferred_stream_key_id"].(float64); !ok || int64(pref) != k2ID {
		t.Fatalf("candidate response preferred = %v, want %d", rel["preferred_stream_key_id"], k2ID)
	}
	if active, ok := rel["active_stream_key_id"].(float64); !ok || int64(active) != k2ID {
		t.Fatalf("candidate response active = %v, want %d", rel["active_stream_key_id"], k2ID)
	}
	waitUntil(t, 3*time.Second, "k2 takes over, k1 standby", func() bool {
		return relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateConnected &&
			relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateStandby
	})
	select {
	case <-mock.starts:
	case <-time.After(3 * time.Second):
		t.Fatal("mock platform did not receive the candidate publish")
	}
	if v := liveRelayByID(t, e, k2ID, relayID); v["state"] != rtmp.RelayStateConnected {
		t.Fatalf("k2 live view state = %v", v["state"])
	}
	if v := liveRelayByID(t, e, k1ID, relayID); v["state"] != rtmp.RelayStateStandby {
		t.Fatalf("k1 live view state = %v", v["state"])
	}

	// The switch is recorded in the audit log without any secret material.
	entries, _, _ := auditEntries(t, e, "?action=relay.select_key")
	var hit map[string]any
	for _, entry := range entries {
		if entry["result"] == "success" && entry["target_id"] == itoa(relayID) {
			hit = entry
			break
		}
	}
	if hit == nil {
		t.Fatalf("missing relay.select_key audit entry: %v", entries)
	}
	detail, _ := hit["detail"].(map[string]any)
	if got := int64(num(t, detail, "candidate_key_id")); got != k2ID {
		t.Fatalf("audit candidate_key_id = %d, want %d", got, k2ID)
	}
	rawAudit, _ := json.Marshal(hit)
	if strings.Contains(string(rawAudit), "sharedCandidateSecret") {
		t.Fatalf("audit entry leaked relay secret: %s", rawAudit)
	}

	// Clearing the candidate restores automatic election but keeps the
	// current owner until it ends.
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/candidate", e.aliceTok, map[string]any{"stream_key_id": nil})
	if status != http.StatusOK {
		t.Fatalf("clear candidate: status %d body %v", status, m)
	}
	if pref, present := m["relay"].(map[string]any)["preferred_stream_key_id"]; !present || pref != nil {
		t.Fatalf("cleared candidate preferred = %v (present=%v), want null", pref, present)
	}
	time.Sleep(150 * time.Millisecond)
	if got := relaySnapState(e.relays, k2ID, relayID); got != rtmp.RelayStateConnected {
		t.Fatalf("owner after clearing candidate = %q, want connected", got)
	}

	// Unbinding the candidate key clears the stored preference and promotes
	// the remaining live key.
	if status, _, _ := e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/candidate", e.aliceTok, map[string]any{"stream_key_id": k2ID}); status != http.StatusOK {
		t.Fatalf("re-select candidate k2: status %d", status)
	}
	// k2 is already the sticky owner, so re-selecting it must not reconnect.
	if got := relaySnapState(e.relays, k2ID, relayID); got != rtmp.RelayStateConnected {
		t.Fatalf("k2 state after re-selecting same candidate = %q, want connected", got)
	}
	select {
	case <-mock.starts:
		t.Fatal("re-selecting the current owner unexpectedly reconnected the platform publish")
	case <-time.After(150 * time.Millisecond):
	}
	if status, _, _ := e.do("DELETE", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("unbind k2: status %d", status)
	}
	waitUntil(t, 3*time.Second, "k2 loses target and k1 takes over", func() bool {
		return len(e.relays.Snapshot(k2ID)) == 0 && relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateConnected
	})
	libView = relayViewByID(t, e, relayID)
	if pref, present := libView["preferred_stream_key_id"]; !present || pref != nil {
		t.Fatalf("preferred after unbinding candidate = %v (present=%v), want null", pref, present)
	}
	if active, ok := libView["active_stream_key_id"].(float64); !ok || int64(active) != k1ID {
		t.Fatalf("active after unbinding candidate = %v, want %d", libView["active_stream_key_id"], k1ID)
	}

	// Re-binding k2 while both keys are live adds it back on standby: the
	// preference cleared by the unbind must not resurface as a stale candidate.
	if status, _, _ := e.do("PUT", "/api/v1/stream-keys/"+itoa(k2ID)+"/relays/"+itoa(relayID), e.aliceTok, nil); status != http.StatusOK {
		t.Fatalf("re-bind k2: status %d", status)
	}
	waitUntil(t, 2*time.Second, "re-bound k2 on standby under k1", func() bool {
		return relaySnapState(e.relays, k2ID, relayID) == rtmp.RelayStateStandby &&
			relaySnapState(e.relays, k1ID, relayID) == rtmp.RelayStateConnected
	})
	if active := int64(num(t, relayViewByID(t, e, relayID), "active_stream_key_id")); active != k1ID {
		t.Fatalf("active after re-bind = %d, want %d", active, k1ID)
	}
}

func TestConfigExportImportCandidateKey(t *testing.T) {
	e := newTestEnv(t)
	k1 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_cand_rt_1", "title": "Alpha"})
	k2 := createKey(t, e, e.aliceTok, map[string]any{"app_name": "live", "stream_key": "alice_cand_rt_2", "title": "Beta"})
	k1ID, k2ID := numI(t, k1, "id"), numI(t, k2, "id")
	status, m, _ := e.do("POST", "/api/v1/relays", e.adminTok, map[string]any{
		"platform": "youtube", "name": "Shared", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2",
		"stream_secret": "candidateExportSecret", "user_id": e.alice.ID,
		"stream_key_ids": []int64{k1ID, k2ID}, "is_enabled": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay: status %d body %v", status, m)
	}
	relayID := numI(t, m["relay"].(map[string]any), "id")
	status, m, _ = e.do("PUT", "/api/v1/relays/"+itoa(relayID)+"/candidate", e.aliceTok, map[string]any{"stream_key_id": k2ID})
	if status != http.StatusOK {
		t.Fatalf("select candidate: status %d body %v", status, m)
	}

	rawExport, resp := e.doRaw("GET", "/api/v1/config/export", e.adminTok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("export: status %d body %s", resp.status, rawExport)
	}
	if strings.Contains(string(rawExport), "candidateExportSecret") {
		t.Fatal("config export leaked relay secret")
	}
	var exported map[string]any
	if err := json.Unmarshal(rawExport, &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	var exportedRelay map[string]any
	for _, rv := range exported["relays"].([]any) {
		rm := rv.(map[string]any)
		if rm["name"] == "Shared" {
			exportedRelay = rm
		}
	}
	if exportedRelay == nil {
		t.Fatalf("exported relay missing: %v", exported["relays"])
	}
	cand, _ := exportedRelay["candidate_stream_key"].(map[string]any)
	if cand == nil || cand["owner"] != "alice" || cand["app_name"] != "live" || cand["title"] != "Beta" {
		t.Fatalf("exported candidate_stream_key = %v", exportedRelay["candidate_stream_key"])
	}

	// A fresh instance imports the file: the candidate key resolves to the
	// newly created stream key and the relay is created disabled (secret is
	// never exported).
	e2 := newTestEnv(t)
	rawApply, resp := e2.doRaw("POST", "/api/v1/config/import", e2.adminTok, string(rawExport))
	if resp.status != http.StatusOK {
		t.Fatalf("import: status %d body %s", resp.status, rawApply)
	}
	applied, _ := decodeImportResult(t, rawApply)
	if applied.DryRun || !applied.Applied {
		t.Fatalf("import flags = %+v", applied)
	}
	if applied.Summary.Added != 5 || applied.Summary.Updated != 0 || applied.Summary.Skipped != 3 {
		t.Fatalf("import summary = %+v (sections %+v)", applied.Summary, applied.Sections)
	}
	_, keysM, _ := e2.do("GET", "/api/v1/stream-keys", e2.adminTok, nil)
	var newBetaID int64
	for _, kv := range keysM["stream_keys"].([]any) {
		km := kv.(map[string]any)
		if km["title"] == "Beta" {
			newBetaID = int64(num(t, km, "id"))
		}
	}
	if newBetaID == 0 {
		t.Fatalf("imported Beta stream key missing: %v", keysM)
	}
	_, relaysM, _ := e2.do("GET", "/api/v1/relays", e2.adminTok, nil)
	var imported map[string]any
	for _, rv := range relaysM["relays"].([]any) {
		rm := rv.(map[string]any)
		if rm["name"] == "Shared" {
			imported = rm
		}
	}
	if imported == nil {
		t.Fatalf("imported relay missing: %v", relaysM)
	}
	pref, ok := imported["preferred_stream_key_id"].(float64)
	if !ok || int64(pref) != newBetaID {
		t.Fatalf("imported preferred_stream_key_id = %v, want %d", imported["preferred_stream_key_id"], newBetaID)
	}
	if len(imported["bound_stream_key_ids"].([]any)) != 2 {
		t.Fatalf("imported bound keys = %v", imported["bound_stream_key_ids"])
	}

	// Re-importing the same file is a no-op (relay, bindings and candidate all
	// skipped).
	rawDry, resp := e2.doRaw("POST", "/api/v1/config/import?dry_run=true", e2.adminTok, string(rawExport))
	if resp.status != http.StatusOK {
		t.Fatalf("dry-run re-import: status %d body %s", resp.status, rawDry)
	}
	dry, _ := decodeImportResult(t, rawDry)
	if dry.Summary.Added != 0 || dry.Summary.Updated != 0 || dry.Sections["relays"].Skipped != 1 || dry.Sections["bindings"].Skipped != 2 {
		t.Fatalf("dry-run re-import summary = %+v sections = %+v", dry.Summary, dry.Sections)
	}

	// Validation: candidate reference must be listed and bound.
	withCandidate := func(mutate func(cfg map[string]any)) []byte {
		var cfg map[string]any
		if err := json.Unmarshal(rawExport, &cfg); err != nil {
			t.Fatalf("clone export: %v", err)
		}
		mutate(cfg)
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		return b
	}
	unlisted := withCandidate(func(cfg map[string]any) {
		cfg["relays"].([]any)[0].(map[string]any)["candidate_stream_key"] = map[string]any{"owner": "alice", "app_name": "live", "title": "Missing"}
	})
	raw, resp := e.doRaw("POST", "/api/v1/config/import?dry_run=true", e.adminTok, string(unlisted))
	if resp.status != http.StatusBadRequest || !strings.Contains(string(raw), "candidate_stream_key reference is not listed in stream_keys") {
		t.Fatalf("unlisted candidate: status %d body %s", resp.status, raw)
	}
	unbound := withCandidate(func(cfg map[string]any) {
		var kept []any
		for _, bv := range cfg["bindings"].([]any) {
			bm := bv.(map[string]any)
			if bm["stream_key"].(map[string]any)["title"] != "Beta" {
				kept = append(kept, bv)
			}
		}
		cfg["bindings"] = kept
	})
	raw, resp = e.doRaw("POST", "/api/v1/config/import?dry_run=true", e.adminTok, string(unbound))
	if resp.status != http.StatusBadRequest || !strings.Contains(string(raw), "candidate_stream_key must be bound to this relay") {
		t.Fatalf("unbound candidate: status %d body %s", resp.status, raw)
	}
}
