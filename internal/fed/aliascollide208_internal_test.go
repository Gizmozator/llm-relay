// Tickets #208 + #209: two catalog entries of ONE frame that share the frame's
// PLAIN name (a spoke serving two same-named models off two of its own
// backends, or a hub whose own backends have two owners sharing a name) used
// to lose one model, and the surviving row's contents depended on the frame's
// ENTRY ORDER rather than on the data.
//
// The two tickets are one defect: the per-backend alias index (models_alias_uq)
// lets only one row on a backend carry the frame's plain name, and the alias
// arm of UpsertFedModelGated then either (a) renamed the first entry's row onto
// the second entry's uniquified name (#208 — the -2 suffix stampGlobal had just
// handed out got undone, so one row survived and its upstream/prices flipped
// between frames) or (b) hit the unique index and dropped the second insert
// (#209). Both are the alias being treated as a claim on the plain name, and
// both are fixed by the same rule: the alias is a convenience (since #52 the
// wire name rides fed_wire_name), so a row that cannot have it keeps NULL and
// still materializes.
//
// These tests drive the REAL paths (peerBackend → stampGlobal → applyModels and
// hubFrame → builtName → applyModels) against real migrations and real
// indexes — the gap that hid #208 was a test that stopped at the name builder.
// Every case runs the frame in BOTH entry orders and requires the same two
// rows, each carrying its own upstream and its own prices, and requires the row
// ids to survive a second frame (no prune churn).
package fed

import (
	"database/sql"
	"fmt"
	"testing"

	"llm-relay/internal/store"
)

// aliasRow is one materialized row as the collision pins need to see it: the
// name it answers to, the alias claim it holds (NULL = it gave up the plain
// name), the wire name its upstream serves it under, and the two fields that
// must never depend on frame ordering — upstream and prices.
type aliasRow struct {
	ID       int64
	Name     string
	Alias    string // "<null>" when the column is NULL
	Wire     string
	Upstream string
	PriceIn  int64
	Enabled  int
	Pruned   int
}

const nullAlias = "\x00null"

