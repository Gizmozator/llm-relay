// Session recency tracking for drain mode: which sessions are "currently
// running" so a draining backend can keep them while refusing new ones.
// Memory-only like the in-flight tracker — a relay restart falls back to
// usage_log (store.SessionRecent).
package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"sync"
	"time"
)

// drainSessionWindow is how recently a session must have been active to
// count as "currently running" while its backend drains (owner decision:
// 15 minutes). A var so tests can shrink it.
var drainSessionWindow = 15 * time.Minute

// The tracker's memory is bounded on BOTH axes (#40), because the session
// id is client-controlled (X-Session-Id):
//   - cardinality: at most sessionMax ids; at the cap an insert sweeps
//     expired entries first, then evicts the oldest down to the low-water
//     mark (the Store idiom — evicting one slot per insert would re-sweep
//     on every mark while pinned at the cap).
//   - key size: ids longer than sessionKeyMax are replaced by their
//     SHA-256 digest, so a flood of megabyte headers cannot grow the map
//     in bytes per entry. Mark and Recent normalize identically, so the
//     hashed form is a deterministic per-session identity.
//
// Eviction order comes from per-minute FIFO buckets, NOT a sort of the
// whole map (#40 ocr round): sorting ~65k keys under s.mu on the
// per-request hot path held the lock for tens of milliseconds exactly
// under the flood this bound exists for. A bucket is a slice of refs
// appended in mark order; eviction walks buckets oldest-minute-first and
// pops FIFO within a bucket, touching ~one evicted entry per step. A ref
// carries the mark time it stands for: a re-marked session's older copies
// no longer match the live entry's timestamp and are skipped lazily as
// they surface (so eviction is oldest-LAST-MARK first, not
// oldest-insertion first), and whole buckets past the window are dropped
// by the amortized sweep.
const (
	sessionMax      = 65536
	sessionLowWater = sessionMax - sessionMax/10
	sessionKeyMax   = 128
	sessionSweep    = 128
)

// sessionKey normalizes one client-supplied session id for storage.
func sessionKey(session string) string {
	if len(session) <= sessionKeyMax {
		return session
	}
	sum := sha256.Sum256([]byte(session))
	return "h:" + hex.EncodeToString(sum[:])
}

// sessionRef is one bucket entry: a session key plus the mark it stands
// for. It is live iff seen[key] still carries exactly that timestamp.
type sessionRef struct {
	key string
	at  time.Time
}

// SessionTracker remembers the last activity time per session id. Mark is
// called on every proxied request (not only while draining) so the set is
// warm the moment an admin flips a backend to draining.
type SessionTracker struct {
	mu      sync.Mutex
	seen    map[string]time.Time
	buckets map[int64][]sessionRef // minute → marks in that minute, oldest first
	marks   int
}

func NewSessionTracker() *SessionTracker {
	return &SessionTracker{
		seen:    map[string]time.Time{},
		buckets: map[int64][]sessionRef{},
	}
}

// Mark records session activity now and bounds the map: an amortized
// sweep (every sessionSweep marks) drops expired entries, and the hard
// cardinality cap evicts oldest-last-mark first when a flood of unique
// fresh ids outgrows it (the age sweep alone cannot bound a within-window
// flood).
func (s *SessionTracker) Mark(session string) {
	if s == nil || session == "" {
		return
	}
	now := time.Now()
	key := sessionKey(session)
	bucket := now.Unix() / 60
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[key] = now
	s.buckets[bucket] = append(s.buckets[bucket], sessionRef{key: key, at: now})
	s.marks++
	if s.marks >= sessionSweep {
		s.marks = 0
		s.sweepLocked(now)
	}
	if len(s.seen) > sessionMax {
		s.evictLocked()
	}
}

// sweepLocked drops entries older than the drain window and buckets whose
// whole minute lies past it (every ref in such a bucket is expired or
// stale). Caller holds s.mu.
func (s *SessionTracker) sweepLocked(now time.Time) {
	for k, t := range s.seen {
		if now.Sub(t) > drainSessionWindow {
			delete(s.seen, k)
		}
	}
	past := now.Unix() - int64(drainSessionWindow.Seconds())
	for b := range s.buckets {
		// Bucket b covers minute [b·60, (b+1)·60); its newest possible
		// mark is (b+1)·60 — if even that is older than the window, the
		// whole bucket is dead.
		if int64(b+1)*60 < past {
			delete(s.buckets, b)
		}
	}
}

// evictLocked drops the oldest-marked entries down to the low-water mark.
// The minute buckets give the order for free (oldest minute first, FIFO
// within a bucket), so the sweep costs ~O(evicted) map ops under the lock
// instead of an O(N log N) sort of every key — and the freshest marks are
// deterministically the last to go. Caller holds s.mu.
func (s *SessionTracker) evictLocked() {
	over := len(s.seen) - sessionLowWater
	if over <= 0 {
		return
	}
	mins := make([]int64, 0, len(s.buckets))
	for b := range s.buckets {
		mins = append(mins, b)
	}
	sort.Slice(mins, func(i, j int) bool { return mins[i] < mins[j] })
	for _, b := range mins {
		if over <= 0 {
			break
		}
		q := s.buckets[b]
		used := 0
		for used < len(q) && over > 0 {
			r := q[used]
			used++
			if t, ok := s.seen[r.key]; ok && t.Equal(r.at) {
				delete(s.seen, r.key)
				over--
			}
			// else: stale copy (key gone, or re-marked with a newer
			// timestamp) — consumed lazily, costs one skip.
		}
		if used >= len(q) {
			delete(s.buckets, b)
		} else {
			s.buckets[b] = q[used:]
		}
	}
}

// Recent reports whether the session was active within the window.
func (s *SessionTracker) Recent(session string) bool {
	if s == nil || session == "" {
		return false
	}
	key := sessionKey(session)
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.seen[key]
	return ok && time.Since(t) <= drainSessionWindow
}
