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
