package rtmp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func buildProxyV2(cmd byte, famProto byte, payload []byte) []byte {
	out := make([]byte, 0, 16+len(payload))
	out = append(out, proxyV2Signature...)
	out = append(out, 0x20|cmd, famProto)
	var l [2]byte
	binary.BigEndian.PutUint16(l[:], uint16(len(payload)))
	out = append(out, l[:]...)
	out = append(out, payload...)
	return out
}

func proxyV2IPv4Payload(src [4]byte, sport uint16, dst [4]byte, dport uint16) []byte {
	p := make([]byte, 12)
	copy(p[0:4], src[:])
	copy(p[4:8], dst[:])
	binary.BigEndian.PutUint16(p[8:10], sport)
	binary.BigEndian.PutUint16(p[10:12], dport)
	return p
}

func proxyV2IPv6Payload(src net.IP, sport uint16, dst net.IP, dport uint16) []byte {
	p := make([]byte, 36)
	copy(p[0:16], src.To16())
	copy(p[16:32], dst.To16())
	binary.BigEndian.PutUint16(p[32:34], sport)
	binary.BigEndian.PutUint16(p[34:36], dport)
	return p
}

func TestParseProxyHeaderV1(t *testing.T) {
	cases := []struct {
		header string
		want   string
	}{
		{"PROXY TCP4 203.0.113.10 198.51.100.1 51234 1936\r\n", "203.0.113.10:51234"},
		{"PROXY TCP6 2001:db8::1 2001:db8::2 40000 1936\r\n", "[2001:db8::1]:40000"},
		{"PROXY UNKNOWN\r\n", ""},
		{"PROXY UNKNOWN ffff::1 192.0.2.1 1 2\r\n", ""},
	}
	for _, tc := range cases {
		br := bufio.NewReader(strings.NewReader(tc.header + "APPDATA"))
		addr, err := parseProxyHeader(br)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.header, err)
		}
		got := ""
		if addr != nil {
			got = addr.String()
		}
		if got != tc.want {
			t.Fatalf("parse %q = %q, want %q", tc.header, got, tc.want)
		}
		rest, _ := io.ReadAll(br)
		if string(rest) != "APPDATA" {
			t.Fatalf("bytes after v1 header = %q, want APPDATA", rest)
		}
	}
	bad := []string{
		"PROXY TCP4 203.0.113.10 198.51.100.1 51234\r\n",            // missing field
		"PROXY TCP4 203.0.113.10 198.51.100.1 51234 1936\n",         // LF only
		"PROXY TCP4 ::1 198.51.100.1 51234 1936\r\n",                // wrong family
		"PROXY TCP6 203.0.113.10 198.51.100.1 51234 1936\r\n",       // wrong family
		"PROXY TCP4 999.1.1.1 198.51.100.1 51234 1936\r\n",          // bad IP
		"PROXY TCP4 203.0.113.10 198.51.100.1 0 1936\r\n",           // port 0
		"PROXY TCP4 203.0.113.10 198.51.100.1 70000 1936\r\n",       // port too large
		"PROXY TCP4 203.0.113.10 198.51.100.1 51234 1936 extra\r\n", // too many fields
		"PROXY " + strings.Repeat("A", proxyV1MaxLine) + "\r\n",     // too long
	}
	for _, h := range bad {
		if _, err := parseProxyHeader(bufio.NewReader(strings.NewReader(h))); err == nil {
			t.Errorf("malformed v1 header %q accepted", h)
		}
	}
}

