package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"rtmp-relay/internal/recordupload"
	"rtmp-relay/internal/recsettings"
)

const (
	rcloneStatusTimeout = 3 * time.Second
	rcloneTestTimeout   = 45 * time.Second
	rollbackDBTimeout   = 5 * time.Second
)

// RecordingSettingsStatus is the observed host state around the configured
// recording/rclone settings (admin-only).
type RecordingSettingsStatus struct {
	RcloneBin            string `json:"rclone_bin"`
	RcloneAvailable      bool   `json:"rclone_available"`
	RcloneVersion        string `json:"rclone_version,omitempty"`
	RcloneError          string `json:"rclone_error,omitempty"`
	RcloneConfig         string `json:"rclone_config"`
	RcloneConfigExists   bool   `json:"rclone_config_exists"`
	RcloneConfigWritable bool   `json:"rclone_config_writable"`
	RecordDir            string `json:"record_dir"`
	RecordingActive      bool   `json:"recording_active"`
	CloudActive          bool   `json:"cloud_active"`
}

// RecordingSettingsView is returned by GET/PUT /api/v1/recordings/settings.
type RecordingSettingsView struct {
	Settings  recsettings.Settings    `json:"settings"`
	Defaults  recsettings.Settings    `json:"defaults"`
	Overrides recsettings.Overrides   `json:"overrides"`
	UpdatedAt *time.Time              `json:"updated_at,omitempty"`
	Status    RecordingSettingsStatus `json:"status"`
	// Adjusted is true when the effective settings had to be clamped or fell
	// back to sanitized environment defaults (for example an invalid stored
	// override, or cloud upload configured while recording is disabled).
	Adjusted bool `json:"adjusted,omitempty"`
}

// recordingSettingsStatus inspects the configured rclone binary/config path
// and the live recorder/uploader state.
func (rt *Router) recordingSettingsStatus(s recsettings.Settings) RecordingSettingsStatus {
	st := RecordingSettingsStatus{RcloneBin: s.RcloneBin, RcloneConfig: s.RcloneConfig}
	if rt.recorder != nil {
		st.RecordDir = rt.recorder.Dir()
		st.RecordingActive = rt.recorder.Enabled()
	}
	if u := rt.uploadsManager(); u != nil {
		st.CloudActive = u.Enabled()
	}
	if s.RcloneConfig != "" {
		if info, err := os.Stat(s.RcloneConfig); err == nil && info.Mode().IsRegular() {
			st.RcloneConfigExists = true
		}
		st.RcloneConfigWritable = rcloneConfigWritable(s.RcloneConfig)
	}
	if _, err := exec.LookPath(s.RcloneBin); err != nil {
		st.RcloneError = "rclone binary not found"
		return st
	}
	ctx, cancel := context.WithTimeout(context.Background(), rcloneStatusTimeout)
	defer cancel()
	ver, err := recordupload.Version(ctx, s.RcloneBin)
	if err != nil {
		st.RcloneError = recordupload.SanitizeMessage(err.Error(), s.CloudRemote, s.RcloneConfig, s.RcloneBin, "")
		return st
	}
	st.RcloneAvailable = true
	st.RcloneVersion = ver
	return st
}

