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
// are dropped with a log; the next push is authoritative anyway. The store
// mirrors this number (store.hubNoticeBatchMax) so the ingest boundary keeps
// its own invariant even if this clamp is ever bypassed (#252).
const noticesWireMax = 32

// noticeExpiryHorizon bounds how far ahead a hub-supplied expires_at may
// claim (#252): an entry expiring beyond now+this is dropped exactly like
// an unparseable one. Justification against the existing expiry semantics:
// notices are operational announcements (maintenance windows, incidents —
// hours to days), the hub re-pushes its set on every change, and the local
// API already demands a FUTURE expiry with no ceiling, so a YEAR covers
// any legitimately scheduled announcement (even an annual window posted
// months ahead) while refusing the 9999-12-31 class that would otherwise
// sit in the spoke cache until the hub's next set-replace. Compared as
// parsed INSTANTS (time.After against a UTC now), so offsets and calendar
// arithmetic never enter the verdict; PAST expiries are deliberately NOT
// dropped here — they are inert at read time and the sweep collects them.
const noticeExpiryHorizon = 365 * 24 * time.Hour

// noticesCtl owns the hub-side debounced push loop. Spokes never push, so
// there is no spoke-side state: the frame handler writes straight to the
// store cache.
type noticesCtl struct {
	mgr      *Manager
	debounce time.Duration

	// sendBudget bounds one peer's queue wait per push (see pushAll). A
	// field, not just the pushSendBudget const, so a test can shrink it.
	sendBudget time.Duration

	mu       sync.Mutex
	timer    *time.Timer
	timerGen uint64
	retry    time.Duration
	stopped  bool

	// pushMu serializes push runs (same reason as catalogCtl): two
	// interleaved pushes could deliver a stale snapshot after a fresh one.
	pushMu sync.Mutex
}

func newNoticesCtl(mgr *Manager) *noticesCtl {
	return &noticesCtl{mgr: mgr, debounce: mgr.opts.CatalogDebounce, sendBudget: pushSendBudget}
}

// stop cancels any pending debounce/retry arm and refuses every later one.
// Manager.Close calls it: after Close there is nothing left to push to, and
// a late fire would run against torn-down channels and (possibly) a closed
// store — the loop's safety must not depend on the peer registry happening
// to be empty by then (Close's bounded waits can time out with a channel
// still registered, and rearmAfterFailure would then keep re-arming past
// shutdown).
func (nc *noticesCtl) stop() {
	nc.mu.Lock()
	nc.stopped = true
	if nc.timer != nil {
		nc.timer.Stop()
		nc.timer = nil
	}
	nc.timerGen++ // any in-flight fire() no longer owns the arm
	nc.mu.Unlock()
	// Wait out a push that already passed the stopped check: it may still be
	// inside ListLocalActiveNotices or SendTimeout, and main closes the
	// sql.DB the moment Close returns (residual: after-close query errors,
	// and the "no post-shutdown work" promise would be a lie). pushAll
	// holds pushMu for its whole run and only takes nc.mu briefly, so
	// acquiring it here waits for exactly that push. The wait IS bounded,
	// but NOT by the sends alone (the #218 honest-bound standard): the
	// ListLocalActiveNotices read runs BEFORE any send and carries no
	// deadline of its own — bounded in practice by the DSN's
	// busy_timeout(5000) plus query time — and the send phase is capped at
	// ~one peer's sendBudget by the per-iteration stopped re-check (scan-3
	// #138), not the sum over peers. No lock inversion: stop never holds
	// nc.mu while acquiring pushMu, and pushAll's order is pushMu → nc.mu.
	nc.pushMu.Lock()
	nc.pushMu.Unlock()
}

// changed schedules a debounced re-push (the FedController hook: notice
// create/update/delete, the expiry sweep, and a spoke channel coming up).
func (nc *noticesCtl) changed() { nc.changedAfter(nc.debounce) }

func (nc *noticesCtl) changedAfter(d time.Duration) {
	nc.mu.Lock()
	defer nc.mu.Unlock()
	if nc.stopped {
		return // Manager.Close stopped the loop: nothing left to push to
	}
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
	stopped := nc.stopped
	nc.mu.Unlock()
	if stopped {
		return
	}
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
	nc.mu.Lock()
	stopped := nc.stopped
	nc.mu.Unlock()
	if stopped {
		return // Manager.Close ran: any later push is post-shutdown work
	}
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
		// Re-check stopped per iteration (scan-3 #138): stop() blocks on
		// pushMu, so without this the shutdown wait is the SUM of every
		// remaining send — N wedged peers ≈ N×sendBudget of Manager.Close
		// stall (which also holds reloadMu). Abandoning the remaining
		// destinations is safe: a stopped loop must not re-arm anyway, and
		// a skipped peer gets the set on its next channel-up/event push.
		nc.mu.Lock()
		stopped := nc.stopped
		nc.mu.Unlock()
		if stopped {
			return
		}
		// Bounded queue wait (the #29 rule catalogCtl runs, and the one
		// protection this loop previously claimed but did not mirror):
		// Hub.Send → Conn.Send blocks on the out queue with NO deadline, so
		// one slow-but-alive peer (frames still writing inside the per-frame
		// deadline) parks this goroutine and holds pushMu from every other
		// destination — and every intervening changed() piles a fire
		// goroutine behind it. A dropped send is not data loss: the failure
		// re-arm below re-pushes the full set next window.
		conn := nc.mgr.hub.connFor(p.PeerID)
		if conn == nil {
			// Gone since the Peers() snapshot: a miss, not a success — the
			// re-arm ends once it leaves the registry (a reconnect re-pushes
			// via the channel-up hook).
			nc.mgr.opts.Log.Printf("fed: notices push → peer %d: channel gone", p.PeerID)
			failed = true
			continue
		}
		if err := conn.SendTimeout(frame, nc.sendBudget); err != nil {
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
	if len(items) == 0 && len(nf.Notices) > 0 {
		// Every entry was rejected: that is a malformed frame (a hub
		// version/format skew in the timestamps), not an "nothing to
		// announce" set — the same half-truth rule as the null guard above.
		// An honest empty set has len(nf.Notices)==0 and still clears the
		// cache (that is how a delete or an expiry propagates).
		m.opts.Log.Printf("fed: notices frame (conn %d): no usable entries of %d: cache kept", connID, len(nf.Notices))
		return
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
// degrades, content survives); expires_at unreadable OR claiming a lifetime
// past noticeExpiryHorizon → the entry is dropped (its lifetime claim is
// untrustworthy — a well-formed 9999-12-31 is just as permanent as an
// unparseable one until the hub's next set-replace, #252).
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
		// The horizon verdict reads the parsed instant against the wall
		// clock directly — no seam: the pins sit years/days clear of the
		// boundary, so no verdict here is clock-phase sensitive (the #266
		// invite law needed a seam because ITS verdict hinged on
		// sub-second interleave; this one does not — see the test file).
		if e.After(time.Now().UTC().Add(noticeExpiryHorizon)) {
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
