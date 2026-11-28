// Notice sync (ticket #51): the hub pushes its FULL active notice set to
// every spoke; a spoke set-replaces its hub-tagged cache and never pushes
// anything up (its own notices are for its own users only).
//
// PUSH-ONLY by design (resolved open question #1): the set-sync push fires
// on channel-up and on every create/delete/expiry, so a scheduled pull
// would only ever re-deliver a set that cannot have drifted in between —
// it is redundant, and offline spokes catch up completely on the
// channel-up push instead.
//
// The push loop mirrors catalogCtl (debounce + failure re-arm with
// exponential backoff): a burst of admin edits lands as one push, and a
// push that could not deliver everything retries on its own instead of
// waiting for an unrelated event.
package fed

import (
	"sync"
	"time"
	"unicode/utf8"

	"llm-relay/internal/store"
)

// noticesWireMax caps how many entries one inbound frame may install. The
// hub's own set is bounded by store.NoticeCap; this is the spoke-side guard
// against a hostile or buggy hub flooding the cache (the frame byte size is
// already capped by ReadLimit — this bounds the ROW COUNT). Excess entries
// are dropped with a log; the next push is authoritative anyway.
const noticesWireMax = 32

// noticesCtl owns the hub-side debounced push loop. Spokes never push, so
// there is no spoke-side state: the frame handler writes straight to the
// store cache.
type noticesCtl struct {
	mgr      *Manager
	debounce time.Duration

	mu       sync.Mutex
	timer    *time.Timer
	timerGen uint64
	retry    time.Duration

	// pushMu serializes push runs (same reason as catalogCtl): two
	// interleaved pushes could deliver a stale snapshot after a fresh one.
	pushMu sync.Mutex
}

func newNoticesCtl(mgr *Manager) *noticesCtl {
	return &noticesCtl{mgr: mgr, debounce: mgr.opts.CatalogDebounce}
}

// changed schedules a debounced re-push (the FedController hook: notice
// create/update/delete, the expiry sweep, and a spoke channel coming up).
func (nc *noticesCtl) changed() { nc.changedAfter(nc.debounce) }

func (nc *noticesCtl) changedAfter(d time.Duration) {
	nc.mu.Lock()
	defer nc.mu.Unlock()
	if nc.timer != nil {
		nc.timer.Stop()
	}
	nc.timerGen++
	gen := nc.timerGen
	nc.timer = time.AfterFunc(d, func() { nc.fire(gen) })
}

// fire is the debounce callback; the generation rule is catalogCtl's (a
// fired callback clears nc.timer only if it still owns the current arm).
func (nc *noticesCtl) fire(gen uint64) {
	nc.mu.Lock()
	if nc.timerGen == gen {
		nc.timer = nil
	}
	nc.mu.Unlock()
	nc.pushAll()
}

// rearmAfterFailure retries a push that could not deliver everything,
// doubling the delay up to pushRetryMax (a persistent failure is background
// noise, not a query storm); a fully delivered push clears the streak.
func (nc *noticesCtl) rearmAfterFailure() {
	nc.mu.Lock()
	delay := nc.debounce
	if nc.retry > delay {
		delay = nc.retry
	}
	nc.retry = min(delay*2, pushRetryMax)
	nc.mu.Unlock()
	nc.changedAfter(delay)
}

func (nc *noticesCtl) pushSucceeded() {
	nc.mu.Lock()
	nc.retry = 0
	nc.mu.Unlock()
}

// pushAll sends the hub's full active set to every live peer channel.
// Hub-role only: a standalone has no channels, and a spoke never pushes
// (its notices stay home). A failed list read ABORTS the push entirely —
// a half-truth frame must never replace a spoke's good cache; the re-arm
// retries with fresh data. An empty set is a legitimate frame ([] on the
// wire) and does clear the spokes' caches: that is how a delete or an
// expiry propagates.
func (nc *noticesCtl) pushAll() {
	nc.pushMu.Lock()
	defer nc.pushMu.Unlock()
	if nc.mgr.currentRole() != store.FedRoleHub {
		return
	}
	peers := nc.mgr.hub.Peers()
	if len(peers) == 0 {
		nc.pushSucceeded() // nothing failed: end any failure streak
		return
	}
	active, err := store.ListLocalActiveNotices(nc.mgr.db)
	if err != nil {
		nc.mgr.opts.Log.Printf("fed: notices list: %v (push skipped, will retry)", err)
		nc.rearmAfterFailure()
		return
	}
	frame := &Notices{T: TNotices, Notices: []Notice{}}
	for _, n := range active {
		frame.Notices = append(frame.Notices, Notice{
			ID: n.ID, Title: n.Title, Body: n.Body, Severity: n.Severity,
			CreatedAt: n.CreatedAt, ExpiresAt: n.ExpiresAt,
		})
	}
	failed := false
	for _, p := range peers {
		if err := nc.mgr.hub.Send(p.PeerID, frame); err != nil {
			nc.mgr.opts.Log.Printf("fed: notices push → peer %d: %v", p.PeerID, err)
			failed = true
		}
	}
	if failed {
		nc.rearmAfterFailure()
	} else {
		nc.pushSucceeded()
	}
}

