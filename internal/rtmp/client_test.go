package rtmp

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParsePublishURL(t *testing.T) {
	cases := []struct {
		raw        string
		scheme     string
		port       string
		app        string
		streamName string
		tcURL      string
	}{
		{"rtmp://example.com/live/key", "rtmp", "1935", "live", "key", "rtmp://example.com/live"},
		{"rtmps://example.com/live/key", "rtmps", "443", "live", "key", "rtmps://example.com/live"},
		{"rtmps://example.com:8443/live/key?x=1&y=2", "rtmps", "8443", "live", "key?x=1&y=2", "rtmps://example.com:8443/live"},
		{"rtmp://127.0.0.1:1935/live/key", "rtmp", "1935", "live", "key", "rtmp://127.0.0.1:1935/live"},
		{"rtmp://host/live-bvc/?streamname=abc&key=xyz", "rtmp", "1935", "live-bvc", "?streamname=abc&key=xyz", "rtmp://host/live-bvc"},
	}
	for _, tc := range cases {
		got, err := parsePublishURL(tc.raw)
		if err != nil {
			t.Fatalf("parsePublishURL(%q): %v", tc.raw, err)
		}
		if got.scheme != tc.scheme || got.port != tc.port || got.app != tc.app || got.streamName != tc.streamName || got.tcURL != tc.tcURL {
			t.Errorf("parsePublishURL(%q) = %+v, want scheme=%s port=%s app=%s stream=%q tcUrl=%q",
				tc.raw, got, tc.scheme, tc.port, tc.app, tc.streamName, tc.tcURL)
		}
	}
	bad := []string{
		"",
		"http://example.com/live/key",
		"rtmp://example.com",
		"rtmp://example.com/",
		"rtmp://example.com/live",
		"rtmp://example.com/live/",
		"rtmp:///live/key",
	}
	for _, raw := range bad {
		if got, err := parsePublishURL(raw); err == nil {
			t.Errorf("parsePublishURL(%q) = %+v, want error", raw, got)
		}
	}
}

func TestBuildPublishURL(t *testing.T) {
	cases := []struct {
		base, secret, want string
	}{
		{"rtmp://a.rtmp.youtube.com/live2", "abcd-1234", "rtmp://a.rtmp.youtube.com/live2/abcd-1234"},
		{"rtmp://live.twitch.tv/app/", "/abcd-1234", "rtmp://live.twitch.tv/app/abcd-1234"},
		{"rtmp://live-push.bilivideo.com/live-bvc/", "?streamname=abc&key=xyz", "rtmp://live-push.bilivideo.com/live-bvc/?streamname=abc&key=xyz"},
		{"rtmps://live-push.bilivideo.com/live-bvc/", "?streamname=abc&key=xyz", "rtmps://live-push.bilivideo.com/live-bvc/?streamname=abc&key=xyz"},
		{"rtmp://push-rtmp.online.douyincdn.com/third/", "stream-abc?expire=123&sign=zz", "rtmp://push-rtmp.online.douyincdn.com/third/stream-abc?expire=123&sign=zz"},
		{"rtmp://host/live?foo=1", "key", "rtmp://host/live/key?foo=1"},
		{"rtmp://host/live/", "&a=1&b=2", "rtmp://host/live/?a=1&b=2"},
	}
	for _, tc := range cases {
		got, err := BuildPublishURL(tc.base, tc.secret)
		if err != nil {
			t.Fatalf("BuildPublishURL(%q,%q): %v", tc.base, tc.secret, err)
		}
		if got != tc.want {
			t.Errorf("BuildPublishURL(%q,%q) = %q, want %q", tc.base, tc.secret, got, tc.want)
		}
		if _, err := parsePublishURL(got); err != nil {
			t.Errorf("BuildPublishURL(%q,%q) produced unparsable URL %q: %v", tc.base, tc.secret, got, err)
		}
	}
	// Bilibili query-style secret keeps the query as the stream name.
	full, _ := BuildPublishURL("rtmp://live-push.bilivideo.com/live-bvc/", "?streamname=abc&key=xyz")
	target, _ := parsePublishURL(full)
	if target.app != "live-bvc" || target.streamName != "?streamname=abc&key=xyz" {
		t.Fatalf("bilibili parse = app %q stream %q", target.app, target.streamName)
	}

	bad := [][2]string{
		{"", "secret"},
		{"ftp://host/app", "secret"},
		{"rtmp://host", "secret"},
		{"rtmp://host/app", ""},
		{"rtmp://host/app", "has\nnewline"},
		{"rtmp://host/app", "has space"},
	}
	for _, tc := range bad {
		if got, err := BuildPublishURL(tc[0], tc[1]); err == nil {
			t.Errorf("BuildPublishURL(%q,%q) = %q, want error", tc[0], tc[1], got)
		}
	}
}