func aliasRows(t *testing.T, d *sql.DB) []aliasRow {
	t.Helper()
	rows, err := d.Query(`SELECT id, name, COALESCE(alias,'<null>'), fed_wire_name, upstream_model,
		price_in, enabled, fed_pruned FROM models ORDER BY name`)
	if err != nil {
		t.Fatalf("alias rows: %v", err)
	}
	defer rows.Close()
	var out []aliasRow
	for rows.Next() {
		var r aliasRow
		if err := rows.Scan(&r.ID, &r.Name, &r.Alias, &r.Wire, &r.Upstream,
			&r.PriceIn, &r.Enabled, &r.Pruned); err != nil {
			t.Fatalf("alias rows scan: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("alias rows end: %v", err)
	}
	return out
}

func idsOf(rows []aliasRow) []int64 {
	out := make([]int64, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

// requireBothModels is the shared acceptance assertion: two rows, distinct
// names, each entry's own upstream paired with its own price (never a
// mixture), exactly one row holding the plain-name alias, and the other row
// still remembering the wire name so forwarding and frame-to-frame matching
// keep working.
func requireBothModels(t *testing.T, rows []aliasRow, label string) {
	t.Helper()
	if len(rows) != 2 {
		t.Fatalf("%s: %d rows, want 2: %v", label, len(rows), rows)
	}
	by := map[string]aliasRow{}
	for _, r := range rows {
		if _, dup := by[r.Name]; dup {
			t.Errorf("%s: two rows share the name %q", label, r.Name)
		}
		by[r.Name] = r
	}
	if len(by) != 2 {
		t.Fatalf("%s: names not distinct: %v", label, rows)
	}
	// Each model keeps its OWN prices: the row that carries g1 must carry
	// price 100, the row that carries g2 price 200. A mixture (g1's upstream
	// with g2's price, or one row carrying both entries' fields) is the
	// corruption #208 describes.
	held := map[string]int64{}
	aliasHolders := 0
	for _, r := range rows {
		if r.Enabled != 1 || r.Pruned != 0 {
			t.Errorf("%s: row %q enabled=%d fed_pruned=%d, want live", label, r.Name, r.Enabled, r.Pruned)
		}
		switch r.Upstream {
		case "g1":
			held["g1"] = r.PriceIn
		case "g2":
			held["g2"] = r.PriceIn
		default:
			t.Errorf("%s: unexpected upstream %q on row %q", label, r.Upstream, r.Name)
		}
		if r.Alias == "gamma" {
			aliasHolders++
		}
		if r.Wire != "gamma" {
			t.Errorf("%s: row %q wire name %q, want gamma — the upstream serves it under "+
				"the frame's plain name whatever the alias column says", label, r.Name, r.Wire)
		}
	}
	if held["g1"] != 100 || held["g2"] != 200 {
		t.Errorf("%s: entry data mixed (g1 price %d want 100, g2 price %d want 200): %v",
			label, held["g1"], held["g2"], rows)
	}
	if aliasHolders != 1 {
		t.Errorf("%s: %d rows claim the plain-name alias, want exactly 1 (the other must "+
			"carry NULL): %v", label, aliasHolders, rows)
	}
}

// hubPeer sets up a hub-side peer backend: the stamped path (#208's path).
func hubPeer(t *testing.T, d *sql.DB) int64 {
	t.Helper()
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := store.CreatePeer(d, "spoke1", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// The hub side (#208's stated scenario): stampGlobal walks -2 for the second
// entry, and the alias-arm rename used to undo exactly that.
func TestHubFrameSameNameEntriesBothMaterialize(t *testing.T) {
	for _, order := range []string{"g1-first", "g2-first"} {
		t.Run(order, func(t *testing.T) {
			d := scanDB(t)
			peerID := hubPeer(t, d)
			var logs []string
			m := &materializer{db: d, logf: capturingLogf(&logs)}
			g1 := CatalogModel{Name: "gamma", UpstreamModel: "g1", PriceIn: 100}
			g2 := CatalogModel{Name: "gamma", UpstreamModel: "g2", PriceIn: 200}
			cat := &Catalog{Models: []CatalogModel{g1, g2}}
			if order == "g2-first" {
				cat.Models = []CatalogModel{g2, g1}
			}

			m.peerBackend(peerID, "spoke1", cat)
			first := aliasRows(t, d)
			requireBothModels(t, first, "frame 1 ("+order+")")

			// Second frame: the same two rows must survive with the same ids
			// (the prune must not churn either one).
			m.peerBackend(peerID, "spoke1", cat)
			second := aliasRows(t, d)
			requireBothModels(t, second, "frame 2 ("+order+")")
			if fmt.Sprint(idsOf(second)) != fmt.Sprint(idsOf(first)) {
				t.Errorf("the second frame churned the rows:\n before %v\n after  %v", first, second)
			}
			if dups := dupNames(t, d); len(dups) > 0 {
				t.Errorf("rows share names %v", dups)
			}
			// The plain name resolves to exactly one of them (the alias
			// holder), and both resolve by their canonical names. Both rows are
			// born price-gated (#124) — accept so the serving path can see them.
			for _, r := range second {
				if _, err := store.AcceptFedModelPrice(d, r.ID); err != nil {
					t.Fatalf("accept gate for %q: %v", r.Name, err)
				}
			}
			for _, r := range second {
				got, _, err := store.ModelByName(d, r.Name)
				if err != nil {
					t.Errorf("ModelByName(%q): %v", r.Name, err)
					continue
				}
				if got.UpstreamModel != r.Upstream {
					t.Errorf("ModelByName(%q) resolves upstream %q, want %q",
						r.Name, got.UpstreamModel, r.Upstream)
				}
			}
			if _, _, err := store.ModelByName(d, "gamma"); err != nil {
				t.Errorf("the plain name no longer resolves for clients: %v", err)
			}
		})
	}
}

// The spoke side, different owners (#209's stated scenario): the two entries
// build DIFFERENT canonical names (the owner segment differs), so nothing on
// the name side collides — only the alias index did, and the second insert was
// dropped after the cross-owner guard refused the alias-arm match.
func TestSpokeFrameDifferentOwnerBothMaterialize(t *testing.T) {
	for _, order := range []string{"alice-first", "bob-first"} {
		t.Run(order, func(t *testing.T) {
			d := scanDB(t)
			var logs []string
			m := &materializer{db: d, logf: capturingLogf(&logs)}
			alice := CatalogModel{Name: "gamma", UpstreamModel: "g1", Owner: "alice", PriceIn: 100}
			bob := CatalogModel{Name: "gamma", UpstreamModel: "g2", Owner: "bob", PriceIn: 200}
			cat := &Catalog{Origin: 0, Models: []CatalogModel{alice, bob}}
			if order == "bob-first" {
				cat.Models = []CatalogModel{bob, alice}
			}

			m.hubFrame(7, "hub7", cat)
			first := aliasRows(t, d)
			requireBothModels(t, first, "frame 1 ("+order+")")
			for _, r := range first {
				want := "hub7/alice/gamma"
				if r.Upstream == "g2" {
					want = "hub7/bob/gamma"
				}
				if r.Name != want {
					t.Errorf("frame 1 (%s): %q landed on %q, want %q", order, r.Upstream, r.Name, want)
				}
			}

			m.hubFrame(7, "hub7", cat)
			second := aliasRows(t, d)
			requireBothModels(t, second, "frame 2 ("+order+")")
			if fmt.Sprint(idsOf(second)) != fmt.Sprint(idsOf(first)) {
				t.Errorf("the second frame churned the rows:\n before %v\n after  %v", first, second)
			}
		})
	}
}

// The spoke side, SAME owner: two entries of one hub frame building the same
// candidate. This is the case #170 documented as unfixable ("no name scheme can
// give both a row") and pinned as one surviving row; the alias — not the name —
// is what made it unfixable, so with the alias no longer a claim both models
// materialize, each with its own data.
func TestSpokeFrameSameOwnerBothMaterialize(t *testing.T) {
	for _, order := range []string{"g1-first", "g2-first"} {
		t.Run(order, func(t *testing.T) {
			d := scanDB(t)
			var logs []string
			m := &materializer{db: d, logf: capturingLogf(&logs)}
			g1 := CatalogModel{Name: "gamma", UpstreamModel: "g1", Owner: "alice", PriceIn: 100}
			g2 := CatalogModel{Name: "gamma", UpstreamModel: "g2", Owner: "alice", PriceIn: 200}
			cat := &Catalog{Origin: 0, Models: []CatalogModel{g1, g2}}
			if order == "g2-first" {
				cat.Models = []CatalogModel{g2, g1}
			}

			m.hubFrame(7, "hub7", cat)
			first := aliasRows(t, d)
			requireBothModels(t, first, "frame 1 ("+order+")")

			m.hubFrame(7, "hub7", cat)
			second := aliasRows(t, d)
			requireBothModels(t, second, "frame 2 ("+order+")")
			if fmt.Sprint(idsOf(second)) != fmt.Sprint(idsOf(first)) {
				t.Errorf("the second frame churned the rows:\n before %v\n after  %v", first, second)
			}
		})
	}
}

// A frame that drops one of the two colliding entries must still find the
// other one by its plain name and keep its row (the suffixed/alias-less row is
// found through the wire name the first materialization left behind), while the
// dropped entry is pruned as usual.
func TestCollidingPairPruneKeepsWhatTheFrameStillAdvertises(t *testing.T) {
	d := scanDB(t)
	peerID := hubPeer(t, d)
	m := &materializer{db: d, logf: func(string, ...any) {}}
	m.peerBackend(peerID, "spoke1", &Catalog{Models: []CatalogModel{
		{Name: "gamma", UpstreamModel: "g1", PriceIn: 100},
		{Name: "gamma", UpstreamModel: "g2", PriceIn: 200},
	}})
	before := aliasRows(t, d)
	if len(before) != 2 {
		t.Fatalf("setup: want 2 rows, got %v", before)
	}
	var kept, dropped aliasRow
	for _, r := range before {
		if r.Upstream == "g1" {
			kept = r
		} else {
			dropped = r
		}
	}

	m.peerBackend(peerID, "spoke1", &Catalog{Models: []CatalogModel{
		{Name: "gamma", UpstreamModel: "g1", PriceIn: 100},
	}})
	after := aliasRows(t, d)
	if len(after) != 2 {
		t.Fatalf("the frame changed the row count: %v", after)
	}
	for _, r := range after {
		switch r.ID {
		case kept.ID:
			if r.Upstream != "g1" || r.Enabled != 1 || r.Pruned != 0 {
				t.Errorf("the advertised row changed: %+v", r)
			}
		case dropped.ID:
			if r.Enabled != 0 || r.Pruned != 1 {
				t.Errorf("the row the frame dropped was not pruned: %+v", r)
			}
		default:
			t.Errorf("a third row appeared: %+v", r)
		}
	}
}
