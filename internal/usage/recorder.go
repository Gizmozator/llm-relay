// Package usage contains the buffered usage recorder: request handlers push
// events onto a channel and a single goroutine writes them to SQLite, so no
// proxied request ever blocks on the database.
package usage

import (
	"database/sql"
	"fmt"
	"log"
	"sync"
	"time"

	"llm-relay/internal/store"
)

// abandonGrace bounds the FINAL wait in Close after the drain was abandoned
// (ticket #39): run() exits within busy_timeout of its current insert, but a
// wedged driver must not hang process shutdown forever. Tests shrink it.
var abandonGrace = 10 * time.Second

type Recorder struct {
	db      *sql.DB
	events  chan *store.UsageEvent
	done    chan struct{}
	stop    chan struct{} // Close's abandon-queue signal (see Close)
	mu      sync.Mutex
	closed  bool
	started bool // Start ran: a writer goroutine exists and will close done
	drops   int64
	// closedDrops counts post-Close Submit drops (throttled logging,
	// ticket #39).
	closedDrops int64
}

func NewRecorder(db *sql.DB) *Recorder {
	return &Recorder{
		db:     db,
		events: make(chan *store.UsageEvent, 1024),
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
// The log line is emitted AFTER releasing mu (ticket #39): a saturated buffer
// is exactly the moment every in-flight request is submitting at once, and
// holding the mutex across a log write serializes all of them behind one
// disk line — backpressure turning into a convoy. Post-Close drops are now
// throttled the same way (the old code logged every single one, an unbounded
// flood for a long-lived stream finishing past shutdown).
func (r *Recorder) Submit(e *store.UsageEvent) {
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
		case r.events <- e:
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

// Close drains the queue, waiting up to timeout for pending writes. It
// always returns with the writer goroutine finished: if the drain overruns
// the timeout the queue is abandoned (counted in the log) and Close still
// waits for run() to exit — returning while an insert is in flight would
// let the caller close the DB underneath it. The extra wait is bounded:
// one insert is at most busy_timeout long.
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
		// its in-flight insert within busy_timeout and exits, but a wedged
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
		select {
		case e, ok := <-r.events:
			if !ok {
				return
			}
			if err := store.InsertUsage(r.db, e); err != nil {
				log.Printf("usage insert failed: %v", err)
				continue
			}
			if e.KeyID != 0 {
				if err := store.TouchKey(r.db, e.KeyID, e.TS); err != nil {
					log.Printf("key touch failed: %v", err)
				}
			}
		case <-r.stop:
			// Close gave up on the drain: count what is still queued and
			// exit promptly so the process can close the DB safely.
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
	}
}
