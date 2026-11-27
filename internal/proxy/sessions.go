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

// SessionTracker remembers the last activity time per session id. Mark is
// called on every proxied request (not only while draining) so the set is
// warm the moment an admin flips a backend to draining.
type SessionTracker struct {
	mu    sync.Mutex
	seen  map[string]time.Time
	marks int
}

func NewSessionTracker() *SessionTracker {
	return &SessionTracker{seen: map[string]time.Time{}}
}

// Mark records session activity now and bounds the map: an amortized
// sweep (every sessionSweep marks) drops expired entries, and the hard
// cardinality cap evicts oldest-first when a flood of unique fresh ids
// outgrows it (the age sweep alone cannot bound a within-window flood).
func (s *SessionTracker) Mark(session string) {
	if s == nil || session == "" {
		return
	}
	now := time.Now()
	key := sessionKey(session)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[key] = now
	s.marks++
	if s.marks >= sessionSweep {
		s.marks = 0
		s.sweepLocked(now)
	}
	if len(s.seen) > sessionMax {
		// The age sweep (if it just ran) cannot help against fresh ids:
		// evict the oldest entries until the map fits the low-water mark,
		// amortizing one sort across the next ~sessionMax/10 inserts.
		s.sweepLocked(now)
		if over := len(s.seen) - sessionLowWater; over > 0 {
			keys := make([]string, 0, len(s.seen))
			for k := range s.seen {
				keys = append(keys, k)
			}
			sort.Slice(keys, func(i, j int) bool { return s.seen[keys[i]].Before(s.seen[keys[j]]) })
			for _, k := range keys[:over] {
				delete(s.seen, k)
			}
		}
	}
}

// sweepLocked drops entries older than the drain window. Caller holds s.mu.
func (s *SessionTracker) sweepLocked(now time.Time) {
	for k, t := range s.seen {
		if now.Sub(t) > drainSessionWindow {
			delete(s.seen, k)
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
