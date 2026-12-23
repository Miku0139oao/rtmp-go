package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestHealthzAndBuildInfo(t *testing.T) {
	const (
		wantVersion = "v9.8.7"
		wantCommit  = "deadbeef"
		wantBuiltAt = "2026-12-23T00:00:00Z"
	)
	e := newTestEnvWith(t, func(o *Options) {
		o.Version = wantVersion
		o.Commit = wantCommit
		o.BuildTime = wantBuiltAt
	})

	// Health probe is unauthenticated, lightweight, and never leaks state.
	raw, resp := e.doRaw("GET", "/healthz", "", nil)
	if resp.status != http.StatusOK {
		t.Fatalf("GET /healthz status = %d body %s", resp.status, raw)
	}
	if ct := resp.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("GET /healthz Content-Type = %q", ct)
	}
	if resp.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /healthz Cache-Control = %q", resp.header.Get("Cache-Control"))
	}
	if strings.TrimSpace(string(raw)) != `{"status":"ok"}` {
		t.Fatalf("GET /healthz body = %q", raw)
	}

	rawHead, respHead := e.doRaw("HEAD", "/healthz", "", nil)
	if respHead.status != http.StatusOK || len(rawHead) != 0 {
		t.Fatalf("HEAD /healthz status=%d body=%q", respHead.status, rawHead)
	}

	rawPost, respPost := e.doRaw("POST", "/healthz", "", nil)
	if respPost.status != http.StatusMethodNotAllowed || respPost.header.Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST /healthz status=%d allow=%q body=%s", respPost.status, respPost.header.Get("Allow"), rawPost)
	}

	// Build metadata is exposed on the authenticated server-info endpoint.
	status, m, _ := e.do("GET", "/api/v1/server-info", e.aliceTok, nil)
	if status != http.StatusOK {
		t.Fatalf("server-info status = %d body %v", status, m)
	}
	if m["version"] != wantVersion || m["commit"] != wantCommit || m["built_at"] != wantBuiltAt {
		t.Fatalf("server-info build fields = version:%v commit:%v built_at:%v", m["version"], m["commit"], m["built_at"])
	}
	// Default test env has no build metadata and omits the fields.
	e2 := newTestEnv(t)
	status, m2, _ := e2.do("GET", "/api/v1/server-info", e2.aliceTok, nil)
	if status != http.StatusOK {
		t.Fatalf("server-info default status = %d", status)
	}
	for _, field := range []string{"version", "commit", "built_at"} {
		if _, has := m2[field]; has {
			t.Fatalf("default server-info unexpectedly has %s: %v", field, m2)
		}
	}
	rawInfo, _ := json.Marshal(m2)
	if strings.Contains(string(rawInfo), "version") || strings.Contains(string(rawInfo), "deadbeef") {
		t.Fatalf("default server-info leaked build fields: %s", rawInfo)
	}
}
