package config

import (
	"testing"

	"rtmp-relay/internal/recsettings"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"HTTP_ADDR", "RTMP_ENABLED", "RTMP_ALLOW_PLAINTEXT", "RTMP_PORT", "RTMPS_ENABLED", "RTMPS_PORT",
		"TLS_CERT_FILE", "TLS_KEY_FILE", "PUBLIC_DOMAIN", "DB_PATH", "JWT_SECRET",
		"RTMPS_PUBLIC_HOST", "RTMPS_PUBLIC_PORT", "RTMPS_PROXY_PROTOCOL", "RTMPS_PROXY_PROTOCOL_TRUSTED",
		"ADMIN_USERNAME", "ADMIN_PASSWORD", "RELAY_ALLOW_PRIVATE_NETWORKS",
		"RECORD_ENABLED", "RECORD_DIR", "RECORD_MAX_SIZE_MB", "RECORD_MAX_TOTAL_GB", "RECORD_RETENTION_DAYS",
		"RECORD_SEGMENT_MINUTES", "RECORD_SEGMENT_SIZE_MB",
		"RECORD_CLOUD_ENABLED", "RECORD_CLOUD_REMOTE", "RECORD_CLOUD_RCLONE_BIN", "RECORD_CLOUD_RCLONE_CONFIG",
		"RECORD_CLOUD_KEEP_LOCAL", "RECORD_CLOUD_CONCURRENCY", "RECORD_CLOUD_MAX_ATTEMPTS", "RECORD_CLOUD_BWLIMIT",
		"AUDIT_LOG_RETENTION_DAYS", "AUDIT_LOG_MAX_ENTRIES",
	} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.HTTPAddr != "127.0.0.1:8080" || !cfg.RTMPEnabled || cfg.RTMPPort != 1935 || cfg.RTMPSEnabled || cfg.RTMPSPort != 1936 {
		t.Fatalf("unexpected network defaults: %+v", cfg)
	}
	if cfg.DBPath != "./data/rtmp-relay.db" || cfg.AdminUsername != "admin" {
		t.Fatalf("unexpected storage/admin defaults: %+v", cfg)
	}
	if !cfg.JWTSecretGenerated || len(cfg.JWTSecret) != 64 {
		t.Fatalf("JWT secret not auto-generated: generated=%v len=%d", cfg.JWTSecretGenerated, len(cfg.JWTSecret))
	}
	if !cfg.AdminPasswordGenerated || len(cfg.AdminPassword) != 16 {
		t.Fatalf("admin password not auto-generated: generated=%v len=%d", cfg.AdminPasswordGenerated, len(cfg.AdminPassword))
	}
	cfg2 := Load()
	if cfg2.JWTSecret == cfg.JWTSecret || cfg2.AdminPassword == cfg.AdminPassword {
		t.Fatal("auto-generated secrets must differ between loads")
	}
}

func TestLoadOverrides(t *testing.T) {
	clearEnv(t)
	t.Setenv("HTTP_ADDR", "0.0.0.0:9000")
	t.Setenv("RTMP_ENABLED", "false")
	t.Setenv("RTMP_PORT", "19350")
	t.Setenv("RTMPS_ENABLED", "true")
	t.Setenv("RTMPS_PORT", "19360")
	t.Setenv("TLS_CERT_FILE", "/etc/caddy/cert.crt")
	t.Setenv("TLS_KEY_FILE", "/etc/caddy/cert.key")
	t.Setenv("PUBLIC_DOMAIN", "stream.example.com")
	t.Setenv("RTMPS_PUBLIC_HOST", "rtmp.example.com")
	t.Setenv("RTMPS_PUBLIC_PORT", "443")
	t.Setenv("DB_PATH", "/var/lib/rtmp-relay/db.sqlite")
	t.Setenv("JWT_SECRET", "fixed-secret")
	t.Setenv("ADMIN_USERNAME", "root")
	t.Setenv("ADMIN_PASSWORD", "fixed-password")

	cfg := Load()
	if cfg.HTTPAddr != "0.0.0.0:9000" || cfg.RTMPEnabled || cfg.RTMPPort != 19350 || !cfg.RTMPSEnabled || cfg.RTMPSPort != 19360 {
		t.Fatalf("network overrides not applied: %+v", cfg)
	}
	if cfg.TLSCertFile != "/etc/caddy/cert.crt" || cfg.TLSKeyFile != "/etc/caddy/cert.key" || cfg.PublicDomain != "stream.example.com" {
		t.Fatalf("TLS/domain overrides not applied: %+v", cfg)
	}
	if cfg.RTMPSPublicHost != "rtmp.example.com" || cfg.RTMPSPublicPort != 443 {
		t.Fatalf("RTMPS public endpoint overrides not applied: %+v", cfg)
	}
	if cfg.DBPath != "/var/lib/rtmp-relay/db.sqlite" || cfg.JWTSecret != "fixed-secret" || cfg.JWTSecretGenerated {
		t.Fatalf("storage/JWT overrides not applied: %+v", cfg)
	}
	if cfg.AdminUsername != "root" || cfg.AdminPassword != "fixed-password" || cfg.AdminPasswordGenerated {
		t.Fatalf("admin overrides not applied: %+v", cfg)
	}
}

