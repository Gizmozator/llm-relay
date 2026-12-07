// #178 rewrote the spoke self-use guard's serving-model lookup from LEFT joins
// to nested scalar subqueries. The rewrite is only correct if it keeps the
// LEFT-join NULL semantics, so these tests pin the three shapes the second
// EXISTS has to tell apart, in ONE database with ONE change between the reads:
//
//   - a served row whose model AND backend rows live and are owned → self-use
//     (the #151 rule as written), invisible on both folds;
//   - the same row after its `backends` row is hard-deleted under the still-live
//     model row → STILL self-use, because the #173 stamp names the owner the
//     join can no longer reach. An INNER join on `backends` would answer
//     differently here, which is why the lookup must stay outer in meaning;
//   - a row with NEITHER a resolvable owner NOR a stamp → NOT self-use: the
//     incoming pass keeps charging it, and the hub-owner pass still credits
//     nobody (the stamp never invents an owner).
//
// The third case is the one a "simplify the fallback away" edit would drop, and
// it is the reason the guard is `IS NOT NULL` rather than a bare comparison.
package store_test

import (
	"database/sql"
	"testing"

	"llm-relay/internal/store"
)

type spoke178Fixture struct {
	db      *sql.DB
	host    int64 // the local account that owns the serving backend
	backend int64
	model   int64
	conn    int64 // the hub connection that learned "host" as its hub-side owner
}

// spoke178: one hub connection whose hub-side owner name is this box's own
// `host` account, and one model on a backend `host` owns. Every row the tests
// insert is a served row on that connection, so each one is either self-use or
// ordinary incoming federation traffic — nothing else can move a column.
func spoke178(t *testing.T) *spoke178Fixture {
	t.Helper()
	d := migratedDB(t)
	host := fedUser(t, d, "host")
	be, err := store.CreateBackendWithOwner(d, "gpu", "http://gpu:8080", "", &host)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "up", "local")
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.CreateHubConnection(d, "hub-me", "https://hub-me.example.fi", "fed-tok", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetHubConnectionOwnerName(d, c.ID, "host"); err != nil {
		t.Fatal(err)
	}
	return &spoke178Fixture{db: d, host: host, backend: be.ID, model: m.ID, conn: c.ID}
}

