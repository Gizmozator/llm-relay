// Package usage contains the buffered usage recorder: request handlers push
// events onto a channel and a single goroutine writes them to SQLite in
// batches, so no proxied request ever blocks on the database.
package usage

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"llm-relay/internal/store"
)

// insertTimeout bounds ONE recorder write. Before #193 that meant one event;
// it now means one batch — the whole batch transaction runs under a single
// deadline (see writeBatch), so a slow database costs the batch its deadline
// and not the writer's whole queue. The old bare Exec parked forever on conn
// acquisition or a wedged write lock: one stalled insert stopped the whole
// drain queue behind it and outran any Close budget. A per-write deadline
// makes the writer fail loud and keep going. Tests shrink it.
var insertTimeout = 10 * time.Second

// abandonGrace bounds the FINAL wait in Close after the drain was abandoned
// (ticket #39). It must cover the worst-case post-abandon loop iteration.
// Before #193 that iteration was TWO bounded writes — the insert plus the key
// touch, each at most insertTimeout long — so the grace was derived as
// 2×insertTimeout (ticket #64); the old fixed 10 s equalled ONE, so a healthy
// writer mid-touch could be cut off while Close logged a misleading "stuck"
// and raced the caller's db.Close.
//
// Batching (#193) moved the unit of work from one event to one batch and the
// derivation follows it, at the same number: a post-abandon iteration is
// still at most TWO bounded database passes — the batch transaction (one
// insertTimeout) and, only if that transaction failed before its commit, the
// per-event salvage pass that replaces it (one SHARED insertTimeout for the
// whole pass, not one per event). The writer also re-checks stop between
// those two passes (see salvage), so it usually abandons right after the
// batch; the 2× bound keeps the guarantee honest even when it cannot. A
// wedged driver must not hang shutdown forever, so this stays finite. Tests
// shrink it.
//
// #213 added a third shape — a batch whose key touches failed is re-landed
// once as a rows-only transaction — and it deliberately rides the BATCH's
// deadline instead of starting one of its own, so batch + rows-only replay
// together still cost at most one insertTimeout and the 2× bound stands.
var abandonGrace = 2 * insertTimeout

// drainBatch is how many queued events one drain pass lands in ONE
// transaction (#193). The writer blocks for the first event and then takes
// whatever else is already queued, up to this cap, so a lone request still
// commits immediately and a backlog commits in chunks instead of one
// transaction per row.
//
// The cap is a measurement, not a taste call (internal/usage/batch193_sweep_test.go,
// full 1024-event queue, median of 30 runs, true-durability timing): the win
// is steep out of the gate and flat after 64 — 17.3 k events/s at N=1 (the
// old granularity), 25.1 k at 8, 30.0 k at 32, 33.2 k at 64, 34.8 k at 128
// (+5 %), 36.4 k at 256 (+4.6 %). Past 64 every doubling buys ~5 % while the
// write lock it holds doubles: 1.56 ms at 64, 3.07 ms at 128, 6.4 ms at 256
// (measured BEGIN IMMEDIATE → COMMIT), and every other writer on the file —
// the fed meter on the request path, the retention purge, admin writes —
// waits that out under busy_timeout. 64 is the plateau's near-start: full
// batching benefit, a ~1.6 ms lock hold, and a worst-case abandoned or
// un-replayable batch of 64 events (128 rows when every event is a pair).
var drainBatch = 64

// usageItem is one queue slot: a single event, or a federation double entry
// whose two legs must land atomically (#167). credit != nil means the writer
// lands e and credit in ONE transaction — inside a batch that means the same
// transaction as everything else in the batch, and in the salvage path it
// means its own pair transaction (store.InsertUsagePair). Either way a
// partial pair (a stamped credit leg with no primary) can never reach the
// ledger, and a full buffer drops both legs or neither.
type usageItem struct {
	e      *store.UsageEvent
	credit *store.UsageEvent
}

// rows is how many usage_log rows this queue slot writes: two for a pair,
// one for a plain event. Loss accounting counts rows, not slots, because a
// row is what the >99 % accuracy bar is about.
func (u *usageItem) rows() int {
	if u.credit != nil {
		return 2
	}
	return 1
}

