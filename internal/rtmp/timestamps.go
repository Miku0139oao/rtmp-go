package rtmp

// TimestampRebaser maps a publisher's raw 32-bit RTMP timestamps onto a
// stream-relative timeline starting at 0. It tolerates out-of-order packets
// (never producing a negative or wrapped value) and 32-bit wraparound of the
// publisher's millisecond clock.
type TimestampRebaser struct {
	haveBase bool
	base     int64
	haveLast bool
	lastRaw  uint32
	ext      int64
	lastOut  uint32
	reset    bool
	// floor is the minimum output after a discontinuity. It is raised as the
	// new epoch advances so the output timeline stays non-decreasing across
	// (and after) a publisher that restarted its clock.
	haveFloor bool
	floor     uint32
}

// Discontinuity marks a publisher clock discontinuity (for example a publisher
// that reconnected during the ingest grace period and restarted its
// timestamps at 0). The next Map call continues the output timeline from the
// last mapped timestamp instead of jumping backwards; later timestamps are
// offset from the new raw value and clamped so they never fall below the last
// timestamp already emitted. Calling it before the first Map is a no-op.
func (r *TimestampRebaser) Discontinuity() {
	if !r.haveBase {
		return
	}
	r.reset = true
}

// Map converts a raw timestamp (milliseconds) to a 32-bit relative timestamp.
// The first mapped timestamp becomes 0; later timestamps are offset from it.
func (r *TimestampRebaser) Map(raw uint32) uint32 {
	if r.reset {
		r.reset = false
		r.ext = 0
		r.base = int64(raw) - int64(r.lastOut)
		r.lastRaw = raw
		r.haveLast = true
		r.haveBase = true
		// A later packet whose raw timestamp is smaller than this anchor (for
		// example interleaved audio that started at 0 after a video keyframe at
		// 40ms) must not move the downstream timeline backwards.
		r.haveFloor = true
		r.floor = r.lastOut
		return r.lastOut
	}
	if r.haveLast && raw < r.lastRaw && r.lastRaw-raw > 1<<31 {
		// A large backward jump means the publisher's 32-bit clock wrapped.
		r.ext += int64(1) << 32
	}
	r.lastRaw = raw
	r.haveLast = true

	total := r.ext + int64(raw)
	if !r.haveBase {
		r.base = total
		r.haveBase = true
	}
	d := total - r.base
	if d < 0 {
		d = 0
	}
	if d > 0xFFFFFFFF {
		d = 0xFFFFFFFF
	}
	if r.haveFloor && d < int64(r.floor) {
		d = int64(r.floor)
	}
	r.lastOut = uint32(d)
	if r.haveFloor {
		r.floor = r.lastOut
	}
	return r.lastOut
}
