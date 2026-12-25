package api

import (
	"context"
	"log"
	"time"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

// ServerInfo is returned by GET /api/v1/server-info.
type ServerInfo struct {
	PublicDomain string `json:"public_domain"`
	RTMPEnabled  bool   `json:"rtmp_enabled"`
	RTMPPort     int    `json:"rtmp_port"`
	RTMPSEnabled bool   `json:"rtmps_enabled"`
	RTMPSPort    int    `json:"rtmps_port"`
	// RTMPSPublicHost/RTMPSPublicPort, when configured, are the host and port
	// the WebUI should show in OBS RTMPS URLs (omitted when unset; fall back to
	// public_domain and rtmps_port).
	RTMPSPublicHost string `json:"rtmps_public_host,omitempty"`
	RTMPSPublicPort int    `json:"rtmps_public_port,omitempty"`
	RecordEnabled   bool   `json:"record_enabled"`
	// RecordCloudEnabled is true when finalized recordings are uploaded to an
	// rclone remote. RecordCloudRemote (the configured destination base) and
	// the retention/attempt settings are only returned when cloud recording is
	// active; RecordCloudRemote itself is admin-only. RecordCloudKeepLocal
	// reports whether local files are kept after a successful upload.
	RecordCloudEnabled     bool   `json:"record_cloud_enabled"`
	RecordCloudRemote      string `json:"record_cloud_remote,omitempty"`
	RecordCloudKeepLocal   bool   `json:"record_cloud_keep_local,omitempty"`
	RecordCloudMaxAttempts int    `json:"record_cloud_max_attempts,omitempty"`
	Version                string `json:"version,omitempty"`
	Commit                 string `json:"commit,omitempty"`
	BuiltAt                string `json:"built_at,omitempty"`
}

// RecordingView describes the local FLV backup recording of a live stream.
// State is "recording", "limit_reached" (a size cap stopped recording) or
// "error" (the file could not be written). Filename is the base name inside
// the server's recording directory and never contains the stream key.
type RecordingView struct {
	State     string    `json:"state"`
	Bytes     int64     `json:"bytes"`
	StartedAt time.Time `json:"started_at"`
	Filename  string    `json:"filename,omitempty"`
}

// RelayBindingView is one stream key bound to a relay target with its
// persistent per-key relay switch (stream_key_relays.is_enabled).
type RelayBindingView struct {
	StreamKeyID int64 `json:"stream_key_id"`
	IsEnabled   bool  `json:"is_enabled"`
}

// RelayView is the API representation of a shared relay target merged with
// live runtime state. BoundStreamKeyIDs lists every stream key the target is
// bound to (ascending), so clients can show sharing information; Bindings
// carries the same list with each binding's persistent per-key switch state. A
// shared target publishes from at most one live bound key at a time: the
// candidate key (PreferredStreamKeyID) when set and live, otherwise the first
// live bound key. The other live bound keys report state "standby".
// ActiveStreamKeyID is the key currently elected to publish (null when no
// bound key is live).
//
// Per-key views (streams[].relays, GET /stream-keys/{id}/relays, relay
// endpoints scoped to a stream key) also carry BindingEnabled — the persistent
// per-key switch for that key — and, while the key is live, LiveOverride, the
// temporary per-broadcast switch set on that key's live session (omitted when
// none is set). While the key is offline they carry PendingOverride, the
// scheduled temporary switch for the next broadcast (omitted when none is set).
// A relay is effectively on for a live broadcast when the live override, if
// set, else the binding switch is enabled; for an offline key the pending
// override, if set, else the binding switch predicts the next broadcast; the
// target's IsEnabled master switch always wins. Per-key views report state
// "disabled" when the target is globally disabled or the effective binding
// switch turns the target off for that key, while other bound keys may still
// be relaying it. RevertibleDefault marks, on per-key views, that cancelling
// the key's broadcast setup would restore this target's persistent switch
// (the value is reported in RestoreDefaultTo); both fields are omitted when
// there is no revertible remembered default.
type RelayView struct {
	ID                   int64              `json:"id"`
	UserID               int64              `json:"user_id"`
	BoundStreamKeyIDs    []int64            `json:"bound_stream_key_ids"`
	Bindings             []RelayBindingView `json:"bindings"`
	ActiveStreamKeyID    *int64             `json:"active_stream_key_id"`
	PreferredStreamKeyID *int64             `json:"preferred_stream_key_id"`
	BindingEnabled       *bool              `json:"binding_enabled,omitempty"`
	LiveOverride         *bool              `json:"live_override,omitempty"`
	PendingOverride      *bool              `json:"pending_override,omitempty"`
	RevertibleDefault    bool               `json:"revertible_default,omitempty"`
	RestoreDefaultTo     *bool              `json:"restore_default_to,omitempty"`
	Platform             string             `json:"platform"`
	Name                 string             `json:"name"`
	RTMPURL              string             `json:"rtmp_url"`
	StreamSecret         string             `json:"stream_secret"`
	IsEnabled            bool               `json:"is_enabled"`
	IsOneTime            bool               `json:"is_one_time"`
	CreatedAt            time.Time          `json:"created_at"`
	State                string             `json:"state"`
	DroppedFrames        uint64             `json:"dropped_frames"`
	ReconnectCount       uint64             `json:"reconnect_count"`
	LastError            string             `json:"last_error"`
	LastErrorClass       string             `json:"last_error_class"`
	RetryExhausted       bool               `json:"retry_exhausted"`
	BytesSent            uint64             `json:"bytes_sent"`
	BitrateKbps          float64            `json:"bitrate_kbps"`
	QueueLen             int                `json:"queue_len"`
}

// StreamView is the API representation of one active stream.
type StreamView struct {
	ID            uint64      `json:"id"`
	StreamKeyID   int64       `json:"stream_key_id"`
	App           string      `json:"app"`
	StreamKey     string      `json:"stream_key"`
	Title         string      `json:"title"`
	Username      string      `json:"username"`
	UserID        int64       `json:"user_id"`
	RemoteAddr    string      `json:"remote_addr"`
	StartedAt     time.Time   `json:"started_at"`
	UptimeSeconds int64       `json:"uptime_seconds"`
	BitrateKbps   float64     `json:"bitrate_kbps"`
	FPS           float64     `json:"fps"`
	Viewers       int         `json:"viewers"`
	VideoCodec    string      `json:"video_codec"`
	AudioCodec    string      `json:"audio_codec"`
	Width         int         `json:"width"`
	Height        int         `json:"height"`
	BytesIn       uint64      `json:"bytes_in"`
	Relays        []RelayView `json:"relays"`
	// State is "live" or "reconnecting" (the publisher dropped unexpectedly and
	// the session is kept alive for the ingest grace period). GraceUntil is
	// when the reconnect window closes; omitted unless State is reconnecting.
	State      string     `json:"state"`
	GraceUntil *time.Time `json:"grace_until,omitempty"`
	// Recording describes the stream's local FLV backup recording; omitted when
	// no recording session exists (recording disabled or turned off for the key).
	Recording *RecordingView `json:"recording,omitempty"`
}

// recordingViewFor returns the recording status of streamID, or nil.
func (rt *Router) recordingViewFor(streamID uint64) *RecordingView {
	if rt.recorder == nil {
		return nil
	}
	st, ok := rt.recorder.Status(streamID)
	if !ok {
		return nil
	}
	return &RecordingView{
		State:     st.State,
		Bytes:     st.Bytes,
		StartedAt: st.StartedAt,
		Filename:  st.Filename,
	}
}

// MaskSecret masks a secret, exposing only its last 4 characters. An empty
// secret (one-time target awaiting its next key) stays empty so callers can
// tell it apart from a stored secret.
func MaskSecret(secret string) string {
	if secret == "" {
		return ""
	}
	r := []rune(secret)
	if len(r) <= 4 {
		return "••••••••"
	}
	return "••••••••" + string(r[len(r)-4:])
}

// relayViewOpts carries the context-dependent inputs for makeRelayView.
type relayViewOpts struct {
	// keyID is the stream-key context of a per-key view; 0 builds a
	// target-level view.
	keyID int64
	// bindings lists every stream key bound to the target (ascending key id).
	bindings []db.RelayBinding
	// override is the live session's temporary per-broadcast switch for keyID
	// (per-key live views only); nil when none is set.
	override *bool
	// pending is the scheduled next-broadcast override for keyID (per-key
	// offline views only); nil when none is set.
	pending *bool
	// revertibleDefault is the persistent switch value cancelling keyID's
	// broadcast setup would restore on this target (per-key views only); nil
	// when there is no revertible remembered default.
	revertibleDefault *bool
	// live reports whether the relevant key (per-key view) or any bound key
	// (target-level view) is currently publishing.
	live bool
	// liveEffective (target-level view only) reports whether at least one live
	// bound key is effectively allowed to relay to the target.
	liveEffective bool
	runtime       *rtmp.RelayRuntime
	bitrateKbps   float64
}

// makeRelayView merges a DB relay row with its bindings and worker runtime (if
// any). live reports whether a relevant bound stream is currently publishing.
// bitrateKbps is the worker's latest bitrate sample for the context that built
// the view (per-key session, or the target-level first live bound key).
func (rt *Router) makeRelayView(t db.RelayTarget, o relayViewOpts) RelayView {
	bindingViews := make([]RelayBindingView, 0, len(o.bindings))
	boundKeyIDs := make([]int64, 0, len(o.bindings))
	persistentEnabled := false
	persistentFound := false
	for _, b := range o.bindings {
		bindingViews = append(bindingViews, RelayBindingView{StreamKeyID: b.StreamKeyID, IsEnabled: b.IsEnabled})
		boundKeyIDs = append(boundKeyIDs, b.StreamKeyID)
		if b.StreamKeyID == o.keyID {
			persistentEnabled = b.IsEnabled
			persistentFound = true
		}
	}
	v := RelayView{
		ID:                t.ID,
		UserID:            t.UserID,
		BoundStreamKeyIDs: boundKeyIDs,
		Bindings:          bindingViews,
		Platform:          t.Platform,
		Name:              t.Name,
		RTMPURL:           t.RTMPURL,
		StreamSecret:      MaskSecret(t.StreamSecret),
		IsEnabled:         t.IsEnabled,
		IsOneTime:         t.IsOneTime,
		CreatedAt:         t.CreatedAt,
	}
	if t.PreferredStreamKeyID != nil {
		cp := *t.PreferredStreamKeyID
		v.PreferredStreamKeyID = &cp
	}
	if rt.relays != nil {
		if activeKey := rt.relays.ActiveStreamKey(t.ID); activeKey > 0 {
			v.ActiveStreamKeyID = &activeKey
		}
	}
	effectiveBinding := true
	if o.keyID > 0 {
		if !persistentFound {
			// The binding row vanished between queries; fall back to the
			// config row loaded by ListRelayTargetsByStreamKey.
			persistentEnabled = !t.BindingDisabled
		}
		pe := persistentEnabled
		v.BindingEnabled = &pe
		if o.override != nil {
			ov := *o.override
			v.LiveOverride = &ov
		}
		if o.pending != nil {
			pv := *o.pending
			v.PendingOverride = &pv
		}
		if o.revertibleDefault != nil {
			rd := *o.revertibleDefault
			v.RevertibleDefault = true
			v.RestoreDefaultTo = &rd
		}
		effectiveBinding = persistentEnabled
		if o.override != nil {
			effectiveBinding = *o.override
		} else if o.pending != nil {
			effectiveBinding = *o.pending
		}
	}
	switch {
	case !t.IsEnabled:
		v.State = rtmp.RelayStateDisabled
	case o.keyID > 0 && !effectiveBinding:
		v.State = rtmp.RelayStateDisabled
	case o.runtime != nil:
		// A running worker is reported as-is even if the stored one-time secret
		// has since been cleared (e.g. another bound broadcast ended).
		rl := o.runtime
		v.State = rl.State
		v.DroppedFrames = rl.DroppedFrames
		v.ReconnectCount = rl.ReconnectCount
		v.LastError = rl.LastError
		v.LastErrorClass = rl.ErrorClass
		v.RetryExhausted = rl.RetryExhausted
		v.BytesSent = rl.BytesSent
		v.QueueLen = rl.QueueLen
		v.BitrateKbps = o.bitrateKbps
	case t.IsOneTime && t.StreamSecret == "":
		v.State = rtmp.RelayStateAwaitingSecret
	case o.live:
		if o.keyID > 0 || o.liveEffective {
			v.State = rtmp.RelayStateConnecting
		} else {
			// Live bound keys exist, but every one of them switched the target
			// off for its broadcast.
			v.State = rtmp.RelayStateDisabled
		}
	default:
		v.State = rtmp.RelayStateOffline
	}
	return v
}

// relayViewsForKeyCtx builds the merged relay list for a stream key. The
// runtime state is the one of that key's live session, if any.
func (rt *Router) relayViewsForKeyCtx(ctx context.Context, keyID int64, live bool, runtimes []rtmp.RelayRuntime) ([]RelayView, error) {
	targets, err := rt.db.ListRelayTargetsByStreamKey(ctx, keyID)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return []RelayView{}, nil
	}
	states, err := rt.db.ListRelayBindingStates(ctx)
	if err != nil {
		return nil, err
	}
	overrides := rt.relays.LiveOverrides(keyID)
	var plans map[int64]bool
	if !live {
		plans, err = rt.db.ListRelayPlanOverrides(ctx, keyID)
		if err != nil {
			return nil, err
		}
	}
	undo, err := rt.db.ListRelayPlanUndo(ctx, keyID)
	if err != nil {
		log.Printf("api: relay plan undo for stream key %d: %v", keyID, err)
		undo = nil
	}
	byID := make(map[int64]rtmp.RelayRuntime, len(runtimes))
	for _, rr := range runtimes {
		byID[rr.TargetID] = rr
	}
	out := make([]RelayView, 0, len(targets))
	for _, t := range targets {
		var ptr *rtmp.RelayRuntime
		if rr, ok := byID[t.ID]; ok {
			cp := rr
			ptr = &cp
		}
		var override, pending, revertible *bool
		if live {
			if v, ok := overrides[t.ID]; ok {
				cp := v
				override = &cp
			}
		} else if v, ok := plans[t.ID]; ok {
			cp := v
			pending = &cp
		}
		if v, ok := undo[t.ID]; ok {
			cp := v
			revertible = &cp
		}
		kbps, _ := rt.stats.Relay(keyID, t.ID)
		out = append(out, rt.makeRelayView(t, relayViewOpts{
			keyID:             keyID,
			bindings:          states[t.ID],
			override:          override,
			pending:           pending,
			revertibleDefault: revertible,
			live:              live,
			runtime:           ptr,
			bitrateKbps:       kbps,
		}))
	}
	return out, nil
}

