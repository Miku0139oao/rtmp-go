package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/rtmp"
)

type alertCollector struct {
	mu     sync.Mutex
	events []alert.Event
}

func (c *alertCollector) notify(ev alert.Event) {
	c.mu.Lock()
	c.events = append(c.events, ev)
	c.mu.Unlock()
}

func (c *alertCollector) snapshot() []alert.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]alert.Event(nil), c.events...)
}

func TestLifecycleEmitsIngestDisconnectedAlertForUnexpectedEnd(t *testing.T) {
	lc, _, hub, keyID, _ := newLifecycleTest(t)
	collector := &alertCollector{}
	lc.alertNotify = collector.notify

	s := registerTestStream(hub, keyID)
	lc.onPublishStart(s)
	hub.Unregister(s)
	lc.onPublishEnd(s)

	events := collector.snapshot()
	if len(events) != 1 {
		t.Fatalf("alerts = %+v, want one ingest.disconnected", events)
	}
	ev := events[0]
	if ev.Type != alert.EventIngestDisconnected || ev.Severity != alert.SeverityWarning {
		t.Fatalf("alert = %+v", ev)
	}
	if !strings.Contains(ev.Title, "Lifecycle") {
		t.Fatalf("title = %q", ev.Title)
	}
	if ev.Data["stream_key_id"] != keyID || ev.Data["stream_key_title"] != "Lifecycle" || ev.Data["app"] != "live" || ev.Data["username"] != "alice" {
		t.Fatalf("alert data = %+v", ev.Data)
	}
	raw, _ := json.Marshal(ev)
	if strings.Contains(string(raw), "key-1") || strings.Contains(string(raw), "stream_key\":\"") {
		t.Fatalf("alert leaks the stream key value: %s", raw)
	}
	if ev.DedupeKey == "" {
		t.Fatal("missing dedupe key")
	}
}

func TestLifecycleSkipsAlertForIntentionalStopShutdownAndReplacement(t *testing.T) {
	lc, _, hub, keyID, _ := newLifecycleTest(t)
	collector := &alertCollector{}
	lc.alertNotify = collector.notify

	// 1. Admin kick / key rotation marks the stream as intentionally stopped.
	kicked := registerTestStream(hub, keyID)
	kicked.MarkIntentionalStop()
	lc.onPublishStart(kicked)
	hub.Unregister(kicked)
	lc.onPublishEnd(kicked)

	// 2. Server shutdown suppresses alerts.
	lc.shuttingDown.Store(true)
	shutdown := registerTestStream(hub, keyID)
	lc.onPublishStart(shutdown)
	hub.Unregister(shutdown)
	lc.onPublishEnd(shutdown)
	lc.shuttingDown.Store(false)

	// 3. A replacement publish marks the old stream intentional (as the RTMP
	// handler does), so its end is not alerted; only the replacement's own
	// unexpected end alerts.
	first := registerTestStream(hub, keyID)
	lc.onPublishStart(first)
	// Register a second stream under the same key: hub.Register returns first
	// as replaced. The handler marks then kicks the old stream.
	second, old := hub.Register(first.Info(), func() {})
	if old != first {
		t.Fatal("expected the first stream to be replaced")
	}
	first.MarkIntentionalStop()
	lc.onPublishEnd(first)
	if got := collector.snapshot(); len(got) != 0 {
		t.Fatalf("alerts after intentional/shutdown/replacement end = %+v, want none", got)
	}

	lc.onPublishStart(second)
	hub.Unregister(second)
	lc.onPublishEnd(second)
	got := collector.snapshot()
	if len(got) != 1 || got[0].Type != alert.EventIngestDisconnected {
		t.Fatalf("alerts after replacement ended unexpectedly = %+v, want one ingest.disconnected", got)
	}
}

func TestLifecycleAlertsUnexpectedDisconnectEvenWhenReplacementRaces(t *testing.T) {
	lc, _, hub, keyID, _ := newLifecycleTest(t)
	collector := &alertCollector{}
	lc.alertNotify = collector.notify

	// Stream A drops unexpectedly (not marked intentional) and a reconnect B
	// registers before A's cleanup runs: A must still produce the alert.
	first := registerTestStream(hub, keyID)
	lc.onPublishStart(first)
	second, old := hub.Register(first.Info(), func() {})
	if old != first {
		t.Fatal("expected the first stream to be replaced")
	}
	lc.onPublishEnd(first)

	got := collector.snapshot()
	if len(got) != 1 || got[0].Type != alert.EventIngestDisconnected {
		t.Fatalf("alerts after raced unexpected disconnect = %+v, want one ingest.disconnected", got)
	}
	hub.Unregister(second)
}