func TestLoadInvalidValuesFallBack(t *testing.T) {
	clearEnv(t)
	t.Setenv("RTMP_PORT", "not-a-port")
	t.Setenv("RTMPS_PORT", "70000")
	t.Setenv("RTMPS_PUBLIC_PORT", "70000")
	t.Setenv("RTMP_ENABLED", "definitely")
	t.Setenv("RTMPS_ENABLED", "0")
	cfg := Load()
	if cfg.RTMPPort != 1935 || cfg.RTMPSPort != 1936 {
		t.Fatalf("invalid ports not defaulted: rtmp=%d rtmps=%d", cfg.RTMPPort, cfg.RTMPSPort)
	}
	if cfg.RTMPSPublicPort != 0 || cfg.RTMPSPublicHost != "" {
		t.Fatalf("invalid RTMPS public endpoint not defaulted: host=%q port=%d", cfg.RTMPSPublicHost, cfg.RTMPSPublicPort)
	}
	t.Setenv("RTMPS_PUBLIC_PORT", "0")
	if cfg := Load(); cfg.RTMPSPublicPort != 0 {
		t.Fatalf("RTMPS_PUBLIC_PORT=0 = %d, want 0 (fall back to RTMPS_PORT)", cfg.RTMPSPublicPort)
	}
	if !cfg.RTMPEnabled || cfg.RTMPSEnabled {
		t.Fatalf("bool parsing wrong: rtmp=%v rtmps=%v", cfg.RTMPEnabled, cfg.RTMPSEnabled)
	}
	if cfg.RelayAllowPrivateNetworks {
		t.Fatal("RELAY_ALLOW_PRIVATE_NETWORKS should default to false")
	}
}

func TestLoadPlaceholderSecrets(t *testing.T) {
	clearEnv(t)
	t.Setenv("JWT_SECRET", "replace-with-a-long-random-secret")
	t.Setenv("ADMIN_PASSWORD", "replace-with-a-strong-admin-password")
	cfg := Load()
	if cfg.JWTSecret == "replace-with-a-long-random-secret" || !cfg.JWTSecretGenerated || len(cfg.JWTSecret) != 64 {
		t.Fatalf("placeholder JWT_SECRET was accepted: generated=%v len=%d", cfg.JWTSecretGenerated, len(cfg.JWTSecret))
	}
	if !cfg.AdminPasswordPlaceholder {
		t.Fatal("placeholder ADMIN_PASSWORD was not flagged")
	}
	if cfg.AdminPasswordGenerated {
		t.Fatal("placeholder ADMIN_PASSWORD must not be silently replaced")
	}
}

func TestPlaintextRTMPDisabledWhenRTMPSEnabled(t *testing.T) {
	clearEnv(t)
	if cfg := Load(); !cfg.PlaintextRTMPEnabled() {
		t.Fatal("plaintext RTMP should be enabled by default when RTMPS is off")
	}

	clearEnv(t)
	t.Setenv("RTMPS_ENABLED", "true")
	cfg := Load()
	if !cfg.RTMPEnabled || cfg.PlaintextRTMPEnabled() {
		t.Fatalf("plaintext RTMP must be disabled when RTMPS is enabled: %+v", cfg)
	}

	clearEnv(t)
	t.Setenv("RTMPS_ENABLED", "true")
	t.Setenv("RTMP_ALLOW_PLAINTEXT", "true")
	if cfg := Load(); !cfg.PlaintextRTMPEnabled() {
		t.Fatal("RTMP_ALLOW_PLAINTEXT=true should allow plaintext RTMP alongside RTMPS")
	}

	clearEnv(t)
	t.Setenv("RTMPS_ENABLED", "true")
	t.Setenv("RTMP_ENABLED", "false")
	t.Setenv("RTMP_ALLOW_PLAINTEXT", "true")
	if cfg := Load(); cfg.PlaintextRTMPEnabled() {
		t.Fatal("RTMP_ENABLED=false must keep plaintext RTMP disabled")
	}
}

