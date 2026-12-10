// Display-order pins for the name-keyed ORDER BY listings (ticket #298,
// the report-only SQL surface #240 deliberately left behind).
//
// Defect: migration 0010 relaxed models.name from globally UNIQUE to
// UNIQUE(backend_id, name), so two backends may each carry a row named
// "dup". A bare `ORDER BY m.name` over such rows has NO contract for the
// tie group — SQLite is free to emit them in whatever order the chosen
// plan delivers — so every display listing of same-name models (admin
// model list, /api/models/mine, the peering share editor + push set, the
// federation shareables) had an order that was plan luck, not a promise.
//
// These pins lock the house idiom already established by ListPublicModels
// (store.go, "Ordered by name then id so a shared name appears in
// ModelByName's tie-break order"): every affected listing appends the
// qualified primary key — `ORDER BY m.name, m.id` — making the row order
// total and stable regardless of plan.
//
// RED methodology (disclosed, per-site honest about what pre-fixes could
// and could not show):
//
//   Each test runs TWO arms over the SAME seeded fixture (two backends,
//   one duplicate-name pair whose smaller id sits on the backend the
//   alternate scan reaches SECOND, plus aaa/zzz name controls around the
//   tie):
//
//   - "standard" — the as-migrated plan state. Here idx_models_name
//     (name + implicit rowid suffix) usually drives the ordering, so the
//     tie group INCIDENTALLY arrives in (name, id) order and the bare
//     query already matches the contract. This arm passes pre-fix by
//     construction; it pins the normal-operation contract.
//
//   - "adverse" — idx_models_name dropped on the test's PRIVATE template
//     copy (testfixture.Migrated hands each caller its own byte-copy, so
//     nothing shared is touched). A legal, reachable schema state (the
//     index is a 0010 artifact; a future rebuild or an operator drop
//     need not reproduce it) that forces the sorter to run. On the three
//     models-scan sites (ListModels, ListModelsByOwner,
//     PeerLinkShareCandidates) the SAME data then lists the tie group in
//     REVERSE id order (bigger id first) — the pre-fix order demonstrably
//     follows the scan, not any contract. That is the fail-first RED.
//     Post-fix, all seven sites hold (name, id) order in BOTH arms: the
//     contract lives in the query text, not the plan.
//
//   Sites D/E (share-list reads) and F/G (fed shareables) could NOT be
//     made to flip under any state tried: their plans are driven by the
//     peering_share_models PK covering scan (link_id → model_id ascending)
//     or fall back to a rowid table scan, and BOTH arrival orders happen
//     to coincide with (name, id) inside a tie group. Their adverse arms
//     are therefore GREEN pre-fix — disclosed, not papered over — and
//     exist to lock plan-independence post-fix. EQP evidence for every
//     claim above is recorded in the ticket report.
package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// nameOrder298 is one seeded fixture per test: two owned backends, a
// duplicate-name pair (smaller id on the SECOND backend), two name
// controls, one peering link whose share list holds the pair inserted
// HIGH-id-first (an arrival-order bait the share PK ignores), and one
// federation peer.
type nameOrder298 struct {
	d       *sql.DB
	owner   int64
	linkID  int64
	peerID  int64
	wantAll []string // "name#id" for aaa-before, dup(lo), dup(hi), zzz-after
	wantDup []string // the share-list slice: dup(lo), dup(hi)
	// upstream-identified keys for the catalog shapes (no id column):
	wantAllUp []string // "name/upstream" for all four
	wantDupUp []string // "name/upstream" for the pair
}

func nameID298(name string, id int64) string { return fmt.Sprintf("%s#%d", name, id) }

func upID298(name, up string) string { return name + "/" + up }

