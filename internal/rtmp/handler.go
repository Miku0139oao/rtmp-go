package rtmp

import (
	"context"
	"errors"
	"log"
	"net"
	"strings"
	"time"
)

type serverConn struct {
	conn net.Conn
	srv  *Server
	cr   *ChunkReader
	cw   *ChunkWriter

	connected  bool
	app        string
	tcURL      string
	streamID   uint32
	stream     *Stream
	publishing bool
	writeErr   error
}

func (c *serverConn) serve() {
	defer c.stopPublish()
	connectDeadline := time.Now().Add(connectTimeout)
	for {
		if !c.connected {
			// The client must send connect within a fixed window after the handshake.
			_ = c.conn.SetReadDeadline(connectDeadline)
		} else if c.srv.ReadTimeout > 0 {
			_ = c.conn.SetReadDeadline(time.Now().Add(c.srv.ReadTimeout))
		}
		msg, err := c.cr.ReadMessage()
		if err != nil {
			return
		}
		switch msg.TypeID {
		case msgCommandAMF0, msgCommandAMF3:
			if !c.handleCommand(msg) || c.writeErr != nil {
				return
			}
		case msgDataAMF0:
			if c.publishing && c.stream != nil {
				payload := normalizeDataPayload(msg.Payload)
				if len(payload) > 0 {
					c.srv.Hub.Publish(c.stream, Packet{TypeID: msgDataAMF0, Timestamp: msg.Timestamp, Payload: payload})
				}
			}
		case msgAudio:
			if c.publishing && c.stream != nil {
				isSeq, _ := audioPacketInfo(msg.Payload)
				c.srv.Hub.Publish(c.stream, Packet{TypeID: msgAudio, Timestamp: msg.Timestamp, Payload: msg.Payload, IsSeqHeader: isSeq})
			}
		case msgVideo:
			if c.publishing && c.stream != nil {
				info, verr := parseVideoPacket(msg.Payload)
				if verr != nil {
					// Unsupported or malformed video: reject the publisher with a
					// readable error instead of forwarding undecodable packets to
					// relays, HTTP-FLV viewers or recordings. This is a
					// server-initiated stop (no ingest grace period, no false
					// disconnect alert) and never logs the stream key.
					c.stream.MarkIntentionalStop()
					si := c.stream.Info()
					log.Printf("rtmp: rejecting publisher for stream key #%d (app %q): %v", si.StreamKeyID, si.App, verr)
					c.sendOnStatus("error", "NetStream.Publish.BadMedia", verr.Error())
					c.drainAfterReject()
					return
				}
				c.srv.Hub.Publish(c.stream, Packet{TypeID: msgVideo, Timestamp: msg.Timestamp, Payload: msg.Payload, IsSeqHeader: info.IsSeqHeader, IsKeyFrame: info.IsKeyFrame})
			}
		}
	}
}

func (c *serverConn) stopPublish() {
	if c.stream == nil {
		return
	}
	s := c.stream
	c.stream = nil
	if c.publishing {
		c.publishing = false
		// An unexpected publisher drop keeps the stream, its subscribers and
		// relay workers alive for the ingest grace period while waiting for a
		// reconnect; the grace timer (or an intentional kick) finalizes it.
		if c.srv.Hub.BeginGrace(s) {
			return
		}
		c.srv.Hub.Unregister(s)
		if c.srv.OnPublishEnd != nil {
			c.srv.OnPublishEnd(s)
		}
	}
}

func decodeCommand(msg *Message) ([]any, error) {
	payload := msg.Payload
	if msg.TypeID == msgCommandAMF3 && len(payload) > 0 && payload[0] == 0x00 {
		payload = payload[1:]
	}
	vals, err := DecodeAMF0All(payload)
	if err != nil {
		return nil, err
	}
	if len(vals) == 0 {
		return nil, errors.New("rtmp: empty command")
	}
	return vals, nil
}

