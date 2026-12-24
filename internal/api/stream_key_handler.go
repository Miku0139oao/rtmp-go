package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
)

var (
	appNameRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)
	streamKeyRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{4,64}$`)
)

func validateAppName(app string) string {
	if !appNameRe.MatchString(app) {
		return "app_name must be 1-32 characters using letters, digits, '_', '.' or '-'"
	}
	return ""
}

func validateStreamKey(key string) string {
	if !streamKeyRe.MatchString(key) {
		return "stream_key must be 4-64 characters using letters, digits, '_', '.' or '-'"
	}
	return ""
}

func validateTitle(title string) string {
	if utf8.RuneCountInString(title) > 200 {
		return "title must be at most 200 characters"
	}
	return ""
}

func generateStreamKey() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "sk_" + hex.EncodeToString(b), nil
}

// loadStreamKeyOwned loads a stream key and enforces owner-or-admin access.
// Non-owned keys are reported as 404 so their existence is not leaked.
func (rt *Router) loadStreamKeyOwned(ctx context.Context, caller *db.User, id int64) (*db.StreamKey, int, string) {
	k, err := rt.db.GetStreamKey(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, http.StatusNotFound, "stream key not found"
		}
		return nil, http.StatusInternalServerError, "failed to load stream key"
	}
	if !auth.IsAdmin(caller) && k.UserID != caller.ID {
		return nil, http.StatusNotFound, "stream key not found"
	}
	return k, 0, ""
}

// annotateBroadcastPlan fills the broadcast_plan summary of the given stream
// key views: scheduled next-broadcast overrides and revertible persistent
// defaults come from the database, live overrides from the key's live relay
// session. A lookup failure leaves zero counts (the plan actions report their
// own errors) and never fails the caller's request.
func (rt *Router) annotateBroadcastPlan(ctx context.Context, keys []db.StreamKey) {
	counts, err := rt.db.ListRelayPlanCounts(ctx)
	if err != nil {
		log.Printf("api: relay plan counts: %v", err)
	}
	for i := range keys {
		c := counts[keys[i].ID]
		summary := db.BroadcastPlanSummary{
			PendingOverrides:   c.PendingOverrides,
			RevertibleDefaults: c.RevertibleDefaults,
		}
		if rt.relays != nil {
			summary.LiveOverrides = len(rt.relays.LiveOverrides(keys[i].ID))
		}
		keys[i].BroadcastPlan = summary
	}
}

// broadcastPlanSummaryFor returns the broadcast_plan summary of one stream
// key: scheduled next-broadcast overrides and revertible persistent defaults
// from the database, live overrides from the key's live relay session (or
// switches parked for its replacement publish). A lookup failure logs and
// reports zero counts instead of failing the caller.
func (rt *Router) broadcastPlanSummaryFor(ctx context.Context, keyID int64) db.BroadcastPlanSummary {
	counts, err := rt.db.GetRelayPlanCounts(ctx, keyID)
	if err != nil {
		log.Printf("api: relay plan counts for stream key %d: %v", keyID, err)
	}
	summary := db.BroadcastPlanSummary{
		PendingOverrides:   counts.PendingOverrides,
		RevertibleDefaults: counts.RevertibleDefaults,
	}
	if rt.relays != nil {
		summary.LiveOverrides = len(rt.relays.LiveOverrides(keyID))
	}
	return summary
}

func (rt *Router) streamKeyView(ctx context.Context, k *db.StreamKey) *db.StreamKey {
	cp := *k
	cp.IsLive = rt.hub.FindByStreamKeyID(cp.ID) != nil
	views := []db.StreamKey{cp}
	rt.annotateBroadcastPlan(ctx, views)
	return &views[0]
}

func (rt *Router) handleListStreamKeys(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	var owner *int64
	if !auth.IsAdmin(caller) {
		id := caller.ID
		owner = &id
	}
	keys, err := rt.db.ListStreamKeys(r.Context(), owner)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to list stream keys")
		return
	}
	if keys == nil {
		keys = []db.StreamKey{}
	}
	for i := range keys {
		keys[i].IsLive = rt.hub.FindByStreamKeyID(keys[i].ID) != nil
	}
	rt.annotateBroadcastPlan(r.Context(), keys)
	writeJSON(w, http.StatusOK, map[string]any{"stream_keys": keys})
}

func (rt *Router) handleCreateStreamKey(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	var req struct {
		AppName       *string `json:"app_name"`
		StreamKey     *string `json:"stream_key"`
		Title         *string `json:"title"`
		IsEnabled     *bool   `json:"is_enabled"`
		RecordEnabled *bool   `json:"record_enabled"`
		UserID        *int64  `json:"user_id"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	appName := "live"
	if req.AppName != nil {
		appName = db.NormalizeApp(*req.AppName)
		if appName == "" {
			appName = "live"
		}
	}
	if msg := validateAppName(appName); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	title := ""
	if req.Title != nil {
		title = strings.TrimSpace(*req.Title)
		if msg := validateTitle(title); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
	}
	enabled := true
	if req.IsEnabled != nil {
		enabled = *req.IsEnabled
	}
	recordEnabled := true
	if req.RecordEnabled != nil {
		recordEnabled = *req.RecordEnabled
	}
	ownerID := caller.ID
	if auth.IsAdmin(caller) && req.UserID != nil && *req.UserID > 0 {
		owner, err := rt.db.GetUserByID(r.Context(), *req.UserID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeErr(w, http.StatusBadRequest, "owner user not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, "failed to load owner")
			return
		}
		ownerID = owner.ID
	}

	key := ""
	if req.StreamKey != nil {
		key = strings.TrimSpace(*req.StreamKey)
		if key != "" {
			if msg := validateStreamKey(key); msg != "" {
				writeErr(w, http.StatusBadRequest, msg)
				return
			}
		}
	}

	var created *db.StreamKey
	var err error
	if key == "" {
		for attempt := 0; attempt < 4; attempt++ {
			gen, gerr := generateStreamKey()
			if gerr != nil {
				writeErr(w, http.StatusInternalServerError, "failed to generate stream key")
				return
			}
			created, err = rt.db.CreateStreamKey(r.Context(), ownerID, appName, gen, title, enabled, recordEnabled)
			if err == nil {
				break
			}
			if !errors.Is(err, db.ErrConflict) {
				break
			}
		}
	} else {
		created, err = rt.db.CreateStreamKey(r.Context(), ownerID, appName, key, title, enabled, recordEnabled)
	}
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			writeErr(w, http.StatusConflict, "stream_key already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to create stream key")
		return
	}
	auditSetTarget(r, created.ID, created.Title)
	auditSetDetail(r, map[string]any{
		"app_name":       created.AppName,
		"owner":          created.Username,
		"is_enabled":     created.IsEnabled,
		"record_enabled": created.RecordEnabled,
	})
	writeJSON(w, http.StatusCreated, map[string]any{"stream_key": rt.streamKeyView(r.Context(), created)})
}

