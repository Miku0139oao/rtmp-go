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
	"os/exec"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/api"
	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/config"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/record"
	"rtmp-relay/internal/recordupload"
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
	log.Printf("starting version=%s commit=%s built=%s", version, commit, buildTime)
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

	// Alert manager: delivers admin-configured webhooks off the RTMP hot path.
	cooldown := time.Duration(cfg.AlertCooldownSec) * time.Second
	if cfg.AlertCooldownSec == 0 {
		cooldown = -1 // explicit "no cooldown"
	}
	alerts := alert.NewManager(database, alert.Options{
		Cooldown:             cooldown,
		AllowPrivateNetworks: cfg.AlertAllowPrivateNetworks,
	})
	defer alerts.Close()

	hub := rtmp.NewHub()
	gracePeriod := time.Duration(cfg.IngestGracePeriodSec) * time.Second
	hub.SetGracePeriod(gracePeriod)
	maxRetries := cfg.RelayMaxRetries
	if maxRetries == 0 {
		maxRetries = -1 // unlimited
	}
	relays := rtmp.NewRelayManager(hub, rtmp.RelayManagerOptions{
		AllowPrivateNetworks: cfg.RelayAllowPrivateNetworks,
		MaxRetries:           maxRetries,
		OnEvent: func(ev rtmp.RelayEvent) {
			if ae := relayAlertEvent(ev); ae.Type != "" {
				alerts.Notify(ae)
			}
		},
	})

	// The stream key locker is shared between the API router (relay
	// mutations) and the ingest lifecycle (one-time secret snapshot/cleanup).
	keyLocker := api.NewStreamKeyLocker()
	lifecycle := newRelayLifecycle(hub, database, relays, keyLocker)
	lifecycle.alertNotify = alerts.Notify
	// Local FLV backup recording (DVR): off unless RECORD_ENABLED=true. The
	// recorder runs on its own goroutines with bounded buffers and never blocks
	// ingest fan-out or relays. With RECORD_CLOUD_ENABLED=true each finalized
	// recording (or segment) is uploaded to an rclone remote in the background
	// and the local file is removed after a successful upload unless
	// RECORD_CLOUD_KEEP_LOCAL=true.
	var recorder *record.Manager
	// recorderPtr lets the upload manager's callback (which can fire from
	// startup recovery workers before recorder is constructed) read the
	// recorder pointer without a data race.
	var recorderPtr atomic.Pointer[record.Manager]
	var uploads *recordupload.Manager
	cloudEnabled := false
	if cfg.RecordEnabled {
		var uerr error
		uploads, uerr = recordupload.NewManager(database, recordupload.Options{
			Enabled:      cfg.RecordCloudEnabled,
			Dir:          cfg.RecordDir,
			Remote:       cfg.RecordCloudRemote,
			RcloneBin:    cfg.RecordCloudRcloneBin,
			RcloneConfig: cfg.RecordCloudRcloneConfig,
			KeepLocal:    cfg.RecordCloudKeepLocal,
			Concurrency:  cfg.RecordCloudConcurrency,
			MaxAttempts:  cfg.RecordCloudMaxAttempts,
			BWLimit:      cfg.RecordCloudBWLimit,
			Logf:         log.Printf,
			OnLocalRemoved: func(_ string, size int64) {
				if r := recorderPtr.Load(); r != nil {
					r.ForgetLocalFile(size)
				}
			},
		})
		if uerr != nil {
			log.Printf("WARNING: cloud recording disabled: %v", uerr)
			// Keep a disabled manager so pending upload rows still protect
			// their local files from the retention sweeper.
			uploads, _ = recordupload.NewManager(database, recordupload.Options{Dir: cfg.RecordDir, Logf: log.Printf})
		}
		cloudEnabled = uploads != nil && uploads.Enabled()
		recorder = record.NewManager(hub, record.Options{
			Enabled:         true,
			Dir:             cfg.RecordDir,
			MaxFileBytes:    int64(cfg.RecordMaxSizeMB) << 20,
			MaxTotalBytes:   int64(cfg.RecordMaxTotalGB) << 30,
			Retention:       time.Duration(cfg.RecordRetentionDays) * 24 * time.Hour,
			SegmentDuration: time.Duration(cfg.RecordSegmentMinutes) * time.Minute,
			SegmentBytes:    int64(cfg.RecordSegmentSizeMB) << 20,
			OnFinalized:     uploads.Enqueue,
			IsProtected:     uploads.IsProtected,
			Logf:            log.Printf,
		})
		lifecycle.recorder = recorder
		recorderPtr.Store(recorder)
		log.Printf("DVR recording enabled: dir=%s max_file=%dMiB max_total=%dGiB retention=%dd segment=%dm/%dMiB", cfg.RecordDir, cfg.RecordMaxSizeMB, cfg.RecordMaxTotalGB, cfg.RecordRetentionDays, cfg.RecordSegmentMinutes, cfg.RecordSegmentSizeMB)
		if cloudEnabled {
			log.Printf("cloud recording enabled: remote=%s concurrency=%d keep_local=%v max_attempts=%d rclone=%s", cfg.RecordCloudRemote, cfg.RecordCloudConcurrency, cfg.RecordCloudKeepLocal, cfg.RecordCloudMaxAttempts, cfg.RecordCloudRcloneBin)
			if _, err := exec.LookPath(cfg.RecordCloudRcloneBin); err != nil {
				log.Printf("WARNING: cloud recording enabled but rclone binary %q was not found: uploads will fail until it is installed at that path", cfg.RecordCloudRcloneBin)
			}
		}
	} else {
		if cfg.RecordCloudEnabled {
			log.Printf("WARNING: RECORD_CLOUD_ENABLED=true ignored because RECORD_ENABLED=false")
		}
		// A disabled manager still resets rows left in "uploading" by a crash
		// to "pending" so the recordings history never shows phantom uploads;
		// it starts no workers and runs no rclone.
		uploads, _ = recordupload.NewManager(database, recordupload.Options{Dir: cfg.RecordDir, Logf: log.Printf})
	}
	ingest := rtmp.NewServer(hub)
	// Grace streams expired without a reconnect are finalized through the same
	// lifecycle hook (stops relays, clears one-time secrets, emits alerts).
	hub.SetOnGraceExpired(lifecycle.onPublishEnd)
	if gracePeriod > 0 {
		log.Printf("ingest grace period: %s (unexpected publisher drops keep streams and relays alive waiting for a reconnect)", gracePeriod)
	}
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
	ingest.OnPublishStart = lifecycle.onPublishStart
	ingest.OnPublishEnd = lifecycle.onPublishEnd

	rtmpActive := false
	if cfg.RTMPEnabled && !cfg.PlaintextRTMPEnabled() {
		log.Printf("plaintext RTMP disabled because RTMPS_ENABLED=true (set RTMP_ALLOW_PLAINTEXT=true to serve both)")
	}
	if cfg.PlaintextRTMPEnabled() {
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
	// tlsAlerted dedupes certificate failure alerts: one alert per outage streak
	// (startup/background retry), reset once RTMPS is listening again.
	var tlsAlerted atomic.Bool
	notifyTLSFailure := func(stage string, err error) {
		if tlsAlerted.Swap(true) {
			return
		}
		alerts.Notify(tlsReloadFailedEvent(stage, err))
	}
	// rtmpsFailureNote tells the operator what is (or is not) serving ingest
	// while RTMPS is unavailable, matching the plaintext auto-disable rule.
	rtmpsFailureNote := func() string {
		if cfg.PlaintextRTMPEnabled() {
			return "falling back to plain RTMP only"
		}
		return "plaintext RTMP is disabled (set RTMP_ALLOW_PLAINTEXT=true to serve both)"
	}
	tryStartRTMPS := func(stage string, logFailure bool) bool {
		if sigCtx.Err() != nil {
			return false
		}
		reloader, err := rtmp.NewCertReloader(cfg.TLSCertFile, cfg.TLSKeyFile)
		if err != nil {
			if logFailure {
				log.Printf("WARNING: RTMPS disabled for now, failed to load certificate: %v (%s)", err, rtmpsFailureNote())
			}
			notifyTLSFailure(stage, err)
			return false
		}
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.RTMPSPort))
		if err != nil {
			if logFailure {
				log.Printf("WARNING: RTMPS disabled for now, cannot listen on :%d: %v (%s)", cfg.RTMPSPort, err, rtmpsFailureNote())
			}
			// A bind/port failure is not a certificate problem, so it must not
			// emit tls.reload_failed (and must not set tlsAlerted, which would
			// mask a later real certificate failure). The background retry keeps
			// logging it every 15 seconds until the port is free.
			return false
		}
		reloader.OnReloadError = func(err error) {
			alerts.Notify(tlsReloadFailedEvent("hot_reload", err))
		}
		tlsCfg := &tls.Config{
			GetCertificate: reloader.GetCertificate,
			MinVersion:     tls.VersionTLS12,
		}
		tlsAlerted.Store(false)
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
			if cfg.PlaintextRTMPEnabled() {
				log.Printf("WARNING: RTMPS_ENABLED=true but TLS_CERT_FILE/TLS_KEY_FILE are not set; RTMPS disabled, falling back to plain RTMP only")
			} else {
				log.Printf("WARNING: RTMPS_ENABLED=true but TLS_CERT_FILE/TLS_KEY_FILE are not set; RTMPS disabled and plaintext RTMP is auto-disabled, so no ingest listener is active (set the TLS files or RTMP_ALLOW_PLAINTEXT=true)")
			}
		default:
			if !tryStartRTMPS("startup", true) {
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
							if tryStartRTMPS("background_retry", false) {
								return
							}
						}
					}
				}()
			}
		}
	}
	if !rtmpActive && !rtmpsActive.Load() {
		switch {
		case cfg.RTMPSEnabled && cfg.TLSCertFile != "" && cfg.TLSKeyFile != "":
			log.Printf("WARNING: no ingest listener is active yet; waiting for the RTMPS certificate (plaintext RTMP stays disabled)")
		case cfg.RTMPSEnabled && cfg.RTMPEnabled:
			log.Printf("WARNING: no ingest listener is active: RTMPS is misconfigured (TLS_CERT_FILE/TLS_KEY_FILE unset) and plaintext RTMP is auto-disabled")
		default:
			log.Printf("WARNING: no ingest listener is active (RTMP_ENABLED=false and RTMPS unavailable)")
		}
	}
	if cfg.RTMPSEnabled && !rtmpsActive.Load() {
		if cfg.TLSCertFile != "" && cfg.TLSKeyFile != "" {
			log.Printf("WARNING: RTMPS_ENABLED=true but RTMPS is not active yet; the WebUI will show RTMPS URLs once it comes up")
		} else {
			log.Printf("WARNING: RTMPS_ENABLED=true but RTMPS is not active; the WebUI will hide RTMPS URLs")
		}
	}

	// Stall detection: alert when a connected publisher stops sending media.
	if cfg.AlertStallSec > 0 {
		monitor := newStallMonitor(hub, time.Duration(cfg.AlertStallSec)*time.Second, nil, alerts.Notify)
		go runStallMonitor(sigCtx, monitor, time.Second)
	}

	router := api.NewRouter(api.Options{
		PublicDomain:              cfg.PublicDomain,
		RTMPEnabled:               rtmpActive,
		RTMPPort:                  cfg.RTMPPort,
		RTMPSEnabled:              rtmpsActive.Load(),
		RTMPSPort:                 cfg.RTMPSPort,
		RTMPSPublicHost:           cfg.RTMPSPublicHost,
		RTMPSPublicPort:           cfg.RTMPSPublicPort,
		RTMPSActive:               rtmpsActive.Load,
		RelayAllowPrivateNetworks: cfg.RelayAllowPrivateNetworks,
		StreamKeyLocker:           keyLocker,
		LiveOneTimeTracker:        lifecycle,
		Alerts:                    alerts,
		AlertAllowPrivateNetworks: cfg.AlertAllowPrivateNetworks,
		Recorder:                  recorder,
		RecordingUploads:          uploads,
		AuditRetentionDays:        cfg.AuditRetentionDays,
		AuditMaxEntries:           cfg.AuditMaxEntries,
		Version:                   version,
		Commit:                    commit,
		BuildTime:                 buildTime,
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
	// Shutdown-terminated streams must not consume their one-time secrets:
	// the broadcast is only being interrupted by a restart, not ending.
	lifecycle.shuttingDown.Store(true)
	log.Printf("shutting down...")

	router.Close()
	// Mark and kick active publishers before closing the ingest server so
	// shutdown disconnects never start a grace period (and one-time secrets
	// are not consumed by a restart).
	hub.KickAll()
	ingest.Close()
	// Finalize any publisher that registered while the shutdown kick was
	// running (Close prevents new publishes from starting relay sessions).
	hub.KickAll()
	relays.StopAll()
	if recorder != nil {
		// Streams finalize their recordings through the lifecycle on KickAll;
		// Close flushes anything left and stops the retention sweeper.
		recorder.Close()
	}
	if uploads != nil {
		// Close after the recorder so files finalized during shutdown are
		// persisted; interrupted uploads stay pending for the next start.
		uploads.Close()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		_ = httpSrv.Close()
	}
	log.Printf("bye")
}
