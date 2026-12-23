package rtmp

import "testing"

func TestTimestampRebaser(t *testing.T) {
	var r TimestampRebaser
	if got := r.Map(1000); got != 0 {
		t.Fatalf("first mapped timestamp = %d, want 0", got)
	}
	if got := r.Map(1040); got != 40 {
		t.Fatalf("second timestamp = %d, want 40", got)
	}
	if got := r.Map(1040); got != 40 {
		t.Fatalf("duplicate timestamp = %d, want 40", got)
	}
	// Small backward jitter is clamped, not treated as a wrap or underflow.
	if got := r.Map(1020); got != 20 {
		t.Fatalf("jittered timestamp = %d, want 20", got)
	}
	if got := r.Map(1040); got != 40 {
		t.Fatalf("timestamp after jitter = %d, want 40", got)
	}
}

func TestTimestampRebaserWraparound(t *testing.T) {
	var r TimestampRebaser
	if got := r.Map(0xFFFFFFF0); got != 0 {
		t.Fatalf("base = %d, want 0", got)
	}
	// 0xFFFFFFF0 -> 0x10 is +32ms across the 32-bit boundary.
	if got := r.Map(0x10); got != 0x20 {
		t.Fatalf("post-wrap timestamp = %d, want 32", got)
	}
	if got := r.Map(0x30); got != 0x40 {
		t.Fatalf("post-wrap timestamp = %d, want 64", got)
	}
}

func TestTimestampRebaserClampsAboveMax(t *testing.T) {
	// When more than 2^32-1 ms have elapsed relative to the base, the result
	// clamps at the maximum instead of wrapping back to 0 and staying there.
	var r TimestampRebaser
	if got := r.Map(0); got != 0 {
		t.Fatalf("base = %d, want 0", got)
	}
	if got := r.Map(0xFFFFFFF0); got != 0xFFFFFFF0 {
		t.Fatalf("near-max timestamp = %#x", got)
	}
	if got := r.Map(0x10); got != 0xFFFFFFFF {
		t.Fatalf("wrapped-past-max timestamp = %#x, want 0xFFFFFFFF", got)
	}
	if got := r.Map(0x20); got != 0xFFFFFFFF {
		t.Fatalf("later timestamp = %#x, want 0xFFFFFFFF", got)
	}
}

func TestTimestampRebaserDiscontinuity(t *testing.T) {
	var r TimestampRebaser
	// Discontinuity before any mapping is a no-op.
	r.Discontinuity()
	if got := r.Map(5000); got != 0 {
		t.Fatalf("first mapped timestamp = %d, want 0", got)
	}
	if got := r.Map(6000); got != 1000 {
		t.Fatalf("second timestamp = %d, want 1000", got)
	}
	// The publisher reconnects and restarts its clock at 0: output continues
	// from the last mapped value instead of jumping backwards.
	r.Discontinuity()
	if got := r.Map(0); got != 1000 {
		t.Fatalf("first timestamp after discontinuity = %d, want 1000", got)
	}
	if got := r.Map(40); got != 1040 {
		t.Fatalf("timestamp after discontinuity = %d, want 1040", got)
	}
	// Normal wrap handling resumes in the new epoch.
	if got := r.Map(80); got != 1080 {
		t.Fatalf("third timestamp after discontinuity = %d, want 1080", got)
	}
	// A discontinuity where the new publisher starts at a larger raw value
	// also continues monotonically from the last output.
	r.Discontinuity()
	if got := r.Map(9000); got != 1080 {
		t.Fatalf("first timestamp after second discontinuity = %d, want 1080", got)
	}
	if got := r.Map(9050); got != 1130 {
		t.Fatalf("timestamp after second discontinuity = %d, want 1130", got)
	}
	// A later packet whose raw timestamp is smaller than the anchor of the new
	// epoch (for example audio starting at 0 after a video keyframe at 40ms)
	// must not move the output below the last emitted timestamp.
	r.Discontinuity()
	if got := r.Map(40); got != 1130 {
		t.Fatalf("first timestamp after third discontinuity = %d, want 1130", got)
	}
	if got := r.Map(0); got != 1130 {
		t.Fatalf("regressed timestamp after discontinuity = %d, want 1130 (clamped)", got)
	}
	if got := r.Map(40); got != 1130 {
		t.Fatalf("timestamp at anchor = %d, want 1130", got)
	}
	if got := r.Map(80); got != 1170 {
		t.Fatalf("timestamp after anchor = %d, want 1170", got)
	}
	// A large anchor offset followed by a zero-based packet is clamped the same
	// way until the new epoch catches up with the previous output timeline.
	r.Discontinuity()
	if got := r.Map(500); got != 1170 {
		t.Fatalf("first timestamp after fourth discontinuity = %d, want 1170", got)
	}
	if got := r.Map(0); got != 1170 {
		t.Fatalf("zero-based packet after large anchor = %d, want 1170", got)
	}
	if got := r.Map(100); got != 1170 {
		t.Fatalf("packet still behind the floor = %d, want 1170", got)
	}
	if got := r.Map(600); got != 1270 {
		t.Fatalf("packet past the floor = %d, want 1270", got)
	}
}
