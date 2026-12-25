package config

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"strconv"
	"strings"
)

// Config holds all runtime configuration, loaded from environment variables.
type Config struct {
	HTTPAddr    string
	RTMPEnabled bool
	// RTMPAllowPlaintext permits serving plaintext RTMP alongside RTMPS. By
	// default plaintext RTMP is disabled whenever RTMPS is enabled, so OBS
	// stream keys and media are not exposed unencrypted once TLS is configured.
	RTMPAllowPlaintext bool
	RTMPPort           int
	RTMPSEnabled       bool
	RTMPSPort          int
	// RTMPSPublicHost and RTMPSPublicPort override the host and port the WebUI
	// advertises for OBS RTMPS URLs (for example an SNI-routed reverse proxy on
	// port 443 in front of the local RTMPS listener). Empty/0 means use
	// PublicDomain and RTMPSPort.
	RTMPSPublicHost string
	RTMPSPublicPort int
	TLSCertFile     string
	TLSKeyFile      string
	PublicDomain    string
	DBPath          string
	// IngestGracePeriodSec keeps an unexpectedly disconnected publisher's
	// stream, subscribers and relay workers alive for this many seconds waiting
	// for a reconnect (0 disables the grace period).
	IngestGracePeriodSec int

	// RelayAllowPrivateNetworks permits relay targets on loopback/private
	// addresses (disabled by default as SSRF protection for non-admin users).
	RelayAllowPrivateNetworks bool
	// RelayMaxRetries is the maximum number of consecutive failed connect
	// attempts before a relay worker stops reconnecting (0 = unlimited).
	RelayMaxRetries int

	// AlertCooldownSec suppresses repeated webhook notifications for the same
	// (webhook, event, target) within this many seconds.
	AlertCooldownSec int
	// AlertStallSec is how many seconds without audio/video packets trigger an
	// ingest.stalled alert (0 disables stall detection).
	AlertStallSec int
	// AlertAllowPrivateNetworks permits webhook URLs on loopback/private
	// addresses (off by default as SSRF protection; only for tests).
	AlertAllowPrivateNetworks bool

	// RecordEnabled turns on local FLV backup recording (DVR); off by default.
	RecordEnabled bool
	// RecordDir is the directory where FLV recordings are written.
	RecordDir string
	// RecordMaxSizeMB caps each recording file in MiB (0 = unlimited).
	RecordMaxSizeMB int
	// RecordMaxTotalGB caps the combined size of recordings in RecordDir in
	// GiB (0 = unlimited). Recordings stop when the cap is reached.
	RecordMaxTotalGB int
	// RecordRetentionDays deletes recordings older than this many days
	// (0 = keep forever).
	RecordRetentionDays int

	// AuditRetentionDays deletes audit log entries older than this many days
	// (0 = keep forever).
	AuditRetentionDays int
	// AuditMaxEntries keeps at most this many audit log entries (0 = unlimited).
	AuditMaxEntries int

	JWTSecret          string
	JWTSecretGenerated bool

	AdminUsername            string
	AdminPassword            string
	AdminPasswordGenerated   bool
	AdminPasswordPlaceholder bool
}