type Recorder struct {
	db      *sql.DB
	events  chan *usageItem
	done    chan struct{}
	stop    chan struct{} // Close's abandon-queue signal (see Close)
	mu      sync.Mutex
	closed  bool
	started bool // Start ran: a writer goroutine exists and will close done
	drops   int64
	// closedDrops counts post-Close Submit drops (throttled logging,
	// ticket #39).
	closedDrops int64
	// insertFailures/touchFailures throttle the DB-failure logs (#137): a
	// fast-failing database (disk full, immediate SQLITE_BUSY, closed handle
	// after a grace-period race) fails EVERY event, and logging each one
	// floods at event rate exactly when the box is already degraded. Same
	// first + every-100th idiom as the Submit drop counters. Written by the
	// writer goroutine only; atomic so tests can poll them race-free.
	// Since #193 they count the per-event salvage writes; the batch itself
	// reports through the counters below.
	insertFailures atomic.Int64
	touchFailures  atomic.Int64
	// batchFailures counts batch transactions that failed BEFORE their commit
	// and were retried one event at a time (#193). Nothing is lost by the
	// retry — that is the point — so this is a "the batching cost you a
	// second pass" counter, throttled like the rest.
	batchFailures atomic.Int64
	// commitFailures counts batches whose COMMIT itself failed (#193). Those
	// rows are lost: a failed commit may or may not have reached storage, so
	// replaying it risks double-billing, and a silent duplicate is worse than
	// a logged gap. This is the only loss the batching itself can cause, and
	// its worst case is drainBatch rows (pairs count double).
	commitFailures atomic.Int64
	// rollbackFailures counts batches whose ROLLBACK could not be confirmed
	// (#213). Same policy as commitFailures and for the same reason: an
	// unconfirmed rollback may have left the transaction open on its pooled
	// connection, so replaying it could land every row twice. Those rows are
	// counted and logged, never replayed.
	rollbackFailures atomic.Int64
	// salvageLost counts rows the salvage pass gave up on (its shared
	// deadline spent, or Close abandoned mid-pass).
	salvageLost atomic.Int64
}

func NewRecorder(db *sql.DB) *Recorder {
	return &Recorder{
		db:     db,
		events: make(chan *usageItem, 1024),
		done:   make(chan struct{}),
		stop:   make(chan struct{}),
	}
}

// Start launches the writer goroutine.
func (r *Recorder) Start() {
	r.mu.Lock()
	r.started = true
	r.mu.Unlock()
	go r.run()
}

// Submit queues an event. It never blocks: if the buffer is full the event is
// dropped with a log line rather than stalling a live request. After Close it
// drops instead of panicking — a stream finishing past the shutdown deadline
// may still call it.
//
// Ownership transfers to the recorder: the writer goroutine reads e (and the
// pointers it holds) after Submit returns, so callers must fully populate the
// event before submitting and must not mutate, reuse or pool it afterwards.
//
// The log line is emitted AFTER releasing mu (ticket #39): a saturated buffer
// is exactly the moment every in-flight request is submitting at once, and
// holding the mutex across a log write serializes all of them behind one
// disk line — backpressure turning into a convoy. Post-Close drops are now
// throttled the same way (the old code logged every single one, an unbounded
// flood for a long-lived stream finishing past shutdown).
func (r *Recorder) Submit(e *store.UsageEvent) {
	r.submit(&usageItem{e: e})
}

// SubmitPair queues a federation double entry — the primary leg and its
// credit leg (#165) — as ONE item, so the writer lands both in a single
// transaction (#167). Two separate Submit calls could split the pair: a full
// buffer drops one leg and keeps the other, and a failed insert loses one leg
// and keeps the other — either way a stamped credit leg can survive without
// its primary, and the busy math reads the request as zero windows. As one
// item the pair is all-or-nothing at both seams.
//
// Ownership and the never-block contract are Submit's, for both legs.
func (r *Recorder) SubmitPair(primary, credit *store.UsageEvent) {
	r.submit(&usageItem{e: primary, credit: credit})
}