func TestLoadRelayPrivateNetworksFlag(t *testing.T) {
	clearEnv(t)
	t.Setenv("RELAY_ALLOW_PRIVATE_NETWORKS", "true")
	if cfg := Load(); !cfg.RelayAllowPrivateNetworks {
		t.Fatal("RELAY_ALLOW_PRIVATE_NETWORKS=true not applied")
	}
}

func TestLoadIngestGracePeriod(t *testing.T) {
	clearEnv(t)
	t.Setenv("INGEST_GRACE_PERIOD_SEC", "")
	if got := Load().IngestGracePeriodSec; got != 10 {
		t.Fatalf("default INGEST_GRACE_PERIOD_SEC = %d, want 10", got)
	}
	t.Setenv("INGEST_GRACE_PERIOD_SEC", "0")
	if got := Load().IngestGracePeriodSec; got != 0 {
		t.Fatalf("INGEST_GRACE_PERIOD_SEC=0 = %d, want 0 (disabled)", got)
	}
	t.Setenv("INGEST_GRACE_PERIOD_SEC", "45")
	if got := Load().IngestGracePeriodSec; got != 45 {
		t.Fatalf("INGEST_GRACE_PERIOD_SEC=45 = %d, want 45", got)
	}
	for _, bad := range []string{"-5", "601", "abc"} {
		t.Setenv("INGEST_GRACE_PERIOD_SEC", bad)
		if got := Load().IngestGracePeriodSec; got != 10 {
			t.Fatalf("invalid INGEST_GRACE_PERIOD_SEC=%q = %d, want default 10", bad, got)
		}
	}
}

func TestLoadRecording(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.RecordEnabled || cfg.RecordDir != "./data/recordings" || cfg.RecordMaxSizeMB != 0 || cfg.RecordMaxTotalGB != 10 || cfg.RecordRetentionDays != 0 {
		t.Fatalf("recording defaults = %+v", cfg)
	}
	t.Setenv("RECORD_ENABLED", "true")
	t.Setenv("RECORD_DIR", "/var/lib/rtmp-relay/recordings")
	t.Setenv("RECORD_MAX_SIZE_MB", "2048")
	t.Setenv("RECORD_MAX_TOTAL_GB", "50")
	t.Setenv("RECORD_RETENTION_DAYS", "14")
	cfg = Load()
	if !cfg.RecordEnabled || cfg.RecordDir != "/var/lib/rtmp-relay/recordings" || cfg.RecordMaxSizeMB != 2048 || cfg.RecordMaxTotalGB != 50 || cfg.RecordRetentionDays != 14 {
		t.Fatalf("recording overrides not applied: %+v", cfg)
	}
	// Invalid or out-of-range values fall back to defaults.
	t.Setenv("RECORD_MAX_SIZE_MB", "-1")
	t.Setenv("RECORD_MAX_TOTAL_GB", "many")
	t.Setenv("RECORD_RETENTION_DAYS", "999999")
	cfg = Load()
	if cfg.RecordMaxSizeMB != 0 || cfg.RecordMaxTotalGB != 10 || cfg.RecordRetentionDays != 0 {
		t.Fatalf("invalid recording values not defaulted: %+v", cfg)
	}
}