func seedNameOrder298(t *testing.T) nameOrder298 {
	t.Helper()
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	own, err := store.CreateUser(d, "own298", "", "h", "user")
	if err != nil {
		t.Fatal(err)
	}
	b1, err := store.CreateBackendWithOwner(d, "aa-be", "http://a:1", "", &own.ID)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackendWithOwner(d, "bb-be", "http://b:1", "", &own.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The pair: dup on b2 FIRST (smaller id), dup on b1 second (bigger
	// id) — a backend-first scan reaches the bigger id first, the exact
	// order the (name, id) contract must never produce.
	dupLo, err := store.CreateModel(d, b2.ID, "dup-up-lo", "dup")
	if err != nil {
		t.Fatal(err)
	}
	dupHi, err := store.CreateModel(d, b1.ID, "dup-up-hi", "dup")
	if err != nil {
		t.Fatal(err)
	}
	if dupLo.ID >= dupHi.ID {
		t.Fatalf("seed sanity: dup ids %d/%d not in insertion order", dupLo.ID, dupHi.ID)
	}
	aaa, err := store.CreateModel(d, b1.ID, "aaa-up", "aaa-before")
	if err != nil {
		t.Fatal(err)
	}
	zzz, err := store.CreateModel(d, b2.ID, "zzz-up", "zzz-after")
	if err != nil {
		t.Fatal(err)
	}
	// All four federation-shareable so F/G see the full listing, tie
	// included, not just the pair.
	for _, m := range []*store.Model{dupLo, dupHi, aaa, zzz} {
		if err := store.SetModelFedVisibility(d, m.ID, store.FedVisAll, nil); err != nil {
			t.Fatal(err)
		}
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "hp-partnertoken", store.PeerDirDialer)
	if err != nil {
		t.Fatal(err)
	}
	// Share rows inserted HIGH id first: if the plan let insertion order
	// decide the tie, D/E would list dup(hi) before dup(lo) pre-fix.
	if err := store.SetPeerLinkShare(d, link.ID, []int64{dupHi.ID, dupLo.ID}, nil); err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(d, "spoke-a", own.ID)
	if err != nil {
		t.Fatal(err)
	}
	return nameOrder298{
		d:      d,
		owner:  own.ID,
		linkID: link.ID,
		peerID: peer.ID,
		wantAll: []string{
			nameID298(aaa.Name, aaa.ID),
			nameID298(dupLo.Name, dupLo.ID),
			nameID298(dupHi.Name, dupHi.ID),
			nameID298(zzz.Name, zzz.ID),
		},
		wantDup: []string{
			nameID298(dupLo.Name, dupLo.ID),
			nameID298(dupHi.Name, dupHi.ID),
		},
		wantAllUp: []string{
			upID298(aaa.Name, aaa.UpstreamModel),
			upID298(dupLo.Name, dupLo.UpstreamModel),
			upID298(dupHi.Name, dupHi.UpstreamModel),
			upID298(zzz.Name, zzz.UpstreamModel),
		},
		wantDupUp: []string{
			upID298(dupLo.Name, dupLo.UpstreamModel),
			upID298(dupHi.Name, dupHi.UpstreamModel),
		},
	}
}

// dropNameIndex298 removes idx_models_name from the caller's PRIVATE db
// copy — the adverse plan state. Never touches the shared template.
func dropNameIndex298(t *testing.T, d *sql.DB) {
	t.Helper()
	if _, err := d.Exec(`DROP INDEX idx_models_name`); err != nil {
		t.Fatalf("drop idx_models_name: %v", err)
	}
}

func assertSeq298(t *testing.T, arm string, got, want []string) {
	t.Helper()
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("%s arm: order = [%s], want [%s]", arm, strings.Join(got, " "), strings.Join(want, " "))
	}
}

// A — store.ListModels (admin model listing + live/utilization readers).
func TestListModelsBreaksNameTiesOnID298(t *testing.T) {
	f := seedNameOrder298(t)
	run := func(arm string) {
		ms, err := store.ListModels(f.d)
		if err != nil {
			t.Fatalf("%s arm: %v", arm, err)
		}
		got := make([]string, 0, len(ms))
		for _, m := range ms {
			got = append(got, nameID298(m.Name, m.ID))
		}
		assertSeq298(t, arm, got, f.wantAll)
	}
	run("standard")
	dropNameIndex298(t, f.d)
	run("adverse")
}

// B — store.ListModelsByOwner (GET /api/models/mine, the user model
// surface listing).
func TestListModelsByOwnerBreaksNameTiesOnID298(t *testing.T) {
	f := seedNameOrder298(t)
	run := func(arm string) {
		ms, err := store.ListModelsByOwner(f.d, f.owner)
		if err != nil {
			t.Fatalf("%s arm: %v", arm, err)
		}
		got := make([]string, 0, len(ms))
		for _, m := range ms {
			got = append(got, nameID298(m.Name, m.ID))
		}
		assertSeq298(t, arm, got, f.wantAll)
	}
	run("standard")
	dropNameIndex298(t, f.d)
	run("adverse")
}

// C — store.PeerLinkShareCandidates, models leg (share editor inventory).
func TestShareCandidatesBreakNameTiesOnID298(t *testing.T) {
	f := seedNameOrder298(t)
	run := func(arm string) {
		c, _, err := store.PeerLinkShareCandidates(context.Background(), f.d)
		if err != nil {
			t.Fatalf("%s arm: %v", arm, err)
		}
		got := make([]string, 0, len(c))
		for _, x := range c {
			got = append(got, nameID298(x.Name, x.ID))
		}
		assertSeq298(t, arm, got, f.wantAll)
	}
	run("standard")
	dropNameIndex298(t, f.d)
	run("adverse")
}

// D — store.PeerLinkSharedRows, models leg (editor "what is ON" view).
// Pre-fix disclosure: the share PK covering scan (link_id → model_id
// ascending) delivers the tie group in id order under every state tried,
// so this pin's adverse arm is GREEN pre-fix; the id secondary key makes
// the contract plan-independent instead of PK-order luck.
func TestSharedRowsBreakNameTiesOnID298(t *testing.T) {
	f := seedNameOrder298(t)
	run := func(arm string) {
		c, _, err := store.PeerLinkSharedRows(context.Background(), f.d, f.linkID)
		if err != nil {
			t.Fatalf("%s arm: %v", arm, err)
		}
		got := make([]string, 0, len(c))
		for _, x := range c {
			got = append(got, nameID298(x.Name, x.ID))
		}
		assertSeq298(t, arm, got, f.wantDup)
	}
	run("standard")
	dropNameIndex298(t, f.d)
	run("adverse")
}

// E — store.PeerLinkShareModels (the catalog push set for one link).
// Same PK-driven arrival as D; adverse arm GREEN pre-fix by the same
// evidence. Rows carry no id column — the upstream model identifies each
// tie member.
func TestSharePushBreaksNameTiesOnID298(t *testing.T) {
	f := seedNameOrder298(t)
	run := func(arm string) {
		c, err := store.PeerLinkShareModels(f.d, f.linkID)
		if err != nil {
			t.Fatalf("%s arm: %v", arm, err)
		}
		got := make([]string, 0, len(c))
		for _, x := range c {
			got = append(got, upID298(x.Name, x.UpstreamModel))
		}
		assertSeq298(t, arm, got, f.wantDupUp)
	}
	run("standard")
	dropNameIndex298(t, f.d)
	run("adverse")
}

// F — store.ListSpokeShareable (spoke→hub publish set). Without
// idx_models_name the plan falls back to a rowid table scan whose arrival
// is already id-ascending, so the adverse arm is GREEN pre-fix (disclosed
// in the file header); the pin locks the contract for any future plan.
func TestSpokeShareableBreaksNameTiesOnID298(t *testing.T) {
	f := seedNameOrder298(t)
	run := func(arm string) {
		c, err := store.ListSpokeShareable(f.d)
		if err != nil {
			t.Fatalf("%s arm: %v", arm, err)
		}
		got := make([]string, 0, len(c))
		for _, x := range c {
			got = append(got, upID298(x.Name, x.UpstreamModel))
		}
		assertSeq298(t, arm, got, f.wantAllUp)
	}
	run("standard")
	dropNameIndex298(t, f.d)
	run("adverse")
}

// G — store.ListHubShareable (hub→peer push set). Same class as F.
func TestHubShareableBreaksNameTiesOnID298(t *testing.T) {
	f := seedNameOrder298(t)
	run := func(arm string) {
		c, err := store.ListHubShareable(f.d, f.peerID)
		if err != nil {
			t.Fatalf("%s arm: %v", arm, err)
		}
		got := make([]string, 0, len(c))
		for _, x := range c {
			got = append(got, upID298(x.Name, x.UpstreamModel))
		}
		assertSeq298(t, arm, got, f.wantAllUp)
	}
	run("standard")
	dropNameIndex298(t, f.d)
	run("adverse")
}