func TestParseProxyHeaderV2(t *testing.T) {
	src4 := [4]byte{203, 0, 113, 10}
	dst4 := [4]byte{198, 51, 100, 1}
	tlv := append(proxyV2IPv4Payload(src4, 51234, dst4, 1936), []byte("TLVDATA")...)
	hdr := buildProxyV2(0x1, 0x11, tlv)
	br := bufio.NewReader(io.MultiReader(bytes.NewReader(hdr), strings.NewReader("CLIENTHELLO")))
	addr, err := parseProxyHeader(br)
	if err != nil || addr == nil || addr.String() != "203.0.113.10:51234" {
		t.Fatalf("v2 ipv4 = %v err=%v", addr, err)
	}
	rest, _ := io.ReadAll(br)
	if string(rest) != "CLIENTHELLO" {
		t.Fatalf("bytes after v2 header = %q", rest)
	}

	hdr6 := buildProxyV2(0x1, 0x21, proxyV2IPv6Payload(net.ParseIP("2001:db8::1"), 40000, net.ParseIP("2001:db8::2"), 1936))
	addr, err = parseProxyHeader(bufio.NewReader(bytes.NewReader(hdr6)))
	if err != nil || addr == nil || addr.String() != "[2001:db8::1]:40000" {
		t.Fatalf("v2 ipv6 = %v err=%v", addr, err)
	}

	// LOCAL and UNSPEC keep the original peer address (nil addr).
	for _, h := range [][]byte{
		buildProxyV2(0x0, 0x11, proxyV2IPv4Payload(src4, 1234, dst4, 1936)),
		buildProxyV2(0x1, 0x00, nil),
	} {
		addr, err := parseProxyHeader(bufio.NewReader(bytes.NewReader(h)))
		if err != nil || addr != nil {
			t.Fatalf("local/unspec = %v err=%v, want nil nil", addr, err)
		}
	}

	bad := [][]byte{
		[]byte("\x16\x03\x01\x00\x50 not a proxy header at all"),
		buildProxyV2(0x1, 0x11, proxyV2IPv4Payload(src4, 1, dst4, 2))[:15],    // truncated fixed header
		buildProxyV2(0x1, 0x11, proxyV2IPv4Payload(src4, 1, dst4, 2))[:20],    // truncated payload
		buildProxyV2(0x2, 0x11, proxyV2IPv4Payload(src4, 1, dst4, 2)),         // bad version (2 in low? 0x2_ => ver 0)
		buildProxyV2(0x7, 0x11, proxyV2IPv4Payload(src4, 1, dst4, 2)),         // invalid command
		buildProxyV2(0x1, 0x31, make([]byte, 216)),                            // AF_UNIX unsupported
		buildProxyV2(0x1, 0x12, proxyV2IPv4Payload(src4, 1, dst4, 2)),         // DGRAM unsupported
		buildProxyV2(0x1, 0x11, []byte{1, 2, 3}),                              // payload too short
		append(append([]byte{}, proxyV2Signature...), 0x21, 0x11, 0xff, 0xff), // length > max (truncated)
	}
	for i, h := range bad {
		if _, err := parseProxyHeader(bufio.NewReaderSize(bytes.NewReader(h), 4096)); err == nil {
			t.Errorf("malformed v2 header %d accepted", i)
		}
	}
}

