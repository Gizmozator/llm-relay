// Ticket #166: the #163 ceiling bounded member weights and bench speeds where
// an ADMIN creates them, but the federation WIRE path wrote peer-supplied
// values straight onto the rows. These tests pin the wire-bound: a catalog
// frame carrying an out-of-range member weight or bench_tok_per_s must not land
// in model_group_members.weight / models.bench_tok_per_s, and the quarantine is
// OBSERVABLE (logged), never silent. The bound is the shared
// store.MaxMemberWeight / store.MemberWeightInBounds — the same ceiling the
// admin doors enforce.
//
// The wire format is UNCHANGED (no new frame fields), so a frame from a peer
// that predates this bound is processed byte-for-byte as before: a well-formed
// frame materializes identically, and no hub↔spoke version pairing is forced.
package fed

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// capturingLogf returns a materializer logf that appends every formatted line
// to a slice the test can assert on — the observability half of the policy.
func capturingLogf(logs *[]string) func(string, ...any) {
	return func(f string, a ...any) { *logs = append(*logs, fmt.Sprintf(f, a...)) }
}

// groupMemberWeights reads back one group's members as model-name → weight, in
// position order.
func groupMemberWeights(t *testing.T, d *sql.DB, groupName string) []struct {
	Name   string
	Weight float64
} {
	t.Helper()
	rows, err := d.Query(`SELECT m.name, gm.weight FROM model_group_members gm
		JOIN model_groups g ON g.id=gm.group_id
		JOIN models m ON m.id=gm.model_id
		WHERE g.name=? ORDER BY gm.position, m.id`, groupName)
	if err != nil {
		t.Fatalf("group member query: %v", err)
	}
	defer rows.Close()
	var out []struct {
		Name   string
		Weight float64
	}
	for rows.Next() {
		var name string
		var w float64
		if err := rows.Scan(&name, &w); err != nil {
			t.Fatalf("scan member: %v", err)
		}
		out = append(out, struct {
			Name   string
			Weight float64
		}{name, w})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("group member rows: %v", err)
	}
	return out
}

// An out-of-range member weight is quarantined: the offending member is DROPPED
// (the group keeps serving from its remaining members), the absurd weight never
// lands in model_group_members.weight, and the drop is logged.
func TestWireBoundDropsOutOfRangeMemberWeight(t *testing.T) {
	d := scanDB(t)
	var logs []string
	m := &materializer{db: d, logf: capturingLogf(&logs)}

	// Two local models the group members resolve to (local-first).
	b, err := store.CreateBackend(d, "local", "http://local.invalid", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, b.ID, "m1-up", "m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, b.ID, "m2-up", "m2"); err != nil {
		t.Fatal(err)
	}

	// A hub frame (Origin 0) whose group pools m1 at a sane weight and m2 at
	// an absurd one — the pre-#166 wire would have stored 1e21 verbatim.
	m.hubFrame(7, "hub7", &Catalog{
		Origin: 0,
		Groups: []CatalogGroup{{Name: "pool", Members: []CatalogGroupMember{
			{ModelName: "m1", Weight: 2},
			{ModelName: "m2", Weight: 1e21},
		}}},
	})

	got := groupMemberWeights(t, d, "hub7/pool")
	if len(got) != 1 {
		t.Fatalf("group members = %d (%v), want 1 — the absurd-weight member must be dropped", len(got), got)
	}
	if got[0].Name != "m1" || got[0].Weight != 2 {
		t.Errorf("surviving member = %v, want m1 at weight 2", got[0])
	}
	// The absurd weight must not have landed anywhere in the group.
	for _, g := range got {
		if g.Weight > store.MaxMemberWeight {
			t.Errorf("member %q stored weight %v above the ceiling", g.Name, g.Weight)
		}
	}
	// Observable: the drop is logged, naming the group, the member and the bound.
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, `group "hub7/pool"`) ||
		!strings.Contains(joined, `"m2"`) ||
		!strings.Contains(joined, "out of range") ||
		!strings.Contains(joined, "dropping") {
		t.Errorf("drop not logged; logs =\n%s", joined)
	}
}

