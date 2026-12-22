package api

import (
	"context"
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
}

// RelayView is the API representation of a relay target merged with live runtime state.
type RelayView struct {
	ID             int64     `json:"id"`
	StreamKeyID    int64     `json:"stream_key_id"`
	Platform       string    `json:"platform"`
	Name           string    `json:"name"`
	RTMPURL        string    `json:"rtmp_url"`
	StreamSecret   string    `json:"stream_secret"`
	IsEnabled      bool      `json:"is_enabled"`
	IsOneTime      bool      `json:"is_one_time"`
	CreatedAt      time.Time `json:"created_at"`
	State          string    `json:"state"`
	DroppedFrames  uint64    `json:"dropped_frames"`
	ReconnectCount uint64    `json:"reconnect_count"`
	LastError      string    `json:"last_error"`
	BytesSent      uint64    `json:"bytes_sent"`
	BitrateKbps    float64   `json:"bitrate_kbps"`
	QueueLen       int       `json:"queue_len"`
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

// makeRelayView merges a DB relay row with its worker runtime (if any). live
// reports whether the owning stream is currently publishing.
func (rt *Router) makeRelayView(t db.RelayTarget, runtime *rtmp.RelayRuntime, live bool) RelayView {
	v := RelayView{
		ID:           t.ID,
		StreamKeyID:  t.StreamKeyID,
		Platform:     t.Platform,
		Name:         t.Name,
		RTMPURL:      t.RTMPURL,
		StreamSecret: MaskSecret(t.StreamSecret),
		IsEnabled:    t.IsEnabled,
		IsOneTime:    t.IsOneTime,
		CreatedAt:    t.CreatedAt,
	}
	switch {
	case !t.IsEnabled:
		v.State = rtmp.RelayStateDisabled
	case t.IsOneTime && t.StreamSecret == "":
		v.State = rtmp.RelayStateAwaitingSecret
	case runtime != nil:
		v.State = runtime.State
		v.DroppedFrames = runtime.DroppedFrames
		v.ReconnectCount = runtime.ReconnectCount
		v.LastError = runtime.LastError
		v.BytesSent = runtime.BytesSent
		v.QueueLen = runtime.QueueLen
		if kbps, ok := rt.stats.Relay(t.ID); ok {
			v.BitrateKbps = kbps
		}
	default:
		if live {
			v.State = rtmp.RelayStateConnecting
		} else {
			v.State = rtmp.RelayStateOffline
		}
	}
	return v
}

// relayViewsForKeyCtx builds the merged relay list for a stream key.
func (rt *Router) relayViewsForKeyCtx(ctx context.Context, keyID int64, live bool, runtimes []rtmp.RelayRuntime) ([]RelayView, error) {
	targets, err := rt.db.ListRelayTargetsByStreamKey(ctx, keyID)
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
		out = append(out, rt.makeRelayView(t, ptr, live))
	}
	return out, nil
}
