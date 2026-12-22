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
	"syscall"
	"time"

	"rtmp-relay/internal/api"
	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/config"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("[rtmp-relay] ")
	cfg := config.Load()

	database, err := db.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("open database %q: %v", cfg.DBPath, err)
	}
	defer database.Close()

	// Bootstrap the initial admin account on an empty database.
	adminHash, err := auth.HashPassword(cfg.AdminPassword)
	if err != nil {
		log.Fatalf("hash admin password: %v", err)
	}
	bootCtx, cancelBoot := context.WithTimeout(context.Background(), 10*time.Second)
	created, err := database.EnsureAdmin(bootCtx, cfg.AdminUsername, adminHash)
	cancelBoot()
	if err != nil {
		log.Fatalf("bootstrap admin user: %v", err)
	}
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
	relays := rtmp.NewRelayManager(hub, rtmp.RelayManagerOptions{})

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
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		targets, err := database.ListRelayTargetsByStreamKey(ctx, s.Info.StreamKeyID)
		if err != nil {
			log.Printf("load relay targets for stream key %d: %v", s.Info.StreamKeyID, err)
			return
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
		relays.StartStream(s, cfgs)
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

	rtmpsActive := false
	if cfg.RTMPSEnabled {
		switch {
		case cfg.TLSCertFile == "" || cfg.TLSKeyFile == "":
			log.Printf("WARNING: RTMPS_ENABLED=true but TLS_CERT_FILE/TLS_KEY_FILE are not set; RTMPS disabled, falling back to plain RTMP only")
		default:
			reloader, err := rtmp.NewCertReloader(cfg.TLSCertFile, cfg.TLSKeyFile)
			if err != nil {
				log.Printf("WARNING: RTMPS disabled, failed to load certificate: %v (falling back to plain RTMP only)", err)
				break
			}
			ln, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.RTMPSPort))
			if err != nil {
				log.Printf("WARNING: RTMPS disabled, cannot listen on :%d: %v (falling back to plain RTMP only)", cfg.RTMPSPort, err)
				break
			}
			tlsCfg := &tls.Config{
				GetCertificate: reloader.GetCertificate,
				MinVersion:     tls.VersionTLS12,
			}
			rtmpsActive = true
			go func() {
				if err := ingest.Serve(tls.NewListener(ln, tlsCfg)); err != nil {
					log.Printf("RTMPS server stopped: %v", err)
				}
			}()
			log.Printf("RTMPS ingest listening on :%d (certificate hot-reload from %s)", cfg.RTMPSPort, cfg.TLSCertFile)
		}
	}
	if !rtmpActive && !rtmpsActive {
		log.Printf("WARNING: no ingest listener is active (RTMP_ENABLED=false and RTMPS unavailable)")
	}
	if cfg.RTMPSEnabled && !rtmpsActive {
		log.Printf("WARNING: RTMPS_ENABLED=true but RTMPS is not active; the WebUI will hide RTMPS URLs")
	}

	router := api.NewRouter(api.Options{
		PublicDomain: cfg.PublicDomain,
		RTMPEnabled:  rtmpActive,
		RTMPPort:     cfg.RTMPPort,
		RTMPSEnabled: rtmpsActive,
		RTMPSPort:    cfg.RTMPSPort,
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

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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
