package api

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStaticHandlerSPARoutesAndUnknownPaths(t *testing.T) {
	h := newStaticHandler()
	index, err := fs.ReadFile(distFS, "dist/index.html")
	if err != nil {
		t.Fatalf("read embedded index.html: %v", err)
	}
	assets, err := fs.Glob(distFS, "dist/assets/*.js")
	if err != nil || len(assets) == 0 {
		t.Fatalf("no embedded js asset: err=%v assets=%v", err, assets)
	}
	assetURL := "/" + strings.TrimPrefix(assets[0], "dist/")

	cases := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantIndex  bool
	}{
		{"root", http.MethodGet, "/", http.StatusOK, true},
		{"login", http.MethodGet, "/login", http.StatusOK, true},
		{"streams", http.MethodGet, "/streams", http.StatusOK, true},
		{"streams trailing slash", http.MethodGet, "/streams/", http.StatusOK, true},
		{"stream keys", http.MethodGet, "/stream-keys", http.StatusOK, true},
		{"recordings", http.MethodGet, "/recordings", http.StatusOK, true},
		{"settings", http.MethodGet, "/settings", http.StatusOK, true},
		{"security", http.MethodGet, "/security", http.StatusOK, true},
		{"access log", http.MethodGet, "/access-log", http.StatusOK, true},
		{"audit", http.MethodGet, "/audit", http.StatusOK, true},
		{"alerts", http.MethodGet, "/alerts", http.StatusOK, true},
		{"users", http.MethodGet, "/users", http.StatusOK, true},
		{"index.html", http.MethodGet, "/index.html", http.StatusOK, true},
		{"embedded asset", http.MethodGet, assetURL, http.StatusOK, false},
		{"head spa route", http.MethodHead, "/streams", http.StatusOK, false},
		{"unknown extension-less", http.MethodGet, "/unknown-route", http.StatusNotFound, false},
		{"scanner probe", http.MethodGet, "/ui/@id/__vite-browser-t=1/" + strings.Repeat("QUJD", 400), http.StatusNotFound, false},
		{"missing asset", http.MethodGet, "/assets/missing.js", http.StatusNotFound, false},
		{"favicon", http.MethodGet, "/favicon.ico", http.StatusNotFound, false},
		{"post rejected", http.MethodPost, "/streams", http.StatusMethodNotAllowed, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s %s status = %d, want %d", tc.method, tc.path, rec.Code, tc.wantStatus)
			}
			if tc.wantIndex {
				if tc.method == http.MethodHead {
					if rec.Body.Len() != 0 {
						t.Fatalf("HEAD body length = %d, want 0", rec.Body.Len())
					}
				} else if rec.Body.String() != string(index) {
					t.Fatalf("%s body does not match embedded index.html", tc.path)
				}
			} else if tc.wantStatus == http.StatusNotFound && strings.Contains(rec.Body.String(), `<div id="app">`) {
				t.Fatalf("%s 404 body unexpectedly serves the SPA shell", tc.path)
			}
		})
	}
}
