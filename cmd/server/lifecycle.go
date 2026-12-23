package main

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/api"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/record"
	"rtmp-relay/internal/rtmp"
)

const oneTimeCleanupTimeout = 5 * time.Second

// relayLifecycle wires publish start/end to relay workers and one-time stream
// secret cleanup. It lives outside main so tests can drive the same logic.
type relayLifecycle struct {
	hub    *rtmp.Hub
	db     *db.DB
	relays *rtmp.RelayManager
	// recorder, when set, writes a local FLV backup of live streams whose
	// stream key has recording enabled (global RECORD_ENABLED must also be on).
	recorder     *record.Manager
	locker       *api.StreamKeyLocker
	startSecrets sync.Map // *rtmp.Stream -> map[int64]string
	// pendingSecrets holds the startSecrets snapshot of a stream that was
	// replaced in the hub before the replacement broadcast started. It is
	// consumed if the replacement ends without ever taking a snapshot (e.g.
	// it fails its publish recheck), and discarded when a replacement starts.
	pendingSecrets sync.Map // int64 (stream key id) -> map[int64]string
	// cleanupMu serialises relay session start/end (and one-time secret
	// cleanup) across stream keys so a broadcast starting on one key cannot
	// load a shared one-time secret while another key's end-of-broadcast
	// cleanup is clearing it. Always taken after the per-key stripe lock.
	cleanupMu    sync.Mutex
	shuttingDown atomic.Bool
	// alertNotify, when set, receives ingest lifecycle alerts (currently
	// ingest.disconnected). It must be non-blocking.
	alertNotify func(alert.Event)
	logf        func(format string, args ...any)
}

func newRelayLifecycle(hub *rtmp.Hub, database *db.DB, relays *rtmp.RelayManager, locker *api.StreamKeyLocker) *relayLifecycle {
	if locker == nil {
		locker = api.NewStreamKeyLocker()
	}
	return &relayLifecycle{hub: hub, db: database, relays: relays, locker: locker, logf: log.Printf}
}

func (lc *relayLifecycle) log(format string, args ...any) {
	if lc.logf != nil {
		lc.logf(format, args...)
	}
}

// TrackLiveOneTimeSecret records a one-time secret that became active on an
// already-live stream key mid-broadcast (target created or bound after the
// broadcast started). The caller (API layer) holds the stream key lock, which
// serialises this with onPublishStart/onPublishEnd for the same key. An
// existing snapshot entry is kept so a secret rotated during the broadcast is
// still preserved for the next one (see db.ClearOneTimeSecrets).
func (lc *relayLifecycle) TrackLiveOneTimeSecret(streamKeyID, relayID int64, secret string) {
	if secret == "" {
		return
	}
	s := lc.hub.FindByStreamKeyID(streamKeyID)
	if s == nil {
		return
	}
	add := func(secrets map[int64]string) {
		if _, exists := secrets[relayID]; !exists {
			secrets[relayID] = secret
		}
	}
	if v, ok := lc.startSecrets.Load(s); ok {
		if secrets, ok := v.(map[int64]string); ok {
			add(secrets)
		}
		return
	}
	// The replacement stream has not stored its snapshot yet (onPublishStart
	// holds the stripe, so it will query the bindings after this call and
	// capture the secret itself). If an older broadcast's snapshot is parked
	// pending, add the secret there so it survives the merge at start or the
	// cleanup when the replacement ends without starting.
	if p, ok := lc.pendingSecrets.Load(streamKeyID); ok {
		if pending, ok := p.(map[int64]string); ok {
			add(pending)
		}
	}
}

