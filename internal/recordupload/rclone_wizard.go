package recordupload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"rtmp-relay/internal/recsettings"
)

// RemoteSpec is the admin-supplied input of the rclone setup wizard: which
// cloud provider to configure, the remote (section) name, the destination
// path (bucket/prefix or local directory) and the provider-specific options.
type RemoteSpec struct {
	Provider   string            `json:"provider"`
	RemoteName string            `json:"remote_name"`
	Path       string            `json:"path"`
	Options    map[string]string `json:"options"`
}

// BuiltRemote is the validated wizard result: the rclone config section to
// write (empty for the local provider, which needs no config file) and the
// destination base to store as cloud_remote.
type BuiltRemote struct {
	Provider    string
	RemoteName  string
	Section     string
	Remote      string
	NeedsConfig bool
}

type optionKind int

const (
	optText optionKind = iota
	optSecret
	optToken
	optURL
	optBool
	optEnum
)

type wizardOption struct {
	key      string
	required bool
	kind     optionKind
	maxLen   int
	enum     []string
	def      string
}

type wizardProvider struct {
	id           string
	rcloneType   string
	fixed        []string // extra fixed "key = value" lines after type
	options      []wizardOption
	needsConfig  bool
	pathRequired bool
	oauthPair    bool // client_id and client_secret must be both set or both empty
}

var wizardProviders = map[string]wizardProvider{
	"gdrive": {
		id: "gdrive", rcloneType: "drive", needsConfig: true, oauthPair: true,
		// drive.file is a non-sensitive scope: the app can create and manage
		// its own files/folders (including the recording folder it creates)
		// without Google OAuth verification, and can be published to
		// production with long-lived refresh tokens.
		fixed: []string{"scope = drive.file"},
		options: []wizardOption{
			{key: "client_id", kind: optText, maxLen: 256},
			{key: "client_secret", kind: optSecret, maxLen: 256},
			{key: "token", required: true, kind: optToken, maxLen: 16384},
		},
	},
	"onedrive": {
		id: "onedrive", rcloneType: "onedrive", needsConfig: true, oauthPair: true,
		options: []wizardOption{
			{key: "client_id", kind: optText, maxLen: 256},
			{key: "client_secret", kind: optSecret, maxLen: 256},
			{key: "drive_type", kind: optEnum, maxLen: 32, enum: []string{"personal", "business"}},
			{key: "token", required: true, kind: optToken, maxLen: 16384},
		},
	},
	"dropbox": {
		id: "dropbox", rcloneType: "dropbox", needsConfig: true, oauthPair: true,
		options: []wizardOption{
			{key: "client_id", kind: optText, maxLen: 256},
			{key: "client_secret", kind: optSecret, maxLen: 256},
			{key: "token", required: true, kind: optToken, maxLen: 16384},
		},
	},
	"s3": {
		id: "s3", rcloneType: "s3", needsConfig: true, pathRequired: true,
		fixed: []string{"provider = AWS", "env_auth = false"},
		options: []wizardOption{
			{key: "access_key_id", required: true, kind: optSecret, maxLen: 512},
			{key: "secret_access_key", required: true, kind: optSecret, maxLen: 512},
			{key: "region", kind: optText, maxLen: 64, def: "us-east-1"},
		},
	},
	"r2": {
		id: "r2", rcloneType: "s3", needsConfig: true, pathRequired: true,
		fixed: []string{"provider = Cloudflare", "env_auth = false"},
		options: []wizardOption{
			{key: "access_key_id", required: true, kind: optSecret, maxLen: 512},
			{key: "secret_access_key", required: true, kind: optSecret, maxLen: 512},
			{key: "endpoint", required: true, kind: optURL, maxLen: 1024},
		},
	},
	"s3compat": {
		id: "s3compat", rcloneType: "s3", needsConfig: true, pathRequired: true,
		fixed: []string{"provider = Other", "env_auth = false"},
		options: []wizardOption{
			{key: "access_key_id", required: true, kind: optSecret, maxLen: 512},
			{key: "secret_access_key", required: true, kind: optSecret, maxLen: 512},
			{key: "endpoint", required: true, kind: optURL, maxLen: 1024},
			{key: "region", kind: optText, maxLen: 64, def: "us-east-1"},
			{key: "force_path_style", kind: optBool, maxLen: 8},
		},
	},
	"webdav": {
		id: "webdav", rcloneType: "webdav", needsConfig: true,
		options: []wizardOption{
			{key: "url", required: true, kind: optURL, maxLen: 1024},
			{key: "vendor", kind: optEnum, maxLen: 32, enum: []string{"nextcloud", "owncloud", "sharepoint", "other"}},
			{key: "user", required: true, kind: optText, maxLen: 256},
			{key: "pass", required: true, kind: optSecret, maxLen: 256},
		},
	},
	"local": {
		id: "local", needsConfig: false, pathRequired: true,
	},
}

