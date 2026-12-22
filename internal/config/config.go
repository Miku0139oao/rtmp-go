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
	TLSCertFile        string
	TLSKeyFile         string
	PublicDomain       string
	DBPath             string

	// RelayAllowPrivateNetworks permits relay targets on loopback/private
	// addresses (disabled by default as SSRF protection for non-admin users).
	RelayAllowPrivateNetworks bool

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
		TLSCertFile:        strings.TrimSpace(os.Getenv("TLS_CERT_FILE")),
		TLSKeyFile:         strings.TrimSpace(os.Getenv("TLS_KEY_FILE")),
		PublicDomain:       strings.TrimSpace(os.Getenv("PUBLIC_DOMAIN")),
		DBPath:             env("DB_PATH", "./data/rtmp-relay.db"),

		RelayAllowPrivateNetworks: envBool("RELAY_ALLOW_PRIVATE_NETWORKS", false),
		JWTSecret:                 strings.TrimSpace(os.Getenv("JWT_SECRET")),
		AdminUsername:             env("ADMIN_USERNAME", "admin"),
		AdminPassword:             strings.TrimSpace(os.Getenv("ADMIN_PASSWORD")),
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
