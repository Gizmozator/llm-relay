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
