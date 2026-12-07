// Ticket #167, the recorder half: the hub mirror pair (proxy.fedMirrorRow's
// primary + credit leg) is submitted as ONE item and written in ONE
// transaction. The pin: a failed primary leg must not leave the stamped
// credit leg behind — two separate Submit calls could split the pair at the
// insert seam (one insert fails, the other lands) AND at the drop seam (a
// full buffer drops one leg, keeps the other).
package usage

import (
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func pairDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/pair167.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func pairEvents() (*store.UsageEvent, *store.UsageEvent) {
	ts := time.Now().UTC().Format(time.RFC3339)
	primary := &store.UsageEvent{TS: ts, UserID: 1, KeyID: 0, Endpoint: "chat",
		Status: 200, LatencyMS: 30_000, FedDirection: "consumed"}
	credit := &store.UsageEvent{TS: ts, UserID: 2, KeyID: 0, Endpoint: "chat",
		Status: 200, LatencyMS: 30_000, FedDirection: "served", FedCredit: true}
	return primary, credit
}

func countRows(t *testing.T, d *sql.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The pin: the primary leg fails → the pair rolls back entirely, no orphan
// stamped credit leg.
func TestRecorderPairIsAtomic(t *testing.T) {
	d := pairDB(t)
	if _, err := d.Exec(`CREATE TRIGGER fail_primary BEFORE INSERT ON usage_log
		WHEN NEW.fed_direction = 'consumed'
		BEGIN SELECT RAISE(ABORT, 'injected primary failure (#167 test)'); END`); err != nil {
		t.Fatal(err)
	}

	r := NewRecorder(d)
	r.Start()
	primary, credit := pairEvents()
	r.SubmitPair(primary, credit)
	r.Close(2 * time.Second)

	if n := countRows(t, d); n != 0 {
		t.Errorf("recorder left %d rows after the primary leg failed, want 0 — a stamped "+
			"credit leg survived without its primary (#167)", n)
	}
	if inUse := d.Stats().InUse; inUse != 0 {
		t.Errorf("pool InUse = %d after the failed pair, want 0 — the tx connection leaked", inUse)
	}
}

// The normal case: both legs land through the pair path.
func TestRecorderPairBothLegsLand(t *testing.T) {
	d := pairDB(t)

	r := NewRecorder(d)
	r.Start()
	primary, credit := pairEvents()
	r.SubmitPair(primary, credit)
	r.Close(2 * time.Second)

	if n := countRows(t, d); n != 2 {
		t.Errorf("recorder left %d rows, want the pair", n)
	}
	var credits int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE fed_credit = 1`).Scan(&credits); err != nil {
		t.Fatal(err)
	}
	if credits != 1 {
		t.Errorf("stamped credit legs = %d, want 1 (#165)", credits)
	}
}

// A single event still takes the plain insert path (the pair change must not
// regress the non-federated writer).
func TestRecorderSingleEventUnaffected(t *testing.T) {
	d := pairDB(t)

	r := NewRecorder(d)
	r.Start()
	r.Submit(&store.UsageEvent{TS: time.Now().UTC().Format(time.RFC3339), UserID: 1,
		KeyID: 0, Endpoint: "chat", Status: 200, LatencyMS: 1000})
	r.Close(2 * time.Second)

	if n := countRows(t, d); n != 1 {
		t.Errorf("recorder left %d rows, want 1", n)
	}
}
