package api

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
)

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,32}$`)

func validateUsername(s string) string {
	if !usernameRe.MatchString(s) {
		return "username must be 3-32 characters using letters, digits, '_', '.' or '-'"
	}
	return ""
}

func validatePassword(s string) string {
	if utf8.RuneCountInString(s) < 8 {
		return "password must be at least 8 characters"
	}
	if len(s) > 72 {
		return "password must be at most 72 bytes"
	}
	return ""
}

func validRole(s string) bool { return s == db.RoleAdmin || s == db.RoleUser }

func (rt *Router) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := rt.db.ListUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to list users")
		return
	}
	if users == nil {
		users = []db.User{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (rt *Router) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if msg := validateUsername(req.Username); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if msg := validatePassword(req.Password); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if req.Role == "" {
		req.Role = db.RoleUser
	}
	if !validRole(req.Role) {
		writeErr(w, http.StatusBadRequest, "role must be 'admin' or 'user'")
		return
	}
	if !rt.acquireBcrypt(r.Context()) {
		writeErr(w, http.StatusServiceUnavailable, "server busy, try again")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	rt.releaseBcrypt()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to hash password")
		return
	}
	u, err := rt.db.CreateUser(r.Context(), req.Username, hash, req.Role)
	if err == nil {
		auditSetTarget(r, u.ID, u.Username)
		auditSetDetail(r, map[string]any{"role": u.Role})
	}
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			writeErr(w, http.StatusConflict, "username already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to create user")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

func (rt *Router) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var req struct {
		Username *string `json:"username"`
		Password *string `json:"password"`
		Role     *string `json:"role"`
		IsActive *bool   `json:"is_active"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	// Validate and hash before touching the database: bcrypt is deliberately
	// slow and must not run while holding a transaction or a stale row copy.
	patch := db.UserPatch{IsActive: req.IsActive}
	if req.Username != nil {
		name := strings.TrimSpace(*req.Username)
		if msg := validateUsername(name); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		patch.Username = &name
	}
	if req.Role != nil {
		if !validRole(*req.Role) {
			writeErr(w, http.StatusBadRequest, "role must be 'admin' or 'user'")
			return
		}
		patch.Role = req.Role
	}
	if req.Password != nil {
		if msg := validatePassword(*req.Password); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		if !rt.acquireBcrypt(r.Context()) {
			writeErr(w, http.StatusServiceUnavailable, "server busy, try again")
			return
		}
		hash, err := auth.HashPassword(*req.Password)
		rt.releaseBcrypt()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to hash password")
			return
		}
		patch.PasswordHash = &hash
	}

	updated, err := rt.db.UpdateUserAtomic(r.Context(), id, caller.ID, patch)
	if err == nil {
		fields := make([]string, 0, 4)
		if patch.Username != nil {
			fields = append(fields, "username")
		}
		if patch.PasswordHash != nil {
			fields = append(fields, "password")
			auditSetAction(r, "user.password_reset")
		}
		if patch.Role != nil {
			fields = append(fields, "role")
		}
		if patch.IsActive != nil {
			fields = append(fields, "is_active")
		}
		auditSetTarget(r, updated.ID, updated.Username)
		detail := map[string]any{"fields": fields}
		if patch.Role != nil {
			detail["role"] = updated.Role
		}
		if patch.IsActive != nil {
			detail["is_active"] = updated.IsActive
		}
		auditSetDetail(r, detail)
	}
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeErr(w, http.StatusNotFound, "user not found")
		case errors.Is(err, db.ErrConflict):
			writeErr(w, http.StatusConflict, "username already exists")
		case errors.Is(err, db.ErrSelfLockout):
			writeErr(w, http.StatusBadRequest, "you cannot deactivate or demote your own account")
		case errors.Is(err, db.ErrLastAdmin):
			writeErr(w, http.StatusBadRequest, "cannot remove the last active admin")
		default:
			writeErr(w, http.StatusInternalServerError, "failed to update user")
		}
		return
	}
	if patch.Role != nil || patch.IsActive != nil || patch.PasswordHash != nil {
		// Role changes, (de)activation and password resets must take effect on
		// open WebSocket sessions immediately; password resets and deactivation
		// also end live streams/relays.
		if !updated.IsActive {
			rt.hub.KickUser(id)
		}
		rt.ws.closeUser(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": updated})
}

func (rt *Router) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid user id")
		return
	}
	if target, terr := rt.db.GetUserByID(r.Context(), id); terr == nil {
		auditSetTarget(r, target.ID, target.Username)
	}
	if id == caller.ID {
		writeErr(w, http.StatusBadRequest, "you cannot delete your own account")
		return
	}
	// Deleting the user cascades their stream keys, shared relay targets and
	// all bindings. Serialise with relay/binding mutations and the ingest
	// lifecycle (relayMu -> key stripes, the same order as the relay handlers)
	// so bindings cannot change under us, then push fresh (now missing) relay
	// lists to every affected key: other users' live streams may have relay
	// workers bound to a target owned by the deleted user.
	rt.relayMu.Lock()
	affected, err := rt.db.ListStreamKeyIDsAffectedByUserDelete(r.Context(), id)
	if err != nil {
		rt.relayMu.Unlock()
		writeErr(w, http.StatusInternalServerError, "failed to delete user")
		return
	}
	unlockKeys := rt.lockStreamKeys(affected)
	err = rt.db.DeleteUserAtomic(r.Context(), id)
	if err != nil {
		unlockKeys()
		rt.relayMu.Unlock()
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeErr(w, http.StatusNotFound, "user not found")
		case errors.Is(err, db.ErrLastAdmin):
			writeErr(w, http.StatusBadRequest, "cannot remove the last active admin")
		default:
			writeErr(w, http.StatusInternalServerError, "failed to delete user")
		}
		return
	}
	rt.syncRelaysForKeys(affected)
	unlockKeys()
	rt.relayMu.Unlock()
	// The row and its stream keys/relays are gone; cut any live streams and
	// WebSocket sessions the user still has open.
	rt.hub.KickUser(id)
	rt.ws.closeUser(id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
