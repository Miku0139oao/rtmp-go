package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/rtmp"
)

// streamDisplayName returns a human label for a stream that never leaks the
// stream key value.
func streamDisplayName(s *rtmp.Stream) string {
	if s == nil {
		return "unknown stream"
	}
	if t := strings.TrimSpace(s.Info().Title); t != "" {
		return t
	}
	return fmt.Sprintf("stream key #%d", s.Info().StreamKeyID)
}

func formatDurationSeconds(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	return d.Round(time.Second).String()
}

// ingestDisconnectedEvent builds the ingest.disconnected alert for a stream
// whose publisher went away unexpectedly.
func ingestDisconnectedEvent(s *rtmp.Stream, now time.Time) alert.Event {
	// Duration covers the broadcast up to the disconnect, not the grace window
	// that elapsed before the alert was emitted.
	end := now
	if d := s.DisconnectedAt(); !d.IsZero() {
		end = d
	}
	dur := end.Sub(s.StartedAt())
	name := streamDisplayName(s)
	return alert.Event{
		Type:     alert.EventIngestDisconnected,
		Severity: alert.SeverityWarning,
		Title:    "Publisher disconnected: " + name,
		Message: fmt.Sprintf("Publisher for stream %q (app %q, user %q) disconnected unexpectedly after %s.",
			name, s.Info().App, s.Info().Username, formatDurationSeconds(dur)),
		Data: map[string]any{
			"stream_key_id":    s.Info().StreamKeyID,
			"stream_key_title": s.Info().Title,
			"app":              s.Info().App,
			"username":         s.Info().Username,
			"duration_seconds": int64(dur / time.Second),
			"remote_addr":      s.Info().RemoteAddr,
		},
		DedupeKey:  fmt.Sprintf("%d", s.Info().StreamKeyID),
		OccurredAt: now.UTC(),
	}
}

// ingestStalledEvent builds the ingest.stalled alert for a live stream that
// stopped sending media packets.
func ingestStalledEvent(s *rtmp.Stream, idle time.Duration, now time.Time) alert.Event {
	name := streamDisplayName(s)
	seconds := int64(idle / time.Second)
	return alert.Event{
		Type:     alert.EventIngestStalled,
		Severity: alert.SeverityWarning,
		Title:    "Ingest stalled: " + name,
		Message: fmt.Sprintf("Stream %q (app %q, user %q) is still connected but has not sent audio/video packets for %s.",
			name, s.Info().App, s.Info().Username, formatDurationSeconds(idle)),
		Data: map[string]any{
			"stream_key_id":          s.Info().StreamKeyID,
			"stream_key_title":       s.Info().Title,
			"app":                    s.Info().App,
			"username":               s.Info().Username,
			"stalled_seconds":        seconds,
			"last_media_seconds_ago": seconds,
		},
		DedupeKey:  fmt.Sprintf("%d", s.Info().StreamKeyID),
		OccurredAt: now.UTC(),
	}
}

// relayAlertEvent converts a relay worker event into an alert event. The error
// text is already sanitized by the worker.
func relayAlertEvent(ev rtmp.RelayEvent) alert.Event {
	name := strings.TrimSpace(ev.Name)
	if name == "" {
		name = fmt.Sprintf("relay #%d", ev.TargetID)
	}
	data := map[string]any{
		"relay_id":             ev.TargetID,
		"relay_name":           ev.Name,
		"platform":             ev.Platform,
		"stream_key_id":        ev.StreamKeyID,
		"stream_key_title":     ev.StreamKeyTitle,
		"username":             ev.Username,
		"error":                ev.Error,
		"error_class":          ev.ErrorClass,
		"retry_exhausted":      ev.RetryExhausted,
		"consecutive_failures": ev.ConsecutiveFailures,
		"reconnect_count":      ev.ReconnectCount,
		"is_one_time":          ev.IsOneTime,
	}
	dedupe := fmt.Sprintf("%d:%d", ev.StreamKeyID, ev.TargetID)
	occurred := ev.OccurredAt
	if occurred.IsZero() {
		occurred = time.Now().UTC()
	}
	switch ev.Kind {
	case rtmp.RelayEventDisconnected:
		return alert.Event{
			Type:     alert.EventRelayDisconnected,
			Severity: alert.SeverityWarning,
			Title:    "Relay disconnected: " + name,
			Message: fmt.Sprintf("Relay target %q (%s) lost its connection to the platform: %s",
				name, ev.Platform, ev.Error),
			Data:       data,
			DedupeKey:  dedupe,
			OccurredAt: occurred.UTC(),
		}
	case rtmp.RelayEventRetryExhausted:
		reason := fmt.Sprintf("%d consecutive failed reconnect attempts", ev.ConsecutiveFailures)
		if ev.ErrorClass == rtmp.RelayErrorClassPermanent {
			reason = "a permanent error that retrying cannot fix"
		}
		msg := fmt.Sprintf("Relay target %q (%s) stopped reconnecting after %s: %s",
			name, ev.Platform, reason, ev.Error)
		if ev.IsOneTime {
			msg += " This is a one-time stream target: update its stream secret before the next broadcast if the platform rejected it."
		}
		return alert.Event{
			Type:       alert.EventRelayRetryExhausted,
			Severity:   alert.SeverityError,
			Title:      "Relay stopped retrying: " + name,
			Message:    msg,
			Data:       data,
			DedupeKey:  dedupe,
			OccurredAt: occurred.UTC(),
		}
	}
	return alert.Event{}
}

