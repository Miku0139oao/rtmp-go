package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rtmp-relay/internal/recordupload"
	"rtmp-relay/internal/recsettings"
)

const (
	wizardObscureTimeout = 20 * time.Second
	maxRcloneConfigSize  = 256 << 10
)

type rcloneRemoteRequest struct {
	Provider    string            `json:"provider"`
	RemoteName  string            `json:"remote_name"`
	Path        string            `json:"path"`
	ConfigPath  string            `json:"config_path"`
	Options     map[string]string `json:"options"`
	EnableCloud *bool             `json:"enable_cloud"`
}

func (req rcloneRemoteRequest) spec() recordupload.RemoteSpec {
	return recordupload.RemoteSpec{
		Provider:   req.Provider,
		RemoteName: req.RemoteName,
		Path:       req.Path,
		Options:    req.Options,
	}
}

// buildWizardRemote validates req and builds the rclone section using the
// configured rclone binary to obscure passwords.
func buildWizardRemote(ctx context.Context, bin string, req rcloneRemoteRequest) (recordupload.BuiltRemote, error) {
	return recordupload.BuildRemote(req.spec(), func(plain string) (string, error) {
		return recordupload.ObscureWithRclone(ctx, bin, plain)
	})
}

// handleTestRcloneRemote tests a wizard remote definition (not yet saved)
// against the cloud provider by running "rclone mkdir" with a temporary
// private config. Admin only; credentials are never echoed.
func (rt *Router) handleTestRcloneRemote(w http.ResponseWriter, r *http.Request) {
	if rt.recordingRuntime == nil || rt.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "recording settings are unavailable")
		return
	}
	if msg := requireSameOrigin(r, false); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	var req rcloneRemoteRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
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
	ctx, cancel := context.WithTimeout(r.Context(), rcloneTestTimeout)
	defer cancel()
	built, berr := buildWizardRemote(ctx, s.RcloneBin, req)
	if berr != nil {
		writeErr(w, http.StatusBadRequest, berr.Error())
		return
	}
	auditSetTargetRef(r, "settings", "rclone setup wizard")
	msg, terr := recordupload.TestWizardRemote(ctx, built, s.RcloneBin, s.BWLimit)
	if terr != nil {
		auditSetFailure(r)
		auditSetDetail(r, map[string]any{"provider": built.Provider, "ok": false})
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": terr.Error()})
		return
	}
	auditSetDetail(r, map[string]any{"provider": built.Provider, "ok": true})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

func restoreRcloneConfigFile(path string, existed bool, content []byte) {
	if existed {
		if strings.TrimSpace(string(content)) == "" {
			// WriteRcloneConfig rejects empty content; an originally empty
			// file must still be restored to empty.
			_ = os.WriteFile(path, content, 0o600)
			return
		}
		_ = recordupload.WriteRcloneConfig(path, string(content))
		return
	}
	_ = os.Remove(path)
}

