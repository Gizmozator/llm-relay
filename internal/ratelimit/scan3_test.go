// Scan-3 batch (#137): the full-refill TTL clamp against the float→int64
// overflow, and the FailureTracker eviction early return after the TTL
// sweep already made room.
package ratelimit

import (
	"strconv"
	"testing"
	"time"
)

// [REAL] burst/rate beyond ~292 years overflows the time.Duration
// conversion into a negative ttl, which makes the TTL sweep match every
// bucket and wipe the store on each at-cap call — the tier silently stops
// limiting instead of bounding memory. Absurd values must degrade to
// "never expires".
func TestStoreTTLClampedOnAbsurdRate(t *testing.T) {
	// burst/rate = 1e18 s ≈ 3×10^10 years: the raw conversion wraps.
	s := NewStore(Rate{Rate: 1e-9, Burst: 1e9}, 10)
	now := time.Now()
	for i := 0; i < 10; i++ {
		s.Allow(string(rune('a'+i)), now)
	}
	if s.Len() != 10 {
		t.Fatalf("setup: %d buckets", s.Len())
	}
	s.Allow("k11", now) // at cap: the sweep must NOT wipe the fresh buckets
	if n := s.Len(); n != 10 {
		t.Fatalf("store = %d buckets after an at-cap insert, want 10 (ttl overflowed negative and the sweep wiped the live set)", n)
	}
}

// [REAL] When the TTL sweep alone brought the tracker below MaxEntries but
// it was still above the 90% target, the LRU pass evicted len-target
// entries that did not need evicting — an inflated overage is exactly what
// reached live lockouts in the comparator order. The sweep result must be
// honored (the Store.evictLocked early return, mirrored).
func TestTrackerEvictSkipsLRUWhenSweepMadeRoom(t *testing.T) {
	f := NewFailureTracker(Lockout{
		Threshold: 5, Base: time.Minute, Max: time.Hour,
		IdleTTL: time.Minute, MaxEntries: 100,
	})
	t0 := time.Now()
	// 5 pairs that will go idle past the TTL, then 95 fresh pairs.
	for i := 0; i < 5; i++ {
		f.Record("idle"+strconv.Itoa(i), t0)
	}
	t1 := t0.Add(2 * time.Minute)
	for i := 0; i < 95; i++ {
		f.Record("fresh"+strconv.Itoa(i), t1)
	}
	// The 100th pair trips the cap: the sweep drops the 5 idle ones, which
	// already leaves room — the LRU pass must not evict 5 more.
	f.Record("z", t1)
	if n := f.Len(); n != 96 {
		t.Fatalf("tracker = %d entries, want 96 (LRU evicted fresh entries the sweep made room for)", n)
	}
}