// tlsReloadFailedEvent builds the tls.reload_failed alert. stage is one of
// "startup", "background_retry" or "hot_reload".
func tlsReloadFailedEvent(stage string, err error) alert.Event {
	msg := "RTMPS certificate problem"
	if err != nil {
		msg = err.Error()
	}
	title := "RTMPS certificate reload failed"
	message := "Hot reloading the RTMPS certificate failed (the previous certificate is still served): " + msg
	switch stage {
	case "startup":
		title = "RTMPS certificate failed to load at startup"
		message = "RTMPS ingest could not start because the certificate could not be loaded: " + msg
	case "background_retry":
		title = "RTMPS certificate still unavailable"
		message = "RTMPS ingest is still disabled: the certificate could not be loaded on a background retry: " + msg
	}
	return alert.Event{
		Type:     alert.EventTLSReloadFailed,
		Severity: alert.SeverityError,
		Title:    title,
		Message:  message,
		Data: map[string]any{
			"stage": stage,
			"error": msg,
		},
		DedupeKey:  stage,
		OccurredAt: time.Now().UTC(),
	}
}

// stallMonitor tracks live streams and emits one ingest.stalled alert per stall.
type stallMonitor struct {
	hub       *rtmp.Hub
	threshold time.Duration
	now       func() time.Time
	notify    func(alert.Event)
	stalled   map[uint64]bool
}

func newStallMonitor(hub *rtmp.Hub, threshold time.Duration, now func() time.Time, notify func(alert.Event)) *stallMonitor {
	if now == nil {
		now = time.Now
	}
	return &stallMonitor{hub: hub, threshold: threshold, now: now, notify: notify, stalled: make(map[uint64]bool)}
}

// check scans active streams once. A stream that sent no media packet (and did
// not start) within the threshold is reported once until media resumes.
func (m *stallMonitor) check() {
	if m.threshold <= 0 {
		return
	}
	now := m.now()
	active := m.hub.ActiveStreams()
	seen := make(map[uint64]struct{}, len(active))
	for _, s := range active {
		seen[s.ID] = struct{}{}
		if s.State() != rtmp.StreamStateLive {
			// A stream in the ingest grace period has no publisher by design;
			// reset the stall state so a resumed publisher is evaluated fresh
			// (its media clock restarts at the resume time).
			delete(m.stalled, s.ID)
			continue
		}
		last := s.LastMediaAt()
		if last.IsZero() {
			last = s.StartedAt()
		}
		idle := now.Sub(last)
		if idle >= m.threshold {
			if !m.stalled[s.ID] {
				m.stalled[s.ID] = true
				if m.notify != nil {
					m.notify(ingestStalledEvent(s, idle, now))
				}
			}
			continue
		}
		delete(m.stalled, s.ID)
	}
	for id := range m.stalled {
		if _, ok := seen[id]; !ok {
			delete(m.stalled, id)
		}
	}
}

func runStallMonitor(ctx context.Context, m *stallMonitor, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.check()
		}
	}
}