// WizardProviders returns the supported provider ids.
func WizardProviders() []string {
	return []string{"gdrive", "onedrive", "dropbox", "s3", "r2", "s3compat", "webdav", "local"}
}

// Obscurer encodes a plaintext password the way "rclone obscure" does. The
// wizard passes an Obscurer backed by the configured rclone binary.
type Obscurer func(plain string) (string, error)

// ObscureWithRclone encodes plain with "<bin> obscure -" (password passed on
// stdin, never on the command line).
func ObscureWithRclone(ctx context.Context, bin, plain string) (string, error) {
	if strings.TrimSpace(bin) == "" {
		bin = defaultRcloneBin
	}
	cmd := exec.CommandContext(ctx, bin, "obscure", "-")
	cmd.Env = rcloneEnv()
	configureCommand(cmd)
	cmd.Stdin = strings.NewReader(plain)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &limitedWriter{buf: &out, limit: 4096}
	cmd.Stderr = &limitedWriter{buf: &errBuf, limit: 2048}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", errors.New("rclone obscure timed out")
		}
		return "", errors.New("rclone obscure failed")
	}
	val := strings.TrimSpace(out.String())
	if val == "" {
		return "", errors.New("rclone obscure returned no output")
	}
	return val, nil
}

type limitedWriter struct {
	buf   *bytes.Buffer
	limit int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	remaining := w.limit - w.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			w.buf.Write(p[:remaining])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}

