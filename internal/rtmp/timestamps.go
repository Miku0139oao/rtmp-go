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
}

// Map converts a raw timestamp (milliseconds) to a 32-bit relative timestamp.
// The first mapped timestamp becomes 0; later timestamps are offset from it.
func (r *TimestampRebaser) Map(raw uint32) uint32 {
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
	return uint32(d)
}
