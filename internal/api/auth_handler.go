package api

import (
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
)

// dummyPasswordHash is compared against when a login names an unknown user, so
// the response time does not reveal whether the account exists.
var dummyPasswordHash = func() string {
	h, err := auth.HashPassword("rtmp-relay-dummy-password-for-timing")
	if err != nil {
		return ""
	}
	return h
}()

func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (rt *Router) setAuthCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(rt.tokens.TTL().Seconds()),
	})
}

func (rt *Router) clearAuthCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// requireSameOrigin guards the unauthenticated auth endpoints against
// cross-site login/logout CSRF via plain HTML forms. It rejects requests whose
// Origin/Referer names another host, cross-site Sec-Fetch-Site values, and
// non-JSON content types (a cross-site form cannot send application/json).
// Requests with no browser headers at all (curl, API clients) are allowed.
func requireSameOrigin(r *http.Request, requireJSON bool) string {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return "cross-origin request rejected"
		}
	} else if ref := r.Header.Get("Referer"); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return "cross-origin request rejected"
		}
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
		return "cross-site request rejected"
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || mt != "application/json" {
			return "Content-Type must be application/json"
		}
	} else if requireJSON {
		return "Content-Type must be application/json"
	}
	return ""
}

func writeRateLimited(w http.ResponseWriter, until time.Time) {
	secs := int(time.Until(until).Seconds())
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeErr(w, http.StatusTooManyRequests, "too many failed login attempts, try again later")
}

func (rt *Router) handleLogin(w http.ResponseWriter, r *http.Request) {
	if msg := requireSameOrigin(r, true); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "username and password are required")
		return
	}

	ipKey := "ip:" + clientIP(r)
	userKey := "user:" + strings.ToLower(username)
	if blocked, until := rt.logins.blocked(ipKey); blocked {
		writeRateLimited(w, until)
		return
	}
	if blocked, until := rt.logins.blocked(userKey); blocked {
		writeRateLimited(w, until)
		return
	}

	u, err := rt.db.GetUserByUsername(r.Context(), username)
	var hash string
	switch {
	case err == nil && u != nil:
		hash = u.PasswordHash
	case errors.Is(err, db.ErrNotFound):
		// Compare against a dummy hash below so unknown usernames take as long
		// as known ones (no timing-based account enumeration).
		hash = dummyPasswordHash
	default:
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}

	if !rt.acquireBcrypt(r.Context()) {
		writeErr(w, http.StatusServiceUnavailable, "server busy, try again")
		return
	}
	ok := len(req.Password) <= 72 && hash != "" && auth.CheckPassword(hash, req.Password)
	rt.releaseBcrypt()

	if !ok || u == nil {
		rt.logins.fail(ipKey)
		rt.logins.fail(userKey)
		writeErr(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	if !u.IsActive {
		writeErr(w, http.StatusForbidden, "account is disabled")
		return
	}
	rt.logins.succeed(userKey)
	token, err := rt.tokens.Generate(u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to issue token")
		return
	}
	rt.setAuthCookie(w, r, token)
	noteAccessUserFor(r, u)
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "user": u})
}

func (rt *Router) handleLogout(w http.ResponseWriter, r *http.Request) {
	if msg := requireSameOrigin(r, false); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	// Revoke every JWT issued to this user so a stolen token cannot outlive a
	// logout. (Ordinary session expiry still bounds tokens of other users.)
	if u := auth.UserFromContext(r.Context()); u != nil {
		_ = rt.db.BumpTokenVersion(r.Context(), u.ID)
	}
	rt.clearAuthCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (rt *Router) handleMe(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (rt *Router) handleServerInfo(w http.ResponseWriter, r *http.Request) {
	rtmpsEnabled := rt.opts.RTMPSEnabled
	if rt.opts.RTMPSActive != nil {
		rtmpsEnabled = rt.opts.RTMPSActive()
	}
	uploads := rt.uploadsManager()
	info := ServerInfo{
		PublicDomain:       rt.opts.PublicDomain,
		RTMPEnabled:        rt.opts.RTMPEnabled,
		RTMPPort:           rt.opts.RTMPPort,
		RTMPSEnabled:       rtmpsEnabled,
		RTMPSPort:          rt.opts.RTMPSPort,
		RTMPSPublicHost:    rt.opts.RTMPSPublicHost,
		RTMPSPublicPort:    rt.opts.RTMPSPublicPort,
		RecordEnabled:      rt.recorder.Enabled(),
		RecordCloudEnabled: uploads.Enabled(),
		Version:            rt.opts.Version,
		Commit:             rt.opts.Commit,
		BuiltAt:            rt.opts.BuildTime,
	}
	if uploads.Enabled() {
		info.RecordCloudKeepLocal = uploads.KeepLocal()
		info.RecordCloudMaxAttempts = uploads.MaxAttempts()
		// The remote/account name is host configuration; only admins see it.
		if caller := auth.UserFromContext(r.Context()); auth.IsAdmin(caller) {
			info.RecordCloudRemote = uploads.Destination()
		}
	}
	writeJSON(w, http.StatusOK, info)
}
