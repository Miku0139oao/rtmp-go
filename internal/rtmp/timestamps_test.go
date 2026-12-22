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