// BuildRemote validates a wizard RemoteSpec and renders the rclone config
// section and destination base. Secrets are only placed into the section
// (WebDAV passwords are encoded through obscure, normally rclone obscure).
func BuildRemote(spec RemoteSpec, obscure Obscurer) (BuiltRemote, error) {
	providerID := strings.ToLower(strings.TrimSpace(spec.Provider))
	p, ok := wizardProviders[providerID]
	if !ok {
		return BuiltRemote{}, errors.New("unsupported provider")
	}
	opts := make(map[string]string, len(spec.Options))
	for k, v := range spec.Options {
		opts[strings.TrimSpace(k)] = v
	}
	if !p.needsConfig {
		if len(opts) > 0 {
			return BuiltRemote{}, errors.New("options are not supported for the local provider")
		}
		dir := strings.TrimSpace(spec.Path)
		if dir == "" {
			return BuiltRemote{}, errors.New("path is required")
		}
		if len(dir) > 1024 {
			return BuiltRemote{}, errors.New("path is too long")
		}
		if err := recsettings.ValidateRemote(dir); err != nil {
			return BuiltRemote{}, errors.New("path: " + err.Error())
		}
		if !filepath.IsAbs(dir) {
			return BuiltRemote{}, errors.New("path must be an absolute directory")
		}
		return BuiltRemote{Provider: p.id, Remote: dir, NeedsConfig: false}, nil
	}

	name := strings.TrimSpace(spec.RemoteName)
	if err := recsettings.ValidateRemoteName(name); err != nil {
		return BuiltRemote{}, errors.New("remote_name: " + err.Error())
	}
	if len(name) > 64 {
		return BuiltRemote{}, errors.New("remote_name must be at most 64 characters")
	}
	destPath := strings.Trim(strings.TrimSpace(spec.Path), "/")
	if p.pathRequired && destPath == "" {
		return BuiltRemote{}, errors.New("path is required")
	}
	if len(destPath) > 512 {
		return BuiltRemote{}, errors.New("path is too long")
	}
	remoteSpec := name + ":"
	if destPath != "" {
		remoteSpec += destPath
	}
	if err := recsettings.ValidateRemote(remoteSpec); err != nil {
		return BuiltRemote{}, errors.New("path: " + err.Error())
	}

	// Validate option keys against the provider whitelist.
	declared := make(map[string]wizardOption, len(p.options))
	for _, o := range p.options {
		declared[o.key] = o
	}
	for k := range opts {
		if _, ok := declared[k]; !ok {
			return BuiltRemote{}, fmt.Errorf("unknown option %q for provider %s", k, p.id)
		}
	}

	lines := []string{"[" + name + "]", "type = " + p.rcloneType}
	lines = append(lines, p.fixed...)
	values := make(map[string]string, len(p.options))
	for _, o := range p.options {
		raw, provided := opts[o.key]
		v := strings.TrimSpace(raw)
		if !provided {
			v = ""
		}
		if err := validateWizardValue(o, v); err != nil {
			return BuiltRemote{}, err
		}
		if v == "" && o.def != "" {
			v = o.def
		}
		values[o.key] = v
		switch o.kind {
		case optBool:
			// Emit both true and false explicitly: rclone's default for e.g.
			// S3 force_path_style is true, so dropping an explicit false would
			// silently flip the setting.
			if v != "" {
				lines = append(lines, o.key+" = "+v)
			}
			continue
		case optEnum:
			v = strings.ToLower(v)
		case optToken:
			// Compact the pasted JSON token onto one line.
			var tok map[string]any
			if err := json.Unmarshal([]byte(v), &tok); err == nil && len(tok) > 0 {
				if compact, merr := json.Marshal(tok); merr == nil {
					v = string(compact)
				}
			}
		case optSecret:
			if o.key == "pass" && v != "" {
				if obscure == nil {
					return BuiltRemote{}, fmt.Errorf("%s: rclone is required to encode the password", o.key)
				}
				obscured, err := obscure(v)
				if err != nil {
					return BuiltRemote{}, fmt.Errorf("%s: %v", o.key, err)
				}
				v = strings.TrimSpace(obscured)
				if v == "" || strings.ContainsAny(v, "\r\n") {
					return BuiltRemote{}, fmt.Errorf("%s: invalid obscured password", o.key)
				}
			}
		}
		if v != "" {
			lines = append(lines, o.key+" = "+v)
		}
	}
	if p.oauthPair {
		hasID := values["client_id"] != ""
		hasSecret := values["client_secret"] != ""
		if hasID != hasSecret {
			return BuiltRemote{}, errors.New("client_id and client_secret must be provided together")
		}
	}
	return BuiltRemote{
		Provider:    p.id,
		RemoteName:  name,
		Section:     strings.Join(lines, "\n") + "\n",
		Remote:      remoteSpec,
		NeedsConfig: true,
	}, nil
}

func validateWizardValue(o wizardOption, v string) error {
	if v == "" {
		if o.required {
			return fmt.Errorf("%s is required", o.key)
		}
		return nil
	}
	if len(v) > o.maxLen {
		return fmt.Errorf("%s is too long", o.key)
	}
	if o.kind != optToken {
		// JSON tokens may be pasted pretty-printed (and are compacted later).
		for _, r := range v {
			if unicode.IsControl(r) {
				return fmt.Errorf("%s contains control characters", o.key)
			}
		}
	}
	switch o.kind {
	case optToken:
		var tok map[string]any
		if err := json.Unmarshal([]byte(v), &tok); err != nil || len(tok) == 0 {
			return fmt.Errorf("%s must be the JSON token object printed by rclone authorize", o.key)
		}
	case optURL:
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(v, " \t") {
			return fmt.Errorf("%s must be an http(s) URL", o.key)
		}
	case optBool:
		if v != "true" && v != "false" {
			return fmt.Errorf("%s must be true or false", o.key)
		}
	case optEnum:
		ok := false
		for _, allowed := range o.enum {
			if strings.EqualFold(v, allowed) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("%s must be one of %s", o.key, strings.Join(o.enum, ", "))
		}
	}
	return nil
}

