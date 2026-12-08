// #195: the spoke self-use guard must agree with the hub-owner pass on the ONE
// row shape the two read differently — a served row whose `models` row was
// hard-deleted while its #173 `served_owner_user_id` stamp survives.
//
// The hub-owner pass asks for a VALUE: `COALESCE(b.owner_user_id, stamp) IS NOT
// NULL` is true on zero joined rows, so the stamp alone credits the owner. The
// guard's owner term asked for a ROW: `EXISTS (SELECT 1 FROM models m_self …)`
// is false when there is no `m_self` row at all, however strong the stamp is.
// One shape, two answers — and on that shape #151 silently stopped applying: the
// spoke booked its owner as a net contributor and the hub-side account as a net
// consumer for traffic that was one person serving themselves.
//
// #178 covers the BACKEND dying under a live model row; #169 covers the model row
// dying and its identity re-linking. This is the model row dying with nothing to
// re-link to: the stamp is the only evidence left, and the pass that credits
// already trusts it, so the guard has to as well.
//
// The counter-case is pinned in the same file: the stamp is evidence that SOME
// owned local backend served the row, never evidence of WHOSE self-use it is.
// That question is the name term's alone, so a stamped row whose hub-side
// consumer is a different account must still be booked on both folds.
//
// #201 extends this file with the shape MATRIX (TestSpokeSelfUseGuardShapeMatrix):
// every row shape the guard's owner term and pass 2's owner predicate can tell
// apart, row by row, each with its two expected columns written down before the
// fix ran. The matrix is the before/after pin #201 needs: the thirteen shapes
// that were already right pass unchanged across the fix, and the five
// synthetic-owned shapes (S1–S5) are the only rows allowed to move — they fail
// against the pre-fix guard with the wrong values recorded in the failure text,
// which is the fail-first evidence and the residual's closure in one run.
package store_test

import (
	"database/sql"
	"testing"

	"llm-relay/internal/store"
)

// deleteModelRowUnderFK hard-deletes a `models` row while the usage rows that
// name it survive. The app reaches this state through `model.delete` (and the
// pre-#155 restart purge), and `usage_log.model_id` has no foreign key, so no
// PRAGMA dance is needed — but the rows left behind are exactly the ones the
// guard must keep answering.
func deleteModelRowUnderFK(t *testing.T, d *sql.DB, modelID int64) {
	t.Helper()
	if _, err := d.Exec(`DELETE FROM models WHERE id=?`, modelID); err != nil {
		t.Fatal(err)
	}
	if n := countOrDie(t, d, `SELECT COUNT(*) FROM models WHERE id=?`, modelID); n != 0 {
		t.Fatalf("the models row must be gone, got %d rows", n)
	}
}

// spoke195Row writes one spoke served row on the fixture's connection: no local
// user, the hub-stamped consumer name, the connection it arrived on.
func spoke195Row(t *testing.T, d *sql.DB, f *spoke178Fixture, user string, prompt int, stamp *int64) {
	t.Helper()
	insertFed(t, d, &store.UsageEvent{UserID: 0, ModelID: f.model,
		FedDirection: "served", FedUser: user, FedConnID: &f.conn,
		Prompt: int64(prompt), Completion: int64(prompt) / 5, CostTotal: int64(prompt) * 5,
		ServedOwner: stamp})
}

