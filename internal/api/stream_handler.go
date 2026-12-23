package api

import (
	"net/http"
	"strconv"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/rtmp"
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
	if !auth.IsAdmin(caller) && stream.Info().UserID != caller.ID {
		writeErr(w, http.StatusNotFound, "stream not found")
		return
	}
	rt.kickStream(stream)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// kickStream atomically removes s from the hub and closes its publisher
// connection. It holds the stream key lock across the removal and, for a
// stream in the ingest grace state (whose publisher handler has already
// exited), the synchronous relay and one-time-secret finalization, so a
// reconnect cannot start a new broadcast on the same key with the kicked
// broadcast's one-time secrets.
func (rt *Router) kickStream(s *rtmp.Stream) {
	if s == nil {
		return
	}
	unlock := rt.lockStreamKey(s.Info().StreamKeyID)
	defer unlock()
	wasGrace, finalize := rt.hub.KickStream(s)
	if !wasGrace {
		// Live stream: the publisher handler reports the end via OnPublishEnd
		// once its connection closes.
		return
	}
	if rt.graceFinalize != nil {
		rt.graceFinalize.FinalizeKickedStream(s)
		return
	}
	if finalize != nil {
		finalize(s)
	}
}
