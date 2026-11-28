// Scan-2 hardening tests: eviction policy must not undo the limits it
// enforces (#58 drained-bucket refill, #59 live-lockout eviction), and the
// exported Lockout struct's zero-value hazards must be clamped at the
// constructor (#60 Max=0 never locks, #61 IdleTTL<=0 makes the threshold
// unreachable).
package ratelimit

import (
	"strconv"
	"testing"
	"time"
)

// #58: a key-space flood pinned at the cap must not keep a chosen DRAINED
// bucket evicted so its owner refills for free. Fullest-credit-first
// eviction churns the flood's own full buckets instead; the victim's
// drained state survives.
func TestEvictionSparesDrainedVictim(t *testing.T) {
	now := time.Now()
	s := NewStore(Rate{Rate: 0.001, Burst: 10}, 20) // ttl ≈ 2.8 h: no refill drift
	// Drain the victim to empty.
	for i := 0; i < 10; i++ {
		if ok, _ := s.Allow("victim", now); !ok {
			t.Fatal("victim should still have burst left while draining")
		}
	}
	if ok, _ := s.Allow("victim", now); ok {
		t.Fatal("drained victim must be denied")
	}
	// Flood fresh keys (each full-minus-one) past the cap, forcing the LRU
	// pass. The victim is the OLDEST last-touch — plain LRU evicts it.
	for i := 0; i < 25; i++ {
		s.Allow("flood-"+strconv.Itoa(i), now.Add(time.Duration(i)*time.Millisecond))
	}
	if ok, _ := s.Allow("victim", now.Add(5*time.Millisecond)); ok {
		t.Fatal("eviction recreated the drained victim at full burst — the flood refilled it")
	}
}

// #59: the tracker's LRU pass must evict unlocked entries before a pair
// serving a live lockout — a username-spray pinned at the cap may not keep
// undoing the victim pair's lockout.
func TestEvictionSparesLiveLockout(t *testing.T) {
	now := time.Now()
	f := NewFailureTracker(Lockout{
		Threshold: 2, Base: time.Hour, Max: time.Hour,
		IdleTTL: time.Hour, MaxEntries: 10,
	})
	// Lock the victim pair out (2 fails → 1 h lockout).
	f.Record("victim", now)
	f.Record("victim", now)
	if locked, _ := f.Locked("victim", now); !locked {
		t.Fatal("victim pair must be locked out")
	}
	// Spray fresh unlocked pairs past the cap.
	for i := 0; i < 15; i++ {
		f.Record("spray-"+strconv.Itoa(i), now.Add(time.Duration(i)*time.Millisecond))
	}
	if locked, _ := f.Locked("victim", now.Add(10*time.Millisecond)); !locked {
		t.Fatal("spray eviction dropped the victim's live lockout")
	}
}

// #60: a Lockout literal with Max=0 passes enabled() but clamps every
// lockout to zero — the tier silently never locks. The constructor must
// fall back to the shipped escalation cap.
func TestLockoutZeroMaxClamped(t *testing.T) {
	now := time.Now()
	f := NewFailureTracker(Lockout{Threshold: 3, Base: 30 * time.Second, Max: 0, IdleTTL: time.Hour})
	f.Record("k", now)
	f.Record("k", now)
	dur := f.Record("k", now)
	if dur <= 0 {
		t.Fatalf("Max=0 silently disabled lockout (Record returned %v)", dur)
	}
	if locked, _ := f.Locked("k", now); !locked {
		t.Fatal("pair must be locked after threshold")
	}
}

// #61: IdleTTL<=0 makes the idle-reset fire on every failure (fails reset
// to 1), so the threshold is unreachable. The constructor must fall back
// to the shipped idle window.
func TestLockoutZeroIdleTTLClamped(t *testing.T) {
	now := time.Now()
	f := NewFailureTracker(Lockout{Threshold: 3, Base: 30 * time.Second, Max: 15 * time.Minute, IdleTTL: 0})
	f.Record("k", now)
	f.Record("k", now)
	if dur := f.Record("k", now); dur <= 0 {
		t.Fatalf("IdleTTL=0 reset the streak every failure — threshold unreachable (got %v)", dur)
	}
}