// handleConfigureRcloneRemote applies a wizard remote definition: writes (or
// merges) the section into the rclone config file, stores cloud_remote /
// rclone_config (and optionally cloud_enabled) overrides and applies them at
// runtime. Admin only; credentials are never returned by any endpoint.
func (rt *Router) handleConfigureRcloneRemote(w http.ResponseWriter, r *http.Request) {
	if rt.recordingRuntime == nil || rt.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "recording settings are unavailable")
		return
	}
	if msg := requireSameOrigin(r, false); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	var req rcloneRemoteRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	rt.recordingMu.Lock()
	defer rt.recordingMu.Unlock()

	defaults := rt.recordingRuntime.Defaults()
	prevOv, _, _, err := rt.db.GetRecordingSettingsOverride(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to load recording settings")
		return
	}
	prevOv = prevOv.Normalized()
	prevSettings, _ := recsettings.Resolve(defaults, prevOv)
	spaceCtx, cancel := context.WithTimeout(r.Context(), wizardObscureTimeout)
	built, berr := buildWizardRemote(spaceCtx, prevSettings.RcloneBin, req)
	cancel()
	if berr != nil {
		writeErr(w, http.StatusBadRequest, berr.Error())
		return
	}

	ov := prevOv
	remote := built.Remote
	ov.CloudRemote = &remote
	var configPath string
	if built.NeedsConfig {
		requestedPath := strings.TrimSpace(req.ConfigPath)
		configPath = requestedPath
		if configPath == "" {
			configPath = prevSettings.RcloneConfig
		}
		if configPath == "" {
			writeErr(w, http.StatusBadRequest, "rclone config path is required")
			return
		}
		if err := recsettings.ValidateRcloneConfigRaw(configPath); err != nil {
			writeErr(w, http.StatusBadRequest, "rclone config path: "+err.Error())
			return
		}
		configPath = filepath.Clean(configPath)
		// Only store an override when the wizard actually specified a path;
		// otherwise an env-provided path stays inherited.
		if requestedPath != "" {
			ov.RcloneConfig = &configPath
		}
	}
	if req.EnableCloud != nil {
		// Tri-state: omitted/null leaves cloud_enabled unchanged, true enables
		// cloud upload, false disables it (explicit override).
		v := *req.EnableCloud
		ov.CloudEnabled = &v
	}
	candidate := recsettings.Effective(defaults, ov)
	if candidate.CloudEnabled && !candidate.Enabled {
		if req.EnableCloud != nil && *req.EnableCloud {
			writeErr(w, http.StatusBadRequest, "cloud upload requires recording to be enabled")
			return
		}
		candidate.CloudEnabled = false
	}
	if err := recsettings.Validate(candidate); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	// Write/merge the rclone config section (config-based providers).
	var prevConfig []byte
	prevConfigExists := false
	if built.NeedsConfig {
		if st, serr := os.Stat(configPath); serr == nil {
			if !st.Mode().IsRegular() {
				writeErr(w, http.StatusBadRequest, "rclone config path is not a regular file")
				return
			}
			if st.Size() > maxRcloneConfigSize {
				writeErr(w, http.StatusBadRequest, "existing rclone config is too large")
				return
			}
		} else if !errors.Is(serr, os.ErrNotExist) {
			writeErr(w, http.StatusInternalServerError, "failed to read existing rclone config")
			return
		}
		prevConfig, err = os.ReadFile(configPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			writeErr(w, http.StatusInternalServerError, "failed to read existing rclone config")
			return
		}
		prevConfigExists = err == nil
		if len(prevConfig) > maxRcloneConfigSize {
			writeErr(w, http.StatusBadRequest, "existing rclone config is too large")
			return
		}
		merged, merr := recordupload.MergeRcloneSection(string(prevConfig), built.RemoteName, built.Section)
		if merr != nil {
			writeErr(w, http.StatusBadRequest, merr.Error())
			return
		}
		if len(merged) > maxRcloneConfigSize {
			writeErr(w, http.StatusBadRequest, "rclone config would exceed 256 KiB")
			return
		}
		if werr := recordupload.WriteRcloneConfig(configPath, merged); werr != nil {
			msg := recordupload.SanitizeMessage("failed to write rclone config: "+werr.Error(), candidate.CloudRemote, configPath, candidate.RcloneBin, "")
			writeErr(w, http.StatusInternalServerError, msg)
			return
		}
	}

	updatedAt, serr := rt.db.SaveRecordingSettingsOverride(r.Context(), ov)
	if serr != nil {
		if built.NeedsConfig {
			restoreRcloneConfigFile(configPath, prevConfigExists, prevConfig)
		}
		writeErr(w, http.StatusInternalServerError, "failed to save recording settings")
		return
	}
	if aerr := rt.recordingRuntime.Apply(candidate); aerr != nil {
		rctx, rcancel := context.WithTimeout(context.Background(), rollbackDBTimeout)
		_, _ = rt.db.SaveRecordingSettingsOverride(rctx, prevOv)
		rcancel()
		_ = rt.recordingRuntime.Apply(prevSettings)
		if built.NeedsConfig {
			restoreRcloneConfigFile(configPath, prevConfigExists, prevConfig)
		}
		writeErr(w, http.StatusBadRequest, aerr.Error())
		return
	}
	auditSetTargetRef(r, "settings", "rclone remote")
	auditSetDetail(r, map[string]any{
		"provider":       built.Provider,
		"remote_name":    built.RemoteName,
		"config_updated": built.NeedsConfig,
		"cloud_enabled":  candidate.CloudEnabled,
		"enable_cloud":   req.EnableCloud != nil,
	})
	ts := updatedAt
	view := rt.buildRecordingSettingsView(defaults, ov, &ts, false)
	writeJSON(w, http.StatusOK, view)
}