// rcloneConfigWritable is a best-effort permission check for the status
// display; the actual write reports real errors.
func rcloneConfigWritable(path string) bool {
	if err := recordupload.ValidateRcloneConfigPath(path); err != nil {
		return false
	}
	clean := filepath.Clean(strings.TrimSpace(path))
	if info, err := os.Stat(clean); err == nil {
		if !info.Mode().IsRegular() {
			return false
		}
		return info.Mode().Perm()&0o200 != 0
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	dirInfo, err := os.Stat(filepath.Dir(clean))
	if err != nil || !dirInfo.IsDir() {
		return false
	}
	return dirInfo.Mode().Perm()&0o200 != 0
}

// buildRecordingSettingsView assembles the API view from stored overrides
// using the same resolution rules as startup (recsettings.Resolve).
func (rt *Router) buildRecordingSettingsView(defaults recsettings.Defaults, ov recsettings.Overrides, updatedAt *time.Time, adjusted bool) RecordingSettingsView {
	s, resAdjust := recsettings.Resolve(defaults, ov)
	defaultsEff, _ := recsettings.Resolve(defaults, recsettings.Overrides{})
	return RecordingSettingsView{
		Settings:  s,
		Defaults:  defaultsEff,
		Overrides: ov,
		UpdatedAt: updatedAt,
		Status:    rt.recordingSettingsStatus(s),
		Adjusted:  adjusted || resAdjust,
	}
}

// handleGetRecordingSettings returns the effective recording/cloud settings
// (environment defaults merged with stored WebUI overrides) plus host status.
// Admin only.
func (rt *Router) handleGetRecordingSettings(w http.ResponseWriter, r *http.Request) {
	if rt.recordingRuntime == nil || rt.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "recording settings are unavailable")
		return
	}
	rt.recordingMu.RLock()
	defer rt.recordingMu.RUnlock()
	defaults := rt.recordingRuntime.Defaults()
	ov, found, updatedAt, err := rt.db.GetRecordingSettingsOverride(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load recording settings")
		return
	}
	var ts *time.Time
	if found {
		t := updatedAt
		ts = &t
	}
	writeJSON(w, http.StatusOK, rt.buildRecordingSettingsView(defaults, ov, ts, false))
}

