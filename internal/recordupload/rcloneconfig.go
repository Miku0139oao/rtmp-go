package recordupload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

const maxRcloneConfigBytes = 256 << 10

// ValidateRcloneConfigPath checks a path an admin may write rclone
// configuration to: absolute, .conf suffix, no control characters or ".."
// segments, and not starting with '-'.
func ValidateRcloneConfigPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("rclone config path is not set")
	}
	if len(path) > 1024 {
		return errors.New("rclone config path is too long")
	}
	if strings.HasPrefix(path, "-") {
		return errors.New("rclone config path must not start with '-'")
	}
	for _, r := range path {
		if unicode.IsControl(r) {
			return errors.New("rclone config path contains control characters")
		}
	}
	if !filepath.IsAbs(path) {
		return errors.New("rclone config path must be absolute")
	}
	for _, seg := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return errors.New("rclone config path must not contain '..'")
		}
	}
	base := strings.ToLower(filepath.Base(filepath.Clean(path)))
	if base == "." || base == string(filepath.Separator) || !strings.HasSuffix(base, ".conf") {
		return errors.New("rclone config path must end with .conf")
	}
	return nil
}

// WriteRcloneConfig atomically writes rclone configuration content to path
// with 0600 permissions (the file may hold remote credentials and OAuth
// tokens). The parent directory must already exist; the service user must be
// able to write there (for example /var/lib/rtmp-relay/rclone owned by the
// service user).
func WriteRcloneConfig(path, content string) error {
	if err := ValidateRcloneConfigPath(path); err != nil {
		return err
	}
	if strings.ContainsRune(content, 0) {
		return errors.New("rclone config content contains NUL bytes")
	}
	if strings.TrimSpace(content) == "" {
		return errors.New("rclone config content is empty")
	}
	if len(content) > maxRcloneConfigBytes {
		return fmt.Errorf("rclone config content is too large (max %d KiB)", maxRcloneConfigBytes>>10)
	}
	target := filepath.Clean(strings.TrimSpace(path))
	dir := filepath.Dir(target)
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("rclone config directory does not exist: %s", dir)
	}
	tmp, err := os.CreateTemp(dir, ".rclone-config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary rclone config: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("chmod temporary rclone config: %w", err)
	}
	if _, err := tmp.WriteString(content); err != nil {
		cleanup()
		return fmt.Errorf("write rclone config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync rclone config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close rclone config: %w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("install rclone config: %w", err)
	}
	_ = os.Chmod(target, 0o600)
	return nil
}