func TestStallMonitorEmitsOncePerStall(t *testing.T) {
	hub := rtmp.NewHub()
	s, _ := hub.Register(rtmp.PublishInfo{
		StreamKeyID: 7, UserID: 1, Username: "alice", App: "live", StreamKey: "stall-key", Title: "Stall Stream",
	}, func() {})
	defer hub.Unregister(s)

	var mu sync.Mutex
	clock := s.StartedAt()
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	setClock := func(t time.Time) {
		mu.Lock()
		clock = t
		mu.Unlock()
	}
	collector := &alertCollector{}
	mon := newStallMonitor(hub, 15*time.Second, nowFn, collector.notify)

	// Right after start nothing is stalled.
	mon.check()
	if got := collector.snapshot(); len(got) != 0 {
		t.Fatalf("unexpected early stall alert: %+v", got)
	}

	// 20 seconds without any media packet triggers exactly one alert.
	setClock(s.StartedAt().Add(20 * time.Second))
	mon.check()
	mon.check()
	events := collector.snapshot()
	if len(events) != 1 {
		t.Fatalf("stall alerts = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Type != alert.EventIngestStalled || ev.Data["stream_key_id"] != int64(7) || ev.Data["stream_key_title"] != "Stall Stream" {
		t.Fatalf("stall alert = %+v", ev)
	}
	if secs, _ := ev.Data["stalled_seconds"].(int64); secs < 20 {
		t.Fatalf("stalled_seconds = %v, want >= 20", ev.Data["stalled_seconds"])
	}

	// Media resumes: the stalled state resets.
	const msgVideo uint8 = 9
	hub.Publish(s, rtmp.Packet{TypeID: msgVideo, Timestamp: 40, Payload: []byte{0x17, 0x01, 0x00, 0x00, 0x00}})
	setClock(time.Now().UTC())
	mon.check()
	if got := collector.snapshot(); len(got) != 1 {
		t.Fatalf("alerts after media resumed = %d, want still 1", len(got))
	}

	// A second stall alerts again.
	setClock(time.Now().UTC().Add(20 * time.Second))
	mon.check()
	if got := collector.snapshot(); len(got) != 2 {
		t.Fatalf("alerts after second stall = %d, want 2", len(got))
	}

	// A zero threshold disables the monitor.
	disabled := newStallMonitor(hub, 0, nowFn, collector.notify)
	setClock(time.Now().UTC().Add(time.Hour))
	disabled.check()
	if got := collector.snapshot(); len(got) != 2 {
		t.Fatalf("disabled monitor emitted alerts: %d", len(got))
	}
}

func TestRelayAlertEventBuilder(t *testing.T) {
	base := rtmp.RelayEvent{
		TargetID: 5, StreamKeyID: 11, StreamKeyTitle: "Main", Username: "alice",
		Platform: "youtube", Name: "YouTube Main", Error: "rtmp: publish rejected: NetStream.Publish.BadName (Invalid stream key)",
		ErrorClass: rtmp.RelayErrorClassPermanent, RetryExhausted: true, ReconnectCount: 1,
		OccurredAt: time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC),
	}

	disc := base
	disc.Kind = rtmp.RelayEventDisconnected
	disc.RetryExhausted = false
	disc.ErrorClass = rtmp.RelayErrorClassRetryable
	ev := relayAlertEvent(disc)
	if ev.Type != alert.EventRelayDisconnected || ev.Severity != alert.SeverityWarning || !strings.HasPrefix(ev.Title, "Relay disconnected: YouTube Main") {
		t.Fatalf("disconnected alert = %+v", ev)
	}
	if ev.Data["relay_id"] != int64(5) || ev.Data["error_class"] != rtmp.RelayErrorClassRetryable || ev.Data["retry_exhausted"] != false || ev.DedupeKey != "11:5" {
		t.Fatalf("disconnected data = %+v", ev.Data)
	}

	perm := base
	perm.Kind = rtmp.RelayEventRetryExhausted
	ev = relayAlertEvent(perm)
	if ev.Type != alert.EventRelayRetryExhausted || ev.Severity != alert.SeverityError {
		t.Fatalf("retry_exhausted alert = %+v", ev)
	}
	if !strings.Contains(ev.Message, "permanent error") || !strings.Contains(ev.Message, "NetStream.Publish.BadName") {
		t.Fatalf("retry_exhausted message = %q", ev.Message)
	}
	if strings.Contains(ev.Message, "one-time") {
		t.Fatalf("non-one-time target message mentions one-time: %q", ev.Message)
	}

	oneTime := base
	oneTime.Kind = rtmp.RelayEventRetryExhausted
	oneTime.IsOneTime = true
	ev = relayAlertEvent(oneTime)
	if !strings.Contains(ev.Message, "one-time") || ev.Data["is_one_time"] != true {
		t.Fatalf("one-time retry_exhausted alert = %+v", ev)
	}

	exhausted := base
	exhausted.Kind = rtmp.RelayEventRetryExhausted
	exhausted.ErrorClass = rtmp.RelayErrorClassRetryable
	exhausted.ConsecutiveFailures = 10
	ev = relayAlertEvent(exhausted)
	if !strings.Contains(ev.Message, "10 consecutive failed reconnect attempts") {
		t.Fatalf("exhausted message = %q", ev.Message)
	}

	if ev := relayAlertEvent(rtmp.RelayEvent{Kind: "unknown"}); ev.Type != "" {
		t.Fatalf("unknown relay event produced %+v", ev)
	}
}

func TestTLSReloadFailedEventBuilder(t *testing.T) {
	ev := tlsReloadFailedEvent("startup", errString("open /certs/tls.crt: no such file"))
	if ev.Type != alert.EventTLSReloadFailed || ev.Data["stage"] != "startup" || !strings.Contains(ev.Message, "could not start") {
		t.Fatalf("startup event = %+v", ev)
	}
	if ev.Severity != alert.SeverityError {
		t.Fatalf("severity = %q", ev.Severity)
	}
	ev = tlsReloadFailedEvent("hot_reload", errString("load key pair: tls: failed to find any PEM data"))
	if !strings.Contains(ev.Title, "reload failed") || !strings.Contains(ev.Message, "previous certificate") || ev.Data["stage"] != "hot_reload" {
		t.Fatalf("hot reload event = %+v", ev)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