func asTID(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

// writeMessage writes one RTMP message with a fresh write deadline. The first
// write error is remembered so the serve loop closes the connection instead of
// blocking again on a peer that stopped reading.
func (c *serverConn) writeMessage(csid uint32, typeID uint8, msgStreamID, timestamp uint32, payload []byte) error {
	if c.writeErr != nil {
		return c.writeErr
	}
	if c.srv.WriteTimeout > 0 {
		_ = c.conn.SetWriteDeadline(time.Now().Add(c.srv.WriteTimeout))
	}
	if err := c.cw.WriteMessage(csid, typeID, msgStreamID, timestamp, payload); err != nil {
		c.writeErr = err
		return err
	}
	return nil
}

func (c *serverConn) writeSetChunkSize(size uint32) error {
	if c.writeErr != nil {
		return c.writeErr
	}
	if c.srv.WriteTimeout > 0 {
		_ = c.conn.SetWriteDeadline(time.Now().Add(c.srv.WriteTimeout))
	}
	if err := c.cw.WriteSetChunkSize(size); err != nil {
		c.writeErr = err
		return err
	}
	return nil
}

func (c *serverConn) sendCommand(msgStreamID uint32, values ...any) error {
	payload, err := EncodeAMF0(values...)
	if err != nil {
		return err
	}
	return c.writeMessage(csidCommand, msgCommandAMF0, msgStreamID, 0, payload)
}

func (c *serverConn) sendOnStatus(level, code, description string) {
	_ = c.sendCommand(c.streamID, "onStatus", float64(0), nil, Object{
		"level":       level,
		"code":        code,
		"description": description,
	})
}

// handleCommand processes one command message. It returns false when the
// connection should be closed.
func (c *serverConn) handleCommand(msg *Message) bool {
	vals, err := decodeCommand(msg)
	if err != nil {
		return false
	}
	name, _ := vals[0].(string)
	var tid float64
	if len(vals) > 1 {
		tid = asTID(vals[1])
	}
	var arg any
	if len(vals) > 2 {
		arg = vals[2]
	}

	switch name {
	case "connect":
		return c.handleConnect(tid, arg)

	case "releaseStream", "FCPublish":
		if tid != 0 {
			_ = c.sendCommand(0, "_result", tid, nil, nil)
		}
		return true

	case "createStream":
		c.streamID = 1
		_ = c.sendCommand(0, "_result", tid, nil, float64(c.streamID))
		return true

	case "publish":
		var streamName, publishType string
		if len(vals) > 3 {
			streamName, _ = vals[3].(string)
		}
		if len(vals) > 4 {
			publishType, _ = vals[4].(string)
		}
		_ = publishType
		return c.handlePublish(streamName)

	case "FCUnpublish", "closeStream", "deleteStream":
		// A clean publisher-initiated unpublish is an expected end of broadcast,
		// not an unexpected disconnect, so mark it intentional before stopping.
		if c.stream != nil {
			c.stream.MarkIntentionalStop()
		}
		c.stopPublish()
		if name == "FCUnpublish" && tid != 0 {
			_ = c.sendCommand(0, "_result", tid, nil, nil)
		}
		return true

	case "play", "play2":
		c.sendOnStatus("error", "NetStream.Play.StreamNotFound", "RTMP playback is not supported on this server")
		return true

	case "_checkbw", "getStreamLength", "_result", "_error":
		if tid != 0 && (name == "_checkbw" || name == "getStreamLength") {
			_ = c.sendCommand(0, "_result", tid, nil, nil)
		}
		return true

	default:
		if tid != 0 {
			_ = c.sendCommand(0, "_result", tid, nil, nil)
		}
		return true
	}
}

func (c *serverConn) handleConnect(tid float64, cmdObj any) bool {
	if tid == 0 {
		tid = 1
	}
	app, _ := AmfString(cmdObj, "app")
	if i := strings.IndexByte(app, '?'); i >= 0 {
		app = app[:i]
	}
	c.app = strings.Trim(app, "/")
	c.tcURL, _ = AmfString(cmdObj, "tcUrl")
	c.connected = true

	// Protocol control messages, then the connect result. The order mirrors
	// what Flash Media Server / nginx-rtmp send and what OBS expects.
	_ = c.writeMessage(csidControl, msgWindowAckSize, 0, 0, windowAckSizePayload(serverAckWindow))
	_ = c.writeMessage(csidControl, msgSetPeerBandwidth, 0, 0, setPeerBandwidthPayload(serverAckWindow, 2))
	if err := c.writeSetChunkSize(serverChunkSize); err != nil {
		return false
	}

	err := c.sendCommand(0, "_result", tid,
		Object{
			"fmsVer":       "FMS/3,0,1,123",
			"capabilities": float64(31),
		},
		Object{
			"level":          "status",
			"code":           "NetConnection.Connect.Success",
			"description":    "Connection succeeded.",
			"objectEncoding": float64(0),
			// Advertise Enhanced RTMP FourCCs so publishers can negotiate
			// hvc1/av01/vp09 passthrough.
			"fourCcList": enhancedFourCCList(),
		},
	)
	return err == nil
}

func (c *serverConn) rejectPublish(description string) bool {
	c.sendOnStatus("error", "NetStream.Publish.BadName", description)
	return false
}

// rejectDrainTimeout bounds how long a rejected publisher connection waits for
// the peer to read the onStatus error before the socket is closed.
const rejectDrainTimeout = 250 * time.Millisecond

// drainAfterReject half-closes the outbound direction and drains inbound data
// for a short bounded window so the encoder can read the onStatus error before
// the connection closes; closing immediately with unread inbound media can
// send a TCP reset that hides the readable error.
func (c *serverConn) drainAfterReject() {
	if cw, ok := c.conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(rejectDrainTimeout))
	var buf [4096]byte
	for {
		if _, err := c.conn.Read(buf[:]); err != nil {
			return
		}
	}
}