// onPublishStart attaches the relay session for s and snapshots the one-time
// secrets in use so they can be consumed when this broadcast ends. The stream
// key lock is shared with the API router, so relay edits for the same key
// cannot interleave with the snapshot or the end-of-broadcast cleanup.
func (lc *relayLifecycle) onPublishStart(s *rtmp.Stream) {
	if s == nil {
		return
	}
	if lc.shuttingDown.Load() {
		// A publish that raced shutdown must not start relay workers after
		// relays.StopAll has run.
		return
	}
	unlock := lc.locker.Lock(s.Info().StreamKeyID)
	defer unlock()
	// Relays are started under cleanupMu; the recording start does not touch
	// relay state or one-time secrets, so it runs outside cleanupMu.
	func() {
		lc.cleanupMu.Lock()
		defer lc.cleanupMu.Unlock()
		if lc.shuttingDown.Load() {
			return
		}
		// Scheduled next-broadcast overrides are consumed atomically with the
		// session start (before the first election) and then cleared from the
		// database so the plan applies to exactly one broadcast.
		planCtx, planCancel := context.WithTimeout(context.Background(), oneTimeCleanupTimeout)
		keyPlan, planErr := lc.db.ListRelayPlanOverrides(planCtx, s.Info().StreamKeyID)
		planCancel()
		planLoaded := planErr == nil
		if planErr != nil {
			lc.log("load relay plan for stream key %d: %v", s.Info().StreamKeyID, planErr)
			keyPlan = nil
		}
		targetsLoaded := false
		started := lc.relays.StartStreamWithPlan(s, func() []rtmp.RelayTargetConfig {
			ctx, cancel := context.WithTimeout(context.Background(), oneTimeCleanupTimeout)
			defer cancel()
			targets, err := lc.db.ListRelayTargetsByStreamKey(ctx, s.Info().StreamKeyID)
			if err != nil {
				lc.log("load relay targets for stream key %d: %v", s.Info().StreamKeyID, err)
			} else {
				targetsLoaded = true
			}
			cfgs := make([]rtmp.RelayTargetConfig, 0, len(targets))
			startSecrets := make(map[int64]string)
			for _, t := range targets {
				if t.IsOneTime && t.StreamSecret != "" {
					startSecrets[t.ID] = t.StreamSecret
				}
				var candidateKey int64
				if t.PreferredStreamKeyID != nil {
					candidateKey = *t.PreferredStreamKeyID
				}
				cfgs = append(cfgs, rtmp.RelayTargetConfig{
					ID:                   t.ID,
					StreamKeyID:          s.Info().StreamKeyID,
					Platform:             t.Platform,
					Name:                 t.Name,
					RTMPURL:              t.RTMPURL,
					StreamSecret:         t.StreamSecret,
					Enabled:              t.IsEnabled,
					IsOneTime:            t.IsOneTime,
					CandidateStreamKeyID: candidateKey,
					BindingDisabled:      t.BindingDisabled,
				})
			}
			// A new broadcast takes over cleanup for this key. Carry over entries
			// parked by a replaced broadcast that never started so one-time secrets
			// from the previous broadcast are still consumed when this one ends;
			// fresh entries win because they reflect what this broadcast uses.
			if prev, ok := lc.pendingSecrets.LoadAndDelete(s.Info().StreamKeyID); ok {
				if old, ok := prev.(map[int64]string); ok {
					for id, secret := range old {
						if _, exists := startSecrets[id]; !exists {
							startSecrets[id] = secret
						}
					}
				}
			}
			lc.startSecrets.Store(s, startSecrets)
			return cfgs
		}, keyPlan)
		// Only consume the stored plan when it was actually loaded and the
		// target list loaded too (otherwise setTargets would have dropped the
		// merged overrides): a transient load error must leave the plan for the
		// next broadcast rather than silently deleting it.
		if started && planLoaded && targetsLoaded {
			clearCtx, clearCancel := context.WithTimeout(context.Background(), oneTimeCleanupTimeout)
			if err := lc.db.ClearRelayPlanOverrides(clearCtx, s.Info().StreamKeyID); err != nil {
				lc.log("clear relay plan for stream key %d: %v", s.Info().StreamKeyID, err)
			}
			clearCancel()
		}
	}()
	if lc.shuttingDown.Load() {
		return
	}
	if lc.recorder != nil && lc.recorder.Enabled() {
		// Recording is independent of relay targets; the per-key toggle is read
		// fresh so edits made just before the broadcast are honoured. Start is
		// non-blocking (the writer runs on its own goroutine).
		rctx, rcancel := context.WithTimeout(context.Background(), oneTimeCleanupTimeout)
		key, kerr := lc.db.GetStreamKey(rctx, s.Info().StreamKeyID)
		rcancel()
		if kerr != nil {
			lc.log("load stream key %d for recording: %v", s.Info().StreamKeyID, kerr)
		} else if key.RecordEnabled {
			lc.recorder.Start(s)
		}
	}
}