func TestLoadRecordingCloud(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.RecordCloudEnabled || cfg.RecordCloudRemote != "" || cfg.RecordCloudRcloneBin != "rclone" ||
		cfg.RecordCloudRcloneConfig != "" || cfg.RecordCloudKeepLocal || cfg.RecordCloudConcurrency != 1 ||
		cfg.RecordCloudMaxAttempts != 5 || cfg.RecordCloudBWLimit != "" ||
		cfg.RecordSegmentMinutes != 0 || cfg.RecordSegmentSizeMB != 0 {
		t.Fatalf("cloud recording defaults = %+v", cfg)
	}
	t.Setenv("RECORD_CLOUD_ENABLED", "true")
	t.Setenv("RECORD_CLOUD_REMOTE", "gdrive:rtmp-recordings")
	t.Setenv("RECORD_CLOUD_RCLONE_BIN", "/usr/local/bin/rclone")
	t.Setenv("RECORD_CLOUD_RCLONE_CONFIG", "/etc/rtmp-relay/rclone.conf")
	t.Setenv("RECORD_CLOUD_KEEP_LOCAL", "true")
	t.Setenv("RECORD_CLOUD_CONCURRENCY", "3")
	t.Setenv("RECORD_CLOUD_MAX_ATTEMPTS", "7")
	t.Setenv("RECORD_CLOUD_BWLIMIT", "10M")
	cfg = Load()
	if !cfg.RecordCloudEnabled || cfg.RecordCloudRemote != "gdrive:rtmp-recordings" ||
		cfg.RecordCloudRcloneBin != "/usr/local/bin/rclone" || cfg.RecordCloudRcloneConfig != "/etc/rtmp-relay/rclone.conf" ||
		!cfg.RecordCloudKeepLocal || cfg.RecordCloudConcurrency != 3 || cfg.RecordCloudMaxAttempts != 7 ||
		cfg.RecordCloudBWLimit != "10M" {
		t.Fatalf("cloud recording overrides not applied: %+v", cfg)
	}
	// Cloud upload without an explicit segment setting defaults to 10-minute
	// segments so local disk usage stays bounded.
	if cfg.RecordSegmentMinutes != 10 || cfg.RecordSegmentSizeMB != 512 {
		t.Fatalf("default segment limits with cloud = %dm/%dMiB, want 10m/512MiB", cfg.RecordSegmentMinutes, cfg.RecordSegmentSizeMB)
	}
	// An explicit segment value (including 0) is honoured.
	t.Setenv("RECORD_SEGMENT_MINUTES", "0")
	if got := Load().RecordSegmentMinutes; got != 0 {
		t.Fatalf("explicit RECORD_SEGMENT_MINUTES=0 = %d, want 0", got)
	}
	t.Setenv("RECORD_SEGMENT_MINUTES", "")
	t.Setenv("RECORD_SEGMENT_SIZE_MB", "256")
	if got := Load(); got.RecordSegmentMinutes != 0 || got.RecordSegmentSizeMB != 256 {
		t.Fatalf("explicit RECORD_SEGMENT_SIZE_MB = %dm/%dMiB, want 0m/256MiB", got.RecordSegmentMinutes, got.RecordSegmentSizeMB)
	}
	// Invalid values fall back to defaults.
	t.Setenv("RECORD_CLOUD_CONCURRENCY", "99")
	t.Setenv("RECORD_CLOUD_MAX_ATTEMPTS", "0")
	t.Setenv("RECORD_CLOUD_ENABLED", "maybe")
	t.Setenv("RECORD_SEGMENT_MINUTES", "2000")
	t.Setenv("RECORD_SEGMENT_SIZE_MB", "-1")
	cfg = Load()
	if cfg.RecordCloudConcurrency != 1 || cfg.RecordCloudMaxAttempts != 5 || cfg.RecordCloudEnabled ||
		cfg.RecordSegmentMinutes != 0 || cfg.RecordSegmentSizeMB != 0 {
		t.Fatalf("invalid cloud recording values not defaulted: %+v", cfg)
	}
	// A local-only deployment keeps the original single-file default.
	clearEnv(t)
	if got := Load().RecordSegmentMinutes; got != 0 {
		t.Fatalf("local-only default segment minutes = %d, want 0", got)
	}
}

func TestRecordingDefaultsWithWebUIOverrides(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	d := cfg.RecordingDefaults()
	if d.Enabled || d.CloudEnabled || d.SegmentMinutes != 0 || d.SegmentSizeMB != 0 || d.SegmentMinutesSet || d.SegmentSizeSet || d.RcloneBin != "rclone" || d.Concurrency != 1 || d.MaxAttempts != 5 || d.MaxTotalGB != 10 {
		t.Fatalf("local defaults = %+v", d)
	}
	// Env cloud enabled without segment variables: Config bakes 10m/512MiB,
	// but RecordingDefaults keeps segments raw so Effective recomputes them
	// from the effective cloud_enabled (turning cloud off drops them).
	t.Setenv("RECORD_ENABLED", "true")
	t.Setenv("RECORD_CLOUD_ENABLED", "true")
	t.Setenv("RECORD_CLOUD_REMOTE", "gdrive:recs")
	cfg = Load()
	if cfg.RecordSegmentMinutes != 10 || cfg.RecordSegmentSizeMB != 512 {
		t.Fatalf("env cloud defaults not baked: %dm/%dMiB", cfg.RecordSegmentMinutes, cfg.RecordSegmentSizeMB)
	}
	d = cfg.RecordingDefaults()
	if !d.Enabled || !d.CloudEnabled || d.CloudRemote != "gdrive:recs" || d.SegmentMinutes != 0 || d.SegmentSizeMB != 0 || d.SegmentMinutesSet || d.SegmentSizeSet {
		t.Fatalf("cloud defaults raw = %+v", d)
	}
	on := recsettings.Effective(d, recsettings.Overrides{})
	if on.SegmentMinutes != 10 || on.SegmentSizeMB != 512 {
		t.Fatalf("effective with cloud on = %dm/%dMiB, want 10/512", on.SegmentMinutes, on.SegmentSizeMB)
	}
	off := false
	offEff := recsettings.Effective(d, recsettings.Overrides{CloudEnabled: &off})
	if offEff.CloudEnabled || offEff.SegmentMinutes != 0 || offEff.SegmentSizeMB != 0 {
		t.Fatalf("effective with cloud off = %+v", offEff)
	}
	// Explicit environment segment values are flagged and honoured.
	t.Setenv("RECORD_SEGMENT_MINUTES", "0")
	cfg = Load()
	d = cfg.RecordingDefaults()
	if !d.SegmentMinutesSet || d.SegmentMinutes != 0 || d.SegmentSizeMB != 0 || d.SegmentSizeSet {
		t.Fatalf("explicit env zero = %+v", d)
	}
	if got := recsettings.Effective(d, recsettings.Overrides{}); got.SegmentMinutes != 0 || got.SegmentSizeMB != 0 {
		t.Fatalf("explicit env zero effective = %+v", got)
	}
	t.Setenv("RECORD_SEGMENT_MINUTES", "15")
	t.Setenv("RECORD_SEGMENT_SIZE_MB", "256")
	cfg = Load()
	d = cfg.RecordingDefaults()
	on = recsettings.Effective(d, recsettings.Overrides{})
	if !d.SegmentMinutesSet || !d.SegmentSizeSet || on.SegmentMinutes != 15 || on.SegmentSizeMB != 256 {
		t.Fatalf("explicit env segments = %+v (effective %+v)", d, on)
	}
}

