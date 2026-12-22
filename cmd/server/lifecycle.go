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
				StreamKeyID:  t.StreamKeyID,
				Platform:     t.Platform,
				Name:         t.Name,
				RTMPURL:      t.RTMPURL,
				StreamSecret: t.StreamSecret,
				Enabled:      t.IsEnabled,
			})
		}
		lc.startSecrets.Store(s, startSecrets)
		return cfgs
	})
}

// onPublishEnd stops the relay session for s and clears the one-time stream
// secrets used by this broadcast (see db.ClearOneTimeSecrets for the rotation
// rules). Cleanup is skipped when the server is shutting down or when a newer
// stream has already replaced s in the hub: those secrets belong to the newer
// broadcast and must not be consumed here.
func (lc *relayLifecycle) onPublishEnd(s *rtmp.Stream) {
	if s == nil {
		return
	}
	keyID := s.Info.StreamKeyID
	unlock := lc.locker.Lock(keyID)
	defer unlock()
	lc.relays.StopStream(s)
	v, ok := lc.startSecrets.LoadAndDelete(s)
	if !ok || lc.shuttingDown.Load() {
		return
	}
	if cur := lc.hub.FindByStreamKeyID(keyID); cur != nil && cur != s {
		return
	}
	startSecrets := v.(map[int64]string)
	ctx, cancel := context.WithTimeout(context.Background(), oneTimeCleanupTimeout)
	defer cancel()
	cleared, err := lc.db.ClearOneTimeSecrets(ctx, keyID, startSecrets)
	if err != nil {
		lc.log("clear one-time relay secrets for stream key %d: %v", keyID, err)
	} else if cleared > 0 {
		lc.log("cleared %d one-time relay secret(s) for stream key %d", cleared, keyID)
	}
}