// TestFedUserTotalsSpokeSelfUseSurvivesModelDeletion is #195's pin: the same
// shape as TestFedUserTotalsSpokeSelfUsePair, one hard-delete later. Every read
// below differs from the previous one by exactly one fact, so every column that
// moves is attributable to that fact alone.
func TestFedUserTotalsSpokeSelfUseSurvivesModelDeletion(t *testing.T) {
	f := spoke178(t)
	host := f.host

	// A: the shape #151 was written for — live model row, live owned backend,
	// and a stamp that agrees with it. Self-use: neither gross column moves.
	f.row(t, 100, &host)
	before := totalsByUser(t, f.db, 0)
	if e := before["host"]; e.Served.Prompt != 0 || e.Consumed.Prompt != 0 {
		t.Fatalf("baseline: host = %+v, want 0/0 (the row is self-use)", e)
	}
	if e, ok := before[store.FedConnVirtualUser("hub-me")]; ok {
		t.Fatalf("baseline: self-use federation account present (%+v), want absent", e)
	}

	// The model row dies. The backend row it pointed at is still there and still
	// owned, but nothing reachable from the usage row leads to it any more:
	// `usage_log.model_id` dangles and the row carries no model_uid.
	deleteModelRowUnderFK(t, f.db, f.model)

	// The SAME row must still be self-use. The hub-owner pass credits host from
	// the stamp (that is #173), so the guard must call it self-use too — if it
	// does not, host's served half and the connection's consumed half move apart
	// and Net stops being 0 for traffic that is one person serving themselves.
	after := totalsByUser(t, f.db, 0)
	if h := after["host"]; h.Served.Prompt != 0 || h.Consumed.Prompt != 0 {
		t.Errorf("host = %+v after the model row was deleted, want 0/0 — the stamp still names "+
			"this account as the owner, so the hub-owner pass still credits it and both folds "+
			"must drop the row together (#195)", h)
	}
	if e, ok := after[store.FedConnVirtualUser("hub-me")]; ok {
		t.Errorf("self-use federation account present after the model row died (%+v), want absent — "+
			"the pair moved apart: one gross column alone is the failure #151 exists to prevent", e)
	}
	// Net stays 0 on every account: nothing in this ledger moved.
	for name, e := range after {
		if e.Served.Prompt != 0 || e.Consumed.Prompt != 0 {
			t.Errorf("%s moved: %+v, want both gross columns at 0 (#195)", name, e)
		}
	}

	// B: a row written AFTER the model row was gone — the stamp is the only
	// evidence it has, and the pass that credits already trusts it.
	f.row(t, 100, &host)
	b := totalsByUser(t, f.db, 0)
	if h := b["host"]; h.Served.Prompt != 0 || h.Consumed.Prompt != 0 {
		t.Errorf("host = %+v with a stamped row on a dead model row, want 0/0 — the hub-owner "+
			"pass credits host from the stamp, so the guard must call this self-use too (#195)", h)
	}
	if e, ok := b[store.FedConnVirtualUser("hub-me")]; ok {
		t.Errorf("stamped self-use row on a dead model row was booked (%+v), want absent (#195)", e)
	}

	// C: the same row with NO stamp. Neither the join nor the stamp names anyone,
	// so the hub-owner pass credits nobody — and the guard must refuse to call it
	// self-use, or the consumed half would vanish alone and drive the connection
	// account's Net negative for traffic that credits nobody.
	f.row(t, 37, nil)
	c := totalsByUser(t, f.db, 0)
	e := c[store.FedConnVirtualUser("hub-me")]
	if e.Consumed.Prompt != 37 || e.Consumed.Requests != 1 {
		t.Errorf("federation account = %+v, want consumed 37 prompt / 1 request (row C alone) — "+
			"B must stay dropped and C must stay counted (#195)", e)
	}
	if h := c["host"]; h.Served.Prompt != 0 {
		t.Errorf("host served = %d, want 0: only the unstamped row may move a column, "+
			"and it credits nobody", h.Served.Prompt)
	}
}

// TestFedUserTotalsSpokeSelfUseDeadModelOtherConsumerCounts is the over-firing
// guard: the stamp says an OWNED local backend served the row, never that the
// row was the spoke owner's own spending. That question belongs to the name
// term alone, so widening the owner term must not book a genuinely cross-user
// row as self-use — the credit and the debt of a real cross-account flow must
// both still appear.
func TestFedUserTotalsSpokeSelfUseDeadModelOtherConsumerCounts(t *testing.T) {
	f := spoke178(t)
	host := f.host
	deleteModelRowUnderFK(t, f.db, f.model)

	// Same connection the self-use rows arrive on, but the hub stamped a
	// DIFFERENT account as the consumer: this box's engine served someone
	// else's spending, and only the stamp can name its owner now.
	spoke195Row(t, f.db, f, "someone-else", 100, &host)

	after := totalsByUser(t, f.db, 0)
	if h := after["host"]; h.Served.Prompt != 100 {
		t.Errorf("host served = %d, want 100 — a stamped row on a dead model row is credited "+
			"by the hub-owner pass, so the guard may not call it self-use when the hub-side "+
			"consumer is a different account (#195 over-fire)", h.Served.Prompt)
	}
	if e := after[store.FedConnVirtualUser("hub-me")]; e.Consumed.Prompt != 100 {
		t.Errorf("hub-me consumed = %+v, want 100 — the debt half of a real cross-account "+
			"flow must survive the widened owner term (#195 over-fire)", e)
	}
	// Both halves moved, so the pair is intact: the owner is a contributor for
	// someone else's spending, and the connection account carries the debt.
	if h := after["host"]; h.Served.Prompt-h.Consumed.Prompt != 100 {
		t.Errorf("host net = %d, want 100 (a genuine contribution, not self-use)",
			h.Served.Prompt-h.Consumed.Prompt)
	}
}

