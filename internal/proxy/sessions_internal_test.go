// SessionTracker bounds (#40): the session key is client-controlled
// (X-Session-Id), so the tracker must bound its cardinality and key size
// no matter what a flood of unique ids throws at it.
package proxy

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSessionTrackerCardinalityCap(t *testing.T) {
	s := NewSessionTracker()
	// Far more distinct sessions than the cap, all "fresh" (no age sweep
	// can help): the map must stay bounded at the cap.
	for i := 0; i < sessionMax+5000; i++ {
		s.Mark(fmt.Sprintf("sess-%d", i))
	}
	s.mu.Lock()
	n := len(s.seen)
	s.mu.Unlock()
	if n > sessionMax {
		t.Errorf("tracked sessions = %d, want <= cap %d", n, sessionMax)
	}
	// The freshest marks survive (recent sessions are what drain mode needs).
	if !s.Recent(fmt.Sprintf("sess-%d", sessionMax+4999)) {
		t.Error("the newest mark must be tracked")
	}
}

func TestSessionTrackerKeySizeBounded(t *testing.T) {
	s := NewSessionTracker()
	huge := strings.Repeat("s", 1<<20) // a megabyte X-Session-Id
	s.Mark(huge)
	s.mu.Lock()
	var stored int
	for k := range s.seen {
		stored = len(k)
	}
	s.mu.Unlock()
	if stored > 128 {
		t.Errorf("stored key length = %d, want the hashed form (bounded)", stored)
	}
	// Mark and Recent must agree on the normalized key.
	if !s.Recent(huge) {
		t.Error("Recent(marked huge session) = false — key normalization mismatch")
	}
	other := strings.Repeat("s", 1<<20-1) + "t"
	if s.Recent(other) {
		t.Error("a distinct huge session must not share the key")
	}
	// Short ids keep their raw form (and stay consistent both ways).
	s.Mark("abc")
	if !s.Recent("abc") {
		t.Error("short session lost")
	}
}

func TestSessionTrackerPrunesOnInsert(t *testing.T) {
	old := drainSessionWindow
	drainSessionWindow = 20 * time.Millisecond
	defer func() { drainSessionWindow = old }()

	s := NewSessionTracker()
	s.Mark("stale-one")
	time.Sleep(40 * time.Millisecond)
	// The amortized insert sweep (every sessionSweep marks) must drop the
	// expired entry without any timer: mark past the sweep interval.
	for i := 0; i < sessionSweep+2; i++ {
		s.Mark(fmt.Sprintf("fresh-%d", i))
	}
	s.mu.Lock()
	_, stale := s.seen[sessionKey("stale-one")]
	n := len(s.seen)
	s.mu.Unlock()
	if stale {
		t.Error("expired entry survived the insert sweep")
	}
	if n != sessionSweep+2 {
		t.Errorf("tracked = %d, want the %d fresh sessions", n, sessionSweep+2)
	}
}

// #40 (ocr round): eviction is oldest-LAST-MARK first, not oldest-insertion
// first — a re-marked session moved its live entry to a newer bucket, and
// the stale copy left in the old bucket must be skipped, not evicted.
func TestSessionTrackerReMarkSurvives(t *testing.T) {
	s := NewSessionTracker()
	s.Mark("veteran") // the oldest insertion of them all
	for i := 0; i < sessionMax-1; i++ {
		s.Mark(fmt.Sprintf("f-%d", i))
	}
	s.Mark("veteran") // re-mark: moves to the current bucket
	s.Mark("push")    // one past the cap: evicts exactly one entry
	if !s.Recent("veteran") {
		t.Error("re-marked session was evicted — the stale bucket copy was not skipped")
	}
	if s.Recent("f-0") {
		t.Error("the oldest never-re-marked session should have been the eviction")
	}
}
