package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

var allowedPlatforms = map[string]bool{
	"douyin":   true,
	"bilibili": true,
	"youtube":  true,
	"twitch":   true,
	"facebook": true,
	"custom":   true,
}

func (rt *Router) validateRelayTarget(platform, name, rtmpURL, secret string, oneTime bool) string {
	if !allowedPlatforms[platform] {
		return "platform must be one of douyin, bilibili, youtube, twitch, facebook, custom"
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > 64 {
		return "name must be 1-64 characters"
	}
	if len(rtmpURL) > 512 {
		return "rtmp_url must be at most 512 characters"
	}
	if err := rtmp.ValidateRTMPURL(rtmpURL); err != nil {
		return err.Error()
	}
	if !rt.opts.RelayAllowPrivateNetworks {
		// Reject literal loopback/private hosts up front. Hostnames are checked
		// again at dial time (after DNS resolution) by the outbound client.
		if u, err := url.Parse(strings.TrimSpace(rtmpURL)); err == nil {
			if err := rtmp.ValidateRelayHost(u.Hostname()); err != nil {
				return err.Error()
			}
		}
	}
	if secret == "" {
		// One-time targets may be created waiting for the next broadcast's key.
		if !oneTime {
			return "stream_secret is required"
		}
		return ""
	}
	if len(secret) > 512 {
		return "stream_secret must be at most 512 characters"
	}
	if strings.ContainsAny(secret, "\r\n\t") {
		return "stream_secret contains invalid characters"
	}
	if _, err := rtmp.BuildPublishURL(rtmpURL, secret); err != nil {
		return err.Error()
	}
	return ""
}

// loadRelayOwned loads a relay target and enforces owner-or-admin access.
func (rt *Router) loadRelayOwned(ctx context.Context, caller *db.User, id int64) (*db.RelayTarget, int, string) {
	t, err := rt.db.GetRelayTarget(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, http.StatusNotFound, "relay not found"
		}
		return nil, http.StatusInternalServerError, "failed to load relay"
	}
	k, err := rt.db.GetStreamKey(ctx, t.StreamKeyID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, http.StatusNotFound, "relay not found"
		}
		return nil, http.StatusInternalServerError, "failed to load relay"
	}
	if !auth.IsAdmin(caller) && k.UserID != caller.ID {
		return nil, http.StatusNotFound, "relay not found"
	}
	return t, 0, ""
}

func (rt *Router) handleListRelays(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, id); status != 0 {
		writeErr(w, status, msg)
		return
	}
	live := rt.hub.FindByStreamKeyID(id) != nil
	runtimes := rt.relays.Snapshot(id)
	views, err := rt.relayViewsForKeyCtx(r.Context(), id, live, runtimes)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to list relays")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"relays": views})
}

func (rt *Router) handleRevealRelaySecret(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	t, status, msg := rt.loadRelayOwned(r.Context(), caller, id)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": t.ID, "stream_secret": t.StreamSecret})
}

