// Package recsettings holds the recording and cloud-upload settings model
// shared by the environment configuration, the database-backed WebUI
// overrides and the upload/runtime layers.
package recsettings

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// Settings is the effective recording/cloud configuration used at runtime.
type Settings struct {
	Enabled       bool `json:"enabled"`
	MaxSizeMB     int  `json:"max_size_mb"`
	MaxTotalGB    int  `json:"max_total_gb"`
	RetentionDays int  `json:"retention_days"`
	// SegmentMinutes / SegmentSizeMB rotate a continuous recording into a new
	// standalone FLV file (0 disables that rotation dimension).
	SegmentMinutes int `json:"segment_minutes"`
	SegmentSizeMB  int `json:"segment_size_mb"`

	CloudEnabled bool   `json:"cloud_enabled"`
	CloudRemote  string `json:"cloud_remote"`
	RcloneBin    string `json:"rclone_bin"`
	RcloneConfig string `json:"rclone_config"`
	KeepLocal    bool   `json:"keep_local"`
	Concurrency  int    `json:"concurrency"`
	MaxAttempts  int    `json:"max_attempts"`
	BWLimit      string `json:"bwlimit"`
}

// Overrides holds WebUI-configured values. A nil field inherits the value
// computed from the environment (and defaults).
type Overrides struct {
	Enabled        *bool `json:"enabled,omitempty"`
	MaxSizeMB      *int  `json:"max_size_mb,omitempty"`
	MaxTotalGB     *int  `json:"max_total_gb,omitempty"`
	RetentionDays  *int  `json:"retention_days,omitempty"`
	SegmentMinutes *int  `json:"segment_minutes,omitempty"`
	SegmentSizeMB  *int  `json:"segment_size_mb,omitempty"`

	CloudEnabled *bool   `json:"cloud_enabled,omitempty"`
	CloudRemote  *string `json:"cloud_remote,omitempty"`
	RcloneBin    *string `json:"rclone_bin,omitempty"`
	RcloneConfig *string `json:"rclone_config,omitempty"`
	KeepLocal    *bool   `json:"keep_local,omitempty"`
	Concurrency  *int    `json:"concurrency,omitempty"`
	MaxAttempts  *int    `json:"max_attempts,omitempty"`
	BWLimit      *string `json:"bwlimit,omitempty"`
}

// Defaults is the environment baseline plus whether the segment variables
// were explicitly set (an explicit 0 disables the cloud default rotation).
type Defaults struct {
	Settings
	SegmentMinutesSet bool `json:"-"`
	SegmentSizeSet    bool `json:"-"`
}

// Effective merges overrides onto the environment defaults. When cloud upload
// ends up enabled and neither segment limit was set by environment or
// override, the 10 minute / 512 MiB cloud defaults apply so local disk usage
// stays bounded while finished segments upload.
func Effective(d Defaults, ov Overrides) Settings {
	s := d.Settings
	if ov.Enabled != nil {
		s.Enabled = *ov.Enabled
	}
	if ov.MaxSizeMB != nil {
		s.MaxSizeMB = *ov.MaxSizeMB
	}
	if ov.MaxTotalGB != nil {
		s.MaxTotalGB = *ov.MaxTotalGB
	}
	if ov.RetentionDays != nil {
		s.RetentionDays = *ov.RetentionDays
	}
	if ov.SegmentMinutes != nil {
		s.SegmentMinutes = *ov.SegmentMinutes
	}
	if ov.SegmentSizeMB != nil {
		s.SegmentSizeMB = *ov.SegmentSizeMB
	}
	if ov.CloudEnabled != nil {
		s.CloudEnabled = *ov.CloudEnabled
	}
	if ov.CloudRemote != nil {
		s.CloudRemote = *ov.CloudRemote
	}
	if ov.RcloneBin != nil {
		s.RcloneBin = *ov.RcloneBin
	}
	if ov.RcloneConfig != nil {
		s.RcloneConfig = *ov.RcloneConfig
	}
	if ov.KeepLocal != nil {
		s.KeepLocal = *ov.KeepLocal
	}
	if ov.Concurrency != nil {
		s.Concurrency = *ov.Concurrency
	}
	if ov.MaxAttempts != nil {
		s.MaxAttempts = *ov.MaxAttempts
	}
	if ov.BWLimit != nil {
		s.BWLimit = *ov.BWLimit
	}
	s.normalize()
	minutesSet := d.SegmentMinutesSet || ov.SegmentMinutes != nil
	sizeSet := d.SegmentSizeSet || ov.SegmentSizeMB != nil
	if s.CloudEnabled && s.Enabled && !minutesSet && !sizeSet {
		s.SegmentMinutes = 10
		s.SegmentSizeMB = 512
	}
	return s
}

