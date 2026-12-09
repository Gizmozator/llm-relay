// Session recency tracking for drain mode: which sessions are "currently
// running" so a draining backend can keep them while refusing new ones.
// Memory-only like the in-flight tracker — a relay restart falls back to
// usage_log (store.SessionRecent).
package proxy

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

// drainSessionWindow is how recently a session must have been active to
// count as "currently running" while its backend drains (owner decision:
// 15 minutes). A var so tests can shrink it.
var drainSessionWindow = 15 * time.Minute

// The tracker's memory is bounded on BOTH axes (#40), because the session
// id is client-controlled (X-Session-Id):
//   - cardinality: at most sessionMax ids; over the cap the oldest-marked
//     entries are evicted (one pop per insert — the ordering structure
//     makes eviction O(1), so no low-water batching is needed).
//   - key size: EVERY id collapses to its fixed-width 66-byte "h:"+SHA-256
//     hex digest (#226), so a flood of megabyte headers cannot grow the map
//     in bytes per entry at all. Mark and Recent normalize identically, so
//     the digest is a deterministic per-session identity.
//
// The ordering structure is an LRU list keyed by last-mark time (#40
// review round): one element per tracked session, so bookkeeping is
// bounded by the cardinality cap ITSELF. The earlier per-minute bucket
// slices were bounded by mark-rate × window instead — a re-mark flood of
// the same ≤cap ids never trips the cap, so eviction never consumed the
// appended refs and they piled up (~55 MB at 1k marks/s over the window).
// The first version before that sorted ~65k keys under the mutex on the
// hot path; the LRU is O(1) per mark (move-to-back), O(1) per eviction
// (pop front), and its front is simultaneously the oldest-last-mark entry
// AND the only entry the age sweep needs to look at (if the front has not
// expired, nothing has), so both bounds hold with no sort, no sweep scan,
// and exact oldest-last-mark eviction order.
const sessionMax = 65536

// sessionKey normalizes one session id to the single namespaced storage
// form: "h:" + the lowercase-hex SHA-256 digest of the raw id. EVERY id is
// hashed, whatever its length or shape (#226): the previous scheme kept ids
// ≤ 128 bytes verbatim and hashed only the over-length ones, so a
// client-minted RAW id of exactly "h:"+64 hex chars (66 B, under that cap)
// passed through verbatim and landed on the same entry as the unrelated
// over-length session whose digest that string names — crossing tracking,
// drain and usage-row identity between two clients. With one representation
// for every input, raw keys never enter the derived namespace and any
// cross-form collision reduces to a SHA-256 collision. Client-supplied
// header ids are also PERSISTED in this form (the proxy seam stores them
// as usage_log.session_id, retention defaults to forever), so the digest
// recipe must stay stable: never change it without a migration note.
//
// Applied EXACTLY ONCE per request path: Mark/Recent normalize internally,
// and the proxy seam normalizes once for the usage row — a caller must
// never hand an already-normalized key to Mark/Recent (the digest would be
// taken a second time and split the tracker from the usage rows).
func sessionKey(session string) string {
	sum := sha256.Sum256([]byte(session))
	return "h:" + hex.EncodeToString(sum[:])
}

// sessionMark is the LRU element payload: the session key (so eviction
// can delete the map entry) and its last-mark time.
type sessionMark struct {
	key string
	at  time.Time
}

// SessionTracker remembers the last activity time per session id. Mark is
// called on every proxied request (not only while draining) so the set is
// warm the moment an admin flips a backend to draining.
type SessionTracker struct {
	mu   sync.Mutex
	lru  *list.List // one element per tracked session, oldest last-mark at front
	seen map[string]*list.Element
}

func NewSessionTracker() *SessionTracker {
	return &SessionTracker{
		lru:  list.New(),
		seen: map[string]*list.Element{},
	}
}

// Mark records session activity now: move (or insert) at the back of the
// LRU, then enforce both bounds from the front — expired entries (age)
// and the cardinality cap. Every step is O(1) amortized on the hot path.
// session is the RAW client-supplied or derived conversation id: the
// normalization happens HERE, exactly once (#226) — never pass an
// already-normalized key.
func (s *SessionTracker) Mark(session string) {
	if s == nil || session == "" {
		return
	}
	now := time.Now()
	key := sessionKey(session)
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.seen[key]; ok {
		e.Value.(*sessionMark).at = now
		s.lru.MoveToBack(e)
	} else {
		s.seen[key] = s.lru.PushBack(&sessionMark{key: key, at: now})
	}
	// Age prune: the list is ordered by last mark, so only the front can
	// be expired; each entry is dropped at most once (amortized O(1)).
	for {
		f := s.lru.Front()
		if f == nil {
			break
		}
		m := f.Value.(*sessionMark)
		if now.Sub(m.at) <= drainSessionWindow {
			break
		}
		s.lru.Remove(f)
		delete(s.seen, m.key)
	}
	// Cardinality cap: evict the oldest last-marked entries (front). One
	// insert adds at most one entry, so this pops at most one — O(1),
	// exact oldest-first, no sort under the lock (#40).
	for s.lru.Len() > sessionMax {
		f := s.lru.Front()
		s.lru.Remove(f)
		delete(s.seen, f.Value.(*sessionMark).key)
	}
}

// Recent reports whether the session was active within the window. Like
// Mark it takes the RAW session id and normalizes exactly once (#226).
func (s *SessionTracker) Recent(session string) bool {
	if s == nil || session == "" {
		return false
	}
	// Hash BEFORE the lock (scan2 #53, the documented Mark idiom): a ~1 MB
	// X-Session-Id costs ~1 ms of SHA-256, and doing it inside the single
	// global tracker mutex serializes every request's drain check behind
	// it during a drain storm.
	key := sessionKey(session)
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.seen[key]
	if !ok {
		return false
	}
	return time.Since(e.Value.(*sessionMark).at) <= drainSessionWindow
}
