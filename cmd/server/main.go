package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"rtmp-relay/internal/api"
	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/config"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

// rtmpsRetryInterval is how often RTMPS startup is retried when the Caddy
// certificate files are not on disk yet (for example during first-boot ACME
// issuance).
const rtmpsRetryInterval = 15 * time.Second

func validateAdminPassword(pw string, placeholder bool) string {
	if placeholder {
		return "ADMIN_PASSWORD still has the example placeholder value; set a real password or leave it unset to auto-generate one"
	}
	if utf8.RuneCountInString(pw) < 8 {
		return "ADMIN_PASSWORD must be at least 8 characters"
	}
	if len(pw) > 72 {
		return "ADMIN_PASSWORD must be at most 72 bytes (bcrypt limit)"
	}
	return ""
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("[rtmp-relay] ")
	cfg := config.Load()

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("open database %q: %v", cfg.DBPath, err)
	}
	defer database.Close()

	// Bootstrap the initial admin account on an empty database. ADMIN_PASSWORD
	// is only validated and hashed when it will actually be used, so a leftover
	// env value (for example an over-long passphrase) cannot block restarts
	// once an admin already exists.
	bootCtx, cancelBoot := context.WithTimeout(context.Background(), 10*time.Second)
	userCount, err := database.CountUsers(bootCtx)
	if err != nil {
		cancelBoot()
		log.Fatalf("count users: %v", err)
	}
	created := false
	if userCount == 0 {
		if !cfg.AdminPasswordGenerated {
			if msg := validateAdminPassword(cfg.AdminPassword, cfg.AdminPasswordPlaceholder); msg != "" {
				cancelBoot()
				log.Fatalf("invalid ADMIN_PASSWORD: %s", msg)
			}
		}
		adminHash, herr := auth.HashPassword(cfg.AdminPassword)
		if herr != nil {
			cancelBoot()
			log.Fatalf("hash admin password: %v", herr)
		}
		created, err = database.EnsureAdmin(bootCtx, cfg.AdminUsername, adminHash)
		if err != nil {
			cancelBoot()
			log.Fatalf("bootstrap admin user: %v", err)
		}
	}
	cancelBoot()
	if created {
		if cfg.AdminPasswordGenerated {
			log.Printf("initial admin account created: username=%q password=%q (set ADMIN_PASSWORD to choose your own)", cfg.AdminUsername, cfg.AdminPassword)
		} else {
			log.Printf("initial admin account created: username=%q (password from ADMIN_PASSWORD)", cfg.AdminUsername)
		}
	}

	if cfg.JWTSecretGenerated {
		log.Printf("warning: JWT_SECRET is not set; using a random secret (sessions will be invalidated on restart)")
	}
	tokens := auth.NewTokenManager(cfg.JWTSecret, 24*time.Hour)

	hub := rtmp.NewHub()
	relays := rtmp.NewRelayManager(hub, rtmp.RelayManagerOptions{
		AllowPrivateNetworks: cfg.RelayAllowPrivateNetworks,
	})

	ingest := rtmp.NewServer(hub)
	ingest.Authorize = func(ctx context.Context, app, key string) (*rtmp.PublishCredentials, error) {
		p, err := database.LookupPublish(ctx, app, key)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return &rtmp.PublishCredentials{Allowed: false, Reason: "Invalid stream key"}, nil
			}
			return nil, err
		}
		switch {
		case !p.KeyEnabled:
			return &rtmp.PublishCredentials{Allowed: false, Reason: "Stream key is disabled"}, nil
		case !p.UserActive:
			return &rtmp.PublishCredentials{Allowed: false, Reason: "Account is disabled"}, nil
		}
		return &rtmp.PublishCredentials{
			StreamKeyID: p.StreamKeyID,
			UserID:      p.UserID,
			Username:    p.Username,
			Title:       p.Title,
			Allowed:     true,
		}, nil
	}
	ingest.OnPublishStart = func(s *rtmp.Stream) {
		// Targets are loaded by the relay manager after the session is
		// registered (under its lock), so a relay edit racing with stream start
		// is never lost.
		relays.StartStream(s, func() []rtmp.RelayTargetConfig {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			targets, err := database.ListRelayTargetsByStreamKey(ctx, s.Info.StreamKeyID)
			if err != nil {
				log.Printf("load relay targets for stream key %d: %v", s.Info.StreamKeyID, err)
				return nil
			}
			cfgs := make([]rtmp.RelayTargetConfig, 0, len(targets))
			for _, t := range targets {
				cfgs = append(cfgs, rtmp.RelayTargetConfig{
					ID:           t.ID,
					StreamKeyID:  t.StreamKeyID,
					Platform:     t.Platform,
					Name:         t.Name,
					RTMPURL:      t.RTMPURL,
					StreamSecret: t.StreamSecret,
					Enabled:      t.IsEnabled,
				})
			}
			return cfgs
		})
	}
	ingest.OnPublishEnd = func(s *rtmp.Stream) {
		relays.StopStream(s)
	}

	rtmpActive := false
	if cfg.RTMPEnabled {
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.RTMPPort))
		if err != nil {
			log.Fatalf("listen RTMP on :%d: %v", cfg.RTMPPort, err)
		}
		rtmpActive = true
		go func() {
			if err := ingest.Serve(ln); err != nil {
				log.Printf("RTMP server stopped: %v", err)
			}
		}()
		log.Printf("RTMP ingest listening on :%d", cfg.RTMPPort)
	}

	var rtmpsActive atomic.Bool
	tryStartRTMPS := func(logFailure bool) bool {
		if sigCtx.Err() != nil {
			return false
		}
		reloader, err := rtmp.NewCertReloader(cfg.TLSCertFile, cfg.TLSKeyFile)
		if err != nil {
			if logFailure {
				log.Printf("WARNING: RTMPS disabled for now, failed to load certificate: %v (falling back to plain RTMP only)", err)
			}
			return false
		}
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.RTMPSPort))
		if err != nil {
			if logFailure {
				log.Printf("WARNING: RTMPS disabled for now, cannot listen on :%d: %v (falling back to plain RTMP only)", cfg.RTMPSPort, err)
			}
			return false
		}
		tlsCfg := &tls.Config{
			GetCertificate: reloader.GetCertificate,
			MinVersion:     tls.VersionTLS12,
		}
		rtmpsActive.Store(true)
		go func() {
			if err := ingest.Serve(tls.NewListener(ln, tlsCfg)); err != nil {
				rtmpsActive.Store(false)
				log.Printf("RTMPS server stopped: %v", err)
			}
		}()
		log.Printf("RTMPS ingest listening on :%d (certificate hot-reload from %s)", cfg.RTMPSPort, cfg.TLSCertFile)
		return true
	}
	if cfg.RTMPSEnabled {
		switch {
		case cfg.TLSCertFile == "" || cfg.TLSKeyFile == "":
			log.Printf("WARNING: RTMPS_ENABLED=true but TLS_CERT_FILE/TLS_KEY_FILE are not set; RTMPS disabled, falling back to plain RTMP only")
		default:
			if !tryStartRTMPS(true) {
				// Caddy may still be obtaining the certificate (first boot,
				// ACME issuance); keep retrying in the background instead of
				// leaving RTMPS disabled until a manual restart.
				log.Printf("RTMPS will be retried every %s until the certificate files are available", rtmpsRetryInterval)
				go func() {
					ticker := time.NewTicker(rtmpsRetryInterval)
					defer ticker.Stop()
					for {
						select {
						case <-sigCtx.Done():
							return
						case <-ticker.C:
							if tryStartRTMPS(false) {
								return
							}
						}
					}
				}()
			}
		}
	}
	if !rtmpActive && !rtmpsActive.Load() {
		log.Printf("WARNING: no ingest listener is active (RTMP_ENABLED=false and RTMPS unavailable)")
	}
	if cfg.RTMPSEnabled && !rtmpsActive.Load() {
		if cfg.TLSCertFile != "" && cfg.TLSKeyFile != "" {
			log.Printf("WARNING: RTMPS_ENABLED=true but RTMPS is not active yet; the WebUI will show RTMPS URLs once it comes up")
		} else {
			log.Printf("WARNING: RTMPS_ENABLED=true but RTMPS is not active; the WebUI will hide RTMPS URLs")
		}
	}

	router := api.NewRouter(api.Options{
		PublicDomain:              cfg.PublicDomain,
		RTMPEnabled:               rtmpActive,
		RTMPPort:                  cfg.RTMPPort,
		RTMPSEnabled:              rtmpsActive.Load(),
		RTMPSPort:                 cfg.RTMPSPort,
		RTMPSActive:               rtmpsActive.Load,
		RelayAllowPrivateNetworks: cfg.RelayAllowPrivateNetworks,
	}, database, hub, relays, tokens)

	httpLn, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		log.Fatalf("listen HTTP on %s: %v", cfg.HTTPAddr, err)
	}
	httpSrv := &http.Server{
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		if err := httpSrv.Serve(httpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("HTTP server stopped: %v", err)
		}
	}()
	log.Printf("WebUI/API/HTTP-FLV listening on http://%s (public domain: %q)", cfg.HTTPAddr, cfg.PublicDomain)

	<-sigCtx.Done()
	log.Printf("shutting down...")

	router.Close()
	ingest.Close()
	relays.StopAll()
	hub.KickAll()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		_ = httpSrv.Close()
	}
	log.Printf("bye")
}
