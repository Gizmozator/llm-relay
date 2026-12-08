// Ticket #217: a spoke group holding a NON-LOCAL (borrowed, synthetic
// peer://…/hub://…) member must never publish — whole or not at all, and
// "not at all" is REPORTED through the existing problems/GroupPublishState
// mechanism (the price-uniformity line is the template). Before this
// ticket the fold's per-member WHERE dropped the borrowed member row-by-
// row and the group published as a silent PARTIAL merge of its remaining
// locals, advertising capacity/modalities the group does not have.
//
// The role door gets the SAME definition: PutFederationSettings refuses a
// transition to spoke (any from-role) while any local (federated=0) group
// holds a non-local member — refuse, never clear or mutate; federated=1
// groups are exempt (frames govern them); only the destination role
// matters. One helper (localGroupNonLocalHoldings) backs both, so the
// door and the fold cannot disagree about what counts as non-local.
package store_test

import (
	"database/sql"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// insertFederatedGroup inserts a materialized (federated=1) group with the
// given members by raw SQL — the shape migration 0012's machinery produces,
// which no admin door creates. Used for #217's exemption pins: frames
// govern these groups, the publish report and the role door both stay out
// of their way.
func insertFederatedGroup(t *testing.T, d *sql.DB, name string, memberIDs ...int64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO model_groups(name, enabled, federated) VALUES(?,1,1)`, name)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for i, mid := range memberIDs {
		if _, err := d.Exec(`INSERT INTO model_group_members(group_id, model_id, weight, position)
			VALUES(?,?,1,?)`, id, mid, i); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// TestSpokePublishNonLocalHoldWholeOrNothing is #217's fail-first fixture:
// a spoke group holding ONE synthetic member (plus one shareable local)
// publishes a PARTIAL merge on main — the merged entry describing only the
// local member, with no problem line. After the fix the group is held
// whole: nothing publishes for it, and the report names the group and the
// offending member.
func TestSpokePublishNonLocalHoldWholeOrNothing(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := store.CreateBackend(d, "federation: peer 7", "peer://7", "")
	if err != nil {
		t.Fatal(err)
	}
	own := func() *store.Model {
		m, err := store.CreateModel(d, b1.ID, "up-1", "own-a")
		if err != nil {
			t.Fatal(err)
		}
		fedAll(t, d, m.ID)
		if err := store.UpdateModelMeta(d, m.ID, ptr(int64(8192)), nil, nil, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		return m
	}()
	borrowed, err := store.CreateModel(d, sb.ID, "up-2", "borrowed")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, borrowed.ID)
	if err := store.UpdateModelMeta(d, borrowed.ID, ptr(int64(1024)), nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	gid := newGroup(t, d, "mixpool", own.ID, borrowed.ID)

	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Whole or not at all: NO entry for the group, and nothing at all —
	// the members of an enabled group never publish individually either.
	for _, m := range rep.Models {
		if m.Name == "mixpool" {
			t.Fatalf("PARTIAL MERGE published (#217): entry %+v — problems %v — group verdicts %+v",
				m, rep.Problems, rep.Groups)
		}
	}
	if len(rep.Models) != 0 {
		t.Fatalf("published = %v, want nothing for a held group", names(rep.Models))
	}
	// ...and the hold is REPORTED: one line naming the group and the
	// offending member, carried as the group's held verdict (#145's shape).
	if len(rep.Problems) != 1 || !hasStr(rep.Problems, "mixpool") || !hasStr(rep.Problems, "borrowed") {
		t.Fatalf("problems = %v, want exactly one line naming mixpool and borrowed", rep.Problems)
	}
	st := rep.Groups[gid]
	if st.Published || st.Problem == "" || st.Problem != rep.Problems[0] {
		t.Errorf("mixpool verdict = %+v, want held with the report's line %q", st, rep.Problems[0])
	}
}

// TestSpokePublishNonLocalHoldScopeEdges pins the hold's population and
// its neighbours: a synthetic-ONLY group (silent on main — it folds to
// nothing and never reaches the opt-in-wall query either) is now held and
// reported; a DISABLED local group holding a borrowed member stays
// lifecycle-silent (it publishes nothing); a federated=1 group is exempt
// (frames govern it); a clean all-local group still publishes (#216's
// folds untouched).
func TestSpokePublishNonLocalHoldScopeEdges(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "node-b", "http://127.0.0.1:2", "")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := store.CreateBackend(d, "federation: peer 7", "peer://7", "")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(bid int64, name string) *store.Model {
		m, err := store.CreateModel(d, bid, name+"-up", name)
		if err != nil {
			t.Fatal(err)
		}
		fedAll(t, d, m.ID)
		return m
	}

	// A group whose ONLY member is borrowed: on main this group is
	// invisible — absent from the fold AND from the opt-in-wall query
	// (both exclude synthetic members), so not even a problem line.
	synthOnly := mk(sb.ID, "ghost")
	synthID := newGroup(t, d, "synthonly", synthOnly.ID)

	// A DISABLED local group holding a borrowed member: publishes
	// nothing, stays silent (the lifecycle rule — a group that cannot
	// serve is not advertised, and its state is not a misconfiguration
	// report).
	offLocal := mk(b1.ID, "off-a")
	offBorrow := mk(sb.ID, "off-b")
	offID := newGroup(t, d, "offpool", offLocal.ID, offBorrow.ID)
	if _, err := store.UpdateGroup(d, offID, nil, ptr(false), nil); err != nil {
		t.Fatal(err)
	}

	// A federated=1 group holding a borrowed member: exempt everywhere —
	// the frame path materializes and prunes it.
	fedBorrow := mk(sb.ID, "mat-b")
	matID := insertFederatedGroup(t, d, "matpool", fedBorrow.ID)

	// A clean all-local group: still publishes, verdict published.
	c1 := mk(b1.ID, "clean-a")
	c2 := mk(b2.ID, "clean-b")
	setPrices(t, d, c1.ID, 7, 8, 0, 0)
	setPrices(t, d, c2.ID, 7, 8, 0, 0)
	cleanID := newGroup(t, d, "cleanpool", c1.ID, c2.ID)

	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Models {
		if m.Name == "synthonly" {
			t.Fatalf("synthonly published (%+v), want nothing", m)
		}
	}
	// The synthetic-only group is held and REPORTED — its absence on main
	// was the silent half of the same defect.
	if len(rep.Problems) != 1 || !hasStr(rep.Problems, "synthonly") || !hasStr(rep.Problems, "ghost") {
		t.Fatalf("problems = %v, want exactly one line naming synthonly and ghost", rep.Problems)
	}
	if st := rep.Groups[synthID]; st.Published || st.Problem == "" {
		t.Errorf("synthonly verdict = %+v, want held with the line above", st)
	}
	// The disabled group stays silent — no line may name it.
	if hasStr(rep.Problems, "offpool") {
		t.Errorf("problems = %v, want the disabled group silent", rep.Problems)
	}
	if _, ok := rep.Groups[offID]; ok {
		t.Errorf("offpool verdict present (%+v), want absent — lifecycle silence", rep.Groups[offID])
	}
	// The federated group is exempt — absent from the report entirely.
	if _, ok := rep.Groups[matID]; ok {
		t.Errorf("matpool verdict present (%+v), want absent — frames govern federated groups", rep.Groups[matID])
	}
	if hasStr(rep.Problems, "matpool") {
		t.Errorf("problems = %v, want no line for the federated group", rep.Problems)
	}
	// The clean group publishes. The disabled group's LOCAL member is
	// individually shareable again by its own fed_visibility (disabling a
	// pool must not silently unshare the models inside it — #30), while
	// its borrowed member still never appears individually: a synthetic row
	// is not this spoke's to share at all.
	if got, want := strings.Join(names(rep.Models), ","), "cleanpool,off-a"; got != want {
		t.Fatalf("published = %v, want %v", got, want)
	}
	if st := rep.Groups[cleanID]; !st.Published {
		t.Errorf("cleanpool verdict = %+v, want published", st)
	}
}
