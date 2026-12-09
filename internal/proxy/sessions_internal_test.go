// SessionTracker bounds (#40): the session key is client-controlled
// (X-Session-Id), so the tracker must bound its cardinality and key size
// no matter what a flood of unique ids throws at it.
package proxy

import (
	"crypto/sha256"
	"encoding/hex"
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
	if stored != 2+64 {
		t.Errorf("stored key length = %d, want the fixed-width h:+64-hex digest (#226)", stored)
	}
	// Mark and Recent must agree on the normalized key.
	if !s.Recent(huge) {
		t.Error("Recent(marked huge session) = false — key normalization mismatch")
	}
	other := strings.Repeat("s", 1<<20-1) + "t"
	if s.Recent(other) {
		t.Error("a distinct huge session must not share the key")
	}
	// Every id — short ones included (#226) — stays consistent both ways.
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
	// The front prune on insert must drop the expired entry without any
	// timer: the LRU front IS the oldest last-mark, so one fresh mark is
	// enough to sweep everything expired.
	for i := 0; i < 5; i++ {
		s.Mark(fmt.Sprintf("fresh-%d", i))
	}
	s.mu.Lock()
	_, stale := s.seen[sessionKey("stale-one")]
	n := len(s.seen)
	s.mu.Unlock()
	if stale {
		t.Error("expired entry survived the insert prune")
	}
	if n != 5 {
		t.Errorf("tracked = %d, want the 5 fresh sessions", n)
	}
}

// #40 (ocr round): eviction is oldest-LAST-MARK first, not oldest-insertion
// first — a re-mark moves the entry to the back of the LRU, so the cap
// eviction (front pop) must take the oldest never-re-marked session and
// leave the re-marked veteran alone.
func TestSessionTrackerReMarkSurvives(t *testing.T) {
	s := NewSessionTracker()
	s.Mark("veteran") // the oldest insertion of them all
	for i := 0; i < sessionMax-1; i++ {
		s.Mark(fmt.Sprintf("f-%d", i))
	}
	s.Mark("veteran") // re-mark: moves to the back of the LRU
	s.Mark("push")    // one past the cap: evicts exactly one entry
	if !s.Recent("veteran") {
		t.Error("re-marked session was evicted — the move-to-back did not happen")
	}
	if s.Recent("f-0") {
		t.Error("the oldest never-re-marked session should have been the eviction")
	}
}

// #40 (review round, finding 2): internal bookkeeping must be bounded by
// the cardinality cap, NOT by the mark rate. The per-minute bucket refs
// this replaced grew with every re-mark — a flood of the same ≤cap ids
// never trips sessionMax, so eviction never consumed refs and they piled
// up (~55 MB at 1k marks/s over the window). The LRU holds exactly ONE
// element per tracked session: pin that under a sustained re-mark flood.
func TestSessionTrackerRefsBoundedByCardinality(t *testing.T) {
	s := NewSessionTracker()
	const ids = 200
	for i := 0; i < ids; i++ {
		s.Mark(fmt.Sprintf("k-%d", i))
	}
	// 10k re-marks of the same ids: seen stays at ids, and the list must
	// not grow one element per mark.
	for round := 0; round < 50; round++ {
		for i := 0; i < ids; i++ {
			s.Mark(fmt.Sprintf("k-%d", i))
		}
	}
	s.mu.Lock()
	n, refs := len(s.seen), s.lru.Len()
	s.mu.Unlock()
	if n != ids {
		t.Errorf("tracked sessions = %d, want %d", n, ids)
	}
	if refs != n {
		t.Errorf("list elements = %d, want exactly one per tracked session (%d) — "+
			"bookkeeping must not grow with the mark rate", refs, n)
	}
}

// #40 (review round, finding 1): the basic window-tracker contract the
// bounds rewrite must not lose — fresh marks are recent, unknown and
// empty ids are not, recency expires with the window, and the nil
// tracker is a safe no-op (the drain path calls it unconditionally).
func TestSessionTrackerWindowBasics(t *testing.T) {
	old := drainSessionWindow
	drainSessionWindow = 60 * time.Millisecond
	defer func() { drainSessionWindow = old }()

	s := NewSessionTracker()
	s.Mark("alpha")
	if !s.Recent("alpha") {
		t.Error("fresh mark must be recent")
	}
	if s.Recent("beta") {
		t.Error("unknown session reported recent")
	}
	s.Mark("")
	if s.Recent("") {
		t.Error("empty id must never be tracked")
	}
	// Window expiry: past the (shrunk) window the mark stops counting,
	// even though the entry may still be held for the prune-on-insert.
	time.Sleep(90 * time.Millisecond)
	if s.Recent("alpha") {
		t.Error("mark survived the drain window")
	}
	// Nil receiver: Mark is a no-op, Recent is false (no panic).
	var nilT *SessionTracker
	nilT.Mark("x")
	if nilT.Recent("x") {
		t.Error("nil tracker reported recent")
	}
}

