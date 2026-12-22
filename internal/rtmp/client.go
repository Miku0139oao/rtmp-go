package rtmp

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	clientChunkSize    uint32 = 4096
	defaultDialTimeout        = 10 * time.Second
	clientWriteTimeout        = 10 * time.Second
)

// ErrClientClosed is returned by a Client that was closed locally.
var ErrClientClosed = errors.New("rtmp: client closed")

// ValidateRTMPURL checks that raw is an rtmp:// or rtmps:// URL with a host.
func ValidateRTMPURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("rtmp_url is required")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return errors.New("rtmp_url must not contain whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("rtmp_url is not a valid URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "rtmp" && scheme != "rtmps" {
		return errors.New("rtmp_url must start with rtmp:// or rtmps://")
	}
	if u.Hostname() == "" {
		return errors.New("rtmp_url must include a host")
	}
	return nil
}

// BuildPublishURL joins a relay's base rtmp(s):// URL and its stream secret into
// a full publish URL. Query-style secrets (starting with "?" or "&", as used by
// Bilibili/Douyin) are appended to the base path; ordinary secrets become the
// stream name (and may themselves carry "?query" parameters).
func BuildPublishURL(base, secret string) (string, error) {
	base = strings.TrimSpace(base)
	secret = strings.TrimSpace(secret)
	if err := ValidateRTMPURL(base); err != nil {
		return "", err
	}
	if secret == "" {
		return "", errors.New("stream_secret is required")
	}
	if strings.ContainsAny(secret, " \t\r\n") {
		return "", errors.New("stream_secret contains invalid characters")
	}
	u, _ := url.Parse(base)
	root := strings.ToLower(u.Scheme) + "://" + u.Host + strings.TrimSuffix(u.Path, "/") + "/"
	var full string
	switch {
	case strings.HasPrefix(secret, "?"):
		full = root + secret
	case strings.HasPrefix(secret, "&"):
		full = root + "?" + secret[1:]
	case u.RawQuery != "":
		full = root + strings.TrimPrefix(secret, "/") + "?" + u.RawQuery
	default:
		full = root + strings.TrimPrefix(secret, "/")
	}
	if _, err := parsePublishURL(full); err != nil {
		return "", fmt.Errorf("invalid relay URL: %w", err)
	}
	return full, nil
}

type publishTarget struct {
	scheme     string
	host       string
	port       string
	addr       string
	app        string
	streamName string
	tcURL      string
}