// relayViewForKey builds the merged relay view for one target in the context
// of a specific stream key (state comes from that key's live session).
func (rt *Router) relayViewForKey(ctx context.Context, keyID int64, t *db.RelayTarget) RelayView {
	live := rt.hub.FindByStreamKeyID(keyID) != nil
	var ptr *rtmp.RelayRuntime
	var override, pending *bool
	if live {
		for _, rr := range rt.relays.Snapshot(keyID) {
			if rr.TargetID == t.ID {
				cp := rr
				ptr = &cp
				break
			}
		}
		if v, ok := rt.relays.LiveOverride(keyID, t.ID); ok {
			cp := v
			override = &cp
		}
	} else if plans, err := rt.db.ListRelayPlanOverrides(ctx, keyID); err == nil {
		if v, ok := plans[t.ID]; ok {
			cp := v
			pending = &cp
		}
	} else {
		log.Printf("api: relay plan for stream key %d: %v", keyID, err)
	}
	bindings, err := rt.db.ListRelayBindingsByRelay(ctx, t.ID)
	if err != nil {
		log.Printf("api: relay %d bindings: %v", t.ID, err)
		bindings = nil
	}
	var revertible *bool
	if undo, err := rt.db.ListRelayPlanUndo(ctx, keyID); err == nil {
		if v, ok := undo[t.ID]; ok {
			cp := v
			revertible = &cp
		}
	} else {
		log.Printf("api: relay plan undo for stream key %d: %v", keyID, err)
	}
	kbps, _ := rt.stats.Relay(keyID, t.ID)
	return rt.makeRelayView(*t, relayViewOpts{
		keyID:             keyID,
		bindings:          bindings,
		override:          override,
		pending:           pending,
		revertibleDefault: revertible,
		live:              live,
		runtime:           ptr,
		bitrateKbps:       kbps,
	})
}