func (rt *Router) handleUpdateStreamKey(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	// Serialise read-modify-write for this key so concurrent edits (for
	// example a title change racing with a disable toggle) cannot revert each
	// other by writing back a stale full row.
	unlock := rt.lockStreamKey(id)
	defer unlock()
	k, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, id)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	var req struct {
		AppName       *string `json:"app_name"`
		StreamKey     *string `json:"stream_key"`
		Title         *string `json:"title"`
		IsEnabled     *bool   `json:"is_enabled"`
		RecordEnabled *bool   `json:"record_enabled"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	oldApp, oldKey := k.AppName, k.StreamKey
	oldRecord := k.RecordEnabled
	if req.AppName != nil {
		app := db.NormalizeApp(*req.AppName)
		if msg := validateAppName(app); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		k.AppName = app
	}
	if req.StreamKey != nil {
		key := strings.TrimSpace(*req.StreamKey)
		if msg := validateStreamKey(key); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		k.StreamKey = key
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if msg := validateTitle(title); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		k.Title = title
	}
	if req.IsEnabled != nil {
		k.IsEnabled = *req.IsEnabled
	}
	if req.RecordEnabled != nil {
		k.RecordEnabled = *req.RecordEnabled
	}
	updated, err := rt.db.UpdateStreamKey(r.Context(), k)
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			writeErr(w, http.StatusConflict, "stream_key already exists")
			return
		}
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "stream key not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to update stream key")
		return
	}
	// Disabling the key or changing its publish path disconnects a live publisher.
	if !updated.IsEnabled || updated.AppName != oldApp || updated.StreamKey != oldKey {
		rt.hub.KickStreamKey(updated.ID)
	}
	// Toggling the per-key recording switch applies to a live broadcast at once
	// (the global RECORD_ENABLED master switch still wins inside the recorder;
	// Stop/Start never block on disk I/O while this handler holds the key lock).
	if updated.RecordEnabled != oldRecord {
		if stream := rt.hub.FindByStreamKeyID(updated.ID); stream != nil && rt.recorder != nil {
			if updated.RecordEnabled {
				rt.recorder.Start(stream)
			} else {
				rt.recorder.Stop(stream)
			}
		}
	}
	fields := make([]string, 0, 5)
	regenerated := req.StreamKey != nil && updated.StreamKey != oldKey
	if req.AppName != nil && updated.AppName != oldApp {
		fields = append(fields, "app_name")
	}
	if req.Title != nil {
		fields = append(fields, "title")
	}
	if req.IsEnabled != nil {
		fields = append(fields, "is_enabled")
	}
	if req.RecordEnabled != nil {
		fields = append(fields, "record_enabled")
	}
	if regenerated {
		fields = append(fields, "regenerated")
		auditSetAction(r, "stream_key.regenerate")
	}
	auditSetTarget(r, updated.ID, updated.Title)
	auditSetDetail(r, map[string]any{"fields": fields})
	writeJSON(w, http.StatusOK, map[string]any{"stream_key": rt.streamKeyView(r.Context(), updated)})
}

func (rt *Router) handleDeleteStreamKey(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid stream key id")
		return
	}
	unlock := rt.lockStreamKey(id)
	defer unlock()
	k, status, msg := rt.loadStreamKeyOwned(r.Context(), caller, id)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	auditSetTarget(r, k.ID, k.Title)
	// Kick a live publisher first; its cleanup stops the relay session. The
	// stream is unregistered synchronously so the row and UI reflect it at once.
	rt.hub.KickStreamKey(id)
	if err := rt.db.DeleteStreamKey(r.Context(), id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "stream key not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to delete stream key")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
