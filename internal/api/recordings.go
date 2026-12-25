package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/recordupload"
)

// RecordingUploadView is the API representation of one finalized local
// recording file tracked for cloud upload. RemotePath is only populated for
// admins; stream key identity fields are snapshots taken when the recording
// was finalized so history survives stream key deletion.
type RecordingUploadView struct {
	ID             int64      `json:"id"`
	StreamKeyID    int64      `json:"stream_key_id"`
	StreamKeyTitle string     `json:"stream_key_title"`
	AppName        string     `json:"app_name"`
	Username       string     `json:"username"`
	Filename       string     `json:"filename"`
	SizeBytes      int64      `json:"size_bytes"`
	StartedAt      time.Time  `json:"started_at"`
	EndedAt        time.Time  `json:"ended_at"`
	State          string     `json:"state"`
	RemotePath     string     `json:"remote_path,omitempty"`
	Error          string     `json:"error,omitempty"`
	Attempts       int        `json:"attempts"`
	UploadedAt     *time.Time `json:"uploaded_at,omitempty"`
	LocalDeleted   bool       `json:"local_deleted"`
	CreatedAt      time.Time  `json:"created_at"`
}

func recordingUploadView(row *db.RecordingUpload, includeRemote bool) RecordingUploadView {
	v := RecordingUploadView{
		ID:             row.ID,
		StreamKeyID:    row.StreamKeyID,
		StreamKeyTitle: row.StreamKeyTitle,
		AppName:        row.AppName,
		Username:       row.Username,
		Filename:       row.Filename,
		SizeBytes:      row.SizeBytes,
		StartedAt:      row.StartedAt,
		EndedAt:        row.EndedAt,
		State:          row.State,
		Error:          row.Error,
		Attempts:       row.Attempts,
		UploadedAt:     row.UploadedAt,
		LocalDeleted:   row.LocalDeleted,
		CreatedAt:      row.CreatedAt,
	}
	if includeRemote {
		v.RemotePath = row.RemotePath
	}
	return v
}

var validRecordingUploadStates = map[string]bool{
	db.RecordingUploadPending:   true,
	db.RecordingUploadUploading: true,
	db.RecordingUploadUploaded:  true,
	db.RecordingUploadFailed:    true,
}

// handleListRecordings lists cloud recording uploads. Admins see every row
// (including the rclone destination); normal users only see rows for their own
// stream keys and never receive the configured remote path.
func (rt *Router) handleListRecordings(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	if caller == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	q := r.URL.Query()
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			writeErr(w, http.StatusBadRequest, "limit must be between 1 and 200")
			return
		}
		limit = n
	}
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, "offset must be a non-negative integer")
			return
		}
		offset = n
	}
	state := strings.TrimSpace(q.Get("state"))
	if state != "" && !validRecordingUploadStates[state] {
		writeErr(w, http.StatusBadRequest, "state must be one of pending, uploading, uploaded, failed")
		return
	}
	isAdmin := auth.IsAdmin(caller)
	ownerID := caller.ID
	if isAdmin {
		ownerID = 0
	}
	rows, total, err := rt.db.ListRecordingUploads(r.Context(), db.RecordingUploadQuery{
		OwnerID: ownerID,
		State:   state,
		Limit:   limit,
		Offset:  offset,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to list recordings")
		return
	}
	counts, err := rt.db.RecordingUploadCounts(r.Context(), ownerID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to list recordings")
		return
	}
	views := make([]RecordingUploadView, 0, len(rows))
	for i := range rows {
		views = append(views, recordingUploadView(&rows[i], isAdmin))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"recordings": views,
		"total":      total,
		"limit":      limit,
		"offset":     offset,
		"counts":     counts,
	})
}

// handleRetryRecording re-queues a failed cloud upload whose local file is
// still present. Only the stream key owner or an admin may retry it.
func (rt *Router) handleRetryRecording(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	if caller == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid recording id")
		return
	}
	row, err := rt.db.GetRecordingUpload(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "recording not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load recording")
		return
	}
	isAdmin := auth.IsAdmin(caller)
	// Ownership uses the owner snapshotted at finalization, so deleting the
	// stream key does not hide or hand over its recording history.
	if !isAdmin && (row.UserID == 0 || row.UserID != caller.ID) {
		// Do not reveal that another user's recording id exists.
		writeErr(w, http.StatusNotFound, "recording not found")
		return
	}
	rt.recordingMu.RLock()
	uploads := rt.uploadsManager()
	if uploads == nil || !uploads.Enabled() {
		rt.recordingMu.RUnlock()
		writeErr(w, http.StatusConflict, "cloud recording is not enabled")
		return
	}
	updated, err := uploads.Retry(r.Context(), id)
	rt.recordingMu.RUnlock()
	switch {
	case err == nil:
	case errors.Is(err, recordupload.ErrNotRetryable):
		writeErr(w, http.StatusConflict, "only failed uploads can be retried")
		return
	case errors.Is(err, recordupload.ErrLocalMissing):
		writeErr(w, http.StatusConflict, "local recording file is missing")
		return
	case errors.Is(err, recordupload.ErrDisabled):
		writeErr(w, http.StatusConflict, "cloud recording is not enabled")
		return
	case errors.Is(err, db.ErrNotFound):
		writeErr(w, http.StatusNotFound, "recording not found")
		return
	default:
		writeErr(w, http.StatusInternalServerError, "failed to retry recording upload")
		return
	}
	auditSetTarget(r, updated.ID, updated.Filename)
	auditSetDetail(r, map[string]any{
		"filename":          updated.Filename,
		"previous_attempts": row.Attempts,
		"state":             updated.State,
	})
	writeJSON(w, http.StatusOK, map[string]any{"recording": recordingUploadView(updated, isAdmin)})
}
