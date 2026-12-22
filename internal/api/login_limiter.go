package api

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	loginMaxFailures   = 10
	loginFailureWindow = 15 * time.Minute
	loginLockout       = 5 * time.Minute
	loginEntryTTL      = 30 * time.Minute
	loginMaxEntries    = 50000
	bcryptConcurrency  = 4
)

type loginFailure struct {
	count        int
	first        time.Time
	blockedUntil time.Time
}

// loginLimiter tracks failed login attempts per key (client IP or username) and
// locks a key out for a while after too many failures. It is in-memory and
// resets on restart.
type loginLimiter struct {
	mu      sync.Mutex
	entries map[string]*loginFailure
	now     func() time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{entries: make(map[string]*loginFailure), now: time.Now}
}

// blocked reports whether key is currently locked out and until when.
func (l *loginLimiter) blocked(key string) (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	if e == nil {
		return false, time.Time{}
	}
	now := l.now()
	if now.Before(e.blockedUntil) {
		return true, e.blockedUntil
	}
	return false, time.Time{}
}

// fail records a failed attempt for key and starts a lockout once the limit is reached.
func (l *loginLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.entries) >= loginMaxEntries {
		l.sweepLocked(now)
		for len(l.entries) >= loginMaxEntries {
			// Still full of fresh entries: evict one arbitrary key to bound memory.
			for k := range l.entries {
				delete(l.entries, k)
				break
			}
		}
	}
	e := l.entries[key]
	if e == nil || now.Sub(e.first) > loginFailureWindow {
		e = &loginFailure{first: now}
		l.entries[key] = e
	}
	e.count++
	if e.count >= loginMaxFailures {
		e.blockedUntil = now.Add(loginLockout)
	}
}

// succeed clears the failure counter for key.
func (l *loginLimiter) succeed(key string) {
	l.mu.Lock()
	delete(l.entries, key)
	l.mu.Unlock()
}

func (l *loginLimiter) sweepLocked(now time.Time) {
	for k, e := range l.entries {
		if now.Sub(e.first) > loginEntryTTL && now.After(e.blockedUntil) {
			delete(l.entries, k)
		}
	}
}

// clientIP returns the best-effort caller address. Behind the documented Caddy
// reverse proxy the first X-Forwarded-For entry is the real client.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i >= 0 {
			xff = xff[:i]
		}
		if ip := strings.TrimSpace(xff); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// acquireBcrypt bounds concurrent bcrypt operations so anonymous login attempts
// (or password resets) cannot saturate the CPU. It returns false if ctx is done.
func (rt *Router) acquireBcrypt(ctx context.Context) bool {
	select {
	case rt.bcryptSem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (rt *Router) releaseBcrypt() { <-rt.bcryptSem }

// fixedWindowLimiter caps how many operations a key (client IP) may perform in
// a rolling fixed window. It is used to throttle anonymous Passkey login/begin
// calls, which each allocate a short-lived ceremony session.
type fixedWindowLimiter struct {
	mu      sync.Mutex
	entries map[string]*rateWindow
	window  time.Duration
	max     int
	now     func() time.Time
}

type rateWindow struct {
	start time.Time
	count int
}

func newFixedWindowLimiter(max int, window time.Duration) *fixedWindowLimiter {
	return &fixedWindowLimiter{entries: make(map[string]*rateWindow), window: window, max: max, now: time.Now}
}

// allow records one operation for key. When the window budget is exhausted it
// returns false and the time at which the window resets.
func (l *fixedWindowLimiter) allow(key string) (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.entries) >= loginMaxEntries {
		for k, e := range l.entries {
			if now.Sub(e.start) >= l.window {
				delete(l.entries, k)
			}
		}
		for len(l.entries) >= loginMaxEntries {
			for k := range l.entries {
				delete(l.entries, k)
				break
			}
		}
	}
	e := l.entries[key]
	if e == nil || now.Sub(e.start) >= l.window {
		e = &rateWindow{start: now}
		l.entries[key] = e
	}
	if e.count >= l.max {
		return false, e.start.Add(l.window)
	}
	e.count++
	return true, time.Time{}
}
