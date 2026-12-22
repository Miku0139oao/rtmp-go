package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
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

func parseRelayIDParam(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("relayID"), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// loadRelayOwned loads a shared relay target and enforces owner-or-admin access.
func (rt *Router) loadRelayOwned(ctx context.Context, caller *db.User, id int64) (*db.RelayTarget, int, string) {
	t, err := rt.db.GetRelayTarget(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, http.StatusNotFound, "relay not found"
		}
		return nil, http.StatusInternalServerError, "failed to load relay"
	}
	if !auth.IsAdmin(caller) && t.UserID != caller.ID {
		return nil, http.StatusNotFound, "relay not found"
	}
	return t, 0, ""
}

// handleListAllRelays serves GET /api/v1/relays: the caller's shared relay
// library (admin sees every target).
func (rt *Router) handleListAllRelays(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	var owner *int64
	if !auth.IsAdmin(caller) {
		id := caller.ID
		owner = &id
	}
	targets, err := rt.db.ListRelayTargets(r.Context(), owner)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to list relays")
		return
	}
	views := make([]RelayView, 0, len(targets))
	for i := range targets {
		views = append(views, rt.relayViewForTarget(r.Context(), &targets[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"relays": views})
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

func isFKConstraintError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "foreign key constraint")
}

func (rt *Router) handleCreateRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	keyID, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	// Decode the body before taking any lock so a slow client cannot pin
	// relayMu / the key stripe.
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
	// relayMu serialises every relay target / binding mutation, and the keyed
	// lock serialises this mutation + SyncTargets with the ingest lifecycle for
	// the key, so the last write always wins and live workers never receive a
	// stale target list.
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	unlock := rt.lockStreamKey(keyID)
	defer unlock()
	key, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	// The target is owned by the stream key's owner (so an admin creating a
	// relay on a user's key adds it to that user's shared library).
	created, err := rt.db.CreateRelayTargetBound(r.Context(), &db.RelayTarget{
		UserID:       key.UserID,
		Platform:     platform,
		Name:         name,
		RTMPURL:      urlStr,
		StreamSecret: secret,
		IsEnabled:    enabled,
		IsOneTime:    oneTime,
	}, keyID)
	if err != nil {
		if isFKConstraintError(err) {
			writeErr(w, http.StatusConflict, "stream key or relay no longer exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to create relay")
		return
	}
	rt.syncRelays(keyID)
	view := rt.relayViewForKey(r.Context(), keyID, created)
	writeJSON(w, http.StatusCreated, map[string]any{"relay": view})
}

// handleBindRelay binds an existing shared relay target to a stream key
// (PUT /api/v1/stream-keys/{id}/relays/{relayID}). Idempotent.
func (rt *Router) handleBindRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	keyID, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	relayID, ok := parseRelayIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	unlock := rt.lockStreamKey(keyID)
	defer unlock()
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	t, status, msg := rt.loadRelayOwned(r.Context(), caller, relayID)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	if err := rt.db.BindRelayToStreamKey(r.Context(), keyID, relayID); err != nil {
		if isFKConstraintError(err) {
			writeErr(w, http.StatusConflict, "stream key or relay no longer exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to bind relay")
		return
	}
	rt.syncRelays(keyID)
	view := rt.relayViewForKey(r.Context(), keyID, t)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
}

// handleUnbindRelay removes a relay target from one stream key without
// deleting the shared target (DELETE /api/v1/stream-keys/{id}/relays/{relayID}).
func (rt *Router) handleUnbindRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	keyID, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	relayID, ok := parseRelayIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	unlock := rt.lockStreamKey(keyID)
	defer unlock()
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	if err := rt.db.UnbindRelayFromStreamKey(r.Context(), keyID, relayID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay is not bound to this stream key")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to unbind relay")
		return
	}
	rt.syncRelays(keyID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (rt *Router) handleUpdateRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	var req struct {
		Platform     *string `json:"platform"`
		Name         *string `json:"name"`
		RTMPURL      *string `json:"rtmp_url"`
		StreamSecret *string `json:"stream_secret"`
		IsEnabled    *bool   `json:"is_enabled"`
		IsOneTime    *bool   `json:"is_one_time"`
	}
	// Decode before taking any lock so a slow client cannot pin relayMu, the
	// bound key stripes, or the ingest lifecycle.
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	// Re-read under the lock so the patch applies to the freshest row.
	t, err := rt.db.GetRelayTarget(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	if !auth.IsAdmin(caller) && t.UserID != caller.ID {
		writeErr(w, http.StatusNotFound, "relay not found")
		return
	}
	// Bindings are stable while relayMu is held; lock every bound stream key so
	// the update + SyncTargets calls serialise with the ingest lifecycle.
	boundIDs, err := rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	unlock := rt.lockStreamKeys(boundIDs)
	defer unlock()
	if req.Platform != nil {
		t.Platform = strings.ToLower(strings.TrimSpace(*req.Platform))
	}
	if req.Name != nil {
		t.Name = strings.TrimSpace(*req.Name)
	}
	if req.RTMPURL != nil {
		t.RTMPURL = strings.TrimSpace(*req.RTMPURL)
	}
	// An omitted or blank secret keeps the existing value. The new secret (if
	// any) is written with a field-scoped UPDATE so a stale read can never
	// restore a one-time secret that was cleared concurrently.
	newSecret := ""
	if req.StreamSecret != nil {
		if s := strings.TrimSpace(*req.StreamSecret); s != "" {
			newSecret = s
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
	updated, err := rt.db.UpdateRelayTargetFields(r.Context(), t, newSecret)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to update relay")
		return
	}
	rt.syncRelaysForKeys(boundIDs)
	view := rt.relayViewForTarget(r.Context(), updated)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
}

func (rt *Router) handleDeleteRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	if _, status, msg := rt.loadRelayOwned(r.Context(), caller, id); status != 0 {
		writeErr(w, status, msg)
		return
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	boundIDs, err := rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	unlock := rt.lockStreamKeys(boundIDs)
	defer unlock()
	if err := rt.db.DeleteRelayTarget(r.Context(), id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to delete relay")
		return
	}
	rt.syncRelaysForKeys(boundIDs)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (rt *Router) handleToggleRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	t, err := rt.db.GetRelayTarget(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	if !auth.IsAdmin(caller) && t.UserID != caller.ID {
		writeErr(w, http.StatusNotFound, "relay not found")
		return
	}
	boundIDs, err := rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	unlock := rt.lockStreamKeys(boundIDs)
	defer unlock()
	enabled := !t.IsEnabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	// Field-scoped UPDATE: toggling must never rewrite (and potentially
	// resurrect) stream_secret.
	updated, err := rt.db.SetRelayEnabled(r.Context(), id, enabled)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to toggle relay")
		return
	}
	// Hot switch: starts or stops the worker immediately on every live bound key.
	rt.syncRelaysForKeys(boundIDs)
	view := rt.relayViewForTarget(r.Context(), updated)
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
		restarted = rt.relays.RestartTarget(t.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarted": restarted})
}