func parsePublishURL(raw string) (*publishTarget, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "rtmp" && scheme != "rtmps" {
		return nil, fmt.Errorf("unsupported scheme %q (want rtmp or rtmps)", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New("missing host")
	}
	port := u.Port()
	if port == "" {
		if scheme == "rtmps" {
			port = "443"
		} else {
			port = "1935"
		}
	}
	path := strings.TrimPrefix(u.Path, "/")
	app := path
	streamName := ""
	if i := strings.IndexByte(path, '/'); i >= 0 {
		app = path[:i]
		streamName = path[i+1:]
	}
	if u.RawQuery != "" {
		if streamName == "" {
			streamName = "?" + u.RawQuery
		} else {
			streamName += "?" + u.RawQuery
		}
	}
	if app == "" {
		return nil, errors.New("missing application name in URL path")
	}
	if streamName == "" {
		return nil, errors.New("missing stream name in URL path")
	}
	return &publishTarget{
		scheme:     scheme,
		host:       host,
		port:       port,
		addr:       net.JoinHostPort(host, port),
		app:        app,
		streamName: streamName,
		tcURL:      scheme + "://" + u.Host + "/" + app,
	}, nil
}

// Client is an outbound RTMP/RTMPS publishing client.
type Client struct {
	conn       net.Conn
	cw         *ChunkWriter
	cr         *ChunkReader
	target     *publishTarget
	streamID   uint32
	publishURL string

	done  chan struct{}
	once  sync.Once
	errMu sync.Mutex
	err   error
}

// Publish dials the given rtmp:// or rtmps:// URL, performs the publish
// handshake (connect → releaseStream → FCPublish → createStream → publish) and
// returns a Client ready to send media packets. timeout <= 0 defaults to 10s.
func Publish(ctx context.Context, rawURL string, timeout time.Duration) (*Client, error) {
	return PublishWithTLS(ctx, rawURL, timeout, nil)
}

// PublishWithTLS is like Publish but uses a caller-supplied base TLS config for
// rtmps:// targets (for example a private RootCAs pool). ServerName defaults to
// the target host and MinVersion defaults to TLS 1.2 when left unset.
func PublishWithTLS(ctx context.Context, rawURL string, timeout time.Duration, tlsConfig *tls.Config) (*Client, error) {
	if timeout <= 0 {
		timeout = defaultDialTimeout
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	target, err := parsePublishURL(rawURL)
	if err != nil {
		return nil, fmt.Errorf("rtmp: %w", err)
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	var conn net.Conn
	if target.scheme == "rtmps" {
		// Spec: use tls.DialWithDialer with SNI and certificate verification.
		cfg := &tls.Config{ServerName: target.host, MinVersion: tls.VersionTLS12}
		if tlsConfig != nil {
			cfg = tlsConfig.Clone()
			if cfg.ServerName == "" {
				cfg.ServerName = target.host
			}
			if cfg.MinVersion == 0 {
				cfg.MinVersion = tls.VersionTLS12
			}
		}
		conn, err = tls.DialWithDialer(dialer, "tcp", target.addr, cfg)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", target.addr)
	}
	if err != nil {
		return nil, fmt.Errorf("rtmp: dial %s: %w", target.addr, err)
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}

	c := &Client{
		conn:       conn,
		cw:         NewChunkWriter(conn),
		cr:         NewChunkReader(conn),
		target:     target,
		publishURL: rawURL,
		done:       make(chan struct{}),
	}
	// Bound the whole handshake/negotiation phase.
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := c.negotiate(); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	go c.readLoop()
	return c, nil
}

func (c *Client) negotiate() error {
	if err := ClientHandshake(c.conn); err != nil {
		return err
	}
	if err := c.cw.WriteSetChunkSize(clientChunkSize); err != nil {
		return fmt.Errorf("rtmp: set chunk size: %w", err)
	}

	// 1. connect (transaction 1)
	connectObj := Object{
		"app":           c.target.app,
		"type":          "nonprivate",
		"tcUrl":         c.target.tcURL,
		"flashVer":      "FMLE/3.0 (compatible; FMSc/1.0)",
		"fpad":          false,
		"capabilities":  float64(15),
		"audioCodecs":   float64(4071),
		"videoCodecs":   float64(252),
		"videoFunction": float64(1),
	}
	if err := c.sendCommand(0, "connect", float64(1), connectObj); err != nil {
		return fmt.Errorf("rtmp: send connect: %w", err)
	}
	if _, err := c.waitResult(1); err != nil {
		return fmt.Errorf("rtmp: connect: %w", err)
	}

	// 2. releaseStream (2), FCPublish (3), createStream (4)
	if err := c.sendCommand(0, "releaseStream", float64(2), nil, c.target.streamName); err != nil {
		return fmt.Errorf("rtmp: send releaseStream: %w", err)
	}
	if err := c.sendCommand(0, "FCPublish", float64(3), nil, c.target.streamName); err != nil {
		return fmt.Errorf("rtmp: send FCPublish: %w", err)
	}
	if err := c.sendCommand(0, "createStream", float64(4), nil); err != nil {
		return fmt.Errorf("rtmp: send createStream: %w", err)
	}
	resVals, err := c.waitResult(4)
	if err != nil {
		return fmt.Errorf("rtmp: createStream: %w", err)
	}
	streamID := uint32(0)
	for i := 2; i < len(resVals); i++ {
		if f, ok := resVals[i].(float64); ok {
			streamID = uint32(f)
			break
		}
	}
	if streamID == 0 {
		streamID = 1
	}
	c.streamID = streamID

	// 3. publish
	if err := c.sendCommand(c.streamID, "publish", float64(0), nil, c.target.streamName, "live"); err != nil {
		return fmt.Errorf("rtmp: send publish: %w", err)
	}
	for {
		msg, err := c.cr.ReadMessage()
		if err != nil {
			return fmt.Errorf("rtmp: waiting for publish start: %w", err)
		}
		if handled, err := c.handleControl(msg); handled {
			if err != nil {
				return err
			}
			continue
		}
		if msg.TypeID != msgCommandAMF0 && msg.TypeID != msgCommandAMF3 {
			continue
		}
		vals, err := decodeCommand(msg)
		if err != nil {
			continue
		}
		name, _ := vals[0].(string)
		switch name {
		case "_error":
			return fmt.Errorf("rtmp: publish error: %s", describeStatus(vals))
		case "onStatus":
			level, code, desc := parseOnStatus(vals)
			if code == "NetStream.Publish.Start" && level != "error" {
				return nil
			}
			if level == "error" || strings.Contains(code, "BadName") || strings.Contains(code, "Rejected") {
				return fmt.Errorf("rtmp: publish rejected: %s (%s)", code, desc)
			}
		}
	}
}

// waitResult reads messages until a _result with the wanted transaction id (or
// an _error) arrives, answering pings along the way.
func (c *Client) waitResult(tid float64) ([]any, error) {
	for {
		msg, err := c.cr.ReadMessage()
		if err != nil {
			return nil, err
		}
		if handled, err := c.handleControl(msg); handled {
			if err != nil {
				return nil, err
			}
			continue
		}
		if msg.TypeID != msgCommandAMF0 && msg.TypeID != msgCommandAMF3 {
			continue
		}
		vals, err := decodeCommand(msg)
		if err != nil {
			continue
		}
		name, _ := vals[0].(string)
		var msgTID float64
		if len(vals) > 1 {
			msgTID = asTID(vals[1])
		}
		switch name {
		case "_result":
			if msgTID == tid {
				return vals, nil
			}
		case "_error":
			if msgTID == tid {
				return nil, fmt.Errorf("server returned _error: %s", describeStatus(vals))
			}
		}
	}
}

// handleControl deals with User Control messages (ping requests). It returns
// handled=true when msg was a control message.
func (c *Client) handleControl(msg *Message) (handled bool, err error) {
	if msg.TypeID != msgUserControl {
		return false, nil
	}
	p := msg.Payload
	if len(p) >= 6 {
		event := binary.BigEndian.Uint16(p[:2])
		if event == ucPingRequest {
			ts := binary.BigEndian.Uint32(p[2:6])
			if err := c.cw.WriteMessage(csidControl, msgUserControl, 0, 0, userControlPayload(ucPingResponse, ts)); err != nil {
				return true, err
			}
		}
	}
	return true, nil
}

func parseOnStatus(vals []any) (level, code, description string) {
	if len(vals) == 0 {
		return
	}
	var info any
	for i := len(vals) - 1; i >= 1; i-- {
		if amfMap(vals[i]) != nil {
			info = vals[i]
			break
		}
	}
	level, _ = AmfString(info, "level")
	code, _ = AmfString(info, "code")
	description, _ = AmfString(info, "description")
	return
}

func describeStatus(vals []any) string {
	level, code, desc := parseOnStatus(vals)
	parts := make([]string, 0, 3)
	if level != "" {
		parts = append(parts, level)
	}
	if code != "" {
		parts = append(parts, code)
	}
	if desc != "" {
		parts = append(parts, desc)
	}
	if len(parts) == 0 {
		return "unknown status"
	}
	return strings.Join(parts, ": ")
}

func (c *Client) sendCommand(msgStreamID uint32, values ...any) error {
	payload, err := EncodeAMF0(values...)
	if err != nil {
		return err
	}
	return c.cw.WriteMessage(csidCommand, msgCommandAMF0, msgStreamID, 0, payload)
}

func (c *Client) shutdown(err error) {
	c.once.Do(func() {
		c.errMu.Lock()
		c.err = err
		c.errMu.Unlock()
		close(c.done)
		c.conn.Close()
	})
}

func (c *Client) readLoop() {
	for {
		msg, err := c.cr.ReadMessage()
		if err != nil {
			c.shutdown(fmt.Errorf("rtmp: connection lost: %w", err))
			return
		}
		if handled, herr := c.handleControl(msg); handled {
			if herr != nil {
				c.shutdown(herr)
				return
			}
			continue
		}
		if msg.TypeID != msgCommandAMF0 && msg.TypeID != msgCommandAMF3 {
			continue
		}
		vals, derr := decodeCommand(msg)
		if derr != nil {
			continue
		}
		name, _ := vals[0].(string)
		switch name {
		case "_error":
			c.shutdown(fmt.Errorf("rtmp: server error: %s", describeStatus(vals)))
			return
		case "onStatus":
			level, code, desc := parseOnStatus(vals)
			if level == "error" {
				c.shutdown(fmt.Errorf("rtmp: stream error: %s (%s)", code, desc))
				return
			}
		}
	}
}

// Done is closed when the connection is lost or the client is closed.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err returns the reason the client stopped, or nil while it is still running.
func (c *Client) Err() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.err
}

func (c *Client) write(csid uint32, typeID uint8, timestamp uint32, payload []byte) error {
	select {
	case <-c.done:
		if err := c.Err(); err != nil {
			return err
		}
		return ErrClientClosed
	default:
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(clientWriteTimeout))
	if err := c.cw.WriteMessage(csid, typeID, c.streamID, timestamp, payload); err != nil {
		werr := fmt.Errorf("rtmp: write: %w", err)
		c.shutdown(werr)
		return werr
	}
	return nil
}

// WriteAudio sends an audio message.
func (c *Client) WriteAudio(timestamp uint32, payload []byte) error {
	return c.write(csidAudio, msgAudio, timestamp, payload)
}

// WriteVideo sends a video message.
func (c *Client) WriteVideo(timestamp uint32, payload []byte) error {
	return c.write(csidVideo, msgVideo, timestamp, payload)
}

// WriteData sends an AMF0 data message (e.g. onMetaData).
func (c *Client) WriteData(timestamp uint32, payload []byte) error {
	return c.write(csidData, msgDataAMF0, timestamp, payload)
}

// WritePacket sends a hub Packet, dispatching on its message type. Other types are ignored.
func (c *Client) WritePacket(pkt Packet) error {
	switch pkt.TypeID {
	case msgAudio:
		return c.WriteAudio(pkt.Timestamp, pkt.Payload)
	case msgVideo:
		return c.WriteVideo(pkt.Timestamp, pkt.Payload)
	case msgDataAMF0:
		return c.WriteData(pkt.Timestamp, pkt.Payload)
	}
	return nil
}

// Close sends FCUnpublish/deleteStream (best effort) and closes the connection.
func (c *Client) Close() error {
	select {
	case <-c.done:
		return nil
	default:
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	_ = c.sendCommand(0, "FCUnpublish", float64(0), nil, c.target.streamName)
	_ = c.sendCommand(0, "deleteStream", float64(0), nil, float64(c.streamID))
	c.shutdown(ErrClientClosed)
	return nil
}
