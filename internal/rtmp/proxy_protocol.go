package rtmp

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// proxyV2Signature is the 12-byte PROXY protocol v2 preamble.
var proxyV2Signature = []byte{0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A}

const (
	proxyV1MaxLine      = 107 // spec maximum including CRLF
	proxyV2MaxHeaderLen = 4096
)

// ParseTrustedProxyCIDRs parses a comma-separated list of IP addresses or
// CIDR ranges whose connections may present a PROXY protocol header. An empty
// list means loopback only (127.0.0.0/8 and ::1/128).
func ParseTrustedProxyCIDRs(raw string) ([]*net.IPNet, error) {
	parts := make([]string, 0, 4)
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		parts = []string{"127.0.0.0/8", "::1/128"}
	}
	out := make([]*net.IPNet, 0, len(parts))
	for _, p := range parts {
		if strings.Contains(p, "/") {
			_, ipNet, err := net.ParseCIDR(p)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR %q", p)
			}
			if v4 := ipNet.IP.To4(); v4 != nil {
				ipNet.IP = v4
			}
			out = append(out, ipNet)
			continue
		}
		ip := net.ParseIP(p)
		if ip == nil {
			return nil, fmt.Errorf("invalid IP address %q", p)
		}
		bits := 128
		if v4 := ip.To4(); v4 != nil {
			ip = v4
			bits = 32
		}
		out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return out, nil
}

func proxyPeerTrusted(addr net.Addr, trusted []*net.IPNet) bool {
	if addr == nil {
		return false
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		host = addr.String()
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	for _, n := range trusted {
		if n.IP.To4() != nil {
			if v4 := ip.To4(); v4 != nil && n.Contains(v4) {
				return true
			}
			continue
		}
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// proxyProtocolListener wraps TCP connections so the first bytes of each
// trusted connection are consumed as a PROXY protocol v1 or v2 header before
// any TLS/RTMP data is read. The parsed source address becomes RemoteAddr, so
// streams, logs and audit entries show the real publisher IP. Connections from
// untrusted peers are closed immediately (fail-closed).
type proxyProtocolListener struct {
	inner   net.Listener
	trusted []*net.IPNet
}

// NewProxyProtocolListener wraps ln to require a PROXY protocol header from
// trusted peers (comma-separated IPs/CIDRs; empty means loopback only) before
// handing the connection to the caller (for example tls.NewListener). It
// returns an error when trustedCIDRs is invalid.
func NewProxyProtocolListener(ln net.Listener, trustedCIDRs string) (net.Listener, error) {
	trusted, err := ParseTrustedProxyCIDRs(trustedCIDRs)
	if err != nil {
		return nil, err
	}
	return &proxyProtocolListener{inner: ln, trusted: trusted}, nil
}

func (l *proxyProtocolListener) Accept() (net.Conn, error) {
	for {
		c, err := l.inner.Accept()
		if err != nil {
			return nil, err
		}
		if !proxyPeerTrusted(c.RemoteAddr(), l.trusted) {
			// Only the configured reverse proxy may supply (and spoof) a
			// PROXY header; drop anyone else before any data is read.
			_ = c.Close()
			continue
		}
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
			_ = tc.SetKeepAlive(true)
			_ = tc.SetKeepAlivePeriod(30 * time.Second)
		}
		return &proxyConn{Conn: c, br: bufio.NewReaderSize(c, 4096)}, nil
	}
}

func (l *proxyProtocolListener) Close() error   { return l.inner.Close() }
func (l *proxyProtocolListener) Addr() net.Addr { return l.inner.Addr() }

// proxyConn parses the PROXY protocol header lazily on the first Read (the
// RTMP server sets a handshake deadline before reading, which bounds a client
// that never sends the header). Bytes buffered while reading the header stay
// available to subsequent Reads, so TLS ClientHello data is not lost.
type proxyConn struct {
	net.Conn
	br *bufio.Reader

	mu       sync.Mutex
	parsed   bool
	parseErr error
	remote   net.Addr
}

func (c *proxyConn) parse() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.parsed {
		return c.parseErr
	}
	addr, err := parseProxyHeader(c.br)
	c.remote = addr
	c.parseErr = err
	c.parsed = true
	return err
}

func (c *proxyConn) Read(p []byte) (int, error) {
	if err := c.parse(); err != nil {
		return 0, err
	}
	return c.br.Read(p)
}

func (c *proxyConn) RemoteAddr() net.Addr {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.parsed && c.parseErr == nil && c.remote != nil {
		return c.remote
	}
	return c.Conn.RemoteAddr()
}

var (
	errProxyHeaderTooShort    = errors.New("proxy protocol: header too short")
	errProxyHeaderMalformed   = errors.New("proxy protocol: malformed header")
	errProxyHeaderUnsupported = errors.New("proxy protocol: unsupported header")
)

// parseProxyHeader consumes one PROXY protocol v1 or v2 header from br. A nil
// net.Addr with nil error means the header carried no usable address (v1
// UNKNOWN, v2 LOCAL or UNSPEC): the caller keeps the original TCP peer address.
func parseProxyHeader(br *bufio.Reader) (net.Addr, error) {
	peek, err := br.Peek(12)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, bufio.ErrBufferFull) {
			return nil, errProxyHeaderTooShort
		}
		return nil, err
	}
	if bytes.Equal(peek, proxyV2Signature) {
		return parseProxyV2(br)
	}
	if bytes.HasPrefix(peek, []byte("PROXY ")) {
		return parseProxyV1(br)
	}
	return nil, errProxyHeaderUnsupported
}

