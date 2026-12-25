package config

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"strconv"
	"strings"

	"rtmp-relay/internal/recsettings"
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
	// RTMPSProxyProtocol requires a PROXY protocol v1/v2 header before the TLS
	// handshake on the RTMPS listener (for example behind HAProxy with
	// send-proxy-v2). Only peers matching RTMPSProxyProtocolTrusted may
	// connect; other peers are dropped.
	RTMPSProxyProtocol bool
	// RTMPSProxyProtocolTrusted is a comma-separated list of IPs/CIDRs allowed
	// to supply a PROXY header; empty means loopback only (127.0.0.0/8, ::1/128).
	RTMPSProxyProtocolTrusted string
	PublicDomain              string
	DBPath                    string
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
	// RecordSegmentMinutes rotates a continuous recording into a new local FLV
	// file after this many minutes (0 = no time rotation). When cloud upload is
	// enabled and neither segment limit is set, Load defaults this to 10 so
	// local disk usage stays bounded while finished segments upload.
	RecordSegmentMinutes int
	// RecordSegmentSizeMB rotates a continuous recording into a new local FLV
	// file once the current segment reaches this size in MiB (0 = no size
	// rotation). Rotation never stops the broadcast recording; the per-file
	// cap RECORD_MAX_SIZE_MB still hard-stops a recording. When cloud upload is
	// enabled and neither segment limit is set, Load defaults this to 512.
	RecordSegmentSizeMB int
	// RecordSegmentMinutesSet/RecordSegmentSizeMBSet record whether the
	// corresponding environment variable was set explicitly (including 0), so
	// the WebUI settings layer can recompute the cloud rotation defaults when
	// cloud upload is toggled at runtime.
	RecordSegmentMinutesSet bool
	RecordSegmentSizeMBSet  bool

	// RecordCloudEnabled uploads finalized recordings to an rclone remote.
	// Requires RECORD_ENABLED and RecordCloudRemote.
	RecordCloudEnabled bool
	// RecordCloudRemote is the rclone destination base (for example
	// "gdrive:rtmp-recordings" or "s3:bucket/prefix"); each local recording
	// file is uploaded to <remote>/<filename>.
	RecordCloudRemote string
	// RecordCloudRcloneBin is the rclone executable to run (default "rclone").
	RecordCloudRcloneBin string
	// RecordCloudRcloneConfig, when set, is passed to rclone as --config=<path>;
	// otherwise rclone's own default/RCLONE_CONFIG resolution applies.
	RecordCloudRcloneConfig string
	// RecordCloudKeepLocal keeps the local FLV after a successful upload
	// (default false: the local file is deleted once the upload succeeded).
	RecordCloudKeepLocal bool
	// RecordCloudConcurrency is the number of concurrent rclone uploads (1-8).
	RecordCloudConcurrency int
	// RecordCloudMaxAttempts is how many upload attempts are made before an
	// upload is marked failed and can be retried from the API/WebUI (1-100).
	RecordCloudMaxAttempts int
	// RecordCloudBWLimit optionally limits rclone upload bandwidth (rclone
	// --bwlimit syntax, for example "10M").
	RecordCloudBWLimit string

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
		HTTPAddr:                  env("HTTP_ADDR", "127.0.0.1:8080"),
		RTMPEnabled:               envBool("RTMP_ENABLED", true),
		RTMPAllowPlaintext:        envBool("RTMP_ALLOW_PLAINTEXT", false),
		RTMPPort:                  envInt("RTMP_PORT", 1935),
		RTMPSEnabled:              envBool("RTMPS_ENABLED", false),
		RTMPSPort:                 envInt("RTMPS_PORT", 1936),
		RTMPSPublicHost:           strings.TrimSpace(os.Getenv("RTMPS_PUBLIC_HOST")),
		RTMPSPublicPort:           envIntInRange("RTMPS_PUBLIC_PORT", 0, 0, 65535),
		TLSCertFile:               strings.TrimSpace(os.Getenv("TLS_CERT_FILE")),
		TLSKeyFile:                strings.TrimSpace(os.Getenv("TLS_KEY_FILE")),
		RTMPSProxyProtocol:        envBool("RTMPS_PROXY_PROTOCOL", false),
		RTMPSProxyProtocolTrusted: strings.TrimSpace(os.Getenv("RTMPS_PROXY_PROTOCOL_TRUSTED")),
		PublicDomain:              strings.TrimSpace(os.Getenv("PUBLIC_DOMAIN")),
		DBPath:                    env("DB_PATH", "./data/rtmp-relay.db"),

		IngestGracePeriodSec: envIntInRange("INGEST_GRACE_PERIOD_SEC", 10, 0, 600),

		RelayAllowPrivateNetworks: envBool("RELAY_ALLOW_PRIVATE_NETWORKS", false),
		RelayMaxRetries:           envIntInRange("RELAY_MAX_RETRIES", 10, 0, 100000),
		AlertCooldownSec:          envIntInRange("ALERT_COOLDOWN_SEC", 60, 0, 86400),
		AlertStallSec:             envIntInRange("ALERT_STALL_SEC", 15, 0, 86400),
		AlertAllowPrivateNetworks: envBool("ALERT_ALLOW_PRIVATE_NETWORKS", false),

		RecordEnabled:        envBool("RECORD_ENABLED", false),
		RecordDir:            env("RECORD_DIR", "./data/recordings"),
		RecordMaxSizeMB:      envIntInRange("RECORD_MAX_SIZE_MB", 0, 0, 1<<20),
		RecordMaxTotalGB:     envIntInRange("RECORD_MAX_TOTAL_GB", 10, 0, 1024),
		RecordRetentionDays:  envIntInRange("RECORD_RETENTION_DAYS", 0, 0, 3650),
		RecordSegmentMinutes: envIntInRange("RECORD_SEGMENT_MINUTES", 0, 0, 1440),
		RecordSegmentSizeMB:  envIntInRange("RECORD_SEGMENT_SIZE_MB", 0, 0, 1<<20),

		RecordCloudEnabled:      envBool("RECORD_CLOUD_ENABLED", false),
		RecordCloudRemote:       strings.TrimSpace(os.Getenv("RECORD_CLOUD_REMOTE")),
		RecordCloudRcloneBin:    env("RECORD_CLOUD_RCLONE_BIN", "rclone"),
		RecordCloudRcloneConfig: strings.TrimSpace(os.Getenv("RECORD_CLOUD_RCLONE_CONFIG")),
		RecordCloudKeepLocal:    envBool("RECORD_CLOUD_KEEP_LOCAL", false),
		RecordCloudConcurrency:  envIntInRange("RECORD_CLOUD_CONCURRENCY", 1, 1, 8),
		RecordCloudMaxAttempts:  envIntInRange("RECORD_CLOUD_MAX_ATTEMPTS", 5, 1, 100),
		RecordCloudBWLimit:      strings.TrimSpace(os.Getenv("RECORD_CLOUD_BWLIMIT")),

		AuditRetentionDays: envIntInRange("AUDIT_LOG_RETENTION_DAYS", 90, 0, 3650),
		AuditMaxEntries:    envIntInRange("AUDIT_LOG_MAX_ENTRIES", 10000, 0, 1000000),

		JWTSecret:     strings.TrimSpace(os.Getenv("JWT_SECRET")),
		AdminUsername: env("ADMIN_USERNAME", "admin"),
		AdminPassword: strings.TrimSpace(os.Getenv("ADMIN_PASSWORD")),
	}
	// Cloud upload alone is not enough to bound local disk usage: when a server
	// enables it without choosing a segment limit, default to 10-minute /
	// 512 MiB segments so each finished FLV can upload and be removed while the
	// next segment records. Explicitly setting either segment variable
	// (including 0) keeps the configured value.
	cfg.RecordSegmentMinutesSet = strings.TrimSpace(os.Getenv("RECORD_SEGMENT_MINUTES")) != ""
	cfg.RecordSegmentSizeMBSet = strings.TrimSpace(os.Getenv("RECORD_SEGMENT_SIZE_MB")) != ""
	if cfg.RecordCloudEnabled && !cfg.RecordSegmentMinutesSet && !cfg.RecordSegmentSizeMBSet {
		cfg.RecordSegmentMinutes = 10
		cfg.RecordSegmentSizeMB = 512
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

// RecordingDefaults returns the environment-provided recording and cloud
// upload settings (before any WebUI overrides stored in the database). The
// automatic cloud segment defaults are left to recsettings.Effective so they
// only apply while cloud upload is actually enabled.
func (c *Config) RecordingDefaults() recsettings.Defaults {
	if c == nil {
		return recsettings.Defaults{}
	}
	segMin, segSize := c.RecordSegmentMinutes, c.RecordSegmentSizeMB
	if c.RecordCloudEnabled && !c.RecordSegmentMinutesSet && !c.RecordSegmentSizeMBSet {
		// Config.Load baked in the 10m/512MiB cloud defaults; Effective
		// recomputes them from the effective cloud_enabled value.
		segMin, segSize = 0, 0
	}
	return recsettings.Defaults{
		Settings: recsettings.Settings{
			Enabled:        c.RecordEnabled,
			MaxSizeMB:      c.RecordMaxSizeMB,
			MaxTotalGB:     c.RecordMaxTotalGB,
			RetentionDays:  c.RecordRetentionDays,
			SegmentMinutes: segMin,
			SegmentSizeMB:  segSize,
			CloudEnabled:   c.RecordCloudEnabled,
			CloudRemote:    c.RecordCloudRemote,
			RcloneBin:      c.RecordCloudRcloneBin,
			RcloneConfig:   c.RecordCloudRcloneConfig,
			KeepLocal:      c.RecordCloudKeepLocal,
			Concurrency:    c.RecordCloudConcurrency,
			MaxAttempts:    c.RecordCloudMaxAttempts,
			BWLimit:        c.RecordCloudBWLimit,
		},
		SegmentMinutesSet: c.RecordSegmentMinutesSet,
		SegmentSizeSet:    c.RecordSegmentSizeMBSet,
	}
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