// TestFedUserTotalsSpokeSelfUseDeadModelUnstampedJoinOnly is the EXISTS half's
// own counter-case: with the model row gone there is no join to resolve, so an
// unstamped row names nobody and must stay booked on the fold that charges it.
// Written separately from row C above because it pins the OTHER direction of the
// same term — the guard may not treat "I cannot prove anything" as self-use.
func TestFedUserTotalsSpokeSelfUseDeadModelUnstampedJoinOnly(t *testing.T) {
	f := spoke178(t)
	deleteModelRowUnderFK(t, f.db, f.model)
	f.row(t, 60, nil)

	e := totalsByUser(t, f.db, 0)
	if got := e[store.FedConnVirtualUser("hub-me")].Consumed.Prompt; got != 60 {
		t.Errorf("hub-me consumed = %d, want 60 — no join and no stamp means no owner is "+
			"credited, so the row is not self-use and the incoming pass keeps charging it", got)
	}
	if h := e["host"]; h.Served.Prompt != 0 {
		t.Errorf("host served = %d, want 0: nobody may be credited for a row no owner is named for",
			h.Served.Prompt)
	}
}

// ---------------------------------------------------------------------------
// #201: the shape matrix.
//
// The guard (spokeSelfUseWhereU) and pass 2 (the hub-owner credit) must agree
// on WHICH served rows are self-use, or one gross column moves without its
// partner. #195 closed the agreement on the OWNER predicate (a dead model row
// is still credited through the stamp). #201 closes the rest of pass 2's
// predicate: the guard now mirrors the locality conjunct too, so a row served
// through a synthetic (peer://, hub://) backend that merely CARRIES an owner
// — a shape SetBackendOwner allows and materialization produces every day —
// stops firing the guard, and its incoming debt survives on the connection
// account instead of being dropped with no credit behind it.
//
// Every shape is one served row on the fixture's connection (hub-side owner
// name "host"), in its OWN database, with the schema fact it needs and the two
// columns it must produce written down as literals. The expectations are the
// post-#201 truth, and the run order is the evidence: against the pre-fix guard
// exactly S1–S5 fail (their pre-fix values are printed), and the other
// thirteen pass — which is the before/after comparison the fix is not allowed
// to widen: those thirteen produced these same values before the guard changed
// and produce them after.
//
// The synthetic definition the mirror uses is the SQL one (LIKE 'peer://%',
// 'hub://%'), never Go's ParseSynthetic: the guard exists to predict what
// pass 2 credits, and pass 2 asks the SQL question, so the guard asks it too.
// S4 is the shape that pins the choice — a hand-made `peer://garbage` backend
// carries a #173 stamp (Go's parser calls it local and ServedOwnerOf stamps
// it), and the guard must still refuse it, because the conjunct reads the LIVE
// backend row rather than trusting the stamp's provenance. That is also why
// the write-side disagreement between ParseSynthetic and the LIKE pair is now
// immaterial to the guard: it gates on the row, not on who stamped what.
// ---------------------------------------------------------------------------

type guardMatrixShape struct {
	name string
	// mutator sets the schema fact the shape needs and returns the model the
	// row rides (and the row's model_uid, "" when it carries none).
	mutator func(t *testing.T, f *spoke178Fixture, host int64) (modelID int64, uid string)
	// consumer is the hub-stamped fed_user on the row: "host" matches the
	// connection's learned owner name (the guard's name term), anything else
	// does not.
	consumer string
	// stamp writes the #173 served_owner stamp naming host, the way a row
	// recorded while the backend was owned-and-local would carry it.
	stamp bool
	// prompt is the row's unique prompt count, so a ledger dump names the shape.
	prompt int64
	// wantHostServed / wantConnConsumed are the expected prompt columns after
	// the fix; requests on the connection account follow wantConnConsumed.
	wantHostServed   int64
	wantConnConsumed int64
}