func (rt *Router) handleCreateRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	keyID, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	// The keyed lock serialises every relay mutation for this stream key
	// together with the SyncTargets call that follows it, so the last write
	// always wins and live workers never receive a stale target list.
	unlock := rt.lockStreamKey(keyID)
	defer unlock()
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	var req struct {
		Platform     string `json:"platform"`
		Name         string `json:"name"`
		RTMPURL      string `json:"rtmp_url"`
		StreamSecret string `json:"stream_secret"`
		IsEnabled    *bool  `json:"is_enabled"`
		IsOneTime    *bool  `json:"is_one_time"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	name := strings.TrimSpace(req.Name)
	urlStr := strings.TrimSpace(req.RTMPURL)
	secret := strings.TrimSpace(req.StreamSecret)
	oneTime := false
	if req.IsOneTime != nil {
		oneTime = *req.IsOneTime
	}
	if msg := rt.validateRelayTarget(platform, name, urlStr, secret, oneTime); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	enabled := true
	if req.IsEnabled != nil {
		enabled = *req.IsEnabled
	}
	created, err := rt.db.CreateRelayTarget(r.Context(), &db.RelayTarget{
		StreamKeyID:  keyID,
		Platform:     platform,
		Name:         name,
		RTMPURL:      urlStr,
		StreamSecret: secret,
		IsEnabled:    enabled,
		IsOneTime:    oneTime,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to create relay")
		return
	}
	rt.syncRelays(keyID)
	view, _ := rt.relayViewByID(r.Context(), created)
	writeJSON(w, http.StatusCreated, map[string]any{"relay": view})
}

func (rt *Router) handleUpdateRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	t, status, msg := rt.loadRelayOwned(r.Context(), caller, id)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	unlock := rt.lockStreamKey(t.StreamKeyID)
	defer unlock()
	// Re-read under the lock so the patch applies to the freshest row.
	if fresh, err := rt.db.GetRelayTarget(r.Context(), id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	} else {
		t = fresh
	}
	var req struct {
		Platform     *string `json:"platform"`
		Name         *string `json:"name"`
		RTMPURL      *string `json:"rtmp_url"`
		StreamSecret *string `json:"stream_secret"`
		IsEnabled    *bool   `json:"is_enabled"`
		IsOneTime    *bool   `json:"is_one_time"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Platform != nil {
		t.Platform = strings.ToLower(strings.TrimSpace(*req.Platform))
	}
	if req.Name != nil {
		t.Name = strings.TrimSpace(*req.Name)
	}
	if req.RTMPURL != nil {
		t.RTMPURL = strings.TrimSpace(*req.RTMPURL)
	}
	if req.StreamSecret != nil {
		// An omitted or blank secret keeps the existing value.
		if s := strings.TrimSpace(*req.StreamSecret); s != "" {
			t.StreamSecret = s
		}
	}
	if req.IsEnabled != nil {
		t.IsEnabled = *req.IsEnabled
	}
	if req.IsOneTime != nil {
		t.IsOneTime = *req.IsOneTime
	}
	if msg := rt.validateRelayTarget(t.Platform, t.Name, t.RTMPURL, t.StreamSecret, t.IsOneTime); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	updated, err := rt.db.UpdateRelayTarget(r.Context(), t)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to update relay")
		return
	}
	rt.syncRelays(updated.StreamKeyID)
	view, _ := rt.relayViewByID(r.Context(), updated)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
}

func (rt *Router) handleDeleteRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	t, status, msg := rt.loadRelayOwned(r.Context(), caller, id)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	unlock := rt.lockStreamKey(t.StreamKeyID)
	defer unlock()
	if err := rt.db.DeleteRelayTarget(r.Context(), id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to delete relay")
		return
	}
	rt.syncRelays(t.StreamKeyID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (rt *Router) handleToggleRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	t, status, msg := rt.loadRelayOwned(r.Context(), caller, id)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	unlock := rt.lockStreamKey(t.StreamKeyID)
	defer unlock()
	if fresh, err := rt.db.GetRelayTarget(r.Context(), id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	} else {
		t = fresh
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Enabled != nil {
		t.IsEnabled = *req.Enabled
	} else {
		t.IsEnabled = !t.IsEnabled
	}
	updated, err := rt.db.UpdateRelayTarget(r.Context(), t)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to toggle relay")
		return
	}
	// Hot switch: starts or stops the worker immediately if the stream is live.
	rt.syncRelays(updated.StreamKeyID)
	view, _ := rt.relayViewByID(r.Context(), updated)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
}

func (rt *Router) handleRestartRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	t, status, msg := rt.loadRelayOwned(r.Context(), caller, id)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	restarted := false
	if t.IsEnabled {
		restarted = rt.relays.RestartWorker(t.StreamKeyID, t.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarted": restarted})
}