// scan2 #53 pinned: sessionKey is the single normalization every path
// (Mark, Recent) must agree on. #226 made it total: EVERY id — whatever its
// length or shape — collapses to its "h:"+64-hex SHA-256 digest, so raw keys
// never enter the derived namespace and a digest-shaped raw id is not a
// fixed point. The behavioral half: a long id marked must be found by
// Recent (both sides normalize identically, now outside the lock).
func TestSessionKeyNormalization(t *testing.T) {
	digest := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return "h:" + hex.EncodeToString(sum[:])
	}
	if got, want := sessionKey("short-id"), digest("short-id"); got != want {
		t.Errorf("short key = %q, want the namespaced digest %q (#226)", got, want)
	}
	long := strings.Repeat("x", 300)
	h := sessionKey(long)
	if h == long || !strings.HasPrefix(h, "h:") || len(h) != 2+64 {
		t.Errorf("oversized key = %q, want h:+64 hex", h)
	}
	if sessionKey(long) != h {
		t.Error("hash must be deterministic")
	}
	if sessionKey(long+"y") == h {
		t.Error("distinct oversized ids must not collide")
	}
	if forged := digest(long); sessionKey(forged) == forged {
		t.Errorf("raw h:+64hex id passed through verbatim — the hashed namespace is forgeable (#226)")
	}
	s := NewSessionTracker()
	s.Mark(long)
	if !s.Recent(long) {
		t.Error("Recent must find the id Mark stored (shared normalization)")
	}
}

// #226: namespace-injectivity pin. Normalization hashed ONLY over-length ids
// and prefixed them "h:", so a client-minted RAW id of exactly "h:"+64 hex
// chars (66 B, under any plausible cap) passed through sessionKey verbatim
// and landed on the SAME tracker entry as the unrelated over-length session
// whose digest is that string — crossing drain/tracking state between two
// clients (and usage rows, since the normalized key IS the persisted
// session_id). A raw key must never be able to present as another key's
// hash: the forged id below must not resolve to the long session's entry,
// and marking it must create its OWN entry instead of riding the victim's.
func TestSessionKeyNamespaceCollision(t *testing.T) {
	long := strings.Repeat("L", 300) // over-length under any historical cap
	sum := sha256.Sum256([]byte(long))
	forged := "h:" + hex.EncodeToString(sum[:])

	s := NewSessionTracker()
	s.Mark(long)
	if !s.Recent(long) {
		t.Fatal("precondition: the over-length session must be tracked")
	}

	// The core collision: the digest string itself, presented as a raw id.
	if s.Recent(forged) {
		t.Error("raw h:+64hex id resolved to the over-length session's entry — namespaces cross (#226)")
	}

	// The storage-level crossing: marking the forged raw id must add its own
	// entry, not refresh/merge into the session whose key hashes to it.
	s.mu.Lock()
	before := len(s.seen)
	s.mu.Unlock()
	s.Mark(forged)
	s.mu.Lock()
	after := len(s.seen)
	s.mu.Unlock()
	if after != before+1 {
		t.Errorf("marking the forged raw id changed entries %d -> %d, want its own new entry (+1) (#226)", before, after)
	}

	// Converse: a second over-length session's digest must not make the
	// first session (or anything else) recent, and distinct raw keys must
	// stay distinct both ways.
	long2 := strings.Repeat("M", 300)
	sum2 := sha256.Sum256([]byte(long2))
	forged2 := "h:" + hex.EncodeToString(sum2[:])
	s2 := NewSessionTracker()
	s2.Mark(long)
	if s2.Recent(forged2) {
		t.Error("an untracked session's digest resolved as recent (#226)")
	}
	s2.Mark(long2)
	if !s2.Recent(long) || !s2.Recent(long2) {
		t.Error("two distinct over-length sessions must each keep their own entry")
	}
	if s2.Recent(forged) {
		t.Error("the first session's digest, sent raw, resolved to an entry (#226)")
	}
}
