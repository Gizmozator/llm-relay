// Ticket #170: the spoke-side LOCAL name build (frameNames' no-GlobalName
// branch — an old hub, or a hub whose frame carries no canonical name) was the
// one name construction in the tree that did not consult store.FedNameTaken.
// Every other path walks -2/-3 past a taken candidate; this one handed the
// plain candidate out blind, so a collision resolved by chance: the entry
// either shared (and rewrote) another row's name or landed a second row under
// a name resolution could only ever find one of.
//
// These tests drive the real spoke path (hubFrame → applyModels) against the
// real migrations, and pin: the collision materializes under a suffix, the
// suffixed name is STABLE across frames, the prune leaves it alone, the
// documented local-owner skip still wins, and the three name branches that
// already behaved are byte-identical.
package fed

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// rowSnap is one materialized row, compared across frames to prove names and
// row identities do not churn.
type rowSnap struct {
	Name     string
	Backend  int64
	Upstream string
	Enabled  int
}

func snapshotRows(t *testing.T, d *sql.DB) []rowSnap {
	t.Helper()
	rows, err := d.Query(`SELECT name, backend_id, upstream_model, enabled FROM models ORDER BY name, id`)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	defer rows.Close()
	var out []rowSnap
	for rows.Next() {
		var s rowSnap
		if err := rows.Scan(&s.Name, &s.Backend, &s.Upstream, &s.Enabled); err != nil {
			t.Fatalf("snapshot scan: %v", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("snapshot rows: %v", err)
	}
	return out
}

func dupNames(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM models GROUP BY name HAVING COUNT(*) > 1 ORDER BY name`)
	if err != nil {
		t.Fatalf("dup names: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("dup scan: %v", err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("dup rows: %v", err)
	}
	return out
}

// collidingLinkRow plants a row on a DIFFERENT synthetic backend holding the
// exact name the spoke-side builder will construct (<slug>/<owner>/<model>):
// the same remote relay reached over two channels that carry one namespace
// (here a peering link beside the hub connection). models.name is unique per
// backend, so nothing at the schema level stops the second row — that is what
// makes this collision silent.
func collidingLinkRow(t *testing.T, d *sql.DB) int64 {
	t.Helper()
	link, err := store.EnsureSyntheticBackend(d, "peering: hub7", store.PeerBackendURLLink(9))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, link.ID, store.FedModelInput{
		Name: "hub7/alice/gamma", UpstreamModel: "from-link", Alias: "gamma", Owner: "alice",
	}); err != nil {
		t.Fatal(err)
	}
	return link.ID
}

// The regression: two rows constructing the same canonical name on the
// no-GlobalName path. The frame's model must MATERIALIZE — a row of its own,
// enabled, carrying its own upstream — instead of landing on the name another
// row already answers to. Without the name-free check the row is inserted
// under the taken name, and ModelByName (public first, then lowest id) keeps
// finding the OTHER row: the provider's model is there in the table and never
// appears anywhere a client can reach it.
func TestSpokeBuiltNameCollisionMaterializesSuffixed(t *testing.T) {
	d := scanDB(t)
	var logs []string
	m := &materializer{db: d, logf: capturingLogf(&logs)}
	linkID := collidingLinkRow(t, d)

	m.hubFrame(7, "hub7", &Catalog{Origin: 0, Models: []CatalogModel{
		{Name: "gamma", UpstreamModel: "from-hub", Owner: "alice"},
	}})

	var id, backendID int64
	var name string
	var enabled int
	err := d.QueryRow(`SELECT id, backend_id, name, enabled FROM models WHERE upstream_model='from-hub'`).
		Scan(&id, &backendID, &name, &enabled)
	if err != nil {
		t.Fatalf("the colliding model did not materialize: %v (logs: %s)",
			err, strings.Join(logs, "; "))
	}
	if enabled != 1 {
		t.Errorf("materialized row enabled=%d, want 1", enabled)
	}
	if backendID == linkID {
		t.Errorf("the frame rewrote the link's row instead of materializing its own")
	}
	if name == "hub7/alice/gamma" {
		t.Errorf("the colliding row kept the taken name %q — two rows answer to it", name)
	}
	if dups := dupNames(t, d); len(dups) > 0 {
		t.Errorf("rows share names %v, want every materialized name distinct", dups)
	}

	// Reachability is the point of the suffix: with the name its own, the row
	// is what the catalog resolves. (Both rows are born price-gated (#124) —
	// accept so the serving path can see either.)
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatalf("accept gate: %v", err)
	}
	var linkIDRow int64
	if err := d.QueryRow(`SELECT id FROM models WHERE upstream_model='from-link'`).Scan(&linkIDRow); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, linkIDRow); err != nil {
		t.Fatalf("accept link gate: %v", err)
	}
	got, _, err := store.ModelByName(d, name)
	if err != nil {
		t.Fatalf("ModelByName(%q): %v", name, err)
	}
	if got.UpstreamModel != "from-hub" {
		t.Errorf("ModelByName(%q) resolves upstream %q, want from-hub — the frame's model is not reachable",
			got.UpstreamModel, name)
	}
}

// The suffixed name must be STABLE: a name re-drawn on every frame would
// re-materialize the row under a fresh suffix each push and leave the previous
// name to the prune (the churn #168's disable-not-delete was meant to stop).
// The frame names the row only by its plain name every time — the row is found
// through the alias/wire name the first materialization left behind.
func TestSpokeBuiltNameStableAcrossFrames(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}
	collidingLinkRow(t, d)

	cat := &Catalog{Origin: 0, Models: []CatalogModel{
		{Name: "gamma", UpstreamModel: "from-hub", Owner: "alice"},
		{Name: "beta", UpstreamModel: "beta-up", Owner: "alice"},
	}}
	m.hubFrame(7, "hub7", cat)
	first := snapshotRows(t, d)
	if n := countRowsSpoke(t, d, `SELECT COUNT(*) FROM models WHERE name='hub7/alice/gamma-2'`); n != 1 {
		t.Fatalf("suffixed rows = %d, want 1 (snapshot %v)", n, first)
	}

	for round := 2; round <= 4; round++ {
		m.hubFrame(7, "hub7", cat)
		if got := snapshotRows(t, d); fmt.Sprint(got) != fmt.Sprint(first) {
			t.Fatalf("round %d changed the rows:\n before %v\n after  %v", round, first, got)
		}
	}
	if dups := dupNames(t, d); len(dups) > 0 {
		t.Errorf("re-pushed frames produced shared names %v", dups)
	}
}

// The prune interacts correctly with a suffixed row: the frame still names it
// by its PLAIN name, so the sweep must keep it (found through the alias, kept
// under its canonical name) and still disable what the frame really dropped.
func TestSpokeBuiltNameSuffixedRowSurvivesPrune(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}
	collidingLinkRow(t, d)

	m.hubFrame(7, "hub7", &Catalog{Origin: 0, Models: []CatalogModel{
		{Name: "gamma", UpstreamModel: "from-hub", Owner: "alice"},
		{Name: "old", UpstreamModel: "old-up", Owner: "alice"},
	}})
	var suffixed, oldID int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub7/alice/gamma-2'`).Scan(&suffixed); err != nil {
		t.Fatalf("the colliding row did not materialize: %v", err)
	}
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub7/alice/old'`).Scan(&oldID); err != nil {
		t.Fatalf("the plain row did not materialize: %v", err)
	}

	// Next frame: gamma is still advertised (by its plain name), old is not.
	m.hubFrame(7, "hub7", &Catalog{Origin: 0, Models: []CatalogModel{
		{Name: "gamma", UpstreamModel: "from-hub", Owner: "alice"},
	}})
	if n := countRowsSpoke(t, d, `SELECT COUNT(*) FROM models WHERE id=? AND name='hub7/alice/gamma-2'
		AND enabled=1 AND fed_pruned=0`, suffixed); n != 1 {
		t.Errorf("the suffixed row was churned or pruned by a frame that still advertises it (rows: %v)",
			snapshotRows(t, d))
	}
	if n := countRowsSpoke(t, d, `SELECT COUNT(*) FROM models WHERE id=? AND enabled=0 AND fed_pruned=1`,
		oldID); n != 1 {
		t.Errorf("the row the frame dropped was not pruned (rows: %v)", snapshotRows(t, d))
	}
}

