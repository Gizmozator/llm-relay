// Ticket #213: #192's window-row guard bounded the reconstruction it fronts
// but not its own COUNT(*), so a ledger past the cap paid a full covering-index
// walk of the retained window on every drawer load and then got the 400: the
// guard's scan was the whole cost of the refused request. The counted subquery
// is now capped one row past the bound, which changes the cost and must not
// change a single verdict.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// ------------------------------------------------- 4: the guard's own cost

// fedPerf213SeedWindow inserts n plain rows spread over one day.
func fedPerf213SeedWindow(t *testing.T, d *sql.DB, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		fedPerf192Seed(t, d, fmt.Sprintf("2026-11-28T%02d:%02d:00Z", i/60, i%60))
	}
}

// The counted subquery must stop at the cap (#213): the guard only ever asks
// "more than maxRows?", so a count that keeps walking the window past the
// answer is the cost this fix exists to remove. With 3×cap rows in the window
// the bounded count returns cap+1 and nothing more; an unbounded COUNT(*)
// returns 3×cap and has already read every index entry in the window to say it.
func TestFedPerfWindowGuardCountStopsEarly(t *testing.T) {
	d, _ := fedPerf192Open(t)
	const since = "2026-11-28T00:00:00Z"
	const until = "2026-11-29T00:00:00Z"
	const bound = 5
	fedPerf213SeedWindow(t, d, 3*bound)

	q, args := fedPerfWindowGuardSQL(since, until, bound)
	var got int64
	if err := d.QueryRow(q, args...).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != bound+1 {
		t.Errorf("guard count = %d, want %d — the counted subquery is not bounded, so a window already "+
			"known to be too wide still costs a full scan of itself before the 400 (SQL: %s %v)",
			got, bound+1, q, args)
	}

	// Below the cap the count is still exact: the bound truncates the work,
	// never an answer the guard would have acted on differently.
	q, args = fedPerfWindowGuardSQL(since, until, 3*bound)
	if err := d.QueryRow(q, args...).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 3*bound {
		t.Errorf("guard count under the cap = %d, want %d — the bound must truncate work, not the count", got, 3*bound)
	}
}

// No window's verdict may change: for every cap around the row count, FedPerf
// refuses exactly when the true window count exceeds the cap — the same rule
// the uncapped count implemented, at a fraction of the cost.
func TestFedPerfWindowGuardVerdictUnchanged(t *testing.T) {
	d, _ := fedPerf192Open(t)
	const since = "2026-11-28T00:00:00Z"
	const until = "2026-11-29T00:00:00Z"
	const rows = 9
	fedPerf213SeedWindow(t, d, rows)

	var trueCount int64
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE ts >= ? AND ts < ?`, since, until).Scan(&trueCount); err != nil {
		t.Fatal(err)
	}
	if trueCount != rows {
		t.Fatalf("fixture = %d rows, want %d", trueCount, rows)
	}

	old := fedPerfMaxWindowRows
	defer func() { fedPerfMaxWindowRows = old }()
	for cap := int64(0); cap <= rows+1; cap++ {
		fedPerfMaxWindowRows = int(cap)
		_, err := FedPerf(context.Background(), d, since, until, 60)
		refused := errors.Is(err, ErrFedPerfWindow)
		want := trueCount > cap
		if err != nil && !refused {
			t.Fatalf("cap %d: %v", cap, err)
		}
		if refused != want {
			t.Errorf("cap %d: refused = %v, want %v (window holds %d rows)", cap, refused, want, trueCount)
		}
	}
}

// The guard still counts through idx_usage_ts and never through 0048's partial
// overlay: a bounded subquery that lured the count onto the overlay would
// exclude the fed rows and start lying. (internal/db pins the same thing
// against the real migration set; this is the store-side copy of the plan.)
func TestFedPerfWindowGuardPlanStaysIndexOnly(t *testing.T) {
	d, _ := fedPerf192Open(t)
	fedPerf213SeedWindow(t, d, 3)
	q, args := fedPerfWindowGuardSQL("2026-11-28T00:00:00Z", "2026-11-29T00:00:00Z", 1_000_000)
	rows, err := d.Query("EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	got := plan.String()
	if !strings.Contains(got, "idx_usage_ts") {
		t.Errorf("the guard no longer counts through idx_usage_ts:\n%s", got)
	}
	if strings.Contains(got, "idx_usage_local_ts_lat") {
		t.Errorf("the guard picked the partial overlay index, which excludes rows it must count:\n%s", got)
	}
	if !strings.Contains(got, "subquery") {
		t.Errorf("the guard no longer counts a bounded subquery, so its scan cannot stop early (#213):\n%s", got)
	}
}