func parseProxyV1(br *bufio.Reader) (net.Addr, error) {
	line, err := br.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, bufio.ErrBufferFull) {
			return nil, errProxyHeaderMalformed
		}
		return nil, err
	}
	if len(line) > proxyV1MaxLine+2 || len(line) < 2 || !bytes.HasSuffix(line, []byte("\r\n")) {
		return nil, errProxyHeaderMalformed
	}
	fields := strings.Split(strings.TrimSuffix(string(line), "\r\n"), " ")
	if len(fields) < 2 || fields[0] != "PROXY" {
		return nil, errProxyHeaderMalformed
	}
	if fields[1] == "UNKNOWN" {
		return nil, nil
	}
	if len(fields) != 6 {
		return nil, errProxyHeaderMalformed
	}
	proto := fields[1]
	if proto != "TCP4" && proto != "TCP6" {
		return nil, errProxyHeaderUnsupported
	}
	srcIP := net.ParseIP(fields[2])
	dstIP := net.ParseIP(fields[3])
	if srcIP == nil || dstIP == nil {
		return nil, errProxyHeaderMalformed
	}
	if proto == "TCP4" {
		if srcIP.To4() == nil || dstIP.To4() == nil {
			return nil, errProxyHeaderMalformed
		}
	} else if srcIP.To4() != nil || dstIP.To4() != nil {
		return nil, errProxyHeaderMalformed
	}
	sport, err1 := strconv.Atoi(fields[4])
	dport, err2 := strconv.Atoi(fields[5])
	if err1 != nil || err2 != nil || sport < 1 || sport > 65535 || dport < 1 || dport > 65535 {
		return nil, errProxyHeaderMalformed
	}
	return &net.TCPAddr{IP: srcIP, Port: sport}, nil
}

func parseProxyV2(br *bufio.Reader) (net.Addr, error) {
	var hdr [16]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return nil, errProxyHeaderTooShort
	}
	verCmd := hdr[12]
	if verCmd>>4 != 0x2 {
		return nil, errProxyHeaderUnsupported
	}
	cmd := verCmd & 0x0f
	if cmd != 0x0 && cmd != 0x1 {
		return nil, errProxyHeaderUnsupported
	}
	famProto := hdr[13]
	length := int(binary.BigEndian.Uint16(hdr[14:16]))
	if length > proxyV2MaxHeaderLen {
		return nil, errProxyHeaderMalformed
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		return nil, errProxyHeaderTooShort
	}
	if cmd == 0x0 { // LOCAL: health check / proxy-originated connection
		return nil, nil
	}
	family := famProto >> 4
	proto := famProto & 0x0f
	switch family {
	case 0x0: // UNSPEC: no address information
		return nil, nil
	case 0x1: // AF_INET
		if proto != 0x1 || len(payload) < 12 {
			return nil, errProxyHeaderMalformed
		}
		ip := make(net.IP, 4)
		copy(ip, payload[0:4])
		port := int(binary.BigEndian.Uint16(payload[8:10]))
		return &net.TCPAddr{IP: ip, Port: port}, nil
	case 0x2: // AF_INET6
		if proto != 0x1 || len(payload) < 36 {
			return nil, errProxyHeaderMalformed
		}
		ip := make(net.IP, 16)
		copy(ip, payload[0:16])
		port := int(binary.BigEndian.Uint16(payload[32:34]))
		return &net.TCPAddr{IP: ip, Port: port}, nil
	default:
		return nil, errProxyHeaderUnsupported
	}
}
