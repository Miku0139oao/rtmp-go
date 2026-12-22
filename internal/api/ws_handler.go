package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
)

type wsStatsMessage struct {
	Type        string       `json:"type"`
	Timestamp   time.Time    `json:"timestamp"`
	InboundBps  float64      `json:"inbound_bps"`
	OutboundBps float64      `json:"outbound_bps"`
	Streams     []StreamView `json:"streams"`
}

type wsClient struct {
	conn   *websocket.Conn
	send   chan []byte
	userID int64
	role   string
}

type wsHub struct {
	mu      sync.Mutex
	clients map[*wsClient]struct{}
}

func newWSHub() *wsHub {
	return &wsHub{clients: make(map[*wsClient]struct{})}
}

func (h *wsHub) add(c *wsClient) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
}

// remove unregisters c and closes its send channel. Safe against concurrent broadcasts.
func (h *wsHub) remove(c *wsClient) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		close(c.send)
	}
	h.mu.Unlock()
}

func (h *wsHub) closeAll() {
	h.mu.Lock()
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()
	for _, c := range clients {
		c.conn.Close()
	}
}

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 8192,
	CheckOrigin:     wsOriginAllowed,
}

// wsOriginAllowed permits same-host origins plus localhost (Vite dev proxy).
func wsOriginAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

func buildStatsPayload(now time.Time, streams []StreamView) ([]byte, error) {
	if streams == nil {
		streams = []StreamView{}
	}
	var inbound, outbound float64
	for _, s := range streams {
		inbound += s.BitrateKbps * 1000
		for _, r := range s.Relays {
			outbound += r.BitrateKbps * 1000
		}
	}
	return json.Marshal(wsStatsMessage{
		Type:        "stats",
		Timestamp:   now,
		InboundBps:  inbound,
		OutboundBps: outbound,
		Streams:     streams,
	})
}

// broadcastStats sends a per-user filtered snapshot to every WebSocket client.
func (rt *Router) broadcastStats(now time.Time, all []StreamView) {
	rt.ws.mu.Lock()
	defer rt.ws.mu.Unlock()
	for c := range rt.ws.clients {
		streams := all
		if c.role != db.RoleAdmin {
			filtered := make([]StreamView, 0, len(all))
			for _, s := range all {
				if s.UserID == c.userID {
					filtered = append(filtered, s)
				}
			}
			streams = filtered
		}
		payload, err := buildStatsPayload(now, streams)
		if err != nil {
			continue
		}
		select {
		case c.send <- payload:
		default:
			// Slow client: skip this tick rather than blocking the loop.
		}
	}
}

func (rt *Router) handleWS(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already wrote an HTTP error
	}
	c := &wsClient{
		conn:   conn,
		send:   make(chan []byte, 8),
		userID: user.ID,
		role:   user.Role,
	}
	rt.ws.add(c)

	// Send an immediate snapshot so the UI does not wait a full second.
	initial := rt.buildStreamViews(r.Context(), user, true)
	if payload, err := buildStatsPayload(time.Now().UTC(), initial); err == nil {
		select {
		case c.send <- payload:
		default:
		}
	}
	go rt.wsWritePump(c)

	conn.SetReadLimit(4096)
	_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
		return nil
	})
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			break
		}
	}
	rt.ws.remove(c)
	conn.Close()
}

func (rt *Router) wsWritePump(c *wsClient) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case msg, ok := <-c.send:
			if !ok {
				_ = c.conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
					time.Now().Add(time.Second))
				c.conn.Close()
				return
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				c.conn.Close()
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				c.conn.Close()
				return
			}
		}
	}
}
