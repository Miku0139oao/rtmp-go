package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"sort"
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

// normalizeRelayKeyIDs validates, deduplicates and sorts stream key ids.
func normalizeRelayKeyIDs(ids []int64) ([]int64, bool) {
	out := make([]int64, 0, len(ids))
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, false
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, true
}

func idSet(ids []int64) map[int64]struct{} {
	out := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}

// trackLiveOneTimeSecret tells the ingest lifecycle about a one-time secret
// that became active on a live stream key mid-broadcast (target created or
// bound after the broadcast started), so the secret is still consumed when the
// broadcast ends even if the binding is removed before then. Callers hold the
// stream key's stripe, which serialises with the lifecycle for that key.
func (rt *Router) trackLiveOneTimeSecret(keyID int64, t *db.RelayTarget) {
	if rt.oneTimeTrack == nil || t == nil || !t.IsOneTime || t.StreamSecret == "" {
		return
	}
	rt.oneTimeTrack.TrackLiveOneTimeSecret(keyID, t.ID, t.StreamSecret)
}

// handleListAllRelays serves GET /api/v1/relays: every target the caller may
// see (admin sees every target; other users see targets they own plus targets
// bound to one of their stream keys).
func (rt *Router) handleListAllRelays(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	var targets []db.RelayTarget
	var err error
	if auth.IsAdmin(caller) {
		targets, err = rt.db.ListRelayTargets(r.Context(), nil)
	} else {
		targets, err = rt.db.ListRelayTargetsVisibleToUser(r.Context(), caller.ID)
	}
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

// handleCreateRelayStandalone serves POST /api/v1/relays: creates a shared
// relay target without requiring a stream key context, optionally binding it
// to an initial set of stream keys (and, for admins, assigning an owner).
func (rt *Router) handleCreateRelayStandalone(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	var req struct {
		Platform     string  `json:"platform"`
		Name         string  `json:"name"`
		RTMPURL      string  `json:"rtmp_url"`
		StreamSecret string  `json:"stream_secret"`
		IsEnabled    *bool   `json:"is_enabled"`
		IsOneTime    *bool   `json:"is_one_time"`
		StreamKeyIDs []int64 `json:"stream_key_ids"`
		UserID       *int64  `json:"user_id"`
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
	keyIDs, ok := normalizeRelayKeyIDs(req.StreamKeyIDs)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	ownerID := caller.ID
	if req.UserID != nil && *req.UserID != caller.ID {
		if !auth.IsAdmin(caller) {
			writeErr(w, http.StatusForbidden, "only admins can set user_id")
			return
		}
		if *req.UserID <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid user id")
			return
		}
		ownerID = *req.UserID
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	unlock := rt.lockStreamKeys(keyIDs)
	defer unlock()
	if ownerID != caller.ID {
		if _, err := rt.db.GetUserByID(r.Context(), ownerID); err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "user not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, "failed to load user")
			return
		}
	}
	for _, keyID := range keyIDs {
		if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
			writeErr(w, status, msg)
			return
		}
	}
	created, err := rt.db.CreateRelayTargetWithBindings(r.Context(), &db.RelayTarget{
		UserID:       ownerID,
		Platform:     platform,
		Name:         name,
		RTMPURL:      urlStr,
		StreamSecret: secret,
		IsEnabled:    enabled,
		IsOneTime:    oneTime,
	}, keyIDs)
	if err != nil {
		if isFKConstraintError(err) {
			writeErr(w, http.StatusConflict, "stream key or relay no longer exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to create relay")
		return
	}
	rt.syncRelaysForKeys(keyIDs)
	for _, keyID := range keyIDs {
		rt.trackLiveOneTimeSecret(keyID, created)
	}
	auditSetTarget(r, created.ID, created.Name)
	auditSetDetail(r, map[string]any{
		"platform":        created.Platform,
		"is_one_time":     created.IsOneTime,
		"bound_key_count": len(keyIDs),
	})
	view := rt.relayViewForTarget(context.WithoutCancel(r.Context()), created)
	writeJSON(w, http.StatusCreated, map[string]any{"relay": view})
}

// handleSetRelayStreamKeys serves PUT /api/v1/relays/{id}/stream-keys: sets
// which stream keys a target applies to in one atomic update.
//
//   - admin: stream_key_ids is the complete desired binding set (any keys).
//   - non-admin owner: stream_key_ids selects among the caller's own keys;
//     bindings to other users' keys (created by an admin) are left untouched.
//   - non-admin non-owner (target bound to one of their keys): may only remove
//     their own keys' bindings; adding keys is reserved for the owner/admin.
func (rt *Router) handleSetRelayStreamKeys(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	var req struct {
		StreamKeyIDs []int64 `json:"stream_key_ids"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.StreamKeyIDs == nil {
		writeErr(w, http.StatusBadRequest, "stream_key_ids is required")
		return
	}
	requested, ok := normalizeRelayKeyIDs(req.StreamKeyIDs)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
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
	isAdmin := auth.IsAdmin(caller)
	isOwner := isAdmin || t.UserID == caller.ID
	var ownKeys map[int64]struct{}
	if !isAdmin {
		keys, err := rt.db.ListStreamKeys(r.Context(), &caller.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to load stream keys")
			return
		}
		ownKeys = make(map[int64]struct{}, len(keys))
		for _, k := range keys {
			ownKeys[k.ID] = struct{}{}
		}
	}
	current, err := rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	visibleToCaller := func(bound []int64) bool {
		if isOwner {
			return true
		}
		for _, keyID := range bound {
			if _, ok := ownKeys[keyID]; ok {
				return true
			}
		}
		return false
	}
	if !visibleToCaller(current) {
		writeErr(w, http.StatusNotFound, "relay not found")
		return
	}
	lockIDs := make([]int64, 0, len(current)+len(requested))
	lockIDs = append(lockIDs, current...)
	lockIDs = append(lockIDs, requested...)
	unlock := rt.lockStreamKeys(lockIDs)
	defer unlock()
	// Re-read under the key stripes: a stream key deletion may have cascaded
	// bindings while we waited for its stripe.
	t, err = rt.db.GetRelayTarget(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	current, err = rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	if !visibleToCaller(current) {
		writeErr(w, http.StatusNotFound, "relay not found")
		return
	}
	// Re-validate every requested key under the stripes: non-admins may only
	// select their own keys, admins may select any existing key.
	for _, keyID := range requested {
		if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
			writeErr(w, status, msg)
			return
		}
	}
	if !isAdmin {
		// Refresh the caller's own key set under the lock (a key deletion may
		// have completed while we waited for its stripe).
		keys, err := rt.db.ListStreamKeys(r.Context(), &caller.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to load stream keys")
			return
		}
		ownKeys = make(map[int64]struct{}, len(keys))
		for _, k := range keys {
			ownKeys[k.ID] = struct{}{}
		}
	}
	requestedSet := idSet(requested)
	currentSet := idSet(current)
	var additions, removals []int64
	if isAdmin {
		for _, keyID := range requested {
			if _, ok := currentSet[keyID]; !ok {
				additions = append(additions, keyID)
			}
		}
		for _, keyID := range current {
			if _, ok := requestedSet[keyID]; !ok {
				removals = append(removals, keyID)
			}
		}
	} else if isOwner {
		// A non-admin owner can only select their own keys; bindings on other
		// users' keys (e.g. added by an admin) are preserved.
		for _, keyID := range requested {
			if _, ok := currentSet[keyID]; !ok {
				additions = append(additions, keyID)
			}
		}
		for _, keyID := range current {
			if _, own := ownKeys[keyID]; !own {
				continue
			}
			if _, ok := requestedSet[keyID]; !ok {
				removals = append(removals, keyID)
			}
		}
	} else {
		for _, keyID := range requested {
			if _, ok := currentSet[keyID]; !ok {
				additions = append(additions, keyID)
			}
		}
		if len(additions) > 0 {
			writeErr(w, http.StatusForbidden, "only the target owner can bind additional stream keys")
			return
		}
		for _, keyID := range current {
			if _, own := ownKeys[keyID]; !own {
				continue
			}
			if _, ok := requestedSet[keyID]; !ok {
				removals = append(removals, keyID)
			}
		}
	}
	if err := rt.db.ReplaceRelayBindings(r.Context(), id, additions, removals); err != nil {
		if isFKConstraintError(err) {
			writeErr(w, http.StatusConflict, "stream key or relay no longer exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to update relay bindings")
		return
	}
	changed := make([]int64, 0, len(additions)+len(removals))
	changed = append(changed, additions...)
	changed = append(changed, removals...)
	sort.Slice(changed, func(i, j int) bool { return changed[i] < changed[j] })
	// Resync the changed keys and every key still bound to the target in one
	// election pass: removals drop the target from their session, additions and
	// remaining keys receive it, and removing a key may have cleared it as the
	// target's candidate preference.
	syncIDs := append([]int64(nil), changed...)
	seenSync := make(map[int64]struct{}, len(changed))
	for _, keyID := range changed {
		seenSync[keyID] = struct{}{}
	}
	if boundIDs, berr := rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id); berr != nil {
		log.Printf("api: relay %d reload bindings after update: %v", id, berr)
	} else {
		for _, keyID := range boundIDs {
			if _, ok := seenSync[keyID]; !ok {
				seenSync[keyID] = struct{}{}
				syncIDs = append(syncIDs, keyID)
			}
		}
	}
	rt.syncRelaysForKeys(syncIDs)
	// Re-read the row after syncing: another live key's end-of-broadcast
	// cleanup can clear a shared one-time secret without taking relayMu, so
	// the snapshot read under the stripes may already be stale.
	readCtx := context.WithoutCancel(r.Context())
	if fresh, ferr := rt.db.GetRelayTarget(readCtx, id); ferr == nil {
		t = fresh
	} else {
		log.Printf("api: relay %d reload after binding update: %v", id, ferr)
	}
	for _, keyID := range additions {
		rt.trackLiveOneTimeSecret(keyID, t)
	}
	auditSetTarget(r, t.ID, t.Name)
	auditSetDetail(r, map[string]any{"added": len(additions), "removed": len(removals)})
	view := rt.relayViewForTarget(readCtx, t)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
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
	rt.trackLiveOneTimeSecret(keyID, created)
	auditSetTarget(r, created.ID, created.Name)
	auditSetDetail(r, map[string]any{
		"platform":     created.Platform,
		"is_one_time":  created.IsOneTime,
		"bound_key_id": keyID,
	})
	view := rt.relayViewForKey(context.WithoutCancel(r.Context()), keyID, created)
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
	// A shared one-time secret may have been cleared by another key's
	// end-of-broadcast cleanup while we waited for this key's stripe.
	readCtx := context.WithoutCancel(r.Context())
	if fresh, ferr := rt.db.GetRelayTarget(readCtx, relayID); ferr == nil {
		t = fresh
	}
	rt.trackLiveOneTimeSecret(keyID, t)
	auditSetTarget(r, t.ID, t.Name)
	auditSetDetail(r, map[string]any{"bound_key_id": keyID})
	view := rt.relayViewForKey(readCtx, keyID, t)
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
	if t, terr := rt.db.GetRelayTarget(r.Context(), relayID); terr == nil {
		auditSetTarget(r, t.ID, t.Name)
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	// Reject callers who do not own the key (or a pair that is not bound) before
	// taking any stream-key stripe, so an unrelated relay id cannot make the
	// caller wait on every key bound to it.
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	boundIDs, err := rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), relayID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	bound := false
	for _, id := range boundIDs {
		if id == keyID {
			bound = true
			break
		}
	}
	if !bound {
		writeErr(w, http.StatusNotFound, "relay is not bound to this stream key")
		return
	}
	// Lock the removed key and every other bound key: unbinding the candidate
	// key clears the target's candidate preference, and all bound sessions are
	// resynced below. Holding their stripes serialises that sync with the
	// ingest lifecycle for every affected key. New bindings cannot appear while
	// relayMu is held.
	unlock := rt.lockStreamKeys(append(boundIDs, keyID))
	defer unlock()
	// Re-validate under the stripes: the key may have been deleted or changed
	// owner while we waited.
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
	// One election pass over the removed key and every remaining bound key:
	// unbinding may have cleared this key as the target's candidate and the
	// removed session must drop the target before the others are re-elected.
	rt.syncRelaysForKeys(append(boundIDs, keyID))
	auditSetDetail(r, map[string]any{"bound_key_id": keyID})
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
	// Re-read the target after acquiring the stripes: a bound key's
	// end-of-broadcast cleanup may have cleared a one-time secret while we
	// waited (it does not take relayMu), and deleting a stream key cascades
	// bindings without relayMu. Validation and sync must see the fresh state.
	t, err = rt.db.GetRelayTarget(r.Context(), id)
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
	boundIDs, err = rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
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
		if errors.Is(err, db.ErrRelaySecretRequired) {
			writeErr(w, http.StatusBadRequest, "stream_secret is required")
			return
		}
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to update relay")
		return
	}
	rt.syncRelaysForKeys(boundIDs)
	for _, keyID := range boundIDs {
		rt.trackLiveOneTimeSecret(keyID, updated)
	}
	fields := make([]string, 0, 6)
	if req.Platform != nil {
		fields = append(fields, "platform")
	}
	if req.Name != nil {
		fields = append(fields, "name")
	}
	if req.RTMPURL != nil {
		fields = append(fields, "rtmp_url")
	}
	if req.StreamSecret != nil {
		fields = append(fields, "stream_secret")
	}
	if req.IsEnabled != nil {
		fields = append(fields, "is_enabled")
	}
	if req.IsOneTime != nil {
		fields = append(fields, "is_one_time")
	}
	auditSetTarget(r, updated.ID, updated.Name)
	auditSetDetail(r, map[string]any{"fields": fields})
	view := rt.relayViewForTarget(context.WithoutCancel(r.Context()), updated)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
}

func (rt *Router) handleDeleteRelay(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	if target, status, msg := rt.loadRelayOwned(r.Context(), caller, id); status != 0 {
		writeErr(w, status, msg)
		return
	} else {
		auditSetTarget(r, target.ID, target.Name)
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
	auditSetTarget(r, t.ID, t.Name)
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
	auditSetDetail(r, map[string]any{"enabled": updated.IsEnabled})
	view := rt.relayViewForTarget(context.WithoutCancel(r.Context()), updated)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
}

// handleSetRelayCandidate serves PUT /api/v1/relays/{id}/candidate. It sets
// the shared target's candidate (preferred) stream key: while that key is live
// it owns the target even when other bound keys are live too. Sending
// {"stream_key_id": null} clears the candidate and restores automatic election
// (the earliest-started live bound key owns the target). The change applies
// immediately to live streams, hot-switching the publish worker without
// interrupting ingest.
func (rt *Router) handleSetRelayCandidate(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	var req struct {
		StreamKeyID *int64 `json:"stream_key_id"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.StreamKeyID != nil && *req.StreamKeyID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	if _, status, msg := rt.loadRelayOwned(r.Context(), caller, id); status != 0 {
		writeErr(w, status, msg)
		return
	}
	boundIDs, err := rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	unlock := rt.lockStreamKeys(boundIDs)
	defer unlock()
	// Re-read under the key stripes: a binding change or stream key deletion
	// may have completed while we waited for the stripes.
	if _, status, msg := rt.loadRelayOwned(r.Context(), caller, id); status != 0 {
		writeErr(w, status, msg)
		return
	}
	boundIDs, err = rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	if req.StreamKeyID != nil {
		bound := false
		for _, keyID := range boundIDs {
			if keyID == *req.StreamKeyID {
				bound = true
				break
			}
		}
		if !bound {
			writeErr(w, http.StatusBadRequest, "stream key is not bound to this relay")
			return
		}
	}
	updated, err := rt.db.SetRelayPreferredStreamKey(r.Context(), id, req.StreamKeyID)
	if err != nil {
		if isFKConstraintError(err) {
			writeErr(w, http.StatusBadRequest, "stream key not found")
			return
		}
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to update candidate key")
		return
	}
	// Hot-apply to every bound live key: the candidate takes ownership at once
	// and the previous owner's worker stops (becoming standby).
	rt.syncRelaysForTarget(id)
	auditSetTarget(r, updated.ID, updated.Name)
	candidateKeyID := int64(0)
	if updated.PreferredStreamKeyID != nil {
		candidateKeyID = *updated.PreferredStreamKeyID
	}
	auditSetDetail(r, map[string]any{"candidate_key_id": candidateKeyID})
	view := rt.relayViewForTarget(context.WithoutCancel(r.Context()), updated)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
}

// handleSetRelayBindingEnabled serves
// PUT /api/v1/relays/{id}/stream-keys/{keyID}: it flips the persistent per-key
// relay switch of an existing binding without touching the target's global
// switch or any other bound key. The change hot-applies to every live bound
// key in one election pass (switching the owner off promotes a standby key).
func (rt *Router) handleSetRelayBindingEnabled(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid relay id")
		return
	}
	keyID, err := strconv.ParseInt(r.PathValue("keyID"), 10, 64)
	if err != nil || keyID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "enabled is required")
		return
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	if _, status, msg := rt.loadRelayOwned(r.Context(), caller, id); status != 0 {
		writeErr(w, status, msg)
		return
	}
	// Non-admin target owners may only switch bindings of their own stream
	// keys; bindings on other users' keys are managed by admins (mirrors the
	// binding-edit policy of handleSetRelayStreamKeys).
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	boundIDs, err := rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	unlock := rt.lockStreamKeys(append(boundIDs, keyID))
	defer unlock()
	// Re-read under the stripes: ownership, bindings or the key itself may have
	// changed while we waited, and a stream key deletion cascades bindings
	// without relayMu.
	if _, status, msg := rt.loadRelayOwned(r.Context(), caller, id); status != 0 {
		writeErr(w, status, msg)
		return
	}
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	boundIDs, err = rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	if err := rt.db.SetRelayBindingEnabled(r.Context(), id, keyID, *req.Enabled); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay is not bound to this stream key")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to update relay binding")
		return
	}
	// Hot-apply to all bound live keys in one election pass.
	rt.syncRelaysForKeys(boundIDs)
	t, err := rt.db.GetRelayTarget(context.WithoutCancel(r.Context()), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	auditSetTarget(r, t.ID, t.Name)
	auditSetDetail(r, map[string]any{"bound_key_id": keyID, "enabled": *req.Enabled})
	view := rt.relayViewForTarget(context.WithoutCancel(r.Context()), t)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
}