func TestValidateRTMPURL(t *testing.T) {
	for _, ok := range []string{"rtmp://host/app", "rtmps://host:443/app", "rtmp://127.0.0.1:1935/live"} {
		if err := ValidateRTMPURL(ok); err != nil {
			t.Errorf("ValidateRTMPURL(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "http://host/app", "rtmp://", "rtmp://host/a b", "just-a-string"} {
		if err := ValidateRTMPURL(bad); err == nil {
			t.Errorf("ValidateRTMPURL(%q) = nil, want error", bad)
		}
	}
}

// makeTestCA creates a CA certificate and a server certificate for 127.0.0.1
// signed by it, returning PEM files on disk and the CA pool.
func makeTestCA(t *testing.T, dir string) (certFile, keyFile string, pool *x509.CertPool) {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "rtmp-relay test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA: %v", err)
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("server key: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certFile = filepath.Join(dir, "server.crt")
	keyFile = filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER}), 0o644); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	pool = x509.NewCertPool()
	pool.AddCert(caCert)
	return certFile, keyFile, pool
}

func TestPublishRTMPS(t *testing.T) {
	certFile, keyFile, pool := makeTestCA(t, t.TempDir())
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("LoadX509KeyPair: %v", err)
	}

	hub := NewHub()
	srv := NewServer(hub)
	started := make(chan *Stream, 1)
	srv.Authorize = func(ctx context.Context, app, key string) (*PublishCredentials, error) {
		return &PublishCredentials{StreamKeyID: 1, UserID: 1, Username: "u", Allowed: true}, nil
	}
	srv.OnPublishStart = func(s *Stream) { started <- s }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	tlsLn := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	go func() { _ = srv.Serve(tlsLn) }()
	t.Cleanup(func() { srv.Close(); hub.KickAll() })

	port := ln.Addr().(*net.TCPAddr).Port
	url := "rtmps://127.0.0.1:" + itoaPort(port) + "/live/secure-key"

	// The first publish attempt to 127.0.0.1 also opts into private networks so
	// the failure comes from certificate verification, not the SSRF guard.
	if c, err := PublishWithOptions(context.Background(), url, 2*time.Second, PublishOptions{AllowPrivateNetworks: true}); err == nil {
		c.Close()
		t.Fatal("Publish to rtmps with an untrusted certificate unexpectedly succeeded")
	}

	// With the test CA in the root pool the RTMPS publish handshake succeeds.
	client, err := PublishWithOptions(context.Background(), url, 3*time.Second, PublishOptions{
		TLSConfig:            &tls.Config{RootCAs: pool},
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("PublishWithOptions: %v", err)
	}
	defer client.Close()

	var stream *Stream
	select {
	case stream = <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not start the RTMPS-published stream")
	}
	if stream.Info().StreamKey != "secure-key" {
		t.Fatalf("published stream key = %q", stream.Info().StreamKey)
	}

	sub, err := hub.Subscribe(stream, "test", 32)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	meta, _ := EncodeAMF0("onMetaData", ECMAArray{"width": float64(1920)})
	vseq := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f}
	key := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0xAA, 0xBB}
	audio := []byte{0xAF, 0x01, 0x00, 0x00, 0xCC}
	if err := client.WriteData(0, meta); err != nil {
		t.Fatalf("WriteData: %v", err)
	}
	if err := client.WriteVideo(0, vseq); err != nil {
		t.Fatalf("WriteVideo seq: %v", err)
	}
	if err := client.WriteVideo(40, key); err != nil {
		t.Fatalf("WriteVideo key: %v", err)
	}
	aseq := []byte{0xAF, 0x00, 0x12, 0x10}
	if err := client.WriteAudio(40, aseq); err != nil {
		t.Fatalf("WriteAudio seq: %v", err)
	}
	if err := client.WriteAudio(40, audio); err != nil {
		t.Fatalf("WriteAudio: %v", err)
	}

	var gotMeta, gotVideoSeq, gotVideoKey, gotAudioSeq, gotAudio []byte
	received := 0
	deadline := time.After(2 * time.Second)
	for received < 5 {
		select {
		case pkt := <-sub.C:
			received++
			switch pkt.TypeID {
			case msgDataAMF0:
				gotMeta = pkt.Payload
			case msgAudio:
				if pkt.IsSeqHeader {
					gotAudioSeq = pkt.Payload
				} else {
					gotAudio = pkt.Payload
				}
			case msgVideo:
				if pkt.IsSeqHeader {
					gotVideoSeq = pkt.Payload
				} else if pkt.IsKeyFrame {
					gotVideoKey = pkt.Payload
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for RTMPS-published packets; received %d", received)
		}
	}
	if !bytes.Equal(gotMeta, meta) || !bytes.Equal(gotVideoSeq, vseq) || !bytes.Equal(gotVideoKey, key) || !bytes.Equal(gotAudioSeq, aseq) || !bytes.Equal(gotAudio, audio) {
		t.Fatal("payloads received over RTMPS publish differ from what was sent")
	}
	snap := stream.Snapshot()
	if snap.VideoCodec != CodecH264 || snap.AudioCodec != CodecAAC {
		t.Fatalf("codec info from RTMPS stream = %+v", snap)
	}
}

func TestBuildPublishURLRoundTripEscaping(t *testing.T) {
	cases := []struct {
		base, secret string
		wantFull     string
		wantStream   string
	}{
		// '#' must be escaped so it does not start a URL fragment and truncate the secret.
		{"rtmp://host/live", "abc#def", "rtmp://host/live/abc%23def", "abc#def"},
		// '%' must be escaped so "%%XX" sequences are not decoded a second time.
		{"rtmp://host/live", "abc%2Fdef", "rtmp://host/live/abc%252Fdef", "abc%2Fdef"},
		// A base query string is preserved alongside the stream name.
		{"rtmp://host/live?foo=1", "abc#def", "rtmp://host/live/abc%23def?foo=1", "abc#def?foo=1"},
	}
	for _, tc := range cases {
		got, err := BuildPublishURL(tc.base, tc.secret)
		if err != nil {
			t.Fatalf("BuildPublishURL(%q,%q): %v", tc.base, tc.secret, err)
		}
		if got != tc.wantFull {
			t.Errorf("BuildPublishURL(%q,%q) = %q, want %q", tc.base, tc.secret, got, tc.wantFull)
		}
		target, err := parsePublishURL(got)
		if err != nil {
			t.Fatalf("parsePublishURL(%q): %v", got, err)
		}
		if target.app != "live" || target.streamName != tc.wantStream {
			t.Errorf("parsePublishURL(%q) = app %q stream %q, want live / %q", got, target.app, target.streamName, tc.wantStream)
		}
	}
}

func TestRelayHostValidation(t *testing.T) {
	blocked := []string{
		"localhost", "foo.localhost",
		"127.0.0.1", "127.1.2.3", "10.0.0.5", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "0.0.0.0", "100.64.0.1", "224.0.0.1", "255.255.255.255",
		"::1", "fc00::1", "fe80::1", "::ffff:127.0.0.1", "64:ff9b::7f00:1", "2002:7f00:1::",
	}
	for _, h := range blocked {
		if err := ValidateRelayHost(h); err == nil {
			t.Errorf("ValidateRelayHost(%q) = nil, want error", h)
		}
	}
	allowed := []string{"a.rtmp.youtube.com", "live.twitch.tv", "8.8.8.8", "2001:4860:4860::8888"}
	for _, h := range allowed {
		if err := ValidateRelayHost(h); err != nil {
			t.Errorf("ValidateRelayHost(%q) = %v, want nil", h, err)
		}
	}
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "::1", "64:ff9b::a00:1", "2002:c0a8:101::"} {
		if !IsBlockedRelayIP(net.ParseIP(s)) {
			t.Errorf("IsBlockedRelayIP(%s) = false, want true", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if IsBlockedRelayIP(net.ParseIP(s)) {
			t.Errorf("IsBlockedRelayIP(%s) = true, want false", s)
		}
	}
}

func TestPublishRefusesPrivateAddressByDefault(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, raw := range []string{"rtmp://127.0.0.1:1/live/key", "rtmp://[::1]:1/live/key", "rtmp://localhost:1/live/key"} {
		c, err := Publish(ctx, raw, time.Second)
		if err == nil {
			c.Close()
			t.Fatalf("Publish(%q) unexpectedly succeeded", raw)
		}
		if !strings.Contains(err.Error(), "private or loopback") {
			t.Fatalf("Publish(%q) error = %v, want SSRF refusal", raw, err)
		}
	}
}

// TestPublishStartEOFError covers platforms (notably Facebook Live) that accept
// the RTMP handshake and publish command and then close the socket with EOF
// when the stream key is expired or rejected. The surfaced error must explain
// that the platform closed the connection during publish start.
func TestPublishStartEOFError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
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
			if msg.TypeID != msgCommandAMF0 {
				continue
			}
			vals, err := decodeCommand(msg)
			if err != nil || len(vals) == 0 {
				continue
			}
			name, _ := vals[0].(string)
			switch name {
			case "connect":
				payload, _ := EncodeAMF0("_result", float64(1), nil, Object{})
				_ = cw.WriteMessage(csidCommand, msgCommandAMF0, 0, 0, payload)
			case "createStream":
				payload, _ := EncodeAMF0("_result", float64(4), nil, float64(1))
				_ = cw.WriteMessage(csidCommand, msgCommandAMF0, 0, 0, payload)
			case "publish":
				// Drop the connection without onStatus, mimicking an invalid key.
				return
			}
		}
	}()
	raw := "rtmp://" + ln.Addr().String() + "/live/expired-key"
	c, err := PublishWithOptions(context.Background(), raw, 2*time.Second, PublishOptions{AllowPrivateNetworks: true})
	if err == nil {
		c.Close()
		t.Fatal("publish to a server that closes during publish start unexpectedly succeeded")
	}
	if !strings.Contains(err.Error(), "during publish start") || !strings.Contains(err.Error(), "stream key") {
		t.Fatalf("error = %v, want a publish-start stream-key explanation", err)
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("error %v does not wrap io.EOF", err)
	}
	<-done
}