func (c *serverConn) handlePublish(rawName string) bool {
	if !c.connected {
		return c.rejectPublish("Not connected")
	}
	if c.publishing {
		return c.rejectPublish("Already publishing")
	}
	if c.srv.Closed() {
		return c.rejectPublish("Server is shutting down")
	}
	streamName := rawName
	if i := strings.IndexByte(streamName, '?'); i >= 0 {
		streamName = streamName[:i]
	}
	streamName = strings.Trim(streamName, "/")
	app := c.app
	// Tolerate encoders configured with rtmp://host/ and a stream name of "live/key".
	if app == "" {
		if i := strings.IndexByte(streamName, '/'); i > 0 {
			app = streamName[:i]
			streamName = strings.Trim(streamName[i+1:], "/")
		}
	}
	if app == "" || streamName == "" {
		return c.rejectPublish("Invalid stream path")
	}
	if c.srv.Authorize == nil {
		return c.rejectPublish("Publishing is not configured")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	creds, err := c.srv.Authorize(ctx, app, streamName)
	cancel()
	if err != nil {
		// streamName is the stream key here, so only the app is logged.
		log.Printf("rtmp: authorize error for app %q: %v", app, err)
		return c.rejectPublish("Authorization failed")
	}
	if creds == nil || !creds.Allowed {
		desc := "Invalid stream key"
		if creds != nil && creds.Reason != "" {
			desc = creds.Reason
		}
		return c.rejectPublish(desc)
	}

	// Shutdown may have started while this publish was being authorized (the
	// shutdown kick can run before the stream is registered). Never register or
	// start a grace period during shutdown.
	if c.srv.Closed() {
		return c.rejectPublish("Server is shutting down")
	}

	// Ensure chunk stream 2 has a header before commands go out on csid 3
	// (already sent during connect). Re-send Set Chunk Size only once per stream.
	_ = c.writeMessage(csidControl, msgUserControl, 0, 0, userControlPayload(ucStreamBegin, c.streamID))

	info := PublishInfo{
		StreamKeyID: creds.StreamKeyID,
		UserID:      creds.UserID,
		Username:    creds.Username,
		App:         app,
		StreamKey:   streamName,
		Title:       creds.Title,
		RemoteAddr:  c.conn.RemoteAddr().String(),
	}
	conn := c.conn
	cur, old := c.srv.Hub.Register(info, func() { conn.Close() })
	if old != nil && old != cur {
		old.MarkIntentionalStop()
		old.Kick()
	}
	c.stream = cur
	c.app = app
	c.publishing = true

	// Shutdown may have started between the check above and Hub.Register. The
	// stream was registered after the shutdown kick snapshot, so finalize it
	// here as an intentional stop instead of entering the grace state.
	if c.srv.Closed() {
		cur.MarkIntentionalStop()
		c.stopPublish()
		return false
	}

	// Re-validate now that the stream is registered. An admin may have
	// disabled or deleted the key (or deactivated the user) between the first
	// authorization check and Hub.Register; that revoke's Kick may have run
	// before the stream existed in the hub.
	rvCtx, rvCancel := context.WithTimeout(context.Background(), 5*time.Second)
	recheck, rvErr := c.srv.Authorize(rvCtx, app, streamName)
	rvCancel()
	if rvErr != nil || recheck == nil || !recheck.Allowed {
		// Server-side revocation is an intentional stop, not a publisher drop.
		cur.MarkIntentionalStop()
		c.stopPublish()
		desc := "Publish authorization revoked"
		if recheck != nil && recheck.Reason != "" {
			desc = recheck.Reason
		}
		return c.rejectPublish(desc)
	}

	if c.srv.Closed() || cur.State() == StreamStateEnded {
		// Shutdown or a concurrent kick/replacement removed the stream while
		// re-validating; never start relaying for a stream that is gone.
		cur.MarkIntentionalStop()
		c.stopPublish()
		return false
	}

	c.sendOnStatus("status", "NetStream.Publish.Start", "Start publishing")
	if c.srv.OnPublishStart != nil {
		c.srv.OnPublishStart(cur)
	}
	return true
}