// handleUpdateRecordingSettings validates and applies admin-supplied
// recording/cloud overrides at runtime (no restart) and persists them. Fields
// omitted or null inherit the environment value; an empty overrides object
// resets everything to the environment defaults.
func (rt *Router) handleUpdateRecordingSettings(w http.ResponseWriter, r *http.Request) {
	if rt.recordingRuntime == nil || rt.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "recording settings are unavailable")
		return
	}
	if msg := requireSameOrigin(r, false); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	var req struct {
		Overrides *recsettings.Overrides `json:"overrides"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Overrides == nil {
		writeErr(w, http.StatusBadRequest, "overrides object is required (send {} to reset to environment defaults)")
		return
	}
	if req.Overrides.RcloneConfig != nil {
		if err := recsettings.ValidateRcloneConfigRaw(*req.Overrides.RcloneConfig); err != nil {
			writeErr(w, http.StatusBadRequest, "rclone_config: "+err.Error())
			return
		}
	}
	ov := req.Overrides.Normalized()

	rt.recordingMu.Lock()
	defer rt.recordingMu.Unlock()

	defaults := rt.recordingRuntime.Defaults()
	s := recsettings.Effective(defaults, ov)
	if s.CloudEnabled && !s.Enabled {
		if ov.CloudEnabled != nil && *ov.CloudEnabled {
			writeErr(w, http.StatusBadRequest, "cloud upload requires recording to be enabled")
			return
		}
		// Cloud upload inherited from the environment is inert while
		// recording is disabled; resolved views show it as disabled too.
		s.CloudEnabled = false
	}
	if err := recsettings.Validate(s); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	prevOv, _, _, err := rt.db.GetRecordingSettingsOverride(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load recording settings")
		return
	}
	prevSettings, _ := recsettings.Resolve(defaults, prevOv)
	updatedAt, err := rt.db.SaveRecordingSettingsOverride(r.Context(), ov)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to save recording settings")
		return
	}
	if err := rt.recordingRuntime.Apply(s); err != nil {
		// Restore the previous persisted overrides and runtime when the
		// runtime rejects the new settings. Use a detached context so a client
		// disconnect cannot skip the rollback.
		rctx, cancel := context.WithTimeout(context.Background(), rollbackDBTimeout)
		_, _ = rt.db.SaveRecordingSettingsOverride(rctx, prevOv)
		cancel()
		_ = rt.recordingRuntime.Apply(prevSettings)
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	auditSetTargetRef(r, "settings", "recording settings")
	auditSetDetail(r, map[string]any{
		"fields":        ov.Fields(),
		"enabled":       s.Enabled,
		"cloud_enabled": s.CloudEnabled,
		"max_attempts":  s.MaxAttempts,
		"keep_local":    s.KeepLocal,
	})
	ts := updatedAt
	defaultsEff, _ := recsettings.Resolve(defaults, recsettings.Overrides{})
	_, adjusted := recsettings.Resolve(defaults, ov)
	writeJSON(w, http.StatusOK, RecordingSettingsView{
		Settings:  s,
		Defaults:  defaultsEff,
		Overrides: ov,
		UpdatedAt: &ts,
		Status:    rt.recordingSettingsStatus(s),
		Adjusted:  adjusted,
	})
}

// handleTestRecordingDestination runs "rclone mkdir" against the configured
// (saved) destination to verify the binary, config and credentials work.
// Admin only.
func (rt *Router) handleTestRecordingDestination(w http.ResponseWriter, r *http.Request) {
	if rt.recordingRuntime == nil || rt.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "recording settings are unavailable")
		return
	}
	if msg := requireSameOrigin(r, false); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	rt.recordingMu.RLock()
	defaults := rt.recordingRuntime.Defaults()
	ov, _, _, err := rt.db.GetRecordingSettingsOverride(r.Context())
	rt.recordingMu.RUnlock()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load recording settings")
		return
	}
	s, _ := recsettings.Resolve(defaults, ov)
	if strings.TrimSpace(s.CloudRemote) == "" {
		writeErr(w, http.StatusBadRequest, "cloud remote is not configured")
		return
	}
	if err := recsettings.ValidateRemote(s.CloudRemote); err != nil {
		writeErr(w, http.StatusBadRequest, "cloud_remote: "+err.Error())
		return
	}
	auditSetTargetRef(r, "settings", "recording destination")
	ctx, cancel := context.WithTimeout(r.Context(), rcloneTestTimeout)
	defer cancel()
	msg, cerr := recordupload.CheckDestination(ctx, s.CloudRemote, s.RcloneBin, s.RcloneConfig, s.BWLimit)
	if cerr != nil {
		auditSetFailure(r)
		auditSetDetail(r, map[string]any{"ok": false})
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": cerr.Error()})
		return
	}
	auditSetDetail(r, map[string]any{"ok": true})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

// handleWriteRcloneConfig writes admin-supplied rclone configuration content
// to the configured rclone config path (write-only; the content is never
// returned by the API). Admin only.
func (rt *Router) handleWriteRcloneConfig(w http.ResponseWriter, r *http.Request) {
	if rt.recordingRuntime == nil || rt.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "recording settings are unavailable")
		return
	}
	if msg := requireSameOrigin(r, false); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	var req struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Hold the recording settings write lock across the read and the write so
	// this overwrite cannot race the setup wizard's read-modify-write of the
	// same config file.
	rt.recordingMu.Lock()
	defer rt.recordingMu.Unlock()
	defaults := rt.recordingRuntime.Defaults()
	ov, _, _, err := rt.db.GetRecordingSettingsOverride(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load recording settings")
		return
	}
	s, _ := recsettings.Resolve(defaults, ov)
	path := strings.TrimSpace(s.RcloneConfig)
	if path == "" {
		writeErr(w, http.StatusBadRequest, "rclone config path is not set")
		return
	}
	if err := recordupload.ValidateRcloneConfigPath(path); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		writeErr(w, http.StatusBadRequest, "rclone config content is empty")
		return
	}
	if strings.ContainsRune(req.Content, 0) {
		writeErr(w, http.StatusBadRequest, "rclone config content contains NUL bytes")
		return
	}
	if len(req.Content) > 256<<10 {
		writeErr(w, http.StatusBadRequest, "rclone config content is too large (max 256 KiB)")
		return
	}
	if err := recordupload.WriteRcloneConfig(path, req.Content); err != nil {
		msg := recordupload.SanitizeMessage(err.Error(), s.CloudRemote, path, s.RcloneBin, "")
		writeErr(w, http.StatusInternalServerError, msg)
		return
	}
	auditSetTargetRef(r, "settings", filepath.Base(filepath.Clean(path)))
	auditSetDetail(r, map[string]any{"path": path, "bytes": len(req.Content)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path, "bytes": len(req.Content)})
}
