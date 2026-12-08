// #196: FedPeerRedCheck's served fold is two index-friendly arms folded by
// UNION ALL instead of one OR-ed query over three LEFT JOINs.
//
// The fold sits on the federation REQUEST path (proxy/redlimit.go gates the
// partner's next request on it), and the old shape paid a catalog walk per row: a
// disjunction over joined columns is not seekable, so the planner walked every row
// of the window through idx_usage_ts and resolved each row's serving model with
// three index seeks to test the arm that needed it. Measured on a 300 k-row
// fixture: 270 ms at a month window, and no index could help it — 0047's
// idx_usage_link_ts is not pickable when the fed_link_id test is buried in an OR.
//
// Three things are pinned, because only one of them is visible to a behavioural
// test:
//
//   - the answer is the SAME set of rows (differential pin against the old text,
//     across every identity shape the COALESCE could resolve and both window
//     edges, compared as the exact multiset of usage_log.id values and as the six
//     aggregates the red limit actually reads);
//   - the arms neither double-count nor collapse (UNION ALL, not UNION);
//   - the plan actually changed — a plan pin, plus the same checks run against the
//     old text so the pin cannot rot into a tautology.
package store

import (
	"database/sql"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// oldServedFoldJoin is the pre-#196 statement, verbatim. Nothing production runs
// it: it is here so the differential test has a reference, and so the plan pin can
// be shown to have teeth (TestFedPeerRedCheckServedFoldPlanRejectsJoinForm).
const oldServedFoldJoin = `SELECT ` + fedCountAggs + ` FROM usage_log u
	LEFT JOIN model_identity mi ON mi.uid = u.model_uid
	LEFT JOIN models m ON m.id=COALESCE(mi.model_id, u.model_id)
	LEFT JOIN backends b ON b.id=m.backend_id
	WHERE u.ts>=? AND ((u.fed_direction='' AND u.user_id>0 AND b.base_url=?)
		OR (u.fed_direction='served' AND u.fed_link_id=?))`

const (
	foldSince  = "2026-12-01T00:00:00Z"
	foldUntil  = "2027-01-01T00:00:00Z"
	foldBefore = "2026-11-30T23:59:59Z" // one second outside the window
)

// foldSeed is a catalog shaped like a box with one local backend and one peering
// link (link 7, so PeerBackendURLLink(7) is the URL under test), plus the
// identity rows the fold has to resolve through.
type foldSeed struct {
	t             *testing.T
	d             *sql.DB
	linkID        int64
	user          int64
	localModel    int64 // a model on this box's own engine
	linkModel     int64 // a model on the link's synthetic backend
	disabledModel int64 // on the link's backend with enabled=0 — the fold does not filter on enabled
	deadModel     int64 // its model row was hard-deleted; identities may still point at it
	uidToLink     string
	uidToLocal    string
	uidToDisabled string // identity pointing at the disabled link model
	uidDead       string // identity whose model_id is 0 — the row is gone
	uidNoIdentity string // a uid stamped on rows that has no identity row
}

func newFoldSeed(t *testing.T) *foldSeed {
	t.Helper()
	s := &foldSeed{t: t, d: migratedForPlan(t), linkID: 7, user: 1,
		localModel: 10, linkModel: 20, disabledModel: 40, deadModel: 30,
		uidToLink: "uid-link", uidToLocal: "uid-local", uidToDisabled: "uid-off",
		uidDead: "uid-dead", uidNoIdentity: "uid-orphan"}
	must := func(q string, args ...any) {
		t.Helper()
		if _, err := s.d.Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	must(`INSERT INTO users(id,username,pass_hash,role,created_at) VALUES(1,'local','h','user','t')`)
	must(`INSERT INTO backends(id,name,base_url,created_at) VALUES(1,'local','http://engine.internal:9','t')`)
	must(`INSERT INTO backends(id,name,base_url,created_at) VALUES(2,'link',?,'t')`, PeerBackendURLLink(s.linkID))
	must(`INSERT INTO models(id,backend_id,upstream_model,name) VALUES(10,1,'up-a','model-a')`)
	must(`INSERT INTO models(id,backend_id,upstream_model,name) VALUES(20,2,'up-p','model-p')`)
	must(`INSERT INTO models(id,backend_id,upstream_model,name) VALUES(30,1,'up-d','model-d')`)
	must(`INSERT INTO model_identity(uid,model_id,created_at) VALUES('uid-link',20,'t')`)
	must(`INSERT INTO model_identity(uid,model_id,created_at) VALUES('uid-local',10,'t')`)
	must(`INSERT INTO model_identity(uid,model_id,created_at) VALUES('uid-dead',0,'t')`)
	// A hard delete leaves the identity behind and takes the model row with it:
	// the exact shape #169 re-attribution exists for, and the shape the fold's
	// COALESCE resolves differently from a plain model_id read.
	must(`DELETE FROM models WHERE id=30`)
	// A DISABLED model on the link's backend. Neither the old join nor the new
	// membership test ever looked at models.enabled, so rows served by it still
	// credit the partner. That is invisible without a row of this shape: adding
	// `AND m.enabled=1` to fedPeerLinkModels reads like a tidy-up but stops those
	// rows buying the cap back — a behaviour change, not a refactor.
	// TestFedPeerRedCheckServedFoldIgnoresModelEnabled is the behavioural pin.
	must(`INSERT INTO models(id,backend_id,upstream_model,name,enabled) VALUES(40,2,'up-off','model-off',0)`)
	must(`INSERT INTO model_identity(uid,model_id,created_at) VALUES('uid-off',40,'t')`)
	return s
}

// row inserts one usage row. A nil uid leaves model_uid NULL, the shape every
// pre-#169 row carries.
func (s *foldSeed) row(ts, dir string, user, model int64, uid *string, peer, link *int64, cost int64) {
	s.t.Helper()
	_, err := s.d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,model_id,model_uid,cost_total,
		prompt_tokens,completion_tokens,fed_direction,fed_peer_id,fed_link_id)
		VALUES(?,'chat',?,?,?,?,0,0,?,?,?)`,
		ts, user, model, uid, cost, dir, peer, link)
	if err != nil {
		s.t.Fatalf("insert usage row (ts=%s dir=%q model=%d): %v", ts, dir, model, err)
	}
}

// foldCounts runs a served-fold statement and folds every row it returns, the way
// FedPeerRedCheck folds the two arms.
func foldCounts(t *testing.T, d *sql.DB, query string, args ...any) FedCounts {
	t.Helper()
	rows, err := d.Query(query, args...)
	if err != nil {
		t.Fatalf("served fold: %v", err)
	}
	defer rows.Close()
	var out FedCounts
	for rows.Next() {
		var c FedCounts
		if err := rows.Scan(&c.Requests, &c.Prompt, &c.Completion,
			&c.Cached, &c.CacheWrite, &c.CostMicro); err != nil {
			t.Fatal(err)
		}
		addFedCounts(&out, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// foldRowIDs returns the sorted ids of the usage rows a served-fold statement
// qualifies. It runs the PRODUCTION statement with its aggregate select list
// swapped for `u.id`, so the WHERE clauses under test stay byte-identical: arm 1's
// membership test and arm 2's stamp test are the same text the fold executes, and
// the compound SELECT keeps its UNION ALL.
//
// This is the stronger half of the differential. Six integers can agree while the
// row sets differ — one row wrongly in and one wrongly out, with equal tokens and
// cost, cancels exactly. Ids cannot cancel. As a side effect they also pin that the
// old LEFT JOINs never fan a row out (a second identity row for one uid would show
// up as a repeated id here long before it moved the red limit).
//
// wantArms is how many copies of the aggregate list the statement must hold (two
// for the fold, one for the old single query): a statement that stopped looking
// like the fold fails loudly instead of quietly comparing something else.
func foldRowIDs(t *testing.T, d *sql.DB, wantArms int, query string, args ...any) []int64 {
	t.Helper()
	if n := strings.Count(query, fedCountAggs); n != wantArms {
		t.Fatalf("statement holds %d copies of the aggregate select list, want %d — this helper no "+
			"longer knows what it is rewriting", n, wantArms)
	}
	rows, err := d.Query(strings.ReplaceAll(query, fedCountAggs, "u.id"), args...)
	if err != nil {
		t.Fatalf("served fold (id form): %v", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

// idDiff splits two sorted id lists into what only one of them has, for an error
// message that names the rows instead of two long lists.
func idDiff(oldIDs, newIDs []int64) (onlyOld, onlyNew []int64) {
	for _, id := range oldIDs {
		if !slices.Contains(newIDs, id) {
			onlyOld = append(onlyOld, id)
		}
	}
	for _, id := range newIDs {
		if !slices.Contains(oldIDs, id) {
			onlyNew = append(onlyNew, id)
		}
	}
	return onlyOld, onlyNew
}

func ptr[T any](v T) *T { return &v }

// TestFedPeerRedCheckServedFoldMatchesJoinForm is the differential pin: on a
// fixture holding every shape the fold can meet, the two-arm statement must fold
// EXACTLY the rows the old OR-ed join folded — checked as the exact multiset of
// usage_log.id values and as the six aggregates, because the red limit's verdict
// is a function of those numbers and a changed bucket set is a changed decision.
func TestFedPeerRedCheckServedFoldMatchesJoinForm(t *testing.T) {
	s := newFoldSeed(t)
	cases := []struct {
		name        string
		ts, dir     string
		user, model int64
		uid         *string
		peer, link  *int64
		want        bool
	}{
		{"arm A: plain row on the link backend", foldSince, "", s.user, s.linkModel, nil, nil, ptr(s.linkID), true},
		{"arm A: plain row on another backend", foldSince, "", s.user, s.localModel, nil, nil, nil, false},
		{"arm A: no local user (user_id 0)", foldSince, "", 0, s.linkModel, nil, nil, ptr(s.linkID), false},
		{"arm A: link stamp, unstamped direction", foldSince, "", s.user, s.linkModel, nil, nil, ptr(s.linkID), true},
		{"arm B: served row stamped to this link", foldSince, "served", s.user, s.localModel, nil, nil, ptr(s.linkID), true},
		{"arm B: served row stamped to another link", foldSince, "served", s.user, s.localModel, nil, nil, ptr(int64(8)), false},
		{"arm B: served row with a peer stamp only", foldSince, "served", s.user, s.localModel, nil, ptr(int64(3)), nil, false},
		{"both shapes at once: served + link stamp + link model", foldSince, "served", s.user, s.linkModel, nil, nil, ptr(s.linkID), true},
		{"consumed rows are not served capacity", foldSince, "consumed", s.user, s.linkModel, nil, nil, ptr(s.linkID), false},
		// The identity shapes the old COALESCE(mi.model_id, u.model_id) resolved.
		{"identity re-attributes onto the link", foldSince, "", s.user, s.localModel, ptr("uid-link"), nil, nil, true},
		{"identity outranks a link model_id", foldSince, "", s.user, s.linkModel, ptr("uid-local"), nil, nil, false},
		{"identity points at a dead row", foldSince, "", s.user, s.linkModel, ptr("uid-dead"), nil, nil, false},
		{"identity dead, local model_id", foldSince, "", s.user, s.localModel, ptr("uid-dead"), nil, nil, false},
		{"uid stamped but no identity row", foldSince, "", s.user, s.linkModel, ptr("uid-orphan"), nil, nil, true},
		{"uid stamped, no identity row, local model", foldSince, "", s.user, s.localModel, ptr("uid-orphan"), nil, nil, false},
		{"no model row at all, identity names the link", foldSince, "", s.user, 0, ptr("uid-link"), nil, nil, true},
		{"no model row and no identity", foldSince, "", s.user, 0, nil, nil, nil, false},
		// models.enabled is not a filter. A disabled model still sitting on the
		// link's backend did serve the traffic, and the old join never read the
		// column, so neither may this one: dropping those rows would quietly cut the
		// partner's credit back.
		{"disabled model on the link backend still counts", foldSince, "", s.user, s.disabledModel, nil, nil, ptr(s.linkID), true},
		{"identity re-attributes onto a disabled link model", foldSince, "", s.user, s.localModel, ptr(s.uidToDisabled), nil, nil, true},
		// Window edges, one pair per arm: `ts>=since` is inclusive, `ts<until` is
		// not, and the fold's edges are the red limit's window — they are pinned
		// here and nowhere else in this family.
		{"arm A at the lower edge (inclusive)", foldSince, "", s.user, s.linkModel, nil, nil, ptr(s.linkID), true},
		{"arm A one second before the window", foldBefore, "", s.user, s.linkModel, nil, nil, ptr(s.linkID), false},
		{"arm A at the upper edge (exclusive)", foldUntil, "", s.user, s.linkModel, nil, nil, ptr(s.linkID), false},
		{"arm B at the lower edge (inclusive)", foldSince, "served", s.user, s.localModel, nil, nil, ptr(s.linkID), true},
		{"arm B one second before the window", foldBefore, "served", s.user, s.localModel, nil, nil, ptr(s.linkID), false},
		{"arm B at the upper edge (exclusive)", foldUntil, "served", s.user, s.localModel, nil, nil, ptr(s.linkID), false},
	}
	want := 0
	for i, c := range cases {
		if c.want {
			want++
		}
		// Distinct costs so a row landing in the wrong arm moves the sum too, not
		// just the count.
		s.row(c.ts, c.dir, c.user, c.model, c.uid, c.peer, c.link, int64(1000+i))
	}

	q, args := fedPeerServedFold(s.linkID, foldSince, foldUntil)
	got := foldCounts(t, s.d, q, args...)
	if got.Requests != int64(want) {
		t.Errorf("served fold counted %d rows, want %d", got.Requests, want)
	}
	old := foldCounts(t, s.d, oldServedFoldJoin+` AND u.ts<?`,
		foldSince, PeerBackendURLLink(s.linkID), s.linkID, foldUntil)
	if old != got {
		t.Errorf("the two shapes disagree:\n  old (OR over three LEFT JOINs): %+v\n  new (UNION ALL of two arms):  %+v", old, got)
	}
	// The same comparison one level down: the exact multiset of qualifying rows.
	// Agreement on six integers is not agreement on rows — a row wrongly in and a
	// row wrongly out, with equal tokens and cost, cancels in the totals and is
	// invisible there. Ids cannot cancel. The old form's ids also show its LEFT
	// JOINs fan no row out (a second identity row for one uid would repeat an id).
	newIDs := foldRowIDs(t, s.d, 2, q, args...)
	oldIDs := foldRowIDs(t, s.d, 1, oldServedFoldJoin+` AND u.ts<?`,
		foldSince, PeerBackendURLLink(s.linkID), s.linkID, foldUntil)
	if onlyOld, onlyNew := idDiff(oldIDs, newIDs); len(onlyOld) > 0 || len(onlyNew) > 0 {
		t.Errorf("the two shapes qualify different usage rows — old only %v, new only %v", onlyOld, onlyNew)
	}
	if len(newIDs) != want {
		t.Errorf("the fold qualified %d rows %v, the fixture expects %d", len(newIDs), newIDs, want)
	}
	// The open-window preset (FedRedWindowAll leaves `until` empty) must agree too:
	// that arm-Arm shape drops the ts bound, so it is a different plan.
	qAll, argsAll := fedPeerServedFold(s.linkID, "0000-01-01T00:00:00Z", "")
	gotAll := foldCounts(t, s.d, qAll, argsAll...)
	oldAll := foldCounts(t, s.d, oldServedFoldJoin, "0000-01-01T00:00:00Z", PeerBackendURLLink(s.linkID), s.linkID)
	if oldAll != gotAll {
		t.Errorf("open-window fold disagrees:\n  old: %+v\n  new: %+v", oldAll, gotAll)
	}
	if onlyOld, onlyNew := idDiff(
		foldRowIDs(t, s.d, 1, oldServedFoldJoin, "0000-01-01T00:00:00Z", PeerBackendURLLink(s.linkID), s.linkID),
		foldRowIDs(t, s.d, 2, qAll, argsAll...)); len(onlyOld) > 0 || len(onlyNew) > 0 {
		t.Errorf("open window qualifies different usage rows — old only %v, new only %v", onlyOld, onlyNew)
	}
	// Four fixture rows sit outside the bounded window (one pair per arm); the
	// open preset must fold them back in.
	if wantAll := int64(want) + 4; gotAll.Requests != wantAll {
		t.Errorf("open window counted %d rows, want %d — the four out-of-window rows must come back in",
			gotAll.Requests, wantAll)
	}
}

// TestFedPeerRedCheckServedArmsAreDisjoint pins the UNION ALL decision from both
// sides. Each arm is a bare aggregate, so the statement returns exactly two rows —
// and a bare aggregate returns a row even when its arm matched nothing.
//
// Half 1 says UNION is wrong: give both arms identical totals and their two result
// rows are equal in every column, which is precisely what UNION de-duplicates. A
// UNION would fold half the credit and the partner would be cut off for traffic
// that credited them.
//
// Half 2 says a naive UNION ALL would be wrong if the arms could overlap: it
// builds the row that satisfies both shapes as far as its columns allow. They are
// disjoint only because arm 1 insists on an empty fed_direction — drop that and this
// row is counted twice, buying the partner back capacity this box never gave them.
func TestFedPeerRedCheckServedArmsAreDisjoint(t *testing.T) {
	s := newFoldSeed(t)
	q, args := fedPeerServedFold(s.linkID, foldSince, foldUntil)

	s.row(foldSince, "", s.user, s.linkModel, nil, nil, ptr(s.linkID), 500)
	s.row(foldSince, "served", s.user, s.localModel, nil, nil, ptr(s.linkID), 500)
	got := foldCounts(t, s.d, q, args...)
	if got.Requests != 2 || got.CostMicro != 1000 {
		t.Errorf("the two arms folded to %d rows / %d micro, want 2 / 1000 — if the arms' identical "+
			"aggregate rows collapsed to one, the statement is a UNION; UNION ALL is the law (#196)",
			got.Requests, got.CostMicro)
	}

	// The both-shapes row: 'served' + this link's stamp + a model on the link's
	// backend + a local user. Arm 1 must refuse it on fed_direction='', arm 2 keeps
	// it — once.
	s.row(foldSince, "served", s.user, s.linkModel, nil, nil, ptr(s.linkID), 500)
	got = foldCounts(t, s.d, q, args...)
	if got.Requests != 3 || got.CostMicro != 1500 {
		t.Errorf("a row that satisfies both arms' column tests folded as %d rows / %d micro, want 3 / 1500 — "+
			"it is counted twice if arm 1 stopped requiring fed_direction='' (#196)",
			got.Requests, got.CostMicro)
	}
}

// TestFedPeerRedCheckServedFoldIgnoresModelEnabled pins the one catalog column the
// fold deliberately does not read. models.enabled decides whether a model is
// routable from now on; it does not decide whose capacity a usage row already
// consumed. The pre-#196 join never looked at enabled, so neither does the
// membership form: a disabled model still sitting on the link's backend did serve
// the traffic, and its rows keep crediting the partner.
//
// This is a behaviour pin, not a style one. Adding `AND m.enabled=1` to
// fedPeerLinkModels reads like a tidy-up and changes the answer — those rows stop
// buying the cap back, so the partner is cut off for traffic that credited them —
// and nothing else in the family would notice.
func TestFedPeerRedCheckServedFoldIgnoresModelEnabled(t *testing.T) {
	s := newFoldSeed(t)
	s.row(foldSince, "", s.user, s.disabledModel, nil, nil, ptr(s.linkID), 700)
	s.row(foldSince, "", s.user, s.localModel, ptr(s.uidToDisabled), nil, nil, 701)
	q, args := fedPeerServedFold(s.linkID, foldSince, foldUntil)
	got := foldCounts(t, s.d, q, args...)
	if got.Requests != 2 || got.CostMicro != 1401 {
		t.Errorf("rows served by the link's DISABLED model folded as %d rows / %d micro, want 2 / 1401 — "+
			"models.enabled is not a filter on this fold; the old join never read it (#196)",
			got.Requests, got.CostMicro)
	}
	if old := foldCounts(t, s.d, oldServedFoldJoin+` AND u.ts<?`,
		foldSince, PeerBackendURLLink(s.linkID), s.linkID, foldUntil); old != got {
		t.Errorf("the disabled-model rows resolve differently between the shapes:\n  old: %+v\n  new: %+v", old, got)
	}
}

// TestFedPeerRedCheckServedFoldWindowEdges pins the window edges on their own,
// without the differential fixture around them: `since` is inclusive, `until` is
// not, and both arms must agree on it — the red limit's window is the same for the
// credit side whichever arm a row arrives through.
func TestFedPeerRedCheckServedFoldWindowEdges(t *testing.T) {
	for _, arm := range []struct {
		name string
		dir  string
	}{
		{"plain local arm", ""},
		{"stamped served arm", "served"},
	} {
		for _, tc := range []struct {
			name string
			ts   string
			want int64
		}{
			{"exactly at since", foldSince, 1},
			{"one second before since", foldBefore, 0},
			{"exactly at until", foldUntil, 0},
			{"one second before until", "2026-12-31T23:59:59Z", 1},
		} {
			t.Run(arm.name+"/"+tc.name, func(t *testing.T) {
				s := newFoldSeed(t)
				s.row(tc.ts, arm.dir, s.user, s.linkModel, nil, nil, ptr(s.linkID), 100)
				q, args := fedPeerServedFold(s.linkID, foldSince, foldUntil)
				got := foldCounts(t, s.d, q, args...)
				if got.Requests != tc.want {
					t.Errorf("%s row %s: fold counted %d rows, want %d",
						arm.name, tc.name, got.Requests, tc.want)
				}
			})
		}
	}
}

// seedFoldVolume gives the planner a ledger shaped like a live box: thousands of
// usage rows against a handful of catalog rows. On an empty table it prefers
// idx_usage_user_ts (every row has a user, no row has a ts worth filtering), and a
// plan pin that measured an empty table would pin a plan no box ever runs — the
// same reason #179's plan test seeds before it EXPLAINs.
//
// Note where the rows land: every one of them is BEFORE `since`, so almost nothing
// is inside the fold's window. That keeps this fixture's plan stable, and the pin
// deliberately does not depend on it — a real box whose window holds most of its
// ledger plans `SCAN u` for the plain arm, and that is a legal plan (see
// assertServedFoldPlan).
func seedFoldVolume(t *testing.T, d *sql.DB, rows int) {
	t.Helper()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	st, err := tx.Prepare(`INSERT INTO usage_log(ts,endpoint,user_id,model_id,cost_total,fed_direction)
		VALUES(?,'chat',1,10,10,'')`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < rows; i++ {
		if _, err := st.Exec(base.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// servedFoldPlan is EXPLAIN QUERY PLAN's detail lines for a statement.
func servedFoldPlan(t *testing.T, d *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+query, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// planNamesIndex reports whether a plan line names the index as a whole word — a
// plain substring would let idx_usage_link_ts be "used" by a plan that picked
// idx_usage_link_ts_other.
func planNamesIndex(lines []string, index string) bool {
	re := regexp.MustCompile(`(^|[^\w])` + regexp.QuoteMeta(index) + `([^\w]|$)`)
	for _, l := range lines {
		if re.MatchString(l) {
			return true
		}
	}
	return false
}

// assertServedFoldPlan is the law, stated once so the pin and the teeth-check
// cannot drift:
//
//   - the stamped arm SEEKS idx_usage_link_ts on the link and on ts — that is what
//     0047 paid for, and it is unreachable from the old shape, because a
//     fed_link_id test buried inside an OR does not imply the partial index's
//     predicate (0047's own header says so, and the teeth-check below proves the
//     planner really does refuse it);
//   - neither arm resolves the serving model by joining the catalog per usage row:
//     no LEFT-JOIN anywhere in the plan.
//
// Two signatures an earlier draft of this pin also banned are deliberately NOT
// banned. Each was shown to appear in a LEGAL plan for the shipped SQL, so banning
// them makes the test red on a planner change that has nothing to do with the
// defect — the same reason it refuses the index coin-flip below:
//
//   - `USING INTEGER PRIMARY KEY`. Both of the old plan's per-row rowid seeks are
//     `… LEFT-JOIN` lines, so the ban above already kills a revert to the old text
//     — and TestFedPeerRedCheckServedFoldPlanRejectsJoinForm checks that instead of
//     trusting it. Banning the phrase outright also banned the catalog subquery's
//     own join order: over a large backends table the shipped statement legitimately
//     plans `SCAN m USING COVERING INDEX … / SEARCH b USING INTEGER PRIMARY KEY
//     (rowid=?)` inside each LIST SUBQUERY (reproduced at 2 000 backends / 20 models
//     and 5 000 / 50 with ANALYZE statistics) — cheaper than scanning every backend
//     for base_url, and nothing about it is the pre-#196 shape.
//   - `SCAN u` when the window has an upper bound. Once the window holds most of
//     the ledger, walking usage_log is cheaper than seeking it and the planner says
//     so (reproduced with ANALYZE at 500 rows, all inside the window). This fixture
//     hides that only because seedFoldVolume writes its rows BEFORE `since`, so
//     nearly nothing is in the window. It is the same walk the pin refuses to pin
//     one bullet down, chosen by the same estimate.
//
// What the pin deliberately does NOT claim:
//
//   - that the plain arm walks the window through idx_usage_ts. Which of
//     idx_usage_ts and idx_usage_user_ts the planner picks for that arm is a cost
//     call that moves with the size of the ledger (measured on this repo's
//     migrations: idx_usage_ts at 300 k rows, idx_usage_user_ts at every size
//     below it, with or without ANALYZE), and both are walks — the fold's floor is
//     the walk either way, which is the honest limit of what #196 buys. Pinning
//     the coin-flip would make the test fail on a small box for a reason that has
//     nothing to do with the defect.
//   - that no catalog table is ever scanned. Each copy of the link's model set is
//     its own LIST SUBQUERY (`SCAN b` under it plus a CREATE BLOOM FILTER), and the
//     first disjunct's uid set is a `SCAN mi` of the identity table — all of them
//     once per statement rather than once per row, which is the opposite of the
//     per-row walk this pin is about: #178's law is per-row, not per-statement.
func assertServedFoldPlan(t *testing.T, joined []string, what string) {
	t.Helper()
	text := strings.Join(joined, "\n")
	linkSeek := false
	for _, l := range joined {
		if planNamesIndex([]string{l}, "idx_usage_link_ts") && strings.Contains(l, "fed_link_id=?") &&
			strings.Contains(l, "ts>?") {
			linkSeek = true
		}
	}
	if !linkSeek {
		t.Errorf("%s: the served fold's stamped arm does not seek idx_usage_link_ts on (fed_link_id, ts) — "+
			"that seek is the whole point of splitting the fold (#196). Plan:\n%s", what, text)
	}
	if strings.Contains(text, "LEFT-JOIN") {
		t.Errorf("%s: the served fold's plan contains \"LEFT-JOIN\" — that is the pre-#196 shape, which "+
			"walked the window and resolved every row's serving model with a per-row catalog seek (#196). "+
			"Plan:\n%s", what, text)
	}
}

// TestFedPeerRedCheckServedFoldPlan pins the shape the rewrite bought, on both
// window forms the red limit actually issues (30d is the default preset and has no
// upper bound; month has both).
func TestFedPeerRedCheckServedFoldPlan(t *testing.T) {
	s := newFoldSeed(t)
	seedFoldVolume(t, s.d, 4000)
	for _, w := range []struct{ name, since, until string }{
		{"30d (default preset)", foldSince, ""},
		{"calendar month", foldSince, foldUntil},
	} {
		q, args := fedPeerServedFold(s.linkID, w.since, w.until)
		assertServedFoldPlan(t, servedFoldPlan(t, s.d, q, args...), w.name)
	}
}

// TestFedPeerRedCheckServedFoldPlanRejectsJoinForm is the teeth-check: the same
// assertions, run against the pre-#196 statement, must FAIL. A plan pin that
// passed both ways would be pinning nothing.
//
// Note for whoever reads the plan after 0048: the retired statement's plan is not
// what #196 recorded, because a second partial index on usage_log lets SQLite
// decompose its OR-ed stamp test. The live fold's pin is unaffected; only the
// foil moved, and the separation this test relies on is named below.
//
// It also checks the one thing the pin's doc claims about being narrower than the
// draft it replaced: that the old plan's per-row rowid seeks ride its LEFT-JOIN
// lines, so banning LEFT-JOIN alone still separates the two shapes. If that ever
// stops holding, the pin needs a rowid-seek check back — scoped to the arms, not to
// the catalog subquery.
func TestFedPeerRedCheckServedFoldPlanRejectsJoinForm(t *testing.T) {
	s := newFoldSeed(t)
	seedFoldVolume(t, s.d, 4000)
	plan := servedFoldPlan(t, s.d, oldServedFoldJoin+` AND u.ts<?`,
		foldSince, PeerBackendURLLink(s.linkID), s.linkID, foldUntil)
	text := strings.Join(plan, "\n")
	// #196's premise was that a stamp test buried in an OR cannot reach the partial
	// stamped index. It held until 0048: once a second partial index exists that the
	// other arm can satisfy, SQLite decomposes the OR (MULTI-INDEX OR) and reaches
	// idx_usage_link_ts after all. That is a plan change for a statement this repo no
	// longer runs — the live fold is the split one, pinned by
	// TestFedPeerRedCheckServedFoldPlan — so the premise is recorded as
	// index-dependent here rather than re-asserted. What still separates the two
	// shapes, and what the checks below keep verifying, is the per-row LEFT-JOIN
	// catalog seek.
	if planNamesIndex(plan, "idx_usage_link_ts") && !strings.Contains(text, "MULTI-INDEX OR") {
		t.Errorf("the old OR-ed shape picks idx_usage_link_ts without decomposing the OR — neither the #196 "+
			"premise nor 0048's MULTI-INDEX OR explains this plan; re-read the pin before trusting it.\nPlan:\n%s", text)
	}
	if !strings.Contains(text, "LEFT-JOIN") {
		t.Errorf("the old shape's plan shows no LEFT-JOIN — the #196 plan pin would no longer distinguish the "+
			"two shapes and is pinning nothing.\nPlan:\n%s", text)
	}
	seeks := 0
	for _, l := range plan {
		if !strings.Contains(l, "USING INTEGER PRIMARY KEY") {
			continue
		}
		seeks++
		if !strings.Contains(l, "LEFT-JOIN") {
			t.Errorf("the old plan has a per-row rowid seek that is NOT a LEFT-JOIN line (%q): the LEFT-JOIN "+
				"ban alone no longer separates the two shapes, so the pin needs a scoped rowid-seek check back.\n"+
				"Plan:\n%s", l, text)
		}
	}
	if seeks == 0 {
		t.Errorf("the old shape's plan shows no per-row rowid seek of models/backends — the #196 premise that "+
			"the old shape resolved each row's serving model through the catalog no longer shows up in the plan.\n"+
			"Plan:\n%s", text)
	}
}
