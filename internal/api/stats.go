package api

import (
	"sync"
	"time"

	"rtmp-relay/internal/rtmp"
)

// StreamSample holds derived per-stream rates for the latest one-second window.
type StreamSample struct {
	BitrateKbps float64
	FPS         float64
}

// relaySampleKey identifies one relay worker: shared relay targets run one
// worker per live bound stream key, so samples must be kept per (key, target).
type relaySampleKey struct {
	streamKeyID int64
	targetID    int64
}

// StatsEngine converts hub/relay cumulative counters into per-second bitrates
// and FPS values. Tick is called once per second by the router's stats loop.
type StatsEngine struct {
	hub    *rtmp.Hub
	relays *rtmp.RelayManager

	mu               sync.Mutex
	lastTick         time.Time
	prevStreamBytes  map[uint64]uint64
	prevStreamFrames map[uint64]uint64
	prevRelayBytes   map[relaySampleKey]uint64
	streamSamples    map[uint64]StreamSample
	relaySamples     map[relaySampleKey]float64
}

// NewStatsEngine creates a StatsEngine.
func NewStatsEngine(hub *rtmp.Hub, relays *rtmp.RelayManager) *StatsEngine {
	return &StatsEngine{
		hub:              hub,
		relays:           relays,
		prevStreamBytes:  make(map[uint64]uint64),
		prevStreamFrames: make(map[uint64]uint64),
		prevRelayBytes:   make(map[relaySampleKey]uint64),
		streamSamples:    make(map[uint64]StreamSample),
		relaySamples:     make(map[relaySampleKey]float64),
	}
}

// Tick computes the latest rates from cumulative counters.
func (e *StatsEngine) Tick(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()

	dt := 1.0
	if !e.lastTick.IsZero() {
		if d := now.Sub(e.lastTick).Seconds(); d > 0 {
			dt = d
		}
	}

	snaps := e.hub.Snapshots()
	streamSamples := make(map[uint64]StreamSample, len(snaps))
	prevBytes := make(map[uint64]uint64, len(snaps))
	prevFrames := make(map[uint64]uint64, len(snaps))
	for _, s := range snaps {
		prevBytes[s.ID] = s.BytesIn
		prevFrames[s.ID] = s.VideoFrames
		if prev, ok := e.prevStreamBytes[s.ID]; ok {
			dBytes := s.BytesIn - prev
			dFrames := uint64(0)
			if pf, ok := e.prevStreamFrames[s.ID]; ok && s.VideoFrames >= pf {
				dFrames = s.VideoFrames - pf
			}
			streamSamples[s.ID] = StreamSample{
				BitrateKbps: float64(dBytes) * 8 / 1000 / dt,
				FPS:         float64(dFrames) / dt,
			}
		} else {
			// First sighting: average over the stream's age so the first tick
			// already shows a meaningful number.
			age := now.Sub(s.StartedAt).Seconds()
			if age < 0.2 {
				age = 0.2
			}
			streamSamples[s.ID] = StreamSample{
				BitrateKbps: float64(s.BytesIn) * 8 / 1000 / age,
				FPS:         float64(s.VideoFrames) / age,
			}
		}
	}

	relaySamples := make(map[relaySampleKey]float64)
	prevRelay := make(map[relaySampleKey]uint64)
	for streamKeyID, list := range e.relays.AllSnapshots() {
		for _, r := range list {
			if r.State == rtmp.RelayStateStandby {
				// Standby keys have no worker yet; skipping them keeps the first
				// active tick from reporting the worker's initial burst as bitrate.
				continue
			}
			k := relaySampleKey{streamKeyID: streamKeyID, targetID: r.TargetID}
			prevRelay[k] = r.BytesSent
			if prev, ok := e.prevRelayBytes[k]; ok {
				dBytes := uint64(0)
				if r.BytesSent >= prev {
					dBytes = r.BytesSent - prev
				}
				relaySamples[k] = float64(dBytes) * 8 / 1000 / dt
			} else {
				relaySamples[k] = 0
			}
		}
	}

	e.prevStreamBytes = prevBytes
	e.prevStreamFrames = prevFrames
	e.prevRelayBytes = prevRelay
	e.streamSamples = streamSamples
	e.relaySamples = relaySamples
	e.lastTick = now
}

// Stream returns the latest sample for a stream runtime ID.
func (e *StatsEngine) Stream(id uint64) (StreamSample, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, ok := e.streamSamples[id]
	return s, ok
}

// Relay returns the latest bitrate (kbps) for the relay worker of targetID in
// streamKeyID's live session.
func (e *StatsEngine) Relay(streamKeyID, targetID int64) (float64, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, ok := e.relaySamples[relaySampleKey{streamKeyID: streamKeyID, targetID: targetID}]
	return v, ok
}