// Resolve merges overrides onto the environment defaults and guarantees a
// valid, safe result for startup and read-only views:
//   - cloud upload is disabled when recording is disabled (for example an
//     override enabled=false after the environment enabled cloud, or the
//     reverse);
//   - if the merged settings are otherwise invalid (for example invalid stored
//     override values or an invalid environment cloud configuration) it falls
//     back to sanitized environment defaults instead of failing open.
//
// adjusted reports that any clamping or fallback happened. Never use Resolve
// to accept user input: PUT validation uses Effective + Validate so explicit
// conflicts are rejected with an error.
func Resolve(d Defaults, ov Overrides) (Settings, bool) {
	s := Effective(d, ov)
	adjusted := false
	if s.CloudEnabled && !s.Enabled {
		s.CloudEnabled = false
		adjusted = true
	}
	if Validate(s) == nil {
		return s, adjusted
	}
	adjusted = true
	f := Effective(d, Overrides{})
	if f.CloudEnabled && !f.Enabled {
		f.CloudEnabled = false
	}
	if Validate(f) != nil {
		// Invalid environment cloud configuration: keep local recording and
		// drop the cloud settings that failed validation.
		f.CloudEnabled = false
		f.CloudRemote = ""
		f.BWLimit = ""
		if Validate(f) != nil {
			f.RcloneConfig = ""
			f.RcloneBin = "rclone"
		}
		clampScalars(&f)
	}
	return f, true
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampScalars(s *Settings) {
	s.MaxSizeMB = clampInt(s.MaxSizeMB, 0, 1<<20)
	s.MaxTotalGB = clampInt(s.MaxTotalGB, 0, 1024)
	s.RetentionDays = clampInt(s.RetentionDays, 0, 3650)
	s.SegmentMinutes = clampInt(s.SegmentMinutes, 0, 1440)
	s.SegmentSizeMB = clampInt(s.SegmentSizeMB, 0, 1<<20)
	s.Concurrency = clampInt(s.Concurrency, 1, 8)
	s.MaxAttempts = clampInt(s.MaxAttempts, 1, 100)
}

// Normalized returns a copy with text fields trimmed (and the rclone config
// path cleaned when non-empty) so persisted and echoed overrides match what
// Effective uses.
func (o Overrides) Normalized() Overrides {
	out := o
	trim := func(p *string) *string {
		if p == nil {
			return nil
		}
		v := strings.TrimSpace(*p)
		return &v
	}
	out.CloudRemote = trim(o.CloudRemote)
	out.RcloneBin = trim(o.RcloneBin)
	out.BWLimit = trim(o.BWLimit)
	if o.RcloneConfig != nil {
		v := strings.TrimSpace(*o.RcloneConfig)
		if v != "" {
			v = filepath.Clean(v)
		}
		out.RcloneConfig = &v
	}
	return out
}

// normalize trims text fields and applies defaults to optional strings so
// callers always see canonical values.
func (s *Settings) normalize() {
	s.CloudRemote = strings.TrimSpace(s.CloudRemote)
	s.RcloneBin = strings.TrimSpace(s.RcloneBin)
	if s.RcloneBin == "" {
		s.RcloneBin = "rclone"
	}
	s.RcloneConfig = strings.TrimSpace(s.RcloneConfig)
	if s.RcloneConfig != "" {
		s.RcloneConfig = filepath.Clean(s.RcloneConfig)
	}
	s.BWLimit = strings.TrimSpace(s.BWLimit)
}

// Fields returns the sorted names of the overridden fields.
func (o Overrides) Fields() []string {
	out := make([]string, 0, 14)
	add := func(name string, set bool) {
		if set {
			out = append(out, name)
		}
	}
	add("enabled", o.Enabled != nil)
	add("max_size_mb", o.MaxSizeMB != nil)
	add("max_total_gb", o.MaxTotalGB != nil)
	add("retention_days", o.RetentionDays != nil)
	add("segment_minutes", o.SegmentMinutes != nil)
	add("segment_size_mb", o.SegmentSizeMB != nil)
	add("cloud_enabled", o.CloudEnabled != nil)
	add("cloud_remote", o.CloudRemote != nil)
	add("rclone_bin", o.RcloneBin != nil)
	add("rclone_config", o.RcloneConfig != nil)
	add("keep_local", o.KeepLocal != nil)
	add("concurrency", o.Concurrency != nil)
	add("max_attempts", o.MaxAttempts != nil)
	add("bwlimit", o.BWLimit != nil)
	sort.Strings(out)
	return out
}

// IsEmpty reports whether no field is overridden.
func (o Overrides) IsEmpty() bool { return len(o.Fields()) == 0 }

// Validate checks the effective settings. Error messages name the API fields.
func Validate(s Settings) error {
	if s.MaxSizeMB < 0 || s.MaxSizeMB > 1<<20 {
		return errors.New("max_size_mb must be between 0 and 1048576")
	}
	if s.MaxTotalGB < 0 || s.MaxTotalGB > 1024 {
		return errors.New("max_total_gb must be between 0 and 1024")
	}
	if s.RetentionDays < 0 || s.RetentionDays > 3650 {
		return errors.New("retention_days must be between 0 and 3650")
	}
	if s.SegmentMinutes < 0 || s.SegmentMinutes > 1440 {
		return errors.New("segment_minutes must be between 0 and 1440")
	}
	if s.SegmentSizeMB < 0 || s.SegmentSizeMB > 1<<20 {
		return errors.New("segment_size_mb must be between 0 and 1048576")
	}
	if s.Concurrency < 1 || s.Concurrency > 8 {
		return errors.New("concurrency must be between 1 and 8")
	}
	if s.MaxAttempts < 1 || s.MaxAttempts > 100 {
		return errors.New("max_attempts must be between 1 and 100")
	}
	if err := validateOptionText("rclone_bin", s.RcloneBin, 1024); err != nil {
		return err
	}
	if err := validateRcloneConfigPath(s.RcloneConfig); err != nil {
		return err
	}
	if err := validateOptionText("bwlimit", s.BWLimit, 256); err != nil {
		return err
	}
	if s.CloudEnabled {
		if !s.Enabled {
			return errors.New("cloud upload requires recording to be enabled")
		}
		if err := ValidateRemote(s.CloudRemote); err != nil {
			return errors.New("cloud_remote: " + err.Error())
		}
	} else if s.CloudRemote != "" {
		// Validate a supplied remote even while cloud upload is off so a typo
		// is reported when it is configured, not when it is enabled later.
		if err := ValidateRemote(s.CloudRemote); err != nil {
			return errors.New("cloud_remote: " + err.Error())
		}
	}
	return nil
}

// ValidateRcloneConfigRaw validates an rclone_config override before it is
// trimmed/cleaned, so raw ".." segments or trailing separators are rejected
// instead of silently normalized.
func ValidateRcloneConfigRaw(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	return validateRcloneConfigPath(v)
}

// validateRcloneConfigPath checks the rclone config path: empty is allowed
// (rclone's own default resolution), otherwise it must be an absolute path
// ending in ".conf" without ".." segments or control characters.
func validateRcloneConfigPath(path string) error {
	if path == "" {
		return nil
	}
	if len(path) > 1024 {
		return errors.New("rclone_config is too long")
	}
	if strings.HasPrefix(path, "-") {
		return errors.New("rclone_config must not start with '-'")
	}
	for _, r := range path {
		if unicode.IsControl(r) {
			return errors.New("rclone_config contains control characters")
		}
	}
	if !filepath.IsAbs(path) {
		return errors.New("rclone_config must be an absolute path")
	}
	for _, seg := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return errors.New("rclone_config must not contain '..'")
		}
	}
	if !strings.HasSuffix(strings.ToLower(filepath.Base(path)), ".conf") {
		return errors.New("rclone_config must end with .conf")
	}
	return nil
}