func TestLoadAuditLog(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.AuditRetentionDays != 90 || cfg.AuditMaxEntries != 10000 {
		t.Fatalf("audit defaults = days:%d max:%d", cfg.AuditRetentionDays, cfg.AuditMaxEntries)
	}
	t.Setenv("AUDIT_LOG_RETENTION_DAYS", "30")
	t.Setenv("AUDIT_LOG_MAX_ENTRIES", "500")
	cfg = Load()
	if cfg.AuditRetentionDays != 30 || cfg.AuditMaxEntries != 500 {
		t.Fatalf("audit overrides not applied: days:%d max:%d", cfg.AuditRetentionDays, cfg.AuditMaxEntries)
	}
	// Zero disables the corresponding pruning rule.
	t.Setenv("AUDIT_LOG_RETENTION_DAYS", "0")
	t.Setenv("AUDIT_LOG_MAX_ENTRIES", "0")
	cfg = Load()
	if cfg.AuditRetentionDays != 0 || cfg.AuditMaxEntries != 0 {
		t.Fatalf("audit zero values not applied: days:%d max:%d", cfg.AuditRetentionDays, cfg.AuditMaxEntries)
	}
	for _, bad := range []string{"-1", "3651", "abc"} {
		t.Setenv("AUDIT_LOG_RETENTION_DAYS", bad)
		if got := Load().AuditRetentionDays; got != 90 {
			t.Fatalf("invalid AUDIT_LOG_RETENTION_DAYS=%q = %d, want default 90", bad, got)
		}
	}
	for _, bad := range []string{"-1", "1000001", "many"} {
		t.Setenv("AUDIT_LOG_MAX_ENTRIES", bad)
		if got := Load().AuditMaxEntries; got != 10000 {
			t.Fatalf("invalid AUDIT_LOG_MAX_ENTRIES=%q = %d, want default 10000", bad, got)
		}
	}
}

func TestLoadRTMPSProxyProtocol(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.RTMPSProxyProtocol || cfg.RTMPSProxyProtocolTrusted != "" {
		t.Fatalf("proxy protocol defaults = enabled:%v trusted:%q", cfg.RTMPSProxyProtocol, cfg.RTMPSProxyProtocolTrusted)
	}
	t.Setenv("RTMPS_PROXY_PROTOCOL", "true")
	t.Setenv("RTMPS_PROXY_PROTOCOL_TRUSTED", " 127.0.0.0/8, 10.0.0.0/8 ")
	cfg = Load()
	if !cfg.RTMPSProxyProtocol || cfg.RTMPSProxyProtocolTrusted != "127.0.0.0/8, 10.0.0.0/8" {
		t.Fatalf("proxy protocol env = enabled:%v trusted:%q", cfg.RTMPSProxyProtocol, cfg.RTMPSProxyProtocolTrusted)
	}
	t.Setenv("RTMPS_PROXY_PROTOCOL", "no")
	if Load().RTMPSProxyProtocol {
		t.Fatal("RTMPS_PROXY_PROTOCOL=no parsed as true")
	}
}
