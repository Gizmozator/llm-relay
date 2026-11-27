// Ticket #39 recorder hardening: Close's final wait after abandoning the
// drain must be bounded (a wedged insert may not hang shutdown), and the
// drop logging must stay throttled — including post-Close drops, which used
// to log every single event.
package usage

import (
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// A writer stuck inside an insert (the sole DB connection is held by a
// transaction, and database/sql waits for it without a deadline) must not
// make Close block forever after the abandon signal.
func TestCloseBoundedWhenWriterWedged(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/usage.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	// The tx now owns the only connection; any insert waits for it.
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}

	old := abandonGrace
	abandonGrace = 200 * time.Millisecond
	defer func() { abandonGrace = old }()

	r := NewRecorder(d)
	r.Start()
	r.Submit(&store.UsageEvent{UserID: 1, KeyID: 0})
	time.Sleep(100 * time.Millisecond) // let the writer take the event and wedge

	done := make(chan struct{})
	go func() { r.Close(100 * time.Millisecond); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung on a wedged writer (unbounded final wait)")
	}
	_ = tx.Rollback()
	// Let the wedged writer land its insert (the tx just released) and
	// exit BEFORE returning: its abandon/insert log lines go to the
	// global logger, which the next test redirects — an async writer
	// past this test's end is a data race on the shared log output.
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Error("writer goroutine never exited after the tx released")
	}
	_ = d.Close()
}

// Post-Close drops must be throttled (1st, then every 100th), not one log
// line per event.
func TestPostCloseDropLogThrottled(t *testing.T) {
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	r := NewRecorder(nil) // never started: Close returns at its timeout
	r.Close(50 * time.Millisecond)
	buf.Reset()
	for i := 0; i < 250; i++ {
		r.Submit(&store.UsageEvent{UserID: 1, KeyID: 2})
	}
	if n := strings.Count(buf.String(), "usage recorder closed, dropped"); n != 3 {
		t.Errorf("post-close drop log: %d lines, want 3 (1st, 100th, 200th):\n%s", n, buf.String())
	}
}

// The full-buffer flood path keeps its throttle (and now logs outside the
// mutex, so concurrent submitters are not serialized behind the log write).
func TestFullBufferDropLogThrottled(t *testing.T) {
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	r := NewRecorder(nil) // no writer: the 1024-slot buffer fills and stays full
	for i := 0; i < 1024+250; i++ {
		r.Submit(&store.UsageEvent{UserID: 1, KeyID: 2})
	}
	if n := strings.Count(buf.String(), "usage recorder full, dropped"); n != 3 {
		t.Errorf("full-buffer drop log: %d lines, want 3 (1st, 100th, 200th):\n%s", n, buf.String())
	}
	r.Close(50 * time.Millisecond)
}

// Ticket #39 review: after Close abandons the drain, the writer must stop
// AT ONCE — the abandon signal takes priority over the (still ready,
// buffered) events arm. Deterministic per trial: the writer wedges on
// insert #1 (the sole DB connection is held), 200 events queue behind it,
// and the tx releases during the grace window. With stop priority exactly
// one insert lands and the writer exits. Without it, select coin-flips
// between the two ready arms each iteration — one extra insert per flip at
// p=1/2 (and under real contention each flip can also burn a full
// busy_timeout of the grace window). A single trial would hide the bug
// half the time, so 30 trials run: the mutation survives with probability
// 2^-30.
func TestAbandonStopsDrainingImmediately(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/usage.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)

	old := abandonGrace
	abandonGrace = 50 * time.Millisecond
	defer func() { abandonGrace = old }()

	var prev int64
	for trial := 0; trial < 30; trial++ {
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`SELECT 1`); err != nil { // tx owns the only conn
			t.Fatal(err)
		}
		r := NewRecorder(d)
		r.Start()
		r.Submit(&store.UsageEvent{UserID: 1}) // writer takes it and wedges
		time.Sleep(40 * time.Millisecond)
		for i := 0; i < 200; i++ {
			r.Submit(&store.UsageEvent{UserID: 1}) // queue piles up behind
		}
		go func() { time.Sleep(60 * time.Millisecond); _ = tx.Rollback() }()
		r.Close(30 * time.Millisecond) // timeout → abandon → bounded grace
		<-r.done                       // insert #1 landed at rollback; writer is out
		var n int
		if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if extra := int64(n) - prev - 1; extra > 0 {
			t.Fatalf("trial %d: %d queued events inserted AFTER the abandon signal — "+
				"the writer does not prioritize stop (select coin-flips against the "+
				"buffered events arm)", trial, extra)
		}
		prev = int64(n)
	}
	_ = d.Close()
}
