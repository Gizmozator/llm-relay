// #178: the spoke self-use guard must SEEK `models` by primary key. Its second
// EXISTS resolves the serving model through the #169 identity table, and the
// shape it does that in is a performance law: written as
//
//	FROM models m_self LEFT JOIN model_identity mi_self ON mi_self.uid = u.model_uid
//	WHERE m_self.id = COALESCE(mi_self.model_id, u.model_id)
//
// the sought value is derived from a LEFT-JOINed table, so the planner cannot
// seek the PK and the plan becomes `SCAN m_self USING COVERING INDEX` — a full
// walk of the catalog ONCE PER OUTER usage row. Measured on a scratch hub
// (100k usage rows in the window): 0.40 s at 100 models → 19.7 s at 5 000,
// linear in catalog size, i.e. the same failure shape that once made
// `FedLocalOnlyUsers` time out the dashboard while holding a pooled connection.
// The nested-scalar form the const now uses measured 0.09 s / 0.12 s for
// byte-identical answers.
//
// The behavioral tests (fedselfuse_test.go, fedstats178_test.go) cannot catch
// this: the join form answers correctly, it just costs a catalog walk per row.
// So this pin reads the plan itself, and the textual pin below refuses the join
// shape at the source — together they mean "tidy it back into a join" fails
// loudly instead of costing 20 s on a hub with a big catalog.
package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"llm-relay/internal/db"
)

func migratedForPlan(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/plan178.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// planDetail runs EXPLAIN QUERY PLAN and returns the plan's detail lines.
func planDetail(t *testing.T, d *sql.DB, query string) []string {
	t.Helper()
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+query, "2000-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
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

// The two queries that interpolate the predicate, transcribed from the two
// production call sites in fedstats.go (the hub-owner pass and the incoming
// pass) clause for clause: same SELECT list (servedOwnerU, the '(deleted user)'
// label default, fedCountAggs), same joins, same WHERE, same GROUP BY. Sharing
// the consts is not enough on its own — the pass's own grouping and aggregate
// shape feed the planner too, so a planner change to the GROUPed form is only
// caught if this mirror has the GROUP BY and the aggregates. If a call site
// changes shape, this mirror has to change with it.
func selfUsePlanQueries() map[string]string {
	ownerWhere := `u.fed_direction != '' AND u.fed_peer_id IS NULL AND ` + servedOwnerU + ` IS NOT NULL AND u.ts >= ?
			AND (u.user_id IS NULL OR u.user_id != ` + servedOwnerU + `)
			AND ` + servedBackendLocalU + `
			AND ` + spokeSelfUseWhereU
	return map[string]string{
		// pass 5 (spoke incoming): usage_log alone, so it isolates the predicate.
		"incoming pass": `SELECT COALESCE(u.fed_conn_id, 0), ` + fedCountAggs + `
			FROM usage_log u WHERE u.fed_direction = 'served' AND (u.user_id IS NULL OR u.user_id = 0) AND u.ts >= ?
				AND ` + spokeSelfUseWhereU + ` GROUP BY COALESCE(u.fed_conn_id, 0)`,
		// pass 2 (hub-owner): the predicate on top of the pass's own joins.
		"hub-owner pass": `SELECT ` + servedOwnerU + `, COALESCE(us.username,'(deleted user)'), ` + fedCountAggs + `
			FROM usage_log u
			LEFT JOIN model_identity mi ON mi.uid = u.model_uid
			LEFT JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
			LEFT JOIN backends b ON b.id = m.backend_id
			LEFT JOIN users us ON us.id = ` + servedOwnerU + `
			WHERE ` + ownerWhere + `
			GROUP BY ` + servedOwnerU + `, us.username`,
	}
}

// TestSpokeSelfUsePlanSeeksModelsPK is the regression pin: neither query that
// uses the predicate may scan `models`, and both must seek it by rowid.
func TestSpokeSelfUsePlanSeeksModelsPK(t *testing.T) {
	d := migratedForPlan(t)
	for name, query := range selfUsePlanQueries() {
		plan := planDetail(t, d, query)
		joined := strings.Join(plan, "\n")

		// A per-row catalog walk: `SCAN m_self` (aliased) or `SCAN models`
		// (if the alias ever goes away). Either one is the #178 defect.
		for _, bad := range []string{"SCAN m_self", "SCAN models"} {
			if strings.Contains(joined, bad) {
				t.Errorf("%s: the plan walks the whole models table per usage row (%q) — "+
					"resolve the serving model with scalar subqueries so the planner can seek "+
					"the PK (#178). Plan:\n%s", name, bad, joined)
			}
		}
		// The shape that replaces it: a rowid seek on the same alias.
		if !strings.Contains(joined, "SEARCH m_self USING INTEGER PRIMARY KEY") {
			t.Errorf("%s: the plan does not seek models by primary key — expected "+
				"`SEARCH m_self USING INTEGER PRIMARY KEY`. Plan:\n%s", name, joined)
		}
	}
}

// spokeSelfUseSource returns the store package's non-test Go source concatenated
// (so the pins watch the whole package, not one file whose name happens to be
// right today) plus the name of the file that DECLARES spokeSelfUseWhereU. A
// const that moves to a file of its own is a legitimate refactor and must not
// surface as `open fedstats.go: no such file or directory`; a const that
// disappears is the invariant breaking, and that is what the failure says.
func spokeSelfUseSource(t *testing.T) (string, string) {
	t.Helper()
	const decl = "const spokeSelfUseWhereU = `"
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list the package's source files: %v", err)
	}
	var (
		text     strings.Builder
		declFile string
	)
	for _, name := range files {
		// The pins themselves name the const and quote its SQL, so only
		// production source can be the single copy they count.
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(src), decl) {
			if declFile != "" {
				t.Fatalf("spokeSelfUseWhereU is declared in both %s and %s — the #178 rule is ONE "+
					"shared predicate that both folds interpolate", declFile, name)
			}
			declFile = name
		}
		text.Write(src)
		text.WriteByte('\n')
	}
	if declFile == "" {
		t.Fatal("no non-test file in this package declares `const spokeSelfUseWhereU` — the #178 " +
			"invariant is that the spoke self-use predicate exists exactly once in the store package " +
			"and BOTH folds of the hub-owner/incoming pair interpolate that one const. If it moved out " +
			"of internal/store, this pin moves with it; deleting it re-opens the defect.")
	}
	return text.String(), declFile
}

