package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"rtmp-relay/internal/db"
)

type ctxKey int

const userKey ctxKey = 1

// UserProvider loads a user by id; *db.DB satisfies it.
type UserProvider interface {
	GetUserByID(ctx context.Context, id int64) (*db.User, error)
}

// Middleware authenticates requests and enforces RBAC.
type Middleware struct {
	Tokens *TokenManager
	Users  UserProvider
}

// NewMiddleware creates auth middleware.
func NewMiddleware(tokens *TokenManager, users UserProvider) *Middleware {
	return &Middleware{Tokens: tokens, Users: users}
}

// TokenFromRequest extracts a JWT from the Authorization header or the session
// cookie. Query-string tokens (?token=) are deliberately NOT accepted here;
// use TokenFromRequestAllowQuery on the WebSocket and HTTP-FLV endpoints only.
func TokenFromRequest(r *http.Request) string {
	return tokenFromRequest(r, false)
}

// TokenFromRequestAllowQuery is like TokenFromRequest but also accepts the
// "token" query parameter, for endpoints where the browser cannot attach a
// header. Do not use it on ordinary REST routes: URLs end up in access logs,
// browser history and Referer headers.
func TokenFromRequestAllowQuery(r *http.Request) string {
	return tokenFromRequest(r, true)
}

func tokenFromRequest(r *http.Request, allowQuery bool) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if parts := strings.SplitN(h, " ", 2); len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			if t := strings.TrimSpace(parts[1]); t != "" {
				return t
			}
		}
	}
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		return c.Value
	}
	if allowQuery {
		if t := r.URL.Query().Get("token"); t != "" {
			return t
		}
	}
	return ""
}

// ResolveUser validates the request's token (header or cookie only) and
// returns the active user, or nil.
func (m *Middleware) ResolveUser(r *http.Request) *db.User {
	return m.ResolveUserAllowQuery(r, false)
}

// ResolveUserAllowQuery is like ResolveUser but optionally accepts ?token=.
func (m *Middleware) ResolveUserAllowQuery(r *http.Request, allowQuery bool) *db.User {
	token := tokenFromRequest(r, allowQuery)
	if token == "" {
		return nil
	}
	claims, err := m.Tokens.Parse(token)
	if err != nil {
		return nil
	}
	uid, err := claims.UserID()
	if err != nil {
		return nil
	}
	u, err := m.Users.GetUserByID(r.Context(), uid)
	if err != nil || u == nil || !u.IsActive {
		return nil
	}
	if claims.TokenVersion != u.TokenVersion {
		return nil
	}
	return u
}

// queryTokenAllowed reports whether a route may authenticate via ?token=.
// Only the WebSocket endpoint and HTTP-FLV streaming paths may; regular REST
// routes must use the cookie or Authorization header.
func queryTokenAllowed(r *http.Request) bool {
	p := r.URL.Path
	return p == "/api/v1/ws" || strings.HasPrefix(p, "/live/")
}

// Authenticate populates the request context with the user when a valid token
// is present. It never rejects the request on its own.
func (m *Middleware) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := m.ResolveUserAllowQuery(r, queryTokenAllowed(r)); u != nil {
			r = r.WithContext(WithUser(r.Context(), u))
		}
		next.ServeHTTP(w, r)
	})
}

// RequireUser rejects unauthenticated requests with 401.
func (m *Middleware) RequireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if UserFromContext(r.Context()) == nil {
			WriteError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAdmin rejects non-admin requests with 403 (and unauthenticated ones with 401).
func (m *Middleware) RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := UserFromContext(r.Context())
		if u == nil {
			WriteError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if u.Role != db.RoleAdmin {
			WriteError(w, http.StatusForbidden, "admin role required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// WithUser stores the authenticated user in a context.
func WithUser(ctx context.Context, u *db.User) context.Context {
	return context.WithValue(ctx, userKey, u)
}

// UserFromContext returns the authenticated user, or nil.
func UserFromContext(ctx context.Context) *db.User {
	u, _ := ctx.Value(userKey).(*db.User)
	return u
}

// IsAdmin reports whether the user has the admin role.
func IsAdmin(u *db.User) bool { return u != nil && u.Role == db.RoleAdmin }

// WriteError writes a JSON error body.
func WriteError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
