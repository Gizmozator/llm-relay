// Drift guard for the member-eligibility rule (#95). The rule lives in two
// languages: eligibleMemberSQL (the query path — UpdateGroup's enable check
// and ListPublicCatalog's advertising filter) and MemberEligible (the Go
// path — ResolveTarget's fold hasEligibleMember, the api chat-pin callers
// and the proxy pin backstop). The compiler cannot compare the two copies,
// so this test materializes the full flag matrix — backend enabled/disabled
// × model enabled/disabled × price-pending on/off — into a temp store and
// asserts the SQL EXISTS, the Go predicate, the membership fold and the
// documented truth table (backend enabled && model enabled && NOT
// price-pending) agree on every cell. Break either copy and its shared
// cells go red.
package store

import (
	"fmt"
	"testing"

	"llm-relay/internal/db"
)

func TestMemberEligibilitySQLGoDrift(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/eligibility-drift.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	i := 0
	for _, backendEnabled := range []bool{true, false} {
		for _, modelEnabled := range []bool{true, false} {
			for _, pricePending := range []bool{false, true} {
				i++
				cell := fmt.Sprintf("backend=%v,model=%v,price_pending=%v",
					backendEnabled, modelEnabled, pricePending)
				t.Run(cell, func(t *testing.T) {
					suffix := fmt.Sprintf("%d", i)
					b, err := CreateBackend(d, "b"+suffix,
						fmt.Sprintf("http://127.0.0.1:9%03d", i), "")
					if err != nil {
						t.Fatal(err)
					}
					m, err := CreateModel(d, b.ID, "up"+suffix, "m"+suffix)
					if err != nil {
						t.Fatal(err)
					}
					g, err := CreateGroup(d, "g"+suffix)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := UpdateGroup(d, g.ID, nil, nil,
						[]GroupMemberInput{{ModelID: m.ID}}); err != nil {
						t.Fatal(err)
					}
					// Flags applied raw: the matrix must cover every
					// column combination regardless of which admin path
					// would normally set them.
					if _, err := d.Exec(`UPDATE backends SET enabled=? WHERE id=?`,
						b2i(backendEnabled), b.ID); err != nil {
						t.Fatal(err)
					}
					if _, err := d.Exec(`UPDATE models SET enabled=?, price_pending=? WHERE id=?`,
						b2i(modelEnabled), b2i(pricePending), m.ID); err != nil {
						t.Fatal(err)
					}

					// SQL verdict — the exact shape the query path runs
					// (UpdateGroup's enable check; ListPublicCatalog adds
					// g.enabled=1 around the same EXISTS).
					var sqlCount int
					if err := d.QueryRow(`SELECT COUNT(*) FROM model_groups g WHERE g.id=? AND `+
						eligibleMemberSQL, g.ID).Scan(&sqlCount); err != nil {
						t.Fatal(err)
					}
					gotSQL := sqlCount > 0

					// Go verdict, caller shape: fresh rows through the same
					// loaders the request paths use.
					fm, err := ModelByID(d, m.ID)
					if err != nil {
						t.Fatal(err)
					}
					fb, err := BackendByID(d, b.ID)
					if err != nil {
						t.Fatal(err)
					}
					gotGo := MemberEligible(fm, fb)

					// Go verdict, fold shape (ResolveTarget's gate).
					members, err := groupMembers(d, g.ID)
					if err != nil {
						t.Fatal(err)
					}
					gotFold := hasEligibleMember(members)

					want := backendEnabled && modelEnabled && !pricePending
					if gotSQL != want {
						t.Errorf("eligibleMemberSQL = %v, want %v", gotSQL, want)
					}
					if gotGo != want {
						t.Errorf("MemberEligible = %v, want %v", gotGo, want)
					}
					if gotFold != want {
						t.Errorf("hasEligibleMember = %v, want %v", gotFold, want)
					}
					if gotSQL != gotGo {
						t.Errorf("SQL and Go copies diverge: SQL=%v Go=%v", gotSQL, gotGo)
					}
				})
			}
		}
	}

	// Unjoinable halves mirror the SQL JOIN dropping the row: a member whose
	// model or backend cannot be resolved is not eligible on either side.
	if MemberEligible(nil, &Backend{}) || MemberEligible(&Model{}, nil) {
		t.Error("MemberEligible must refuse a nil model or backend (the SQL JOIN drops unjoinable rows)")
	}
}