// Load reads configuration from the environment, applying defaults.
func Load() *Config {
	cfg := &Config{
		HTTPAddr:           env("HTTP_ADDR", "127.0.0.1:8080"),
		RTMPEnabled:        envBool("RTMP_ENABLED", true),
		RTMPAllowPlaintext: envBool("RTMP_ALLOW_PLAINTEXT", false),
		RTMPPort:           envInt("RTMP_PORT", 1935),
		RTMPSEnabled:       envBool("RTMPS_ENABLED", false),
		RTMPSPort:          envInt("RTMPS_PORT", 1936),
		RTMPSPublicHost:    strings.TrimSpace(os.Getenv("RTMPS_PUBLIC_HOST")),
		RTMPSPublicPort:    envIntInRange("RTMPS_PUBLIC_PORT", 0, 0, 65535),
		TLSCertFile:        strings.TrimSpace(os.Getenv("TLS_CERT_FILE")),
		TLSKeyFile:         strings.TrimSpace(os.Getenv("TLS_KEY_FILE")),
		PublicDomain:       strings.TrimSpace(os.Getenv("PUBLIC_DOMAIN")),
		DBPath:             env("DB_PATH", "./data/rtmp-relay.db"),

		IngestGracePeriodSec: envIntInRange("INGEST_GRACE_PERIOD_SEC", 10, 0, 600),

		RelayAllowPrivateNetworks: envBool("RELAY_ALLOW_PRIVATE_NETWORKS", false),
		RelayMaxRetries:           envIntInRange("RELAY_MAX_RETRIES", 10, 0, 100000),
		AlertCooldownSec:          envIntInRange("ALERT_COOLDOWN_SEC", 60, 0, 86400),
		AlertStallSec:             envIntInRange("ALERT_STALL_SEC", 15, 0, 86400),
		AlertAllowPrivateNetworks: envBool("ALERT_ALLOW_PRIVATE_NETWORKS", false),

		RecordEnabled:       envBool("RECORD_ENABLED", false),
		RecordDir:           env("RECORD_DIR", "./data/recordings"),
		RecordMaxSizeMB:     envIntInRange("RECORD_MAX_SIZE_MB", 0, 0, 1<<20),
		RecordMaxTotalGB:    envIntInRange("RECORD_MAX_TOTAL_GB", 10, 0, 1024),
		RecordRetentionDays: envIntInRange("RECORD_RETENTION_DAYS", 0, 0, 3650),

		AuditRetentionDays: envIntInRange("AUDIT_LOG_RETENTION_DAYS", 90, 0, 3650),
		AuditMaxEntries:    envIntInRange("AUDIT_LOG_MAX_ENTRIES", 10000, 0, 1000000),

		JWTSecret:     strings.TrimSpace(os.Getenv("JWT_SECRET")),
		AdminUsername: env("ADMIN_USERNAME", "admin"),
		AdminPassword: strings.TrimSpace(os.Getenv("ADMIN_PASSWORD")),
	}
	if isPlaceholderSecret(cfg.JWTSecret) {
		log.Printf("config: JWT_SECRET still has the example placeholder value; ignoring it and generating a random secret")
		cfg.JWTSecret = ""
	}
	if cfg.JWTSecret == "" {
		cfg.JWTSecret = randomHex(32)
		cfg.JWTSecretGenerated = true
	}
	if isPlaceholderSecret(cfg.AdminPassword) {
		// Leave the placeholder in place so startup validation rejects it with
		// an actionable message instead of silently creating a known password.
		cfg.AdminPasswordPlaceholder = true
	}
	if cfg.AdminPassword == "" {
		cfg.AdminPassword = randomHex(8) // 16 hex chars
		cfg.AdminPasswordGenerated = true
	}
	return cfg
}

// PlaintextRTMPEnabled reports whether the plaintext RTMP listener should be
// started. Once RTMPS is enabled (configured), plaintext RTMP is disabled
// unless RTMP_ALLOW_PLAINTEXT=true explicitly allows serving both.
func (c *Config) PlaintextRTMPEnabled() bool {
	return c.RTMPEnabled && (!c.RTMPSEnabled || c.RTMPAllowPlaintext)
}

func isPlaceholderSecret(v string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(v)), "replace-with")
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(strings.ToLower(v))
	if err != nil {
		log.Printf("config: invalid boolean %s=%q, using default %v", key, v, def)
		return def
	}
	return b
}

// envIntInRange reads a non-negative integer in [min, max]; invalid or
// out-of-range values fall back to def with a log line.
func envIntInRange(key string, def, min, max int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < min || n > max {
		log.Printf("config: invalid %s=%q, using default %d", key, v, def)
		return def
	}
	return n
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 || n > 65535 {
		log.Printf("config: invalid port %s=%q, using default %d", key, v, def)
		return def
	}
	return n
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		panic("config: crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b)
}
