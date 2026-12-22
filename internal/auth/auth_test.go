package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"rtmp-relay/internal/db"
)

func TestPasswordHashAndCheck(t *testing.T) {
	hash, err := HashPassword("s3cret-pass")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if hash == "s3cret-pass" {
		t.Fatal("hash must not equal plaintext")
	}
	if !CheckPassword(hash, "s3cret-pass") {
		t.Fatal("correct password rejected")
	}
	if CheckPassword(hash, "wrong-pass") {
		t.Fatal("wrong password accepted")
	}
}

func TestTokenGenerateParse(t *testing.T) {
	tm := NewTokenManager("test-secret", time.Hour)
	u := &db.User{ID: 42, Username: "alice", Role: db.RoleUser}
	tok, err := tm.Generate(u)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	claims, err := tm.Parse(tok)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	uid, err := claims.UserID()
	if err != nil || uid != 42 {
		t.Fatalf("subject = %d (%v), want 42", uid, err)
	}
	if claims.Username != "alice" || claims.Role != db.RoleUser {
		t.Fatalf("claims mismatch: %+v", claims)
	}

	if _, err := NewTokenManager("other-secret", time.Hour).Parse(tok); err == nil {
		t.Fatal("token accepted with wrong secret")
	}
	if _, err := tm.Parse(tok + "x"); err == nil {
		t.Fatal("tampered token accepted")
	}

	expired := NewTokenManager("test-secret", -time.Second)
	expired.ttl = -time.Second
	tok2, err := expired.Generate(u)
	if err != nil {
		t.Fatalf("Generate expired: %v", err)
	}
	if _, err := tm.Parse(tok2); err == nil {
		t.Fatal("expired token accepted")
	}
}

func newTestDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestMiddlewareRBAC(t *testing.T) {
	ctx := context.Background()
	d := newTestDB(t)
	hash, _ := HashPassword("password123")
	admin, err := d.CreateUser(ctx, "admin", hash, db.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	user, err := d.CreateUser(ctx, "bob", hash, db.RoleUser)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	inactive, err := d.CreateUser(ctx, "ghost", hash, db.RoleUser)
	if err != nil {
		t.Fatalf("create inactive: %v", err)
	}
	inactive.IsActive = false
	if _, err := d.UpdateUser(ctx, inactive); err != nil {
		t.Fatalf("deactivate: %v", err)
	}

	tm := NewTokenManager("secret", time.Hour)
	mw := NewMiddleware(tm, d)
	adminTok, _ := tm.Generate(admin)
	userTok, _ := tm.Generate(user)
	inactiveTok, _ := tm.Generate(inactive)

	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := UserFromContext(r.Context())
		_ = json.NewEncoder(w).Encode(map[string]string{"username": u.Username, "role": u.Role})
	})
	adminOnly := mw.Authenticate(mw.RequireAdmin(ok))
	userOnly := mw.Authenticate(mw.RequireUser(ok))

	do := func(h http.Handler, token, cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	cases := []struct {
		name   string
		h      http.Handler
		token  string
		cookie string
		want   int
	}{
		{"admin ok via header", adminOnly, adminTok, "", 200},
		{"admin ok via cookie", adminOnly, "", adminTok, 200},
		{"user forbidden on admin", adminOnly, userTok, "", 403},
		{"anonymous unauthorized on admin", adminOnly, "", "", 401},
		{"inactive rejected", userOnly, inactiveTok, "", 401},
		{"garbage token rejected", userOnly, "not-a-jwt", "", 401},
		{"user ok on user route", userOnly, userTok, "", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(tc.h, tc.token, tc.cookie)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