func TestTrustedProxyPeers(t *testing.T) {
	defaultTrusted, err := ParseTrustedProxyCIDRs("")
	if err != nil {
		t.Fatalf("default trusted: %v", err)
	}
	yes := []net.Addr{
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1},
		&net.TCPAddr{IP: net.ParseIP("127.9.9.9"), Port: 1},
		&net.TCPAddr{IP: net.ParseIP("::1"), Port: 1},
		&net.TCPAddr{IP: net.ParseIP("::ffff:127.0.0.1"), Port: 1},
	}
	for _, a := range yes {
		if !proxyPeerTrusted(a, defaultTrusted) {
			t.Errorf("loopback peer %s not trusted by default", a)
		}
	}
	for _, a := range []net.Addr{
		&net.TCPAddr{IP: net.ParseIP("203.0.113.1"), Port: 1},
		&net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 1},
		&net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 1},
	} {
		if proxyPeerTrusted(a, defaultTrusted) {
			t.Errorf("peer %s unexpectedly trusted by default", a)
		}
	}
	custom, err := ParseTrustedProxyCIDRs("10.0.0.0/8, 192.168.1.5 , 2001:db8::/32")
	if err != nil {
		t.Fatalf("custom trusted: %v", err)
	}
	for _, a := range []net.Addr{
		&net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 1},
		&net.TCPAddr{IP: net.ParseIP("192.168.1.5"), Port: 1},
		&net.TCPAddr{IP: net.ParseIP("2001:db8::abcd"), Port: 1},
	} {
		if !proxyPeerTrusted(a, custom) {
			t.Errorf("custom trusted missing %s", a)
		}
	}
	if proxyPeerTrusted(&net.TCPAddr{IP: net.ParseIP("192.168.1.6"), Port: 1}, custom) {
		t.Error("192.168.1.6 should not match 192.168.1.5")
	}
	for _, bad := range []string{"not-an-ip", "10.0.0.0/33", "::1/129", "300.1.1.1"} {
		if _, err := ParseTrustedProxyCIDRs(bad); err == nil {
			t.Errorf("ParseTrustedProxyCIDRs(%q) = nil, want error", bad)
		}
	}
}

