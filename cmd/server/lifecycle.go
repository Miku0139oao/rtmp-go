package main

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"rtmp-relay/internal/api"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

const oneTimeCleanupTimeout = 5 * time.Second

// relayLifecycle wires publish start/end to relay workers and one-time stream
// secret cleanup. It lives outside main so tests can drive the same logic.
type relayLifecycle struct {
	hub          *rtmp.Hub
	db           *db.DB
	relays       *rtmp.RelayManager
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
	logf         func(format string, args ...any)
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
	v, ok := lc.startSecrets.Load(s)
	if !ok {
		// The broadcast has not taken its snapshot yet; onPublishStart queries
		// the bindings after this call and will capture the secret itself.
		return
	}
	secrets, ok := v.(map[int64]string)
	if !ok {
		return
	}
	if _, exists := secrets[relayID]; exists {
		return
	}
	secrets[relayID] = secret
}

// onPublishStart attaches the relay session for s and snapshots the one-time
// secrets in use so they can be consumed when this broadcast ends. The stream
// key lock is shared with the API router, so relay edits for the same key
// cannot interleave with the snapshot or the end-of-broadcast cleanup.
func (lc *relayLifecycle) onPublishStart(s *rtmp.Stream) {
	if s == nil {
		return
	}
	unlock := lc.locker.Lock(s.Info.StreamKeyID)
	defer unlock()
	lc.cleanupMu.Lock()
	defer lc.cleanupMu.Unlock()
	lc.relays.StartStream(s, func() []rtmp.RelayTargetConfig {
		ctx, cancel := context.WithTimeout(context.Background(), oneTimeCleanupTimeout)
		defer cancel()
		targets, err := lc.db.ListRelayTargetsByStreamKey(ctx, s.Info.StreamKeyID)
		if err != nil {
			lc.log("load relay targets for stream key %d: %v", s.Info.StreamKeyID, err)
			return nil
		}
		cfgs := make([]rtmp.RelayTargetConfig, 0, len(targets))
		startSecrets := make(map[int64]string)
		for _, t := range targets {
			if t.IsOneTime && t.StreamSecret != "" {
				startSecrets[t.ID] = t.StreamSecret
			}
			cfgs = append(cfgs, rtmp.RelayTargetConfig{
				ID:           t.ID,
				StreamKeyID:  s.Info.StreamKeyID,
				Platform:     t.Platform,
				Name:         t.Name,
				RTMPURL:      t.RTMPURL,
				StreamSecret: t.StreamSecret,
				Enabled:      t.IsEnabled,
			})
		}
		// A new broadcast takes over cleanup for this key; any snapshot kept
		// from a replaced stream is superseded by this one.
		lc.pendingSecrets.Delete(s.Info.StreamKeyID)
		lc.startSecrets.Store(s, startSecrets)
		return cfgs
	})
}

// onPublishEnd stops the relay session for s and clears the one-time stream
// secrets used by this broadcast (see db.ClearOneTimeSecrets for the rotation
// rules). Cleanup is skipped when the server is shutting down or when a newer
// stream has already replaced s in the hub and started its own broadcast:
// those secrets belong to the newer broadcast and must not be consumed here.
// Shared one-time secrets used by another still-live stream key are kept until
// the last live broadcast using them ends.
func (lc *relayLifecycle) onPublishEnd(s *rtmp.Stream) {
	if s == nil {
		return
	}
	keyID := s.Info.StreamKeyID
	unlock := lc.locker.Lock(keyID)
	defer unlock()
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
	if cur := lc.hub.FindByStreamKeyID(keyID); cur != nil && cur != s {
		// A newer stream replaced s while this broadcast was ending. If that
		// stream never started its own broadcast (e.g. its publish recheck
		// failed), keep this snapshot pending so the secrets are still
		// consumed when the replacement ends.
		if hasEntry {
			if _, started := lc.startSecrets.Load(cur); !started {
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
		if st.Info.StreamKeyID != keyID {
			liveKeyIDs = append(liveKeyIDs, st.Info.StreamKeyID)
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