// onPublishEnd stops the relay session for s and clears the one-time stream
// secrets used by this broadcast (see db.ClearOneTimeSecrets for the rotation
// rules). Cleanup is skipped when the server is shutting down or when a newer
// stream has already replaced s in the hub and started its own broadcast:
// that broadcast's snapshot takes over, with secrets only s knew about merged
// into it so they are still consumed when the replacement ends. Shared
// one-time secrets used by another still-live stream key are kept until the
// last live broadcast using them ends.
func (lc *relayLifecycle) onPublishEnd(s *rtmp.Stream) {
	if s == nil {
		return
	}
	unlock := lc.locker.Lock(s.Info().StreamKeyID)
	defer unlock()
	lc.finalizeStream(s)
}

// FinalizeKickedStream finalizes s when the caller already holds the stream
// key lock (StreamKeyLocker) for s's key, for example an API handler that
// kicked a stream in the grace state while holding that lock. Holding the lock
// across the hub removal and this call prevents a reconnect from starting a
// new broadcast with the kicked broadcast's one-time secrets.
func (lc *relayLifecycle) FinalizeKickedStream(s *rtmp.Stream) {
	if s == nil {
		return
	}
	lc.finalizeStream(s)
}

// finalizeStream stops the relay session for s and clears the one-time stream
// secrets used by this broadcast (see db.ClearOneTimeSecrets for the rotation
// rules). The caller holds the stream key lock and relay cleanup is serialised
// with cleanupMu. Cleanup is skipped when the server is shutting down or when
// a newer stream has already replaced s in the hub and started its own
// broadcast: that broadcast's snapshot takes over, with secrets only s knew
// about merged into it so they are still consumed when the replacement ends.
// Shared one-time secrets used by another still-live stream key are kept until
// the last live broadcast using them ends.
func (lc *relayLifecycle) finalizeStream(s *rtmp.Stream) {
	keyID := s.Info().StreamKeyID
	if lc.recorder != nil {
		// Signal the backup recording to finish even during shutdown. Stop is
		// non-blocking: the writer flushes and closes the file in the
		// background, so this never holds cleanupMu or the stream-key lock on
		// disk I/O.
		lc.recorder.Stop(s)
	}
	lc.cleanupMu.Lock()
	defer lc.cleanupMu.Unlock()
	lc.relays.StopStream(s)
	v, hasEntry := lc.startSecrets.LoadAndDelete(s)
	if lc.shuttingDown.Load() {
		return
	}
	var startSecrets map[int64]string
	if hasEntry {
		startSecrets = v.(map[int64]string)
	}
	// A publisher that disconnected on its own (not an admin kick, a
	// replacement publish or server shutdown) is worth an alert regardless of
	// the one-time secret bookkeeping below. This runs before the replacement
	// check so a reconnect that registers in between cannot silence the alert.
	if !s.IntentionalStop() && lc.alertNotify != nil {
		lc.alertNotify(ingestDisconnectedEvent(s, time.Now().UTC()))
	}
	if cur := lc.hub.FindByStreamKeyID(keyID); cur != nil && cur != s {
		// A newer stream replaced s while this broadcast was ending. If that
		// stream already took its snapshot, merge entries it does not know
		// about (targets unbound mid-broadcast) so those secrets are still
		// consumed when the replacement ends; if it has not started yet (or
		// its publish recheck fails), keep this snapshot pending instead.
		if hasEntry {
			if v, started := lc.startSecrets.Load(cur); started {
				if curSecrets, ok := v.(map[int64]string); ok {
					for id, secret := range startSecrets {
						if _, exists := curSecrets[id]; !exists {
							curSecrets[id] = secret
						}
					}
				}
			} else {
				lc.pendingSecrets.Store(keyID, startSecrets)
			}
		}
		return
	}
	if !hasEntry {
		p, ok := lc.pendingSecrets.LoadAndDelete(keyID)
		if !ok {
			return
		}
		startSecrets = p.(map[int64]string)
	}
	// Other stream keys that are still live may be bound to the same shared
	// one-time targets and still relaying with this broadcast's secret.
	liveKeyIDs := make([]int64, 0)
	for _, st := range lc.hub.ActiveStreams() {
		if st.Info().StreamKeyID != keyID {
			liveKeyIDs = append(liveKeyIDs, st.Info().StreamKeyID)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), oneTimeCleanupTimeout)
	defer cancel()
	cleared, err := lc.db.ClearOneTimeSecrets(ctx, keyID, startSecrets, liveKeyIDs)
	if err != nil {
		lc.log("clear one-time relay secrets for stream key %d: %v", keyID, err)
	} else if cleared > 0 {
		lc.log("cleared %d one-time relay secret(s) for stream key %d", cleared, keyID)
	}
}