// relayViewForTarget builds the merged relay view for a target without a
// specific key context (library list, target-level update/toggle). The state
// is merged from the target's active owner key when one is live, falling back
// to the first live bound key's non-standby runtime, and then to
// offline/disabled/awaiting_secret when no bound key is live.
func (rt *Router) relayViewForTarget(ctx context.Context, t *db.RelayTarget) RelayView {
	bindings, err := rt.db.ListRelayBindingsByRelay(ctx, t.ID)
	if err != nil {
		log.Printf("api: relay %d bindings: %v", t.ID, err)
		bindings = nil
	}
	live := false
	liveEffective := false
	for _, b := range bindings {
		if rt.hub.FindByStreamKeyID(b.StreamKeyID) == nil {
			continue
		}
		live = true
		effective := b.IsEnabled
		if v, ok := rt.relays.LiveOverride(b.StreamKeyID, t.ID); ok {
			effective = v
		}
		if effective && t.StreamSecret != "" {
			liveEffective = true
		}
	}
	var ptr *rtmp.RelayRuntime
	kbps := 0.0
	findRuntime := func(keyID int64) *rtmp.RelayRuntime {
		for _, rr := range rt.relays.Snapshot(keyID) {
			if rr.TargetID == t.ID && rr.State != rtmp.RelayStateStandby {
				cp := rr
				return &cp
			}
		}
		return nil
	}
	if activeKey := rt.relays.ActiveStreamKey(t.ID); activeKey > 0 {
		if p := findRuntime(activeKey); p != nil {
			ptr = p
			kbps, _ = rt.stats.Relay(activeKey, t.ID)
		}
	}
	if ptr == nil {
		for _, b := range bindings {
			if rt.hub.FindByStreamKeyID(b.StreamKeyID) == nil {
				continue
			}
			if p := findRuntime(b.StreamKeyID); p != nil {
				ptr = p
				kbps, _ = rt.stats.Relay(b.StreamKeyID, t.ID)
				break
			}
		}
	}
	return rt.makeRelayView(*t, relayViewOpts{
		bindings:      bindings,
		live:          live,
		liveEffective: liveEffective,
		runtime:       ptr,
		bitrateKbps:   kbps,
	})
}