func (r *Recorder) submit(item *usageItem) {
	e := item.e
	var flood string
	r.mu.Lock()
	if r.closed {
		r.closedDrops++
		if r.closedDrops == 1 || r.closedDrops%100 == 0 {
			flood = fmt.Sprintf("usage recorder closed, dropped %d events (latest user=%d key=%d)",
				r.closedDrops, e.UserID, e.KeyID)
		}
		r.mu.Unlock()
	} else {
		select {
		case r.events <- item:
			r.mu.Unlock()
		default:
			// A saturated buffer is a sustained condition; logging every drop
			// would be an unbounded log flood exactly when the box is loaded.
			r.drops++
			if r.drops == 1 || r.drops%100 == 0 {
				flood = fmt.Sprintf("usage recorder full, dropped %d events (latest user=%d key=%d)",
					r.drops, e.UserID, e.KeyID)
			}
			r.mu.Unlock()
		}
	}
	if flood != "" {
		log.Print(flood)
	}
}

// Close drains the queue, waiting up to timeout for pending writes. In the
// normal case it returns with the writer goroutine finished: if the drain
// overruns the timeout the queue is abandoned (counted in the log) and Close
// waits a further bounded grace for run() to land its in-flight iteration.
// Since #193 that iteration is a BATCH, not one event: at most the batch
// already in hand lands (up to drainBatch rows), and the bound is the batch
// transaction plus the salvage pass that can follow it — two bounded passes
// of insertTimeout each, which is exactly what abandonGrace is sized for
// (#64, re-derived for batching in #193). If even that grace expires — a
// wedged driver — Close logs loudly and returns anyway: a guaranteed return
// beats an unbounded hang, at the cost of a possible race with the caller's
// db.Close (ticket #39 review: the old contract "always returns with the
// writer finished" was only true under that grace).
func (r *Recorder) Close(timeout time.Duration) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	started := r.started
	close(r.events)
	r.mu.Unlock()
	select {
	case <-r.done:
	case <-time.After(timeout):
		if !started {
			return // no writer goroutine was ever launched
		}
		log.Printf("usage recorder: drain exceeded %v, abandoning queued events", timeout)
		close(r.stop)
		// The final wait is bounded too (ticket #39): normally run() lands
		// its in-flight iteration within abandonGrace (2×insertTimeout: the
		// batch write, plus the salvage pass when that write failed before
		// its commit — or just the batch when the stop check fires between
		// them) and exits, but a wedged driver (a connection wait with no
		// deadline) must not hang process shutdown forever. Giving up here
		// trades a possible race with db.Close for a guaranteed return — the
		// honest failure is a loud log, not a dead process.
		select {
		case <-r.done:
		case <-time.After(abandonGrace):
			log.Printf("usage recorder: writer goroutine stuck after abandon signal; proceeding with shutdown")
		}
	}
}

func (r *Recorder) run() {
	defer close(r.done)
	for {
		// The abandon signal takes priority (ticket #39 review): after
		// Close closes events the events arm stays ready for every buffered
		// slot, and select picks uniformly at random — without this
		// pre-check the writer keeps inserting next to the closed stop
		// channel (~50% of iterations), so the grace window Close grants
		// after close(r.stop) can be exceeded by far.
		select {
		case <-r.stop:
			r.abandon()
			return
		default:
		}
		batch, queueClosed := r.popBatch()
		if len(batch) > 0 {
			r.writeBatch(batch)
		}
		if queueClosed {
			return
		}
	}
}