// TestSpokeSelfUsePredicateIsOneScalarConst pins the two laws the plan pin
// cannot see: the predicate exists exactly ONCE (both folds of the pair read
// the same const, so they cannot drift), and it is the SCALAR shape — no joins
// inside the second EXISTS.
func TestSpokeSelfUsePredicateIsOneScalarConst(t *testing.T) {
	text, declFile := spokeSelfUseSource(t)

	// Both folds (the hub-owner pass and the incoming pass) must INTERPOLATE the
	// const. Counting the bare name would be satisfied by the prose that explains
	// it, and a fold that dropped the predicate or hand-copied it would still pass;
	// the Go concatenation operator in front of the name is only there if the fold
	// really reads the shared const.
	if n := strings.Count(text, "+ spokeSelfUseWhereU"); n != 2 {
		t.Errorf("`+ spokeSelfUseWhereU` is interpolated %d times in the store package's non-test "+
			"source (const declared in %s), want 2 — the hub-owner pass and the incoming pass each "+
			"once. One shared predicate is the rule: a fold that drops it or copies it is how the "+
			"pair drifts apart (#178)", n, declFile)
	}
	// The raw text may not be hand-copied anywhere: the const is the only copy.
	// (The marker is the const's own `EXISTS (SELECT 1 FROM ...` opener — the
	// comment block quotes the join form it replaced, so a looser marker would
	// match the warning as well as the code.)
	if n := strings.Count(text, "EXISTS (SELECT 1 FROM models m_self"); n != 1 {
		t.Errorf("`EXISTS (SELECT 1 FROM models m_self` appears %d times in the store package's "+
			"non-test source, want 1 (the const definition) — a hand-copied variant is how the "+
			"two folds drift apart", n)
	}

	// The const body itself: scalar subqueries, no joins.
	start := strings.Index(text, "const spokeSelfUseWhereU = `")
	if start < 0 {
		t.Fatal("spokeSelfUseWhereU const not found")
	}
	body := text[start:]
	if end := strings.Index(body[len("const spokeSelfUseWhereU = `"):], "`"); end >= 0 {
		body = body[:len("const spokeSelfUseWhereU = `")+end]
	}
	if strings.Contains(body, "LEFT JOIN") {
		t.Error("spokeSelfUseWhereU contains a LEFT JOIN — the join form is the #178 " +
			"defect: the planner cannot seek models' PK through a LEFT-joined COALESCE")
	}
	for _, want := range []string{"model_identity mi_self", "backends b_self", "u.served_owner_user_id"} {
		if !strings.Contains(body, want) {
			t.Errorf("spokeSelfUseWhereU lost %q — the identity lookup, the backend lookup "+
				"and the #173 stamp fallback are all load-bearing", want)
		}
	}
}
