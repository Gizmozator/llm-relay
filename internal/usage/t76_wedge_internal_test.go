// scan2 #76: every recorder write runs under its own deadline. A bare Exec
// parks forever on conn acquisition (pool exhausted) or a wedged write lock
// — one stalled insert used to stop the whole drain queue behind it and
// outrun any Close budget. With the per-insert ctx the writer fails that
// event at the deadline and keeps draining.
package usage

import (
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestRecorderWedgedInsertDoesNotStallQueue(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/wedge.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	old := insertTimeout
	insertTimeout = 100 * time.Millisecond
	defer func() { insertTimeout = old }()

	// Wedge the pool: one conn, held by an open transaction.
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}

	r := NewRecorder(d)
	r.Start()
	r.Submit(&store.UsageEvent{TS: "2026-11-28T12:00:00Z", Endpoint: "chat", Status: 200})
	time.Sleep(300 * time.Millisecond) // the wedged insert hits its deadline

	// Pool frees up; the NEXT event must still land — the writer moved on.
	tx.Rollback()
	d.SetMaxOpenConns(4)
	r.Submit(&store.UsageEvent{TS: "2026-11-28T12:00:01Z", Endpoint: "chat", Status: 200})
	r.Close(2 * time.Second)

	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("rows = %d, want 1 — the second event never landed: the writer stayed wedged on the first", n)
	}
}