// handleSetRelayLiveOverride serves
// PUT /api/v1/stream-keys/{id}/relays/{relayID}/live: it sets (enabled
// true/false) or clears (enabled null, omitted or empty body) the temporary
// per-broadcast relay switch of the key's live session. It never changes the
// persistent binding switch or the target's global switch, and disappears when
// the broadcast ends. The target's global master switch still wins while off.
func (rt *Router) handleSetRelayLiveOverride(w http.ResponseWriter, r *http.Request) {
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
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	t, status, msg := rt.loadRelayOwned(r.Context(), caller, relayID)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	// The temporary switch belongs to the broadcast: non-admins must own the
	// stream key as well as the target, so a target owner cannot mute or force
	// on another user's live session.
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	// Serialise with the ingest lifecycle of this key: its relay session is
	// created and torn down under the key's stripe.
	unlock := rt.lockStreamKey(keyID)
	defer unlock()
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	boundIDs, err := rt.db.ListStreamKeyIDsByRelayTarget(r.Context(), relayID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay")
		return
	}
	bound := false
	for _, id := range boundIDs {
		if id == keyID {
			bound = true
			break
		}
	}
	if !bound {
		writeErr(w, http.StatusNotFound, "relay is not bound to this stream key")
		return
	}
	if !rt.relays.SetLiveOverride(keyID, relayID, req.Enabled) {
		writeErr(w, http.StatusConflict, "stream is not live")
		return
	}
	auditSetTarget(r, t.ID, t.Name)
	var detailEnabled any
	if req.Enabled != nil {
		detailEnabled = *req.Enabled
	}
	auditSetDetail(r, map[string]any{"bound_key_id": keyID, "enabled": detailEnabled})
	view := rt.relayViewForKey(context.WithoutCancel(r.Context()), keyID, t)
	writeJSON(w, http.StatusOK, map[string]any{"relay": view})
}