func itoaPort(p int) string {
	return big.NewInt(int64(p)).String()
}

// TestPublishEndIntentionalFlag verifies the flags the ingest lifecycle uses to
// decide whether a publish end was expected: a clean FCUnpublish is intentional
// (no alert), while dropping the TCP connection is not (alert).
func TestPublishEndIntentionalFlag(t *testing.T) {
	hub := NewHub()
	srv := NewServer(hub)
	started := make(chan *Stream, 4)
	ended := make(chan *Stream, 4)
	srv.Authorize = func(ctx context.Context, app, key string) (*PublishCredentials, error) {
		return &PublishCredentials{StreamKeyID: 1, UserID: 1, Username: "u", Allowed: true}, nil
	}
	srv.OnPublishStart = func(s *Stream) { started <- s }
	srv.OnPublishEnd = func(s *Stream) { ended <- s }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close(); hub.KickAll() })

	url := "rtmp://127.0.0.1:" + itoaPort(ln.Addr().(*net.TCPAddr).Port) + "/live/key"
	publish := func() *Client {
		t.Helper()
		c, err := PublishWithOptions(context.Background(), url, 3*time.Second, PublishOptions{AllowPrivateNetworks: true})
		if err != nil {
			t.Fatalf("PublishWithOptions: %v", err)
		}
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("server did not start the published stream")
		}
		return c
	}
	waitEnd := func() *Stream {
		t.Helper()
		select {
		case s := <-ended:
			return s
		case <-time.After(2 * time.Second):
			t.Fatal("server did not report the publish end")
			return nil
		}
	}

	clean := publish()
	_ = clean.Close() // sends FCUnpublish/deleteStream first
	if s := waitEnd(); !s.IntentionalStop() {
		t.Fatal("clean FCUnpublish should mark the stream as an intentional stop")
	}

	abrupt := publish()
	_ = abrupt.conn.Close() // no FCUnpublish: simulates a network drop
	if s := waitEnd(); s.IntentionalStop() {
		t.Fatal("abrupt disconnect must not be marked as an intentional stop")
	}
}