// popBatch takes the next batch to write: it BLOCKS for the first event (so
// an idle writer costs no CPU) and then takes whatever else is already
// queued up to drainBatch without waiting. Blocking only for the first item
// is what keeps a lone request at its old latency — a batch is never waited
// for, it is whatever had already piled up while the last batch was being
// written.
//
// The second return says the events channel is closed and empty: the writer
// must land what it has and exit. A stop signal seen while filling returns
// the partial batch with queueClosed false — those events were accepted, so
// they are written (one bounded iteration, which is what abandonGrace covers)
// and the loop-top check abandons after it.
func (r *Recorder) popBatch() ([]*usageItem, bool) {
	var batch []*usageItem
	select {
	case <-r.stop:
		return nil, false
	case item, ok := <-r.events:
		if !ok {
			return nil, true
		}
		batch = append(batch, item)
	}
	for len(batch) < drainBatch {
		// stop wins outright rather than coin-flipping against the events arm
		// (#39's lesson, applied to the fill loop).
		select {
		case <-r.stop:
			return batch, false
		default:
		}
		select {
		case item, ok := <-r.events:
			if !ok {
				return batch, true
			}
			batch = append(batch, item)
		default:
			return batch, false
		}
	}
	return batch, false
}

// writeBatch lands a batch in ONE transaction: every event's usage row (both
// legs of a pair together, so a #167 pair can never be split), and one
// coalesced key touch per distinct key. That is one commit for up to
// drainBatch events instead of two per event.
//
// A transaction that fails BEFORE its commit is retried one event at a time
// (salvage): a confirmed rollback means nothing landed, so replaying is safe
// and the batching itself loses nothing — a poisoned row costs one row, not
// the batch. Two failures are NOT replayed, both because replaying them could
// double-bill rows that may already be durable:
//
//   - a failed COMMIT (#193): the writer cannot tell "the commit was refused"
//     from "the commit landed and the error came after";
//   - a failed ROLLBACK (#213): the rollback is only certain if it reported
//     success — see abortBatch.
//
// Either way the rows are counted and logged. That is the worst-case loss this
// path can cause: drainBatch rows (pairs count double).
//
// A failed key TOUCH is neither: touches are best-effort, and pre-#193 the
// usage row was already durable when its touch failed, so the failure was only
// logged. Rolling the batch back over a touch would cost up to drainBatch
// events the per-event replay on a database that just failed, so the batch is
// re-landed once as a rows-only transaction instead.
func (r *Recorder) writeBatch(batch []*usageItem) {
	ctx, cancel := context.WithTimeout(context.Background(), insertTimeout)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		r.retryBatch(batch, err)
		return
	}
	if err := insertBatchRows(ctx, tx, batch); err != nil {
		r.abortBatch(ctx, batch, tx, err, true)
		return
	}
	for keyID, ts := range coalesceTouches(batch) {
		if err := store.TouchKeyExec(ctx, tx, keyID, ts); err != nil {
			// Best-effort (#213): a touch that cannot land must never be the
			// reason a usage row is missing. Log it the way the old writer
			// did and land the rows without the stamps.
			if n := r.touchFailures.Add(1); n == 1 || n%100 == 0 {
				log.Printf("key touch failed (%d so far): %v", n, err)
			}
			r.abortBatch(ctx, batch, tx, err, false)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		// Ambiguous: do not replay. Count the rows and say so.
		r.logCommitFailure(batch, err)
	}
}

// insertBatchRows writes every event's usage row into the caller's
// transaction — both legs of a #167 pair together, so nothing that can happen
// to the batch can split one.
func insertBatchRows(ctx context.Context, tx *sql.Tx, batch []*usageItem) error {
	for _, item := range batch {
		if err := store.InsertUsageExec(ctx, tx, item.e); err != nil {
			return err
		}
		// The credit leg rides the SAME transaction as its primary (#167):
		// inside a batch the whole batch is the transaction, so a failure
		// anywhere in it takes both legs down, exactly as InsertUsagePair
		// guarantees on its own.
		if item.credit != nil {
			if err := store.InsertUsageExec(ctx, tx, item.credit); err != nil {
				return err
			}
		}
	}
	return nil
}