func guardMatrixSynOwned(t *testing.T, f *spoke178Fixture, host int64, url string) (int64, string) {
	t.Helper()
	be, err := store.CreateBackendWithOwner(f.db, "mat-"+url, url, "", &host)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(f.db, be.ID, "up-mat", "mat")
	if err != nil {
		t.Fatal(err)
	}
	return m.ID, ""
}

func TestSpokeSelfUseGuardShapeMatrix(t *testing.T) {
	// The prompt is unique per shape so a dump of the ledger names the row.
	shapes := []guardMatrixShape{
		// --- local owned backend (http://gpu:8080, owner host) -------------
		{name: "L1 live-model stamped", prompt: 110, consumer: "host", stamp: true,
			wantHostServed: 0, wantConnConsumed: 0},
		{name: "L2 live-model unstamped", prompt: 120, consumer: "host",
			wantHostServed: 0, wantConnConsumed: 0},
		{name: "L3 live-model other-consumer", prompt: 130, consumer: "someone-else", stamp: true,
			wantHostServed: 130, wantConnConsumed: 130},
		{name: "L4 dead-model stamped (#195)", prompt: 140, consumer: "host", stamp: true,
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				deleteModelRowUnderFK(t, f.db, f.model)
				return f.model, ""
			},
			wantHostServed: 0, wantConnConsumed: 0},
		{name: "L5 dead-model unstamped (#195-C)", prompt: 150, consumer: "host",
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				deleteModelRowUnderFK(t, f.db, f.model)
				return f.model, ""
			},
			wantHostServed: 0, wantConnConsumed: 150},
		{name: "L6 dead-model other-consumer (#195 over-fire)", prompt: 160, consumer: "someone-else", stamp: true,
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				deleteModelRowUnderFK(t, f.db, f.model)
				return f.model, ""
			},
			wantHostServed: 160, wantConnConsumed: 160},
		{name: "L7 backend-dead stamped (#178-B)", prompt: 170, consumer: "host", stamp: true,
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				deleteBackendUnderFK(t, f.db, f.backend)
				return f.model, ""
			},
			wantHostServed: 0, wantConnConsumed: 0},
		{name: "L8 backend-dead unstamped (#178-C)", prompt: 180, consumer: "host",
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				deleteBackendUnderFK(t, f.db, f.backend)
				return f.model, ""
			},
			wantHostServed: 0, wantConnConsumed: 180},
		{name: "L9 identity-relinked", prompt: 190, consumer: "host",
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				const uid = "3f1c2a6e-0000-4000-8000-000000000201"
				if _, err := f.db.Exec(`UPDATE models SET model_uid=? WHERE id=?`, uid, f.model); err != nil {
					t.Fatal(err)
				}
				if _, err := f.db.Exec(`INSERT INTO model_identity(uid,model_id,created_at) VALUES(?,?,?)`,
					uid, f.model, "2026-01-01T00:00:00Z"); err != nil {
					t.Fatal(err)
				}
				return 9999, uid // the row's own model_id dangles; only the identity resolves
			},
			wantHostServed: 0, wantConnConsumed: 0},
		{name: "L10 unowned-backend", prompt: 200, consumer: "host",
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				be, err := store.CreateBackend(f.db, "guest", "http://guest:9", "")
				if err != nil {
					t.Fatal(err)
				}
				m, err := store.CreateModel(f.db, be.ID, "up-guest", "guest")
				if err != nil {
					t.Fatal(err)
				}
				return m.ID, ""
			},
			wantHostServed: 0, wantConnConsumed: 200},
		// --- synthetic backends that CARRY an owner (#201's shapes) --------
		{name: "S1 peer-owned live unstamped", prompt: 210, consumer: "host",
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				return guardMatrixSynOwned(t, f, host, "peer://7")
			},
			wantHostServed: 0, wantConnConsumed: 210},
		{name: "S2 peer-owned live stamped", prompt: 220, consumer: "host", stamp: true,
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				return guardMatrixSynOwned(t, f, host, "peer://7")
			},
			wantHostServed: 0, wantConnConsumed: 220},
		{name: "S3 hub-owned live unstamped", prompt: 230, consumer: "host",
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				return guardMatrixSynOwned(t, f, host, "hub://c1")
			},
			wantHostServed: 0, wantConnConsumed: 230},
		{name: "S4 peer-garbage Go-stamped", prompt: 240, consumer: "host", stamp: true,
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				// `peer://garbage` is the shape the two definitions of
				// "synthetic" disagree on: Go's ParseSynthetic says no,
				// the SQL LIKE pair says yes, so a row written under the
				// Go rule carries a stamp the SQL rule refuses.
				return guardMatrixSynOwned(t, f, host, "peer://garbage")
			},
			wantHostServed: 0, wantConnConsumed: 240},
		{name: "S5 peer-garbage unstamped", prompt: 250, consumer: "host",
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				return guardMatrixSynOwned(t, f, host, "peer://garbage")
			},
			wantHostServed: 0, wantConnConsumed: 250},
		// --- synthetic shapes that must NOT move (#201 must not widen) ------
		{name: "S6 peer-unowned", prompt: 260, consumer: "host",
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				be, err := store.CreateBackend(f.db, "syn-unowned", "peer://8", "")
				if err != nil {
					t.Fatal(err)
				}
				m, err := store.CreateModel(f.db, be.ID, "up-syn8", "syn8")
				if err != nil {
					t.Fatal(err)
				}
				return m.ID, ""
			},
			wantHostServed: 0, wantConnConsumed: 260},
		{name: "S7 peer-owned dead-model stamped", prompt: 270, consumer: "host", stamp: true,
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				id, uid := guardMatrixSynOwned(t, f, host, "peer://9")
				deleteModelRowUnderFK(t, f.db, id)
				return id, uid
			},
			// The locality gate resolves through the model chain, and the
			// model row is gone: nothing proves the backend synthetic, so
			// the gate is vacuous and the #195 stamp arm governs — the row
			// is still self-use, dropped on both folds.
			wantHostServed: 0, wantConnConsumed: 0},
		{name: "S8 peer-owned other-consumer", prompt: 280, consumer: "someone-else",
			mutator: func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
				return guardMatrixSynOwned(t, f, host, "peer://10")
			},
			// Pass 2 never credited this row (its own locality conjunct),
			// and the guard's name term never fired on it: both halves
			// book exactly as before the fix.
			wantHostServed: 0, wantConnConsumed: 280},
	}

	for _, s := range shapes {
		s := s
		t.Run(s.name, func(t *testing.T) {
			f := spoke178(t)
			mutator := s.mutator
			if mutator == nil {
				mutator = func(t *testing.T, f *spoke178Fixture, host int64) (int64, string) {
					return f.model, ""
				}
			}
			modelID, uid := mutator(t, f, f.host)
			var stamp *int64
			if s.stamp {
				stamp = &f.host
			}
			insertFed(t, f.db, &store.UsageEvent{UserID: 0, ModelID: modelID, ModelUID: uid,
				FedDirection: "served", FedUser: s.consumer, FedConnID: &f.conn,
				Prompt: s.prompt, Completion: s.prompt / 5, CostTotal: s.prompt * 5,
				ServedOwner: stamp})

			got := totalsByUser(t, f.db, 0)
			if h := got["host"]; h.Served.Prompt != s.wantHostServed || h.Consumed.Prompt != 0 {
				t.Errorf("host = served %d / consumed %d, want served %d / consumed 0 (#201 matrix)",
					h.Served.Prompt, h.Consumed.Prompt, s.wantHostServed)
			}
			e := got[store.FedConnVirtualUser("hub-me")]
			wantReq := int64(0)
			if s.wantConnConsumed > 0 {
				wantReq = 1
			}
			if e.Consumed.Prompt != s.wantConnConsumed || e.Consumed.Requests != wantReq || e.Served.Prompt != 0 {
				t.Errorf("Federation - hub-me = consumed %d prompt / %d request(s) / served %d, "+
					"want consumed %d / %d / 0 (#201 matrix)",
					e.Consumed.Prompt, e.Consumed.Requests, e.Served.Prompt,
					s.wantConnConsumed, wantReq)
			}
		})
	}
}