func validateOptionText(name, value string, maxLen int) error {
	if len(value) > maxLen {
		return fmt.Errorf("%s is too long", name)
	}
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s must not start with '-'", name)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("%s contains control characters", name)
		}
	}
	return nil
}

// ValidateRemoteName checks an rclone remote (section) name: non-empty and
// limited to the characters rclone config section names accept here.
func ValidateRemoteName(name string) error {
	return validateRemoteName(strings.TrimSpace(name))
}

// ValidateRemote checks a cloud destination base: a non-empty rclone
// destination ("name:path" or a local path) that cannot be mistaken for a
// flag, contain inline remote credentials/parameters, or escape with "..".
func ValidateRemote(remote string) error {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return errors.New("cloud remote is empty")
	}
	if len(remote) > 1024 {
		return errors.New("cloud remote is too long")
	}
	if strings.HasPrefix(remote, "-") {
		return errors.New("cloud remote must not start with '-'")
	}
	for _, r := range remote {
		if unicode.IsControl(r) {
			return errors.New("cloud remote contains control characters")
		}
	}
	for _, seg := range strings.FieldsFunc(remote, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return errors.New("cloud remote must not contain '..' path segments")
		}
	}
	if colon := strings.IndexByte(remote, ':'); colon >= 0 {
		// A Windows drive path such as C:\dir or C:/dir is a local path, not an
		// rclone remote name.
		isDrive := colon == 1 && len(remote) > 2 && (remote[2] == '/' || remote[2] == '\\') && isASCIILetter(remote[0])
		if !isDrive {
			name := remote[:colon]
			if err := validateRemoteName(name); err != nil {
				return err
			}
			for _, seg := range strings.FieldsFunc(remote[colon+1:], func(r rune) bool { return r == '/' || r == '\\' }) {
				if seg == ".." {
					return errors.New("cloud remote must not contain '..' path segments")
				}
			}
		}
	}
	return nil
}

func validateRemoteName(name string) error {
	if name == "" {
		return errors.New("cloud remote has an empty remote name")
	}
	if strings.ContainsAny(name, ",") {
		return errors.New("cloud remote must name a configured rclone remote; inline connection-string parameters are not allowed")
	}
	if strings.HasPrefix(name, "-") || strings.HasPrefix(name, " ") || strings.HasSuffix(name, " ") {
		return errors.New("cloud remote has an invalid remote name")
	}
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-+.@ ", r) {
			continue
		}
		return fmt.Errorf("cloud remote has an invalid character %q in the remote name", r)
	}
	return nil
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