// abortBatch rolls a failed batch transaction back and decides what happens to
// its rows. replayTouches says whether the replay still owes the key touches:
// a row failure does, a touch failure has already reported its own.
//
// A CONFIRMED rollback (Rollback returned nil) means none of the batch is
// durable, so the batch is replayed. An UNCONFIRMED one is treated exactly
// like an ambiguous commit (#213), because "the rollback happened" is not
// something a failed Rollback can be trusted to mean: database/sql hands the
// connection back to the pool unless the driver says it is dead (Tx.rollback →
// Tx.close → DB.putConn, which discards only on driver.ErrBadConn or a driver
// whose IsValid fails — modernc's IsValid only fails a closed or interrupted
// connection, so a plain I/O-error ROLLBACK keeps the connection), so the
// transaction can still be OPEN on that pooled connection while the replay
// runs. Replaying through r.db could then land every row a second time, and a
// silent duplicate is worse than a logged gap: those rows are counted and
// logged, never replayed.
func (r *Recorder) abortBatch(ctx context.Context, batch []*usageItem, tx *sql.Tx, cause error, replayTouches bool) {
	if err := tx.Rollback(); err != nil {
		r.logRollbackFailure(batch, err)
		return
	}
	if replayTouches {
		r.retryBatch(batch, cause)
		return
	}
	r.replayRows(ctx, batch)
}

// replayRows lands a batch whose key touches failed, in ONE fresh transaction
// and WITHOUT the touches (#213): the rows are what the ledger needs, the
// stamps are not. It rides the batch's own deadline rather than starting a
// third bounded pass, so one abandoned loop iteration is still the batch pass
// plus the salvage pass (see abandonGrace). If even this transaction fails
// before its commit, the per-event salvage path takes over.
func (r *Recorder) replayRows(ctx context.Context, batch []*usageItem) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		r.salvage(batch)
		return
	}
	if err := insertBatchRows(ctx, tx, batch); err != nil {
		if rerr := tx.Rollback(); rerr != nil {
			r.logRollbackFailure(batch, rerr)
			return
		}
		r.salvage(batch)
		return
	}
	if err := tx.Commit(); err != nil {
		r.logCommitFailure(batch, err)
	}
}

// retryBatch logs a batch that failed before its commit and replays it one
// event at a time. Throttled like the other failure counters: a broken
// database fails every batch, and this fires once per batch on exactly the
// box that is already degraded.
func (r *Recorder) retryBatch(batch []*usageItem, cause error) {
	if n := r.batchFailures.Add(1); n == 1 || n%100 == 0 {
		log.Printf("usage batch write failed (%d so far): %v — retrying %d events individually", n, cause, len(batch))
	}
	r.salvage(batch)
}

// logCommitFailure reports a batch whose COMMIT failed (#193): ambiguous, so
// it is counted as lost rather than replayed. Throttled like the rest.
func (r *Recorder) logCommitFailure(batch []*usageItem, err error) {
	rows := batchRows(batch)
	if n := r.commitFailures.Add(1); n == 1 || n%100 == 0 {
		log.Printf("usage batch commit failed (%d so far): %v — %d rows lost", n, err, rows)
	}
}

// logRollbackFailure reports a batch whose ROLLBACK could not be confirmed
// (#213). Whether any of its rows survived is exactly the question the failed
// rollback cannot answer, so they are counted as lost and not replayed.
// Throttled like the rest: a database that fails one rollback fails the next.
func (r *Recorder) logRollbackFailure(batch []*usageItem, err error) {
	rows := batchRows(batch)
	if n := r.rollbackFailures.Add(1); n == 1 || n%100 == 0 {
		log.Printf("usage batch rollback failed (%d so far): %v — %d rows lost (an unconfirmed rollback cannot be replayed without risking a double bill)",
			n, err, rows)
	}
}

