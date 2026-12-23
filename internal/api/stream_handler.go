package api

import (
	"net/http"
	"strconv"

	"rtmp-relay/internal/auth"
)

func (rt *Router) handleListStreams(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	views := rt.buildStreamViews(r.Context(), caller, true)
	if views == nil {
		views = []StreamView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"streams": views})
}

func (rt *Router) handleKickStream(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		writeErr(w, http.StatusBadRequest, "invalid stream id")
		return
	}
	stream := rt.hub.FindByID(id)
	if stream == nil {
		writeErr(w, http.StatusNotFound, "stream not found")
		return
	}
	if !auth.IsAdmin(caller) && stream.Info.UserID != caller.ID {
		writeErr(w, http.StatusNotFound, "stream not found")
		return
	}
	// Mark first so the ingest lifecycle knows this disconnect was requested by
	// the operator and suppresses the ingest.disconnected alert. Unregister
	// immediately so a stream in the ingest grace period (whose publisher
	// handler has already exited) is finalized right away instead of lingering
	// until its grace timer fires.
	stream.MarkIntentionalStop()
	stream.Kick()
	rt.hub.Unregister(stream)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
