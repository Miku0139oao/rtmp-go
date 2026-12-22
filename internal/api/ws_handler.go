package api

import (
	"context"
	"encoding/json"
	"errors"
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
	Type        string          `json:"type"`
	Timestamp   time.Time       `json:"timestamp"`
	InboundBps  float64         `json:"inbound_bps"`
	OutboundBps float64         `json:"outbound_bps"`
	Streams     []StreamView    `json:"streams"`
	HTTP        *latencySummary `json:"http,omitempty"`
}

type wsClient struct {
	conn         *websocket.Conn
	send         chan []byte
	userID       int64
	role         string
	tokenVersion int64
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

// closeUser disconnects every WebSocket client belonging to userID. Called when
// the account is deactivated, deleted, demoted or its password is reset.
func (h *wsHub) closeUser(userID int64) {
	h.mu.Lock()
	for c := range h.clients {
		if c.userID == userID {
			delete(h.clients, c)
			close(c.send)
			c.conn.Close()
		}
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

func buildStatsPayload(now time.Time, streams []StreamView, httpStats *latencySummary) ([]byte, error) {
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
		HTTP:        httpStats,
	})
}

// broadcastStats sends a per-user filtered snapshot to every WebSocket client.
// Each client's account is re-read from the database on every tick so a demoted,
// deactivated, deleted or password-reset user stops receiving (or over-
// receiving) data immediately instead of relying on the role cached at connect.
func (rt *Router) broadcastStats(now time.Time, all []StreamView, httpStats latencySummary) {
	rt.ws.mu.Lock()
	defer rt.ws.mu.Unlock()
	for c := range rt.ws.clients {
		u, err := rt.db.GetUserByID(context.Background(), c.userID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				// Account deleted: drop the client.
				delete(rt.ws.clients, c)
				close(c.send)
				c.conn.Close()
			}
			continue
		}
		if !u.IsActive || u.Role != c.role || u.TokenVersion != c.tokenVersion {
			// Account changed since the socket authenticated: force a
			// reconnect, which re-authenticates via HTTP middleware.
			delete(rt.ws.clients, c)
			close(c.send)
			c.conn.Close()
			continue
		}
		streams := all
		var clientHTTP *latencySummary
		if u.Role != db.RoleAdmin {
			filtered := make([]StreamView, 0, len(all))
			for _, s := range all {
				if s.UserID == c.userID {
					filtered = append(filtered, s)
				}
			}
			streams = filtered
		} else {
			httpCopy := httpStats
			clientHTTP = &httpCopy
		}
		payload, err := buildStatsPayload(now, streams, clientHTTP)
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
		conn:         conn,
		send:         make(chan []byte, 8),
		userID:       user.ID,
		role:         user.Role,
		tokenVersion: user.TokenVersion,
	}
	rt.ws.add(c)

	// Send an immediate snapshot so the UI does not wait a full second. Hold
	// the hub lock and verify the client is still registered: closeUser /
	// broadcastStats may have closed c.send concurrently (account changed), and
	// sending on a closed channel panics.
	initial := rt.buildStreamViews(r.Context(), user, true)
	var initialHTTP *latencySummary
	if user.Role == db.RoleAdmin {
		summary := rt.access.summary()
		initialHTTP = &summary
	}
	if payload, err := buildStatsPayload(time.Now().UTC(), initial, initialHTTP); err == nil {
		rt.ws.mu.Lock()
		if _, ok := rt.ws.clients[c]; ok {
			select {
			case c.send <- payload:
			default:
			}
		}
		rt.ws.mu.Unlock()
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