// An out-of-range bench_tok_per_s is quarantined: the model still materializes
// (a bench is an attribute, not an identity — refusing the whole model would be
// the DoS the ticket rules out), the absurd speed lands as 0 (the schema's
// honest "unmeasured" sentinel), and the quarantine is logged.
func TestWireBoundZeroesOutOfRangeBench(t *testing.T) {
	d := scanDB(t)
	var logs []string
	m := &materializer{db: d, logf: capturingLogf(&logs)}

	m.hubFrame(7, "hub7", &Catalog{
		Origin: 0,
		Models: []CatalogModel{{Name: "benchmodel", UpstreamModel: "benchmodel", BenchTokPerS: 1e21}},
	})

	var bench float64
	if err := d.QueryRow(`SELECT bench_tok_per_s FROM models WHERE name='hub7/benchmodel'`).
		Scan(&bench); err != nil {
		t.Fatalf("bench readback: %v (model did not materialize?)", err)
	}
	if bench != 0 {
		t.Errorf("bench = %v, want 0 — the absurd speed must be quarantined as unmeasured, not stored", bench)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "bench_tok_per_s") ||
		!strings.Contains(joined, "out of range") ||
		!strings.Contains(joined, "unmeasured") {
		t.Errorf("bench quarantine not logged; logs =\n%s", joined)
	}
}

// A well-formed frame — the bytes a pre-#166 peer sends — materializes exactly
// as before: sane weights and benches land verbatim. This is the additive
// guarantee: the bound is a receiving-side policy over an UNCHANGED wire
// format, so no hub↔spoke version pairing is forced.
func TestWireBoundWellFormedFrameUnchanged(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}

	b, err := store.CreateBackend(d, "local", "http://local.invalid", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, b.ID, "m1-up", "m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, b.ID, "m2-up", "m2"); err != nil {
		t.Fatal(err)
	}

	m.hubFrame(7, "hub7", &Catalog{
		Origin: 0,
		Models: []CatalogModel{{Name: "ok", UpstreamModel: "ok", BenchTokPerS: 150}},
		Groups: []CatalogGroup{{Name: "pool", Members: []CatalogGroupMember{
			{ModelName: "m1", Weight: 2},
			{ModelName: "m2", Weight: 3},
		}}},
	})

	var bench float64
	if err := d.QueryRow(`SELECT bench_tok_per_s FROM models WHERE name='hub7/ok'`).
		Scan(&bench); err != nil {
		t.Fatalf("bench readback: %v", err)
	}
	if bench != 150 {
		t.Errorf("bench = %v, want the stated 150 (a well-formed frame is untouched)", bench)
	}
	got := groupMemberWeights(t, d, "hub7/pool")
	if len(got) != 2 || got[0].Name != "m1" || got[0].Weight != 2 ||
		got[1].Name != "m2" || got[1].Weight != 3 {
		t.Errorf("members = %v, want m1@2 and m2@3 verbatim", got)
	}
}

// The ceiling edge on the wire: a weight AT store.MaxMemberWeight is kept, one
// past it is dropped. This pins the wire path to the SAME bound the admin doors
// enforce (store.MaxMemberWeight) — if the wire path ever re-derives its own
// ceiling and it drifts, this fails.
func TestWireBoundAtCeilingEdge(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}

	b, err := store.CreateBackend(d, "local", "http://local.invalid", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"at", "over"} {
		if _, err := store.CreateModel(d, b.ID, name+"-up", name); err != nil {
			t.Fatal(err)
		}
	}

	m.hubFrame(7, "hub7", &Catalog{
		Origin: 0,
		Groups: []CatalogGroup{{Name: "pool", Members: []CatalogGroupMember{
			{ModelName: "at", Weight: store.MaxMemberWeight},
			{ModelName: "over", Weight: store.MaxMemberWeight + 1},
		}}},
	})

	got := groupMemberWeights(t, d, "hub7/pool")
	if len(got) != 1 || got[0].Name != "at" || got[0].Weight != store.MaxMemberWeight {
		t.Errorf("members = %v, want only the at-ceiling member kept", got)
	}
}