// broadcastPlanTarget is one per-target choice in a broadcast-plan request.
type broadcastPlanTarget struct {
	RelayID         int64 `json:"relay_id"`
	Enabled         *bool `json:"enabled"`
	RememberDefault bool  `json:"remember_default"`
}

// handleApplyBroadcastPlan serves PUT /api/v1/stream-keys/{id}/broadcast-plan:
// the setup wizard sends the whole per-key decision in one atomic request. For
// each listed target the persistent per-key switch may be updated (remember
// default) and the requested on/off choice becomes a temporary override only
// when it differs from the resulting default: an immediate live override when
// the key is broadcasting, otherwise a stored plan consumed by the next
// broadcast. Targets that are not listed are left untouched.
func (rt *Router) handleApplyBroadcastPlan(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	keyID, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	var req struct {
		Targets []broadcastPlanTarget `json:"targets"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Targets == nil {
		writeErr(w, http.StatusBadRequest, "targets is required")
		return
	}
	if len(req.Targets) > 100 {
		writeErr(w, http.StatusBadRequest, "too many targets (max 100)")
		return
	}
	seen := make(map[int64]struct{}, len(req.Targets))
	entries := make([]db.RelayPlanEntry, 0, len(req.Targets))
	for _, t := range req.Targets {
		if t.RelayID <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid relay_id")
			return
		}
		if t.Enabled == nil {
			writeErr(w, http.StatusBadRequest, "enabled is required for every target")
			return
		}
		if _, dup := seen[t.RelayID]; dup {
			writeErr(w, http.StatusBadRequest, "duplicate relay_id")
			return
		}
		seen[t.RelayID] = struct{}{}
		entries = append(entries, db.RelayPlanEntry{
			RelayID:         t.RelayID,
			Enabled:         *t.Enabled,
			RememberDefault: t.RememberDefault,
		})
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	key, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	// Every listed target must be owned by the caller (admins may manage any)
	// and currently bound to this key.
	for _, e := range entries {
		if _, status, msg := rt.loadRelayOwned(r.Context(), caller, e.RelayID); status != 0 {
			writeErr(w, status, msg)
			return
		}
	}
	boundSet := func() (map[int64]struct{}, error) {
		targets, err := rt.db.ListRelayTargetsByStreamKey(r.Context(), keyID)
		if err != nil {
			return nil, err
		}
		set := make(map[int64]struct{}, len(targets))
		for _, t := range targets {
			set[t.ID] = struct{}{}
		}
		return set, nil
	}
	bound, err := boundSet()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay bindings")
		return
	}
	for _, e := range entries {
		if _, ok := bound[e.RelayID]; !ok {
			writeErr(w, http.StatusNotFound, "relay is not bound to this stream key")
			return
		}
	}
	// Serialise with the ingest lifecycle: whether the key is live, the live
	// overrides and the one-time plan consumption all happen under its stripe.
	unlock := rt.lockStreamKey(keyID)
	defer unlock()
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	if bound, err = boundSet(); err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relay bindings")
		return
	}
	for _, e := range entries {
		if _, ok := bound[e.RelayID]; !ok {
			writeErr(w, http.StatusNotFound, "relay is not bound to this stream key")
			return
		}
	}
	// The key counts as live only when the hub still holds its stream and the
	// relay session is attached. A broadcast that is starting (hub stream
	// registered, session not installed yet) is treated as offline: the plan is
	// stored and consumed by its own onPublishStart, which takes the same key
	// stripe. A broadcast that is ending (session still attached briefly after
	// the hub stream is gone) is treated as offline so the plan applies to the
	// next broadcast instead of a dying session.
	live := rt.hub.FindByStreamKeyID(keyID) != nil && rt.relays.HasSession(keyID)
	applied, err := rt.db.ApplyRelayPlan(r.Context(), keyID, entries, live)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay is not bound to this stream key")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to apply broadcast plan")
		return
	}
	// Remember which persistent defaults changed in the first transaction so
	// the audit stays truthful if the live session disappears below.
	defaultsChanged := make(map[int64]bool, len(applied))
	for _, a := range applied {
		if a.DefaultChanged {
			defaultsChanged[a.RelayID] = true
		}
	}
	if live {
		overrides := make(map[int64]*bool, len(applied))
		for _, a := range applied {
			overrides[a.RelayID] = a.Override
		}
		if !rt.relays.SetLiveOverrides(keyID, overrides) {
			// Either the broadcast ended between the liveness check and the live
			// override update, or the session still had a stale target list (for
			// example a transient load error at start). Refresh the target list
			// and install the switches in one step; only when no live session
			// remains, re-apply the same choices as an offline plan so the
			// temporary switches are kept for the next broadcast instead of being
			// lost (remember_default decisions are already committed).
			cfgs, ok := rt.relayTargetsFor(keyID)
			if !ok {
				// Cannot tell whether the live session can still adopt the plan.
				// Fail closed instead of clearing switches on a live broadcast or
				// silently downgrading this apply to an offline plan; the caller
				// can retry.
				writeErr(w, http.StatusInternalServerError, "failed to load relay targets")
				return
			}
			if !rt.relays.SetLiveOverridesAndTargets(keyID, cfgs, overrides) {
				if rt.relays.HasSession(keyID) && rt.hub.FindByStreamKeyID(keyID) != nil {
					// The session is still live but could not adopt the plan (for
					// example a target vanished from the refreshed list between
					// checks). Leave the live session untouched and report the
					// failure so the caller can retry.
					writeErr(w, http.StatusInternalServerError, "failed to apply live relay switches")
					return
				}
				// No live session remains (the broadcast ended in the meantime):
				// store the same switches as an offline plan for the next broadcast.
				applied, err = rt.db.ApplyRelayPlan(context.WithoutCancel(r.Context()), keyID, entries, false)
				if err != nil {
					writeErr(w, http.StatusInternalServerError, "failed to store broadcast plan")
					return
				}
				live = false
			}
		}
	}
	if !live {
		// Only a parked switch for a replacement publish can exist without an
		// attached session; clear the listed ones so they do not win over the
		// freshly stored offline plan when the next broadcast starts. A session
		// that is still attached after its hub stream left the broadcast is
		// being torn down (its teardown discards its switches), so it must not
		// be mutated here.
		if !rt.relays.HasSession(keyID) {
			listedIDs := make([]int64, 0, len(entries))
			for _, e := range entries {
				listedIDs = append(listedIDs, e.RelayID)
			}
			rt.relays.ClearLiveOverridesFor(keyID, listedIDs)
		}
	}
	// One election pass so the new defaults/overrides and any owner promotion
	// or preemption happen together without duplicate publishes. Same liveness
	// rule as cancel: skip the pass while a dying session is attached after its
	// hub stream is gone, since syncing it could start workers for an ended
	// broadcast or let it preempt another live key sharing the target.
	if rt.hub.FindByStreamKeyID(keyID) != nil || !rt.relays.HasSession(keyID) {
		rt.syncRelaysForKeys([]int64{keyID})
	}
	const auditTargetsLimit = 32
	targetsDetail := make([]any, 0, min(len(applied), auditTargetsLimit))
	defaultsUpdated, overridesCount := 0, 0
	for i, a := range applied {
		if defaultsChanged[a.RelayID] {
			defaultsUpdated++
		}
		if a.Override != nil {
			overridesCount++
		}
		if i < auditTargetsLimit {
			targetsDetail = append(targetsDetail, map[string]any{
				"relay_id":         a.RelayID,
				"enabled":          a.Enabled,
				"default":          a.Default,
				"remember_default": entries[i].RememberDefault,
			})
		}
	}
	detail := map[string]any{
		"live":             live,
		"defaults_updated": defaultsUpdated,
		"overrides":        overridesCount,
		"targets_total":    len(applied),
		"targets":          targetsDetail,
	}
	if len(applied) > auditTargetsLimit {
		detail["targets_truncated"] = true
	}
	auditSetTarget(r, key.ID, key.Title)
	auditSetDetail(r, detail)
	ctx := context.WithoutCancel(r.Context())
	views, err := rt.relayViewsForKeyCtx(ctx, keyID, live, rt.relays.Snapshot(keyID))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relays")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stream_key_id":  keyID,
		"live":           live,
		"broadcast_plan": rt.broadcastPlanSummaryFor(ctx, keyID),
		"relays":         views,
	})
}

// handleCancelBroadcastPlan serves DELETE /api/v1/stream-keys/{id}/broadcast-plan:
// it cancels the stream key's broadcast setup in one action. Every scheduled
// next-broadcast override and every live override of the current broadcast is
// removed, and persistent per-key defaults changed by an earlier broadcast-plan
// apply (remember_default) are restored while they are still unchanged. The
// target's global master switch, bindings, secrets and other keys are never
// touched. Idempotent: succeeds with zero counts when nothing is set.
func (rt *Router) handleCancelBroadcastPlan(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	keyID, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	rt.relayMu.Lock()
	defer rt.relayMu.Unlock()
	if _, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID); status != 0 {
		writeErr(w, status, msg)
		return
	}
	// Serialise with the ingest lifecycle: its publish-start plan consumption
	// and teardown also run under this key's stripe, so a plan cannot be
	// half-consumed while it is being cancelled.
	unlock := rt.lockStreamKey(keyID)
	defer unlock()
	key, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, keyID)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	res, err := rt.db.CancelRelayPlan(r.Context(), keyID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to cancel broadcast plan")
		return
	}
	cleared := res.OverridesCleared
	if n, _ := rt.relays.ClearLiveOverrides(keyID); n > 0 {
		cleared += n
	}
	changed := cleared > 0 || res.DefaultsRestored > 0
	// Only reconcile against a broadcast the hub still holds. A relay session
	// that is still attached after its stream left the hub (kick, disconnect,
	// replacement publish teardown) is being torn down by onPublishEnd; syncing
	// it would start workers for an ended broadcast or let that dying session
	// preempt another live key sharing the target, and its teardown re-elects
	// immediately anyway. Scheduled plan rows consumed at publish start already
	// bind to a starting broadcast whose stream is registered in the hub.
	// Nothing changed (idempotent repeat): no election pass is needed either.
	liveInHub := rt.hub.FindByStreamKeyID(keyID) != nil
	if liveInHub && changed {
		// One election pass so every target whose effective switch changed
		// (through a cleared override or a restored default) stops, starts or
		// promotes together without duplicate publishes.
		rt.syncRelaysForKeys([]int64{keyID})
	}
	// Same liveness rule as the apply endpoint: a broadcast that is starting
	// (hub stream registered, relay session not installed yet) counts as
	// offline and its stale plan rows are gone for good; a broadcast that is
	// ending has already lost its session's overrides with the session.
	live := liveInHub && rt.relays.HasSession(keyID)
	auditSetTarget(r, key.ID, key.Title)
	detail := map[string]any{
		"live":              live,
		"overrides_cleared": cleared,
		"defaults_restored": res.DefaultsRestored,
	}
	if !changed {
		detail["noop"] = true
	}
	auditSetDetail(r, detail)
	// Report runtime state only for a live session; a dying session's workers
	// must not appear as this key's relay state when live is false.
	var runtimes []rtmp.RelayRuntime
	if live {
		runtimes = rt.relays.Snapshot(keyID)
	}
	ctx := context.WithoutCancel(r.Context())
	views, err := rt.relayViewsForKeyCtx(ctx, keyID, live, runtimes)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load relays")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stream_key_id":     keyID,
		"live":              live,
		"overrides_cleared": cleared,
		"defaults_restored": res.DefaultsRestored,
		// Every scheduled override, live override and revertible default is
		// gone after a successful cancel, so the authoritative summary is zero.
		"broadcast_plan": db.BroadcastPlanSummary{},
		"relays":         views,
	})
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
	auditSetTarget(r, t.ID, t.Name)
	restarted := false
	if t.IsEnabled {
		restarted = rt.relays.RestartTarget(t.ID)
	}
	auditSetDetail(r, map[string]any{"restarted": restarted})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarted": restarted})
}
