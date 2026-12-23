package rtmp

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type relayEventRecorder struct {
	mu     sync.Mutex
	events []RelayEvent
}

func (r *relayEventRecorder) onEvent(ev RelayEvent) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}

func (r *relayEventRecorder) snapshot() []RelayEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]RelayEvent(nil), r.events...)
}

// startRawRTMPServer serves one or more connections with a minimal RTMP
// command loop driven by handle; handle returns false to close the connection.
func startRawRTMPServer(t *testing.T, handle func(name string, vals []any, cw *ChunkWriter) bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				if err := ServerHandshake(conn); err != nil {
					return
				}
				cr := NewChunkReader(conn)
				cw := NewChunkWriter(conn)
				for {
					msg, err := cr.ReadMessage()
					if err != nil {
						return
					}
					if msg.TypeID != msgCommandAMF0 && msg.TypeID != msgCommandAMF3 {
						continue
					}
					vals, err := decodeCommand(msg)
					if err != nil || len(vals) == 0 {
						continue
					}
					name, _ := vals[0].(string)
					if !handle(name, vals, cw) {
						return
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func writeCommand(cw *ChunkWriter, msgStreamID uint32, values ...any) error {
	payload, err := EncodeAMF0(values...)
	if err != nil {
		return err
	}
	return cw.WriteMessage(csidCommand, msgCommandAMF0, msgStreamID, 0, payload)
}

func TestRelayErrorClassification(t *testing.T) {
	rej := &PublishRejectedError{Stage: "publish", Code: "NetStream.Publish.BadName", Description: "Invalid stream key"}
	if got := RelayErrorClass(rej); got != RelayErrorClassPermanent {
		t.Fatalf("PublishRejectedError class = %q, want permanent", got)
	}
	if got := rej.Error(); got != "rtmp: publish rejected: NetStream.Publish.BadName (Invalid stream key)" {
		t.Fatalf("PublishRejectedError.Error() = %q", got)
	}
	if got := RelayErrorClass(&BlockedAddressError{Reason: "blocked"}); got != RelayErrorClassPermanent {
		t.Fatalf("BlockedAddressError class = %q, want permanent", got)
	}
	if got := RelayErrorClass(&InvalidTargetError{Err: errors.New("bad url")}); got != RelayErrorClassPermanent {
		t.Fatalf("InvalidTargetError class = %q, want permanent", got)
	}
	if got := RelayErrorClass(&permanentRelayError{err: errors.New("bad")}); got != RelayErrorClassPermanent {
		t.Fatalf("permanentRelayError class = %q, want permanent", got)
	}
	if got := RelayErrorClass(errors.New("dial tcp: connection refused")); got != RelayErrorClassRetryable {
		t.Fatalf("generic error class = %q, want retryable", got)
	}
	if got := RelayErrorClass(nil); got != "" {
		t.Fatalf("nil class = %q, want empty", got)
	}
}

func TestSanitizeErrorTextRedactsSecretsAndURLs(t *testing.T) {
	msg := `rtmp: dial rtmps://user:pw@live.example.com:443/live/s3cr3t-key?token=abc: connection refused (secret: s3cr3t-key, escaped: s3cr3t%2Fkey)`
	got := SanitizeErrorText(msg, "s3cr3t-key", "s3cr3t/key")
	if strings.Contains(got, "s3cr3t") || strings.Contains(got, "abc") || strings.Contains(got, "user:pw") {
		t.Fatalf("sanitized text still leaks: %q", got)
	}
	if !strings.Contains(got, "rtmps://live.example.com:443/••••••••") {
		t.Fatalf("sanitized text lost the host: %q", got)
	}

	got = SanitizeErrorText(`Post "https://discord.com/api/webhooks/123/very-secret-token": context deadline exceeded`)
	if strings.Contains(got, "very-secret-token") || strings.Contains(got, "/api/webhooks/") {
		t.Fatalf("webhook URL path leaked: %q", got)
	}
	if !strings.Contains(got, `"https://discord.com/••••••••"`) {
		t.Fatalf("webhook host not preserved: %q", got)
	}

	// A secret that collides with the URL scheme must not disable URL masking
	// and leave the URL token exposed.
	got = SanitizeErrorText(`Post "https://hooks.example.com/hook/TOKEN123?x=SECRET": dial tcp`, "https")
	if strings.Contains(got, "TOKEN123") || strings.Contains(got, "SECRET") || strings.Contains(got, "/hook/") {
		t.Fatalf("scheme-colliding secret leaked the URL token: %q", got)
	}
}

func TestSanitizeErrorTextCoversNormalizedRelaySecretForms(t *testing.T) {
	cases := []struct {
		name   string
		base   string
		secret string
		msgs   []string
		leaks  []string
	}{
		{
			name: "leading ampersand query secret", base: "rtmp://live.example.com/live", secret: "&key=SECRET",
			msgs:  []string{"rtmp: publish rejected: NetStream.Publish.BadName (stream ?key=SECRET already in use)", "key=SECRET invalid"},
			leaks: []string{"SECRET"},
		},
		{
			name: "leading slash secret with query", base: "rtmp://live.example.com/live", secret: "/abc123?token=T0P",
			msgs: []string{
				"rtmp: publish rejected: NetStream.Publish.BadName (Invalid stream name abc123?token=T0P)",
				"rtmp: publish rejected: NetStream.Publish.BadName (token=T0P)",
			},
			leaks: []string{"T0P", "abc123"},
		},
		{
			name: "escaped slash in stream name", base: "rtmp://live.example.com/live", secret: "a/b?token=SECRET",
			msgs:  []string{"rtmp: publish rejected: NetStream.Publish.BadName (/live/a%2Fb?token=SECRET)"},
			leaks: []string{"SECRET", "a%2Fb"},
		},
		{
			name: "base url query token", base: "rtmp://live.example.com/live?token=BASESECRET", secret: "abc",
			msgs:  []string{"rtmp: publish rejected: NetStream.Publish.BadName (stream abc?token=BASESECRET)"},
			leaks: []string{"BASESECRET"},
		},
	}
	for _, tc := range cases {
		secrets := relayErrorSecrets(tc.base, tc.secret)
		for _, msg := range tc.msgs {
			got := SanitizeErrorText(msg, secrets...)
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("%s: sanitized text still leaks %q: %q", tc.name, leak, got)
				}
			}
		}
	}
}

func TestPublishRejectedBadNameIsPermanent(t *testing.T) {
	addr := startRawRTMPServer(t, func(name string, vals []any, cw *ChunkWriter) bool {
		switch name {
		case "connect":
			_ = writeCommand(cw, 0, "_result", float64(1), nil, Object{})
		case "createStream":
			_ = writeCommand(cw, 0, "_result", float64(4), nil, float64(1))
		case "publish":
			_ = writeCommand(cw, 1, "onStatus", float64(0), nil, Object{
				"level": "error", "code": "NetStream.Publish.BadName", "description": "Invalid stream key",
			})
			return false
		}
		return true
	})
	raw := "rtmp://" + addr + "/live/bad-stream-key-value"
	_, err := PublishWithOptions(context.Background(), raw, 2*time.Second, PublishOptions{AllowPrivateNetworks: true})
	var rej *PublishRejectedError
	if !errors.As(err, &rej) {
		t.Fatalf("error = %v (%T), want *PublishRejectedError", err, err)
	}
	if rej.Stage != "publish" || rej.Code != "NetStream.Publish.BadName" {
		t.Fatalf("rejection = %+v", rej)
	}
	if !IsPermanentRelayError(err) || RelayErrorClass(err) != RelayErrorClassPermanent {
		t.Fatalf("BadName rejection not classified as permanent: %v", err)
	}
	if msg := SanitizeErrorText(err.Error(), "bad-stream-key-value"); strings.Contains(msg, "bad-stream-key-value") {
		t.Fatalf("secret leaked in sanitized error: %q", msg)
	}
}

func TestPublishConnectErrorIsPermanent(t *testing.T) {
	addr := startRawRTMPServer(t, func(name string, vals []any, cw *ChunkWriter) bool {
		if name == "connect" {
			_ = writeCommand(cw, 0, "_error", float64(1), nil, Object{
				"level": "error", "code": "NetConnection.Connect.Rejected", "description": "application rejected",
			})
			return false
		}
		return true
	})
	_, err := PublishWithOptions(context.Background(), "rtmp://"+addr+"/live/x", 2*time.Second, PublishOptions{AllowPrivateNetworks: true})
	var rej *PublishRejectedError
	if !errors.As(err, &rej) || rej.Stage != "connect" || rej.Code != "NetConnection.Connect.Rejected" {
		t.Fatalf("error = %v, want connect PublishRejectedError with NetConnection.Connect.Rejected", err)
	}
	if RelayErrorClass(err) != RelayErrorClassPermanent {
		t.Fatalf("connect rejection class = %q, want permanent", RelayErrorClass(err))
	}
}

func TestPublishConnectOnStatusRejectionIsPermanent(t *testing.T) {
	addr := startRawRTMPServer(t, func(name string, vals []any, cw *ChunkWriter) bool {
		if name == "connect" {
			_ = writeCommand(cw, 0, "onStatus", float64(0), nil, Object{
				"level": "error", "code": "NetConnection.Connect.Rejected", "description": "rejected",
			})
			return false
		}
		return true
	})
	_, err := PublishWithOptions(context.Background(), "rtmp://"+addr+"/live/x", 2*time.Second, PublishOptions{AllowPrivateNetworks: true})
	var rej *PublishRejectedError
	if !errors.As(err, &rej) || rej.Stage != "connect" || rej.Code != "NetConnection.Connect.Rejected" {
		t.Fatalf("error = %v, want connect PublishRejectedError from onStatus", err)
	}
}

func TestPublishBlockedAndInvalidTargetsArePermanent(t *testing.T) {
	_, err := PublishWithOptions(context.Background(), "rtmp://127.0.0.1:1935/live/key", time.Second, PublishOptions{})
	var blocked *BlockedAddressError
	if !errors.As(err, &blocked) {
		t.Fatalf("private target error = %v (%T), want *BlockedAddressError", err, err)
	}
	if RelayErrorClass(err) != RelayErrorClassPermanent {
		t.Fatalf("blocked address class = %q, want permanent", RelayErrorClass(err))
	}

	_, err = PublishWithOptions(context.Background(), "ftp://example.com/live", time.Second, PublishOptions{})
	var invalid *InvalidTargetError
	if !errors.As(err, &invalid) {
		t.Fatalf("invalid scheme error = %v (%T), want *InvalidTargetError", err, err)
	}
	if RelayErrorClass(err) != RelayErrorClassPermanent {
		t.Fatalf("invalid target class = %q, want permanent", RelayErrorClass(err))
	}
}

func TestRelayWorkerStopsOnPermanentPublishRejection(t *testing.T) {
	hub := NewHub()
	stream, _ := hub.Register(PublishInfo{
		StreamKeyID: 11, UserID: 1, Username: "alice", App: "live", StreamKey: "main-stream-key", Title: "Main",
	}, func() {})
	defer hub.Unregister(stream)

	rec := &relayEventRecorder{}
	mgr := NewRelayManager(hub, RelayManagerOptions{
		AllowPrivateNetworks: true,
		BaseBackoff:          5 * time.Millisecond,
		MaxBackoff:           10 * time.Millisecond,
		DialTimeout:          time.Second,
		QueueSize:            16,
		OnEvent:              rec.onEvent,
	})
	addr := startRawRTMPServer(t, func(name string, vals []any, cw *ChunkWriter) bool {
		switch name {
		case "connect":
			_ = writeCommand(cw, 0, "_result", float64(1), nil, Object{})
		case "createStream":
			_ = writeCommand(cw, 0, "_result", float64(4), nil, float64(1))
		case "publish":
			_ = writeCommand(cw, 1, "onStatus", float64(0), nil, Object{
				"level": "error", "code": "NetStream.Publish.BadName", "description": "Invalid stream key",
			})
			return false
		}
		return true
	})
	target := RelayTargetConfig{
		ID: 5, StreamKeyID: 11, Platform: "youtube", Name: "YouTube Main",
		RTMPURL: "rtmp://" + addr + "/live", StreamSecret: "super-secret-value", Enabled: true,
	}
	mgr.StartStream(stream, func() []RelayTargetConfig { return []RelayTargetConfig{target} })
	defer mgr.StopStream(stream)

	waitFor(t, 3*time.Second, "worker to stop in error state", func() bool {
		snaps := mgr.Snapshot(11)
		return len(snaps) == 1 && snaps[0].State == RelayStateError
	})
	snap := mgr.Snapshot(11)[0]
	if snap.ErrorClass != RelayErrorClassPermanent || !snap.RetryExhausted {
		t.Fatalf("snapshot = %+v, want permanent + retry_exhausted", snap)
	}
	if snap.ReconnectCount != 0 {
		t.Fatalf("reconnect count = %d, want 0 (no retries for permanent errors)", snap.ReconnectCount)
	}
	if !strings.Contains(snap.LastError, "NetStream.Publish.BadName") {
		t.Fatalf("last error = %q, want NetStream.Publish.BadName", snap.LastError)
	}
	if strings.Contains(snap.LastError, "super-secret-value") || strings.Contains(snap.LastError, "/live/") {
		t.Fatalf("last error leaks the stream secret: %q", snap.LastError)
	}
	// Give the worker time to prove it really stopped retrying.
	time.Sleep(80 * time.Millisecond)
	if after := mgr.Snapshot(11)[0]; after.ReconnectCount != 0 || after.State != RelayStateError {
		t.Fatalf("worker kept retrying after a permanent error: %+v", after)
	}
	events := rec.snapshot()
	if len(events) != 1 {
		t.Fatalf("events = %+v, want exactly one relay.retry_exhausted", events)
	}
	ev := events[0]
	if ev.Kind != RelayEventRetryExhausted || ev.ErrorClass != RelayErrorClassPermanent || !ev.RetryExhausted {
		t.Fatalf("event = %+v, want relay.retry_exhausted permanent", ev)
	}
	if ev.TargetID != 5 || ev.StreamKeyID != 11 || ev.StreamKeyTitle != "Main" || ev.Username != "alice" || ev.Platform != "youtube" || ev.Name != "YouTube Main" {
		t.Fatalf("event identity fields = %+v", ev)
	}
	if strings.Contains(ev.Error, "super-secret-value") {
		t.Fatalf("event error leaks the secret: %q", ev.Error)
	}
}

func TestRelayWorkerExhaustsConsecutiveRetries(t *testing.T) {
	// Reserve a port and close it so every dial is refused immediately.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	hub := NewHub()
	stream, _ := hub.Register(PublishInfo{
		StreamKeyID: 21, UserID: 1, Username: "bob", App: "live", StreamKey: "k", Title: "Retry Test",
	}, func() {})
	defer hub.Unregister(stream)

	rec := &relayEventRecorder{}
	mgr := NewRelayManager(hub, RelayManagerOptions{
		AllowPrivateNetworks: true,
		BaseBackoff:          5 * time.Millisecond,
		MaxBackoff:           10 * time.Millisecond,
		DialTimeout:          500 * time.Millisecond,
		QueueSize:            16,
		MaxRetries:           3,
		OnEvent:              rec.onEvent,
	})
	target := RelayTargetConfig{
		ID: 9, StreamKeyID: 21, Platform: "twitch", Name: "Twitch", IsOneTime: true,
		RTMPURL: "rtmp://" + addr + "/live", StreamSecret: "tw-one-time-secret", Enabled: true,
	}
	mgr.StartStream(stream, func() []RelayTargetConfig { return []RelayTargetConfig{target} })
	defer mgr.StopStream(stream)

	waitFor(t, 3*time.Second, "worker to give up after max retries", func() bool {
		snaps := mgr.Snapshot(21)
		return len(snaps) == 1 && snaps[0].State == RelayStateError
	})
	snap := mgr.Snapshot(21)[0]
	if snap.ErrorClass != RelayErrorClassRetryable || !snap.RetryExhausted {
		t.Fatalf("snapshot = %+v, want retryable + retry_exhausted", snap)
	}
	if snap.ReconnectCount != 3 {
		t.Fatalf("reconnect count = %d, want 3 (MaxRetries)", snap.ReconnectCount)
	}
	if snap.LastError == "" || strings.Contains(snap.LastError, "tw-one-time-secret") {
		t.Fatalf("last error = %q", snap.LastError)
	}
	events := rec.snapshot()
	if len(events) != 1 {
		t.Fatalf("events = %+v, want one relay.retry_exhausted", events)
	}
	ev := events[0]
	if ev.Kind != RelayEventRetryExhausted || ev.ErrorClass != RelayErrorClassRetryable || !ev.RetryExhausted || ev.ConsecutiveFailures != 3 || !ev.IsOneTime {
		t.Fatalf("event = %+v", ev)
	}
}

func TestRelayWorkerEmitsDisconnectedEventAndRecovers(t *testing.T) {
	hub := NewHub()
	stream, _ := hub.Register(PublishInfo{
		StreamKeyID: 31, UserID: 2, Username: "carol", App: "live", StreamKey: "k2", Title: "Stream Title",
	}, func() {})
	defer hub.Unregister(stream)

	plat := newMockPlatform(t)
	rec := &relayEventRecorder{}
	mgr := NewRelayManager(hub, RelayManagerOptions{
		AllowPrivateNetworks: true,
		BaseBackoff:          10 * time.Millisecond,
		MaxBackoff:           20 * time.Millisecond,
		DialTimeout:          time.Second,
		QueueSize:            32,
		OnEvent:              rec.onEvent,
	})
	target := RelayTargetConfig{
		ID: 3, StreamKeyID: 31, Platform: "twitch", Name: "Twitch Main",
		RTMPURL: "rtmp://" + plat.addr + "/live", StreamSecret: "tw-secret-value", Enabled: true,
	}
	mgr.StartStream(stream, func() []RelayTargetConfig { return []RelayTargetConfig{target} })
	defer mgr.StopStream(stream)

	first := recvStream(t, plat.starts, 3*time.Second, "first platform publish")
	waitFor(t, 2*time.Second, "worker connected", func() bool {
		snaps := mgr.Snapshot(31)
		return len(snaps) == 1 && snaps[0].State == RelayStateConnected
	})

	// The platform drops the relay's publish connection.
	first.Kick()
	waitFor(t, 3*time.Second, "relay.disconnected event", func() bool { return len(rec.snapshot()) >= 1 })
	ev := rec.snapshot()[0]
	if ev.Kind != RelayEventDisconnected || ev.ErrorClass != RelayErrorClassRetryable || ev.RetryExhausted {
		t.Fatalf("event = %+v, want relay.disconnected retryable", ev)
	}
	if ev.TargetID != 3 || ev.StreamKeyID != 31 || ev.StreamKeyTitle != "Stream Title" || ev.Username != "carol" {
		t.Fatalf("event identity fields = %+v", ev)
	}
	if ev.ReconnectCount < 1 || strings.Contains(ev.Error, "tw-secret-value") {
		t.Fatalf("event error/reconnect = %+v", ev)
	}

	// The worker reconnects with backoff and clears the error state.
	_ = recvStream(t, plat.starts, 3*time.Second, "platform publish after reconnect")
	waitFor(t, 2*time.Second, "worker connected again with cleared error", func() bool {
		snaps := mgr.Snapshot(31)
		return len(snaps) == 1 && snaps[0].State == RelayStateConnected &&
			snaps[0].LastError == "" && snaps[0].ErrorClass == "" && !snaps[0].RetryExhausted
	})
}

func TestRelayWorkerExhaustsFlappingConnections(t *testing.T) {
	// The platform accepts publish and immediately closes the connection, so
	// every handshake "succeeds" yet the relay never stays up. These
	// short-lived connections must count toward MaxRetries instead of retrying
	// forever.
	hub := NewHub()
	stream, _ := hub.Register(PublishInfo{
		StreamKeyID: 41, UserID: 3, Username: "dave", App: "live", StreamKey: "k3", Title: "Flap",
	}, func() {})
	defer hub.Unregister(stream)

	plat := newMockPlatform(t)
	stopKicker := make(chan struct{})
	kickerDone := make(chan struct{})
	go func() {
		defer close(kickerDone)
		for {
			select {
			case s := <-plat.starts:
				s.Kick()
			case <-stopKicker:
				return
			}
		}
	}()
	defer func() {
		close(stopKicker)
		<-kickerDone
	}()

	rec := &relayEventRecorder{}
	mgr := NewRelayManager(hub, RelayManagerOptions{
		AllowPrivateNetworks: true,
		BaseBackoff:          5 * time.Millisecond,
		MaxBackoff:           10 * time.Millisecond,
		DialTimeout:          time.Second,
		QueueSize:            32,
		MaxRetries:           3,
		OnEvent:              rec.onEvent,
	})
	target := RelayTargetConfig{
		ID: 7, StreamKeyID: 41, Platform: "twitch", Name: "Flappy",
		RTMPURL: "rtmp://" + plat.addr + "/live", StreamSecret: "flap-secret-value", Enabled: true,
	}
	mgr.StartStream(stream, func() []RelayTargetConfig { return []RelayTargetConfig{target} })
	defer mgr.StopStream(stream)

	waitFor(t, 5*time.Second, "worker to give up on flapping connections", func() bool {
		snaps := mgr.Snapshot(41)
		return len(snaps) == 1 && snaps[0].State == RelayStateError
	})
	snap := mgr.Snapshot(41)[0]
	if snap.ErrorClass != RelayErrorClassRetryable || !snap.RetryExhausted {
		t.Fatalf("snapshot = %+v, want retryable + retry_exhausted", snap)
	}
	if snap.ReconnectCount != 3 {
		t.Fatalf("reconnect count = %d, want 3 (MaxRetries)", snap.ReconnectCount)
	}
	if strings.Contains(snap.LastError, "flap-secret-value") {
		t.Fatalf("last error leaks the secret: %q", snap.LastError)
	}

	time.Sleep(80 * time.Millisecond)
	if after := mgr.Snapshot(41)[0]; after.State != RelayStateError || after.ReconnectCount != 3 {
		t.Fatalf("worker kept reconnecting after exhaustion: %+v", after)
	}
	var disconnected, exhausted int
	var lastExhausted RelayEvent
	for _, ev := range rec.snapshot() {
		switch ev.Kind {
		case RelayEventDisconnected:
			disconnected++
		case RelayEventRetryExhausted:
			exhausted++
			lastExhausted = ev
		}
	}
	if disconnected != 3 || exhausted != 1 {
		t.Fatalf("events disconnected=%d exhausted=%d, want 3 and 1", disconnected, exhausted)
	}
	if lastExhausted.ErrorClass != RelayErrorClassRetryable || !lastExhausted.RetryExhausted || lastExhausted.ConsecutiveFailures != 3 {
		t.Fatalf("retry_exhausted event = %+v", lastExhausted)
	}
}