// onNotices handles one hub→spoke set frame: after the same role/channel
// guards onCatalog runs (a dying channel's queued frame must not land on
// rows this instance no longer speaks), the frame's entries are normalized
// and set-replace this connection's cache.
func (m *Manager) onNotices(c *Conn, connID int64, f Frame) {
	nf, ok := f.(*Notices)
	if !ok {
		return
	}
	switch {
	case m.currentRole() != store.FedRoleSpoke:
		m.opts.Log.Printf("fed: notices frame dropped: not a spoke")
		return
	case c != m.spokeConnFor(connID):
		m.opts.Log.Printf("fed: notices frame on replaced channel (conn %d) dropped", connID)
		return
	}
	// null (no data) keeps the cache — only a real set replaces it.
	if nf.Notices == nil {
		m.opts.Log.Printf("fed: notices frame (conn %d) carried no data: cache kept", connID)
		return
	}
	if len(nf.Notices) > noticesWireMax {
		m.opts.Log.Printf("fed: notices frame (conn %d) carried %d entries, cap %d: extras dropped",
			connID, len(nf.Notices), noticesWireMax)
		nf.Notices = nf.Notices[:noticesWireMax]
	}
	items := make([]store.HubNoticeItem, 0, len(nf.Notices))
	seen := make(map[int64]bool, len(nf.Notices))
	for _, n := range nf.Notices {
		it, ok := normalizeHubNotice(n)
		if !ok {
			m.opts.Log.Printf("fed: notices frame (conn %d): dropped entry %d (bad id or unusable timestamps)",
				connID, n.ID)
			continue
		}
		// One id, one row: a frame repeating an id would install duplicate
		// cache rows sharing a dismissal key (dismissing one hides all).
		// Last occurrence wins.
		if seen[it.ID] {
			for i := range items {
				if items[i].ID == it.ID {
					items[i] = it
					break
				}
			}
			continue
		}
		seen[it.ID] = true
		items = append(items, it)
	}
	if err := store.ReplaceHubNotices(m.db, connID, items); err != nil {
		// The cache keeps the previous set; the next push (any create,
		// expiry sweep tick, or reconnect) corrects it.
		m.opts.Log.Printf("fed: notices cache replace (conn %d): %v", connID, err)
	}
}

// normalizeHubNotice defends the local store against hub-supplied entries:
// a non-positive id is dropped (it would collapse onto the hub:<conn>:0
// dismissal key and the 0028 CHECK rejects the row anyway), severity falls
// back to info (the CHECK constraint would reject the row wholesale
// otherwise), text is rune-truncated to the same bounds the API enforces
// locally, and timestamps are re-stamped as UTC RFC3339 — a hostile or
// broken expires_at that never compares as expired would otherwise poison
// the cache with a permanent row. created_at unreadable → now (order
// degrades, content survives); expires_at unreadable → the entry is
// dropped (its lifetime claim is untrustworthy).
func normalizeHubNotice(n Notice) (store.HubNoticeItem, bool) {
	if n.ID <= 0 {
		return store.HubNoticeItem{}, false
	}
	it := store.HubNoticeItem{ID: n.ID, Severity: n.Severity, Title: n.Title, Body: n.Body}
	if !store.ValidNoticeSeverity(it.Severity) {
		it.Severity = store.NoticeInfo
	}
	it.Title = truncateRunes(it.Title, store.NoticeTitleMaxRunes)
	it.Body = truncateRunes(it.Body, store.NoticeBodyMaxRunes)
	t, err := time.Parse(time.RFC3339, n.CreatedAt)
	if err != nil {
		t = time.Now().UTC()
	}
	it.CreatedAt = t.UTC().Format(time.RFC3339)
	if n.ExpiresAt != "" {
		e, err := time.Parse(time.RFC3339, n.ExpiresAt)
		if err != nil {
			return store.HubNoticeItem{}, false
		}
		it.ExpiresAt = e.UTC().Format(time.RFC3339)
	}
	return it, true
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}
