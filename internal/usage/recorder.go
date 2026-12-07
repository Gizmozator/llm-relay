// Package usage contains the buffered usage recorder: request handlers push
// events onto a channel and a single goroutine writes them to SQLite, so no
// proxied request ever blocks on the database.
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

// insertTimeout bounds ONE recorder write (scan2 #76). The old bare Exec
// parked forever on conn acquisition or a wedged write lock: one stalled
// insert stopped the whole drain queue behind it and outran any Close
// budget. A per-insert deadline makes the writer fail loud on one event and
// keep going. Tests shrink it.
var insertTimeout = 10 * time.Second

// abandonGrace bounds the FINAL wait in Close after the drain was abandoned
// (ticket #39). It must cover the worst-case post-abandon loop iteration,
// which is TWO bounded writes — the insert plus the key touch, each at most
// insertTimeout long — so it is derived as 2×insertTimeout (ticket #64). The
// old fixed 10 s equalled ONE insertTimeout, so a healthy writer that had
// just landed its insert and was mid-touch could be cut off mid-write while
// Close logged a misleading "stuck" and raced the caller's db.Close. The
// writer also re-checks stop between the two writes (see run), so it usually
// abandons right after the insert; the 2× bound keeps the guarantee honest
// even when it cannot. A wedged driver must not hang shutdown forever, so
// this stays finite. Tests shrink it.
var abandonGrace = 2 * insertTimeout

// usageItem is one queue slot: a single event, or a federation double entry
// whose two legs must land atomically (#167). credit != nil means the writer
// lands e and credit in ONE transaction (store.InsertUsagePair) — a partial
// pair (a stamped credit leg with no primary) can never reach the ledger,
// and a full buffer drops both legs or neither.
type usageItem struct {
	e      *store.UsageEvent
	credit *store.UsageEvent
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
	insertFailures atomic.Int64
	touchFailures  atomic.Int64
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
// waits a further bounded grace for run() to land its in-flight iteration
// (writer-side stop priority means at most one more iteration, and one
// iteration is at most two insertTimeouts long — the insert plus the key
// touch — which is exactly what abandonGrace is sized for; ticket #64). If
// even that grace expires — a wedged
// driver — Close logs loudly and returns anyway: a guaranteed return beats
// an unbounded hang, at the cost of a possible race with the caller's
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
		// its in-flight iteration within abandonGrace (2×insertTimeout:
		// insert + touch, or just the insert when the mid-iteration stop
		// check fires) and exits, but a wedged
		// driver (a connection wait with no deadline) must not hang process
		// shutdown forever. Giving up here trades a possible race with
		// db.Close for a guaranteed return — the honest failure is a loud
		// log, not a dead process.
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
		select {
		case item, ok := <-r.events:
			if !ok {
				return
			}
			// Each write gets its own bounded ctx (scan2 #76): a wedged
			// insert fails loud at the deadline instead of parking the
			// writer — and every queued event behind it — forever.
			// A pair (#167) is ONE bounded write: both legs in a single
			// transaction, so a failed leg rolls the pair back instead of
			// stranding the stamped credit leg.
			ctx, cancel := context.WithTimeout(context.Background(), insertTimeout)
			var err error
			if item.credit != nil {
				err = store.InsertUsagePair(ctx, r.db, item.e, item.credit)
			} else {
				err = store.InsertUsageContext(ctx, r.db, item.e)
			}
			cancel()
			if err != nil {
				// Throttled like Submit drops (#137): a sustained DB
				// failure fails every event and would flood at event rate.
				if n := r.insertFailures.Add(1); n == 1 || n%100 == 0 {
					log.Printf("usage insert failed (%d so far): %v", n, err)
				}
				continue
			}
			// Re-check the abandon signal between the two writes of one
			// event (ticket #64): an iteration is TWO bounded writes, and
			// without this check a stop signal landing mid-insert still
			// pays the full touch deadline after the insert returns.
			// Abandoning here leaves the usage row durable and skips only
			// the best-effort key touch.
			select {
			case <-r.stop:
				r.abandon()
				return
			default:
			}
			if item.e.KeyID != 0 {
				ctx, cancel := context.WithTimeout(context.Background(), insertTimeout)
				err := store.TouchKeyContext(ctx, r.db, item.e.KeyID, item.e.TS)
				cancel()
				if err != nil {
					if n := r.touchFailures.Add(1); n == 1 || n%100 == 0 {
						log.Printf("key touch failed (%d so far): %v", n, err)
					}
				}
			}
		case <-r.stop:
			r.abandon()
			return
		}
	}
}

// abandon counts and logs what the abandoned drain left queued.
func (r *Recorder) abandon() {
	n := 0
	for {
		select {
		case _, ok := <-r.events:
			if !ok {
				log.Printf("usage recorder: shutdown abandoned queue, %d events dropped", n)
				return
			}
			n++
		default:
			log.Printf("usage recorder: shutdown abandoned queue, %d events dropped", n)
			return
		}
	}
}