// A local group or local public model that owns the built name still wins: the
// documented collision policy is to skip and let the admin rename, NOT to
// suffix past the local owner. (The live-harness twin is
// TestSpokeCollisionSkipsBuiltName; this pins the same rule against the
// uniquifier directly.)
func TestSpokeBuiltNameLocalOwnerStillSkips(t *testing.T) {
	d := scanDB(t)
	var logs []string
	m := &materializer{db: d, logf: capturingLogf(&logs)}

	local, err := store.CreateBackend(d, "local", "http://local.invalid", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, local.ID, "own-up", "hub7/alice/gamma"); err != nil {
		t.Fatal(err)
	}

	m.hubFrame(7, "hub7", &Catalog{Origin: 0, Models: []CatalogModel{
		{Name: "gamma", UpstreamModel: "from-hub", Owner: "alice"},
	}})
	if n := countRowsSpoke(t, d, `SELECT COUNT(*) FROM models WHERE upstream_model='from-hub'`); n != 0 {
		t.Errorf("the colliding row materialized %d times, want 0 — a local owner is a skip, not a suffix", n)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, `skipping shared model "hub7/alice/gamma"`) {
		t.Errorf("the skip was not logged as the documented collision; logs =\n%s", joined)
	}
}

// Two entries of ONE frame building the same name (same owner, same plain name
// — the hub can share two same-named models from two of its own backends). #170
// documented this as unfixable ("no name scheme can give both a row") and pinned
// one surviving row; what actually made it unfixable was the ALIAS, not the name
// — models_alias_uq is per backend, so the second entry's row was dropped on the
// index or renamed onto the first's (#208/#209). With the alias no longer a claim
// both entries materialize, each keeping its own upstream, and the outcome is
// stable from the first frame on. The pins #170 wrote for this frame stay: no two
// rows share a name, and a re-push does not churn.
func TestSpokeIntraFrameDuplicateMatchesStampedPath(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}

	cat := &Catalog{Origin: 0, Models: []CatalogModel{
		{Name: "gamma", UpstreamModel: "g1", Owner: "alice"},
		{Name: "gamma", UpstreamModel: "g2", Owner: "alice"},
	}}
	m.hubFrame(7, "hub7", cat)
	m.hubFrame(7, "hub7", cat)

	if dups := dupNames(t, d); len(dups) > 0 {
		t.Errorf("rows share names %v", dups)
	}
	if n := countRowsSpoke(t, d, `SELECT COUNT(*) FROM models WHERE upstream_model='g1' AND enabled=1`); n != 1 {
		t.Errorf("the first entry's model has %d live rows, want 1 (rows: %v)",
			n, snapshotRows(t, d))
	}
	if n := countRowsSpoke(t, d, `SELECT COUNT(*) FROM models WHERE upstream_model='g2' AND enabled=1`); n != 1 {
		t.Errorf("the second entry's model has %d live rows, want 1 (rows: %v)",
			n, snapshotRows(t, d))
	}
	// The first entry keeps the plain candidate; the second is the uniquified
	// sibling, and neither one's row was renamed onto the other's name.
	if n := countRowsSpoke(t, d, `SELECT COUNT(*) FROM models WHERE name='hub7/alice/gamma'
		AND upstream_model='g1'`); n != 1 {
		t.Errorf("the first entry's row is not on the plain candidate (%d)", n)
	}
	if n := countRowsSpoke(t, d, `SELECT COUNT(*) FROM models WHERE name='hub7/alice/gamma-2'
		AND upstream_model='g2'`); n != 1 {
		t.Errorf("the second entry's row is not on the uniquified name (%d)", n)
	}
	before := snapshotRows(t, d)
	m.hubFrame(7, "hub7", cat)
	if got := snapshotRows(t, d); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Errorf("the intra-frame collision churns on re-push:\n before %v\n after  %v", before, got)
	}
}