// deleteBackendUnderFK hard-deletes a backend row while its models row lives.
// The app cannot reach this state (DeleteBackend refuses while models exist,
// DeleteBackendCascade takes the models too, and the FK is on), but the
// predicate must not assume it: the join leg is OUTER, so "backend row gone" is
// a value the fallback has to answer, not an error. Pin one connection so the
// PRAGMA applies to the delete, then restore the pool.
func deleteBackendUnderFK(t *testing.T, d *sql.DB, backendID int64) {
	t.Helper()
	d.SetMaxOpenConns(1)
	defer d.SetMaxOpenConns(4)
	if _, err := d.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM backends WHERE id=?`, backendID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
}

func (f *spoke178Fixture) row(t *testing.T, prompt int, stamp *int64) {
	t.Helper()
	f.rowUID(t, prompt, stamp, "")
}

func (f *spoke178Fixture) rowUID(t *testing.T, prompt int, stamp *int64, uid string) {
	t.Helper()
	insertFed(t, f.db, &store.UsageEvent{UserID: 0, ModelID: f.model, ModelUID: uid,
		FedDirection: "served", FedUser: "host", FedConnID: &f.conn,
		Prompt: int64(prompt), CostTotal: int64(prompt) * 5, ServedOwner: stamp})
}

func TestFedUserTotalsSpokeSelfUseSurvivesBackendDeletion(t *testing.T) {
	f := spoke178(t)
	host := f.host

	// A: the shape #151 was written for — live model row, live owned backend,
	// and a stamp that agrees with it. Self-use: neither gross column moves.
	f.row(t, 100, &host)
	before := totalsByUser(t, f.db, 0)
	if e := before["host"]; e.Served.Prompt != 0 {
		t.Fatalf("baseline: host served = %d, want 0 (the row is self-use)", e.Served.Prompt)
	}
	if e, ok := before[store.FedConnVirtualUser("hub-me")]; ok {
		t.Fatalf("baseline: self-use federation account present (%+v), want absent", e)
	}

	// The backend row dies under the still-live model row.
	deleteBackendUnderFK(t, f.db, f.backend)
	if n := countOrDie(t, f.db, `SELECT COUNT(*) FROM models WHERE id=?`, f.model); n != 1 {
		t.Fatalf("the models row must survive the backend delete, got %d rows", n)
	}

	// B: same as A, written after the backend row was gone — only the stamp can
	// name its owner now. C: the same row with no stamp at all.
	f.row(t, 100, &host)
	f.row(t, 37, nil)

	after := totalsByUser(t, f.db, 0)

	// B is still self-use. The hub-owner pass credits host for it exactly as it
	// did before the delete (which is why the guard must see the same owner),
	// and the guard drops it again, so host's served column has not moved.
	if e := after["host"]; e.Served.Prompt != 0 {
		t.Errorf("host served = %d after the backend row was deleted, want 0 — the stamp still "+
			"names this account as the owner, so the row is still self-use and both folds must "+
			"drop it together (#178's LEFT-join semantics)", e.Served.Prompt)
	}
	// C is NOT self-use: neither the join nor the stamp names anyone, so the
	// incoming pass keeps charging the connection — and it carries ONLY C,
	// which is B having been dropped (237 would mean the guard stopped firing).
	e := after[store.FedConnVirtualUser("hub-me")]
	if e.Consumed.Prompt != 37 || e.Consumed.Requests != 1 {
		t.Errorf("federation account = %+v, want consumed 37 prompt / 1 request (row C alone) — "+
			"B must stay dropped and C must stay counted (#178)", e)
	}
	// C credits nobody: with no owner to name, the served half has no partner.
	// That is the pre-existing "the ledger balances iff every serving backend
	// has an owner" rule, not a new gap — and the reason the guard refuses to
	// call such a row self-use.
	for name, ent := range after {
		if name != "host" && ent.Served.CostMicro != 0 {
			t.Errorf("%s credited %d served for a row no owner can be named for, want 0",
				name, ent.Served.CostMicro)
		}
	}
}

// TestFedUserTotalsSpokeSelfUseUnstampedRowStillCounts is the counter-case on
// its own: with the backend row alive but the stamp absent, the join still names
// the owner, so the row IS self-use — the stamp is a fallback, never a
// requirement.
func TestFedUserTotalsSpokeSelfUseUnstampedRowStillCounts(t *testing.T) {
	f := spoke178(t)
	f.row(t, 100, nil) // unstamped, but the live join names host as the owner
	e := totalsByUser(t, f.db, 0)
	if got := e["host"].Served.Prompt; got != 0 {
		t.Errorf("host served = %d, want 0: the join names the owner, so the stamp is not needed", got)
	}
	if ent, ok := e[store.FedConnVirtualUser("hub-me")]; ok {
		t.Errorf("join-resolved self-use row still booked (%+v), want absent", ent)
	}
}

func countOrDie(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestFedUserTotalsSpokeSelfUseResolvesThroughIdentity pins the OTHER leg of
// the same lookup: the guard resolves the serving model through the #169
// identity table, exactly as the hub-owner pass's FROM clause does. A row whose
// `models` row died and whose identity re-linked to a fresh OWNED row is
// CREDITED by the owner pass (it resolves through the identity), so the guard
// must resolve it the same way — resolving on the raw `u.model_id` instead finds
// no row, calls the row "unowned", and #151 silently stops applying to precisely
// the rows #169 re-attributes.
//
// Found by mutation: rewriting this lookup for #178 was the edit most likely to
// drop the identity leg, and nothing else in the family could tell.
func TestFedUserTotalsSpokeSelfUseResolvesThroughIdentity(t *testing.T) {
	f := spoke178(t)
	const uid = "3f1c2a6e-0000-4000-8000-000000000178"
	if _, err := f.db.Exec(`UPDATE models SET model_uid=? WHERE id=?`, uid, f.model); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO model_identity(uid,model_id,created_at) VALUES(?,?,?)`,
		uid, f.model, "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	host := f.host
	f.rowUID(t, 100, &host, uid)
	if e := totalsByUser(t, f.db, 0); e["host"].Served.Prompt != 0 {
		t.Fatalf("baseline: host served = %d, want 0 (self-use while the row lives)", e["host"].Served.Prompt)
	}

	// The row dies, and the same identity re-materializes as a FRESH row on the
	// same owned backend (the #169 re-link).
	if _, err := f.db.Exec(`DELETE FROM models WHERE id=?`, f.model); err != nil {
		t.Fatal(err)
	}
	reborn, err := store.CreateModel(f.db, f.backend, "up-reborn", "local-reborn")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE models SET model_uid=? WHERE id=?`, uid, reborn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE model_identity SET model_id=? WHERE uid=?`, reborn.ID, uid); err != nil {
		t.Fatal(err)
	}

	// The usage row's own model_id now dangles; only the identity names a live
	// owned row. The owner pass credits host through it, so the guard must drop
	// the pair — host stays uncredited and the connection stays out of the ledger.
	after := totalsByUser(t, f.db, 0)
	if e := after["host"]; e.Served.Prompt != 0 {
		t.Errorf("host served = %d after the row was re-materialized under its identity, want 0 — "+
			"the hub-owner pass credits this account through the identity, so the guard must "+
			"resolve the serving model the same way (#169 in #178's shape)", e.Served.Prompt)
	}
	if e, ok := after[store.FedConnVirtualUser("hub-me")]; ok {
		t.Errorf("self-use federation account present (%+v), want absent — the pair moved apart: "+
			"one gross column alone is the failure #151 exists to prevent", e)
	}
}