func TestProxyProtocolListenerWithTLS(t *testing.T) {
	certFile, keyFile, pool := makeTestCA(t, t.TempDir())
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("LoadX509KeyPair: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	proxyLn, err := NewProxyProtocolListener(ln, "")
	if err != nil {
		t.Fatalf("NewProxyProtocolListener: %v", err)
	}
	base := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	tlsLn := tls.NewListener(proxyLn, base)
	defer tlsLn.Close()

	type result struct {
		remote string
		data   string
		err    error
	}
	results := make(chan result, 2)
	go func() {
		for i := 0; i < 2; i++ {
			c, err := tlsLn.Accept()
			if err != nil {
				results <- result{err: err}
				continue
			}
			go func(c net.Conn) {
				defer c.Close()
				tc := c.(*tls.Conn)
				_ = tc.SetDeadline(time.Now().Add(3 * time.Second))
				if err := tc.Handshake(); err != nil {
					results <- result{err: err}
					return
				}
				buf := make([]byte, 4)
				if _, err := io.ReadFull(tc, buf); err != nil {
					results <- result{remote: tc.RemoteAddr().String(), err: err}
					return
				}
				_, _ = tc.Write([]byte("pong"))
				results <- result{remote: tc.RemoteAddr().String(), data: string(buf)}
			}(c)
		}
	}()

	// 1. PROXY v2 header followed by TLS: RemoteAddr is the original client
	// address from the header and buffered ClientHello bytes are intact.
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	hdr := buildProxyV2(0x1, 0x11, proxyV2IPv4Payload([4]byte{203, 0, 113, 9}, 4242, [4]byte{127, 0, 0, 1}, 1936))
	if _, err := raw.Write(hdr); err != nil {
		t.Fatalf("write proxy header: %v", err)
	}
	tc := tls.Client(raw, &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"})
	_ = tc.SetDeadline(time.Now().Add(3 * time.Second))
	if err := tc.Handshake(); err != nil {
		t.Fatalf("tls handshake over proxy protocol: %v", err)
	}
	if _, err := tc.Write([]byte("ping")); err != nil {
		t.Fatalf("write: %v", err)
	}
	reply := make([]byte, 4)
	if _, err := io.ReadFull(tc, reply); err != nil || string(reply) != "pong" {
		t.Fatalf("reply = %q err=%v", reply, err)
	}
	tc.Close()
	res := <-results
	if res.err != nil || res.remote != "203.0.113.9:4242" || res.data != "ping" {
		t.Fatalf("v2 result = %+v, want remote 203.0.113.9:4242", res)
	}

	// 2. A client that sends TLS without a PROXY header is rejected.
	raw2, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial 2: %v", err)
	}
	tc2 := tls.Client(raw2, &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"})
	_ = tc2.SetDeadline(time.Now().Add(3 * time.Second))
	if err := tc2.Handshake(); err == nil {
		t.Fatal("TLS handshake without PROXY header unexpectedly succeeded")
	}
	tc2.Close()
	res = <-results
	if res.err == nil {
		t.Fatalf("server-side handshake without PROXY header unexpectedly succeeded: %+v", res)
	}
}

func TestProxyProtocolListenerV1WithTLS(t *testing.T) {
	certFile, keyFile, pool := makeTestCA(t, t.TempDir())
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("LoadX509KeyPair: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	proxyLn, err := NewProxyProtocolListener(ln, "")
	if err != nil {
		t.Fatalf("NewProxyProtocolListener: %v", err)
	}
	tlsLn := tls.NewListener(proxyLn, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	defer tlsLn.Close()
	got := make(chan string, 1)
	go func() {
		c, err := tlsLn.Accept()
		if err != nil {
			got <- "accept error: " + err.Error()
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		tc := c.(*tls.Conn)
		if err := tc.Handshake(); err != nil {
			got <- "handshake error: " + err.Error()
			return
		}
		got <- tc.RemoteAddr().String()
	}()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := raw.Write([]byte("PROXY TCP6 2001:db8::5 2001:db8::1 5555 1936\r\n")); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	tc := tls.Client(raw, &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"})
	_ = tc.SetDeadline(time.Now().Add(3 * time.Second))
	if err := tc.Handshake(); err != nil {
		t.Fatalf("tls handshake over v1: %v", err)
	}
	tc.Close()
	if remote := <-got; remote != "[2001:db8::5]:5555" {
		t.Fatalf("v1 remote addr = %q, want [2001:db8::5]:5555", remote)
	}
}

// TestPublishRTMPSViaProxyProtocol publishes through a small TCP relay that
// prepends a PROXY protocol v2 header (like HAProxy send-proxy-v2) and checks
// that the stream's RemoteAddr is the header's source address.
func TestPublishRTMPSViaProxyProtocol(t *testing.T) {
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
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen backend: %v", err)
	}
	proxyLn, err := NewProxyProtocolListener(backend, "")
	if err != nil {
		t.Fatalf("NewProxyProtocolListener: %v", err)
	}
	tlsLn := tls.NewListener(proxyLn, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	go func() { _ = srv.Serve(tlsLn) }()
	t.Cleanup(func() { srv.Close(); hub.KickAll() })

	// Front relay: accepts the client, sends a PROXY v2 header upstream, then
	// copies bytes both ways (stand-in for HAProxy send-proxy-v2).
	relayLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen relay: %v", err)
	}
	t.Cleanup(func() { relayLn.Close() })
	proxyHeader := buildProxyV2(0x1, 0x11, proxyV2IPv4Payload([4]byte{203, 0, 113, 77}, 40001, [4]byte{127, 0, 0, 1}, 1936))
	go func() {
		for {
			c, err := relayLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				up, err := net.Dial("tcp", backend.Addr().String())
				if err != nil {
					return
				}
				defer up.Close()
				if _, err := up.Write(proxyHeader); err != nil {
					return
				}
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(up, c); done <- struct{}{} }()
				go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
				<-done
			}(c)
		}
	}()

	port := relayLn.Addr().(*net.TCPAddr).Port
	url := "rtmps://127.0.0.1:" + itoaPort(port) + "/live/secure-key"
	client, err := PublishWithOptions(context.Background(), url, 3*time.Second, PublishOptions{
		TLSConfig:            &tls.Config{RootCAs: pool},
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("PublishWithOptions via proxy protocol: %v", err)
	}
	defer client.Close()
	select {
	case stream := <-started:
		if got := stream.Info().RemoteAddr; got != "203.0.113.77:40001" {
			t.Fatalf("stream RemoteAddr = %q, want PROXY header source 203.0.113.77:40001", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("publisher never started")
	}
}