// The three name branches that already consulted the name-free check (directly
// or upstream of it) must keep producing byte-identical strings: frameNames is
// the shared builder, so a change here would rename live rows on the hub side
// and on every spoke. The default branch is pinned too — the uniquifier lives
// in the caller (builtName), not in the string builder.
func TestFrameNamesBranchesUnchanged(t *testing.T) {
	cases := []struct {
		name                     string
		slug                     string
		cm                       CatalogModel
		canonical, alias, legacy string
	}{
		{"hub side, hub-built", "", CatalogModel{Name: "gamma", GlobalName: "ranta/alice/gamma"},
			"ranta/alice/gamma", "gamma", "gamma"},
		{"hub side, unstamped frame", "", CatalogModel{Name: "gamma"}, "gamma", "", ""},
		{"spoke side, verbatim GlobalName", "ranta", CatalogModel{Name: "gamma", Owner: "alice",
			GlobalName: "ranta/alice/gamma-2"}, "ranta/alice/gamma-2", "", "gamma"},
		{"spoke side, local build (owned)", "ranta", CatalogModel{Name: "gamma", Owner: "alice"},
			"ranta/alice/gamma", "gamma", "gamma"},
		{"spoke side, local build (ownerless)", "ranta", CatalogModel{Name: "gamma"},
			"ranta/gamma", "gamma", "gamma"},
		{"spoke side, empty slug falls back to the plain name", "", CatalogModel{Name: "a/b"},
			"a/b", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, a, l := frameNames(tc.slug, tc.cm)
			if c != tc.canonical || a != tc.alias || l != tc.legacy {
				t.Errorf("frameNames(%q, %+v) = (%q,%q,%q), want (%q,%q,%q)",
					tc.slug, tc.cm, c, a, l, tc.canonical, tc.alias, tc.legacy)
			}
		})
	}
}

// isBuiltVariant is what makes a suffixed name reusable instead of re-drawn:
// only the candidate and its own -N forms are this entry's row, so a sibling
// entry's row (same frame name, different owner) is never claimed.
func TestIsBuiltVariantAcceptsOnlyOwnNames(t *testing.T) {
	own := []string{"ranta/alice/gamma", "ranta/alice/gamma-2", "ranta/alice/gamma-17"}
	other := []string{"gamma", "ranta/alice/gamma-", "ranta/alice/gamma-x", "ranta/bob/gamma-2",
		"ranta/alice/gamma-2/extra", "ranta/alice/gamma2"}
	for _, n := range own {
		if !isBuiltVariant(n, "ranta/alice/gamma") {
			t.Errorf("%q rejected, want accepted as this entry's own name", n)
		}
	}
	for _, n := range other {
		if isBuiltVariant(n, "ranta/alice/gamma") {
			t.Errorf("%q accepted, want rejected", n)
		}
	}
}

func countRowsSpoke(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", q, err)
	}
	return n
}