// MergeRcloneSection returns existing rclone config content with the section
// for name replaced (or appended when absent). Other sections, comments and
// formatting are preserved, including comment blocks that trail a replaced
// section (which normally belong to the following section), duplicate
// sections with the same name are collapsed to one, and a UTF-8 BOM is kept.
func MergeRcloneSection(existing, name, section string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "[]\r\n") {
		return "", errors.New("invalid remote name")
	}
	header := "[" + name + "]"
	section = strings.TrimRight(section, "\r\n") + "\n"
	// Normalize CRLF so section detection and output are consistent.
	hadBOM := strings.HasPrefix(existing, "\ufeff")
	norm := strings.TrimPrefix(strings.ReplaceAll(existing, "\r\n", "\n"), "\ufeff")
	lines := strings.Split(norm, "\n")
	// strings.Split leaves a trailing empty element for content ending in \n.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	isHeader := func(t string) bool {
		t = strings.TrimSpace(t)
		return strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]")
	}
	// rclone section names are case-sensitive: only replace the exact name so
	// e.g. configuring "archive" never overwrites an unrelated "[Archive]".
	isMatch := func(t string) bool { return strings.TrimSpace(t) == header }
	// contentEnd returns the index just after the last non-blank, non-comment
	// line of the section starting at start (stopping at the next header).
	contentEnd := func(start int) int {
		last := start + 1
		for i := start + 1; i < len(lines); i++ {
			if isHeader(lines[i]) {
				break
			}
			t := strings.TrimSpace(lines[i])
			if t != "" && !strings.HasPrefix(t, "#") && !strings.HasPrefix(t, ";") {
				last = i + 1
			}
		}
		return last
	}
	hasNonBlank := func(part []string) bool {
		for _, l := range part {
			if strings.TrimSpace(l) != "" {
				return true
			}
		}
		return false
	}
	var out []string
	replaced := false
	secLines := strings.Split(strings.TrimRight(section, "\n"), "\n")
	for i := 0; i < len(lines); {
		if isHeader(lines[i]) && isMatch(lines[i]) {
			start := i
			ce := contentEnd(start)
			tailEnd := ce
			for tailEnd < len(lines) && !isHeader(lines[tailEnd]) {
				tailEnd++
			}
			tail := lines[ce:tailEnd]
			if !replaced {
				out = append(out, secLines...)
				replaced = true
			}
			hasTailComment := hasNonBlank(tail)
			if hasTailComment {
				if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" && strings.TrimSpace(tail[0]) != "" {
					out = append(out, "")
				}
				out = append(out, tail...)
			}
			// Keep one blank line before the following section only when no
			// preserved comment already separates them.
			if tailEnd < len(lines) && !hasTailComment && len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
				out = append(out, "")
			}
			i = tailEnd
			continue
		}
		out = append(out, lines[i])
		i++
	}
	if !replaced {
		res := strings.TrimRight(strings.Join(out, "\n"), "\n")
		sec := strings.TrimRight(section, "\n")
		var result string
		if res == "" {
			result = sec + "\n"
		} else {
			result = res + "\n\n" + sec + "\n"
		}
		if hadBOM {
			result = "\ufeff" + result
		}
		return result, nil
	}
	res := strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
	if hadBOM {
		res = "\ufeff" + res
	}
	return res, nil
}

// TestWizardRemote validates that the built remote is usable by running
// "rclone mkdir" against the destination. For config-based providers the
// section is written to a private temporary config file that is removed
// before returning; errors are sanitized (remote, temp config path).
func TestWizardRemote(ctx context.Context, built BuiltRemote, bin, bwlimit string) (string, error) {
	if !built.NeedsConfig {
		if err := recsettings.ValidateRemote(built.Remote); err != nil {
			return "", err
		}
		return CheckDestination(ctx, built.Remote, bin, "", bwlimit)
	}
	if strings.TrimSpace(built.Section) == "" || built.RemoteName == "" {
		return "", errors.New("remote section is empty")
	}
	dir, err := os.MkdirTemp("", "rtmp-rclone-wizard-")
	if err != nil {
		return "", errors.New("failed to create temporary rclone config")
	}
	defer os.RemoveAll(dir)
	cfgPath := filepath.Join(dir, "rclone.conf")
	if err := WriteRcloneConfig(cfgPath, built.Section); err != nil {
		return "", errors.New("failed to prepare temporary rclone config")
	}
	msg, err := CheckDestination(ctx, built.Remote, bin, cfgPath, bwlimit)
	if err != nil {
		// Redact the temporary config directory if it appears in the error.
		clean := SanitizeMessage(err.Error(), built.Remote, cfgPath, bin, dir, built.RemoteName)
		return "", errors.New(clean)
	}
	return msg, nil
}
