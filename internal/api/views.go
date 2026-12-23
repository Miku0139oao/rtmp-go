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
	PublicDomain  string `json:"public_domain"`
	RTMPEnabled   bool   `json:"rtmp_enabled"`
	RTMPPort      int    `json:"rtmp_port"`
	RTMPSEnabled  bool   `json:"rtmps_enabled"`
	RTMPSPort     int    `json:"rtmps_port"`
	RecordEnabled bool   `json:"record_enabled"`
	Version       string `json:"version,omitempty"`
	Commit        string `json:"commit,omitempty"`
	BuiltAt       string `json:"built_at,omitempty"`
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

// RelayView is the API representation of a shared relay target merged with
// live runtime state. BoundStreamKeyIDs lists every stream key the target is
// bound to (ascending), so clients can show sharing information. A shared
// target publishes from at most one live bound key at a time: the candidate
// key (PreferredStreamKeyID) when set and live, otherwise the first live bound
// key. The other live bound keys report state "standby". ActiveStreamKeyID is
// the key currently elected to publish (null when no bound key is live).
type RelayView struct {
	ID                   int64     `json:"id"`
	UserID               int64     `json:"user_id"`
	BoundStreamKeyIDs    []int64   `json:"bound_stream_key_ids"`
	ActiveStreamKeyID    *int64    `json:"active_stream_key_id"`
	PreferredStreamKeyID *int64    `json:"preferred_stream_key_id"`
	Platform             string    `json:"platform"`
	Name                 string    `json:"name"`
	RTMPURL              string    `json:"rtmp_url"`
	StreamSecret         string    `json:"stream_secret"`
	IsEnabled            bool      `json:"is_enabled"`
	IsOneTime            bool      `json:"is_one_time"`
	CreatedAt            time.Time `json:"created_at"`
	State                string    `json:"state"`
	DroppedFrames        uint64    `json:"dropped_frames"`
	ReconnectCount       uint64    `json:"reconnect_count"`
	LastError            string    `json:"last_error"`
	LastErrorClass       string    `json:"last_error_class"`
	RetryExhausted       bool      `json:"retry_exhausted"`
	BytesSent            uint64    `json:"bytes_sent"`
	BitrateKbps          float64   `json:"bitrate_kbps"`
	QueueLen             int       `json:"queue_len"`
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

// makeRelayView merges a DB relay row with its bindings and worker runtime (if
// any). live reports whether a relevant bound stream is currently publishing.
// bitrateKbps is the worker's latest bitrate sample for the context that built
// the view (per-key session, or the target-level first live bound key).
func (rt *Router) makeRelayView(t db.RelayTarget, boundKeyIDs []int64, runtime *rtmp.RelayRuntime, live bool, bitrateKbps float64) RelayView {
	if boundKeyIDs == nil {
		boundKeyIDs = []int64{}
	}
	v := RelayView{
		ID:                t.ID,
		UserID:            t.UserID,
		BoundStreamKeyIDs: boundKeyIDs,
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
	switch {
	case !t.IsEnabled:
		v.State = rtmp.RelayStateDisabled
	case runtime != nil:
		// A running worker is reported as-is even if the stored one-time secret
		// has since been cleared (e.g. another bound broadcast ended).
		v.State = runtime.State
		v.DroppedFrames = runtime.DroppedFrames
		v.ReconnectCount = runtime.ReconnectCount
		v.LastError = runtime.LastError
		v.LastErrorClass = runtime.ErrorClass
		v.RetryExhausted = runtime.RetryExhausted
		v.BytesSent = runtime.BytesSent
		v.QueueLen = runtime.QueueLen
		v.BitrateKbps = bitrateKbps
	case t.IsOneTime && t.StreamSecret == "":
		v.State = rtmp.RelayStateAwaitingSecret
	default:
		if live {
			v.State = rtmp.RelayStateConnecting
		} else {
			v.State = rtmp.RelayStateOffline
		}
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
	bindings, err := rt.db.ListRelayBindings(ctx)
	if err != nil {
		return nil, err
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
		bound := bindings[t.ID]
		if bound == nil {
			bound = []int64{}
		}
		kbps, _ := rt.stats.Relay(keyID, t.ID)
		out = append(out, rt.makeRelayView(t, bound, ptr, live, kbps))
	}
	return out, nil
}

// relayViewForKey builds the merged relay view for one target in the context
// of a specific stream key (state comes from that key's live session).
func (rt *Router) relayViewForKey(ctx context.Context, keyID int64, t *db.RelayTarget) RelayView {
	live := rt.hub.FindByStreamKeyID(keyID) != nil
	var ptr *rtmp.RelayRuntime
	if live {
		for _, rr := range rt.relays.Snapshot(keyID) {
			if rr.TargetID == t.ID {
				cp := rr
				ptr = &cp
				break
			}
		}
	}
	bound, err := rt.db.ListStreamKeyIDsByRelayTarget(ctx, t.ID)
	if err != nil {
		log.Printf("api: relay %d bindings: %v", t.ID, err)
		bound = []int64{}
	}
	kbps, _ := rt.stats.Relay(keyID, t.ID)
	return rt.makeRelayView(*t, bound, ptr, live, kbps)
}

// relayViewForTarget builds the merged relay view for a target without a
// specific key context (library list, target-level update/toggle). The state
// is merged from the target's active owner key when one is live, falling back
// to the first live bound key's non-standby runtime, and then to
// offline/disabled/awaiting_secret when no bound key is live.
func (rt *Router) relayViewForTarget(ctx context.Context, t *db.RelayTarget) RelayView {
	bound, err := rt.db.ListStreamKeyIDsByRelayTarget(ctx, t.ID)
	if err != nil {
		log.Printf("api: relay %d bindings: %v", t.ID, err)
		bound = []int64{}
	}
	live := false
	for _, keyID := range bound {
		if rt.hub.FindByStreamKeyID(keyID) != nil {
			live = true
			break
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
		for _, keyID := range bound {
			if rt.hub.FindByStreamKeyID(keyID) == nil {
				continue
			}
			if p := findRuntime(keyID); p != nil {
				ptr = p
				kbps, _ = rt.stats.Relay(keyID, t.ID)
				break
			}
		}
	}
	return rt.makeRelayView(*t, bound, ptr, live, kbps)
}