// salvage lands one rolled-back batch's events the way the recorder did
// before #193: one write per event, pairs still atomic. This is why batching
// cannot lose a row that the old writer would have landed — the batch is an
// optimisation, and the fallback is the old path.
//
// The whole pass runs under ONE shared deadline (insertTimeout, not one per
// event): that keeps one loop iteration bounded by two passes of
// insertTimeout, which is what abandonGrace is derived from. Events the
// deadline or an abandon signal cuts off are counted and logged — never
// silently dropped.
func (r *Recorder) salvage(batch []*usageItem) {
	ctx, cancel := context.WithTimeout(context.Background(), insertTimeout)
	defer cancel()
	// Only the events whose rows actually landed are still owed a key touch
	// (#213): the pre-#193 writer touched a key after that event's row
	// committed and skipped the touch when the insert failed, so a key the
	// ledger has no row for must not get stamped here either.
	landed := make([]*usageItem, 0, len(batch))
	for i, item := range batch {
		// Re-check the abandon signal between the batch write and each
		// replayed event (#64's lesson, moved to the new seam): an iteration
		// is still at most two bounded passes and a stop landing mid-batch
		// must not pay a full salvage deadline after it.
		select {
		case <-r.stop:
			r.logSalvageLost(batchRows(batch[i:]), "salvage abandoned at shutdown")
			return
		default:
		}
		if ctx.Err() != nil {
			r.logSalvageLost(batchRows(batch[i:]), "salvage deadline spent")
			return
		}
		var err error
		if item.credit != nil {
			err = store.InsertUsagePair(ctx, r.db, item.e, item.credit)
		} else {
			err = store.InsertUsageContext(ctx, r.db, item.e)
		}
		if err != nil {
			// Throttled like Submit drops (#137): a sustained DB failure
			// fails every event and would flood at event rate.
			if n := r.insertFailures.Add(1); n == 1 || n%100 == 0 {
				log.Printf("usage insert failed (%d so far): %v", n, err)
			}
			continue
		}
		landed = append(landed, item)
	}
	// Key touches are best-effort and ride AFTER the rows: a touch that
	// cannot land must never be the reason a usage row is missing. Same
	// coalescing as the batch, same shared deadline, and only over the events
	// that landed (see above).
	for keyID, ts := range coalesceTouches(landed) {
		if ctx.Err() != nil {
			return
		}
		if err := store.TouchKeyContext(ctx, r.db, keyID, ts); err != nil {
			if n := r.touchFailures.Add(1); n == 1 || n%100 == 0 {
				log.Printf("key touch failed (%d so far): %v", n, err)
			}
		}
	}
}

// logSalvageLost counts and reports rows the salvage pass gave up on. It is
// not throttled because the paths that reach it are self-limiting: the
// deadline path can fire at most once per insertTimeout (a batch that spends
// its deadline is a slow batch), and the abandon path fires once per process.
func (r *Recorder) logSalvageLost(rows int, why string) {
	if rows == 0 {
		return
	}
	r.salvageLost.Add(int64(rows))
	log.Printf("usage recorder: %s, %d rows lost (%d lost this way so far)", why, rows, r.salvageLost.Load())
}

// coalesceTouches reduces a batch to one last_used_at stamp per key: the
// newest TS seen for that key. TS is RFC3339 UTC, so the comparison is
// lexicographic — the same ordering the retention purge relies on. Taking the
// MAXIMUM rather than "the last one in queue order" is deliberate: two
// requests can finish out of order, and last_used_at must not step backwards
// because the slower one was recorded second. Key 0 (the synthetic
// federation key) is skipped, as it always has been.
func coalesceTouches(batch []*usageItem) map[int64]string {
	touches := make(map[int64]string, len(batch))
	for _, item := range batch {
		if item.e.KeyID == 0 {
			continue
		}
		if cur, ok := touches[item.e.KeyID]; !ok || item.e.TS > cur {
			touches[item.e.KeyID] = item.e.TS
		}
	}
	return touches
}

// batchRows is the usage_log row count a batch writes.
func batchRows(batch []*usageItem) int {
	n := 0
	for _, item := range batch {
		n += item.rows()
	}
	return n
}

// abandon counts and logs what the abandoned drain left queued. The count
// is ROWS, not queue slots (#255): every sibling loss report — commit,
// rollback, salvage — counts rows, the unit usageItem.rows documents as "what
// the >99 % accuracy bar is about", and one queued pair slot is TWO ledger
// rows. Reporting slots here made incident logs mix units the operator could
// not compare.
func (r *Recorder) abandon() {
	rows := 0
	for {
		select {
		case item, ok := <-r.events:
			if !ok {
				log.Printf("usage recorder: shutdown abandoned queue, %d rows dropped", rows)
				return
			}
			rows += item.rows()
		default:
			log.Printf("usage recorder: shutdown abandoned queue, %d rows dropped", rows)
			return
		}
	}
}
