package rtmp

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"
)

const (
	serverChunkSize     uint32 = 4096
	serverAckWindow     uint32 = 2500000
	connectTimeout             = 10 * time.Second
	defaultReadTimeout         = 30 * time.Second
	defaultWriteTimeout        = 10 * time.Second
	defaultMaxConns            = 2048
)

// PublishCredentials is the result of authorising an inbound publish.
type PublishCredentials struct {
	StreamKeyID int64
	UserID      int64
	Username    string
	Title       string
	Allowed     bool
	Reason      string
}

// PublishAuthorizer decides whether a publisher may publish app/streamKey.
type PublishAuthorizer func(ctx context.Context, app, streamKey string) (*PublishCredentials, error)

// Server is the pure-Go RTMP ingest server.
type Server struct {
	Hub            *Hub
	Authorize      PublishAuthorizer
	OnPublishStart func(*Stream)
	OnPublishEnd   func(*Stream)
	ReadTimeout    time.Duration
	WriteTimeout   time.Duration
	// MaxConnections caps concurrently served connections. Connections over the
	// limit are closed immediately. Values <= 0 use defaultMaxConns.
	MaxConnections int

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	lns    []net.Listener
	closed bool
	sem    chan struct{}
}

// NewServer creates an ingest server bound to hub.
func NewServer(hub *Hub) *Server {
	if hub == nil {
		hub = NewHub()
	}
	return &Server{
		Hub:            hub,
		ReadTimeout:    defaultReadTimeout,
		WriteTimeout:   defaultWriteTimeout,
		MaxConnections: defaultMaxConns,
		conns:          make(map[net.Conn]struct{}),
		sem:            make(chan struct{}, defaultMaxConns),
	}
}

// Serve accepts connections on ln until the listener is closed or Close is called.
func (s *Server) Serve(ln net.Listener) error {
	limit := s.MaxConnections
	if limit <= 0 {
		limit = defaultMaxConns
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		ln.Close()
		return errors.New("rtmp: server closed")
	}
	if cap(s.sem) != limit {
		s.sem = make(chan struct{}, limit)
	}
	sem := s.sem
	s.lns = append(s.lns, ln)
	s.mu.Unlock()

	// Retry transient Accept errors (EMFILE, ENFILE, ECONNABORTED, timeouts, …)
	// with exponential backoff, mirroring net/http.Server.Serve, instead of
	// permanently killing ingest.
	var retryDelay time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed || errors.Is(err, net.ErrClosed) {
				return nil
			}
			if retryDelay == 0 {
				retryDelay = 5 * time.Millisecond
			} else {
				retryDelay *= 2
			}
			if retryDelay > time.Second {
				retryDelay = time.Second
			}
			time.Sleep(retryDelay)
			continue
		}
		retryDelay = 0
		select {
		case sem <- struct{}{}:
			go func() {
				defer func() { <-sem }()
				s.HandleConn(conn)
			}()
		default:
			// Connection limit reached: shed load instead of growing without bound.
			conn.Close()
		}
	}
}

// Closed reports whether Close has been called.
func (s *Server) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Close stops all listeners and force-closes every active connection.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	lns := s.lns
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, ln := range lns {
		ln.Close()
	}
	for _, c := range conns {
		c.Close()
	}
}

func (s *Server) trackConn(c net.Conn, add bool) {
	s.mu.Lock()
	if add {
		if s.closed {
			s.mu.Unlock()
			c.Close()
			return
		}
		s.conns[c] = struct{}{}
	} else {
		delete(s.conns, c)
	}
	s.mu.Unlock()
}

// HandleConn runs the RTMP protocol on an accepted connection.
func (s *Server) HandleConn(conn net.Conn) {
	s.trackConn(conn, true)
	defer func() {
		s.trackConn(conn, false)
		conn.Close()
	}()
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}
	_ = conn.SetDeadline(time.Now().Add(connectTimeout))
	if err := ServerHandshake(conn); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})

	sc := &serverConn{
		conn: conn,
		srv:  s,
		cr:   NewChunkReader(conn),
		cw:   NewChunkWriter(conn),
	}
	sc.serve()
}
