// The bucket-cap contract of the spoke's "Served to hub users" read (#185).
//
// `fed_user` is a HUB-SUPPLIED string, not a local id: nothing on this box
// bounds how many distinct identities a peer can stamp onto served rows, so
// this was the one client-influenced grouping dimension with no cap. The
// convention it joins is `usageGroups`' (scan2 #74) and `FedUserSpend`'s
// (#146): read one row past the cap, materialize at most `usageGroupCap`, and
// say honestly that the list is short.
//
// Severity is bounded in practice — the number of buckets is the hub's user
// count and the hub is a semi-trusted peer — so this is the convention being
// made uniform, not a live slowdown.
//
// The cap is a `var` for exactly these tests (the same shape as
// fedspend_cap_internal_test.go): the real bound is 10 000 hub identities, which
// no unit test at this layer wants to insert. The end-to-end test in internal/api
// does build it once, at the real bound — that is the only way to show the store's
// verdict surviving the handler.
package store

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"llm-relay/internal/db"
)

// servedAs writes one served row for one hub-stamped identity.
func servedAs(t *testing.T, d *sql.DB, fedUser string, prompt int64) {
	t.Helper()
	if err := InsertUsage(d, &UsageEvent{
		TS: "2026-11-28T12:00:00Z", Endpoint: "chat", Status: 200,
		FedDirection: "served", FedUser: fedUser, Prompt: prompt, CostTotal: prompt,
	}); err != nil {
		t.Fatal(err)
	}
}

// shrinkCap sets the bucket cap for one test and puts it back.
func shrinkCap(t *testing.T, n int) {
	t.Helper()
	old := usageGroupCap
	usageGroupCap = n
	t.Cleanup(func() { usageGroupCap = old })
}

// Under the cap the read is untouched: every bucket, exact per-bucket counts,
// and truncated=false (the flag must not become "always true").
func TestFedServedBySourceUnderCap(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-under-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shrinkCap(t, 3)

	servedAs(t, d, "hub-alice", 10)
	servedAs(t, d, "hub-alice", 1)
	servedAs(t, d, "hub-bob", 4)
	// A consumed row for the same identity must not join the served view.
	if err := InsertUsage(d, &UsageEvent{TS: "2026-11-28T12:00:00Z", Endpoint: "chat",
		Status: 200, FedDirection: "consumed", FedUser: "hub-alice", Prompt: 100}); err != nil {
		t.Fatal(err)
	}

	rows, truncated, err := FedServedBySource(context.Background(), d, "2026-01-01T00:00:00Z", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Errorf("truncated = true with 2 buckets under a cap of 3")
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2: %+v", len(rows), rows)
	}
	if rows[0].FedUser != "hub-alice" || rows[0].Counts.Requests != 2 || rows[0].Counts.Prompt != 11 ||
		rows[1].FedUser != "hub-bob" {
		t.Errorf("rows = %+v, want hub-alice (2 req / 11 prompt) then hub-bob", rows)
	}
}

// EXACTLY AT THE CAP — the boundary the flag is decided on, and the one every
// other test here misses: under-cap sits below it (2 of 3) and over-cap is past
// it (5 of 3), so a read that lands ON the cap is the only thing that can see an
// off-by-one in either direction. The plausible "simplify the flag" edit
//
//	return out, truncated || len(out) == usageGroupCap, rows.Err()
//
// passes every other test in this file and the statement pins too, and it makes a
// spoke with exactly 10 000 hub identities render "this list is incomplete" over
// a list that is complete. The note is the panel's only warning, so a note that
// fires when nothing was dropped trains an operator to ignore the one that is
// true.
func TestFedServedBySourceExactlyAtCap(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-exactly-at-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	names := []string{"hub-alice", "hub-bob", "hub-carl"}
	shrinkCap(t, len(names)) // the cap and the identity count are the same number, on purpose
	for _, n := range names {
		servedAs(t, d, n, 5)
	}

	rows, truncated, err := FedServedBySource(context.Background(), d, "2026-01-01T00:00:00Z", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(names) {
		t.Fatalf("rows = %d, want exactly the cap (%d) — a full read must not lose its last bucket: %+v",
			len(rows), len(names), rows)
	}
	if truncated {
		t.Errorf("truncated = true with exactly %d identities at a cap of %d — nothing was dropped, so the "+
			"panel would show its incomplete-list note over a complete list (#185)", len(names), len(names))
	}
	for i, w := range names {
		if rows[i].FedUser != w {
			t.Errorf("rows[%d] = %q, want %q — the identity at the end of the cap is inside it", i, rows[i].FedUser, w)
		}
	}
}

// Past the cap: exactly `usageGroupCap` rows, truncated=true, and no error —
// and the rows that ARE returned stay complete. The LIMIT cuts whole buckets,
// never part of one, so a listed identity is never an under-count.
func TestFedServedBySourceOverCap(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-over-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shrinkCap(t, 3)

	// Five identities, inserted in an order that is neither alphabetical nor
	// by size, so a missing ORDER BY cannot pass by luck.
	for _, u := range []struct {
		name   string
		prompt int64
	}{{"hub-zoe", 50}, {"hub-bob", 2}, {"hub-carl", 7}, {"hub-alice", 1}, {"hub-dave", 9}} {
		servedAs(t, d, u.name, u.prompt)
		servedAs(t, d, u.name, u.prompt) // two rows each: every bucket sums 2
	}

	rows, truncated, err := FedServedBySource(context.Background(), d, "2026-01-01T00:00:00Z", "", "")
	if err != nil {
		t.Fatalf("the cap must not fail the read (the panel still needs the rows it can show): %v", err)
	}
	if !truncated {
		t.Errorf("truncated = false, want true past a cap of 3 (5 hub identities) — a silent " +
			"short list is the under-report this ticket is about")
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want exactly the cap (3): %+v", len(rows), rows)
	}
	want := []string{"hub-alice", "hub-bob", "hub-carl"}
	for i, w := range want {
		if rows[i].FedUser != w {
			t.Errorf("rows[%d] = %q, want %q — the capped list must be the deterministic "+
				"alphabetical prefix, not an arbitrary subset", i, rows[i].FedUser, w)
		}
		if rows[i].Counts.Requests != 2 {
			t.Errorf("rows[%d] (%s) requests = %d, want 2 — a listed bucket must stay complete",
				i, w, rows[i].Counts.Requests)
		}
	}
}

// The cap is only meaningful if the cut is reproducible: the same rows must
// come back in the same order every time, and the set must be the alphabetical
// prefix (an arbitrary LIMIT subset would look stable and not be).
func TestFedServedBySourceCapOrderIsDeterministic(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-cap-order.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shrinkCap(t, 3)

	names := []string{"hub-mall", "hub-alice", "hub-tom", "hub-bob", "hub-zoe", "hub-carl"}
	for i, n := range names {
		for j := 0; j <= i; j++ { // distinct sizes: no tie to hide behind
			servedAs(t, d, n, int64(i+1))
		}
	}

	var first []string
	for pass := 0; pass < 3; pass++ {
		rows, truncated, err := FedServedBySource(context.Background(), d, "2026-01-01T00:00:00Z", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if !truncated {
			t.Fatalf("pass %d: truncated = false with 6 identities under a cap of 3", pass)
		}
		var got []string
		for _, r := range rows {
			got = append(got, r.FedUser)
		}
		if pass == 0 {
			first = got
			continue
		}
		if len(got) != len(first) {
			t.Fatalf("pass %d returned %d rows, pass 0 returned %d", pass, len(got), len(first))
		}
		for i := range first {
			if got[i] != first[i] {
				t.Fatalf("pass %d order = %v, pass 0 order = %v — the cut is not reproducible",
					pass, got, first)
			}
		}
	}
	want := []string{"hub-alice", "hub-bob", "hub-carl"}
	for i, w := range want {
		if first[i] != w {
			t.Errorf("prefix[%d] = %q, want %q", i, first[i], w)
		}
	}
}

// A read scoped to one identity is one bucket: it cannot be truncated, and the
// cap must not hide an identity that sits beyond the unscoped cut.
func TestFedServedBySourceScopedReadNeverTruncates(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-scoped-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	shrinkCap(t, 2)

	for _, n := range []string{"hub-alice", "hub-bob", "hub-carl"} {
		servedAs(t, d, n, 5)
	}

	// hub-carl is beyond the unscoped cut (cap 2 → alice, bob) but a scoped
	// read must still find it: the cap bounds the LIST, not who exists.
	rows, truncated, err := FedServedBySource(context.Background(), d, "2026-01-01T00:00:00Z", "", "hub-carl")
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Errorf("truncated = true for a read scoped to one identity")
	}
	if len(rows) != 1 || rows[0].FedUser != "hub-carl" {
		t.Errorf("scoped read = %+v, want hub-carl — the cap must not hide a scoped identity", rows)
	}

	// An identity with no rows: empty, and not truncated.
	rows, truncated, err = FedServedBySource(context.Background(), d, "2026-01-01T00:00:00Z", "", "hub-zoe")
	if err != nil {
		t.Fatal(err)
	}
	if truncated || len(rows) != 0 {
		t.Errorf("scoped read of an unused identity = %d rows, truncated=%v, want 0/false",
			len(rows), truncated)
	}
}

// goFuncBody returns one top-level function's source from fedstats.go: from its
// signature to the next top-level `func`, with whole-line `//` comments dropped.
//
// Both halves of that window are load-bearing, and both were measured on the
// first version of this pin:
//
//   - the window has to END at the function. A fixed byte budget ran ~1.3 kB past
//     the closing brace, into the next function's doc comments, so a clause that
//     only exists in prose satisfied the pin — and a refactor that moved the query
//     a screen further down turned it red for no reason;
//   - comments inside the function have to go. A `// GROUP BY fed_user ORDER BY
//     fed_user LIMIT ?` line made the pin pass while the query had neither.
//
// What is left is the code the function runs, and nothing else.
func goFuncBody(t *testing.T, src, name string) string {
	t.Helper()
	i := strings.Index(src, "\nfunc "+name+"(")
	if i < 0 {
		t.Fatalf("func %s not found in fedstats.go — the shape pin has nothing to check", name)
	}
	body := src[i:]
	if j := strings.Index(body[1:], "\nfunc "); j >= 0 {
		body = body[:j+1]
	}
	return stripGoLineComments(body)
}

// stripGoLineComments drops whole-line `//` comments from Go source, leaving the
// code that runs. Shared with sliceGo in fairnessdoc176_internal_test.go, which
// pins SQL shapes the same way and needs the same guarantee: prose inside the
// sliced region must not be able to satisfy a shape pin, and a comment that merely
// quotes a form must not be able to trip one either.
func stripGoLineComments(src string) string {
	var kept []string
	for _, line := range strings.Split(src, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "//") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// explainOpcodeCount compiles query and counts how often SQLite's program uses
// `op`. EXPLAIN does not run the statement, so this reads the plan of the
// statement the driver is handed rather than a transcription of it.
func explainOpcodeCount(t *testing.T, d *sql.DB, op, query string, args ...any) int {
	t.Helper()
	rows, err := d.Query("EXPLAIN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	idx := -1
	for i, c := range cols {
		if c == "opcode" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("EXPLAIN has no opcode column (got %v) — this pin cannot read SQLite's program", cols)
	}
	n := 0
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		var s string
		switch v := vals[idx].(type) {
		case string:
			s = v
		case []byte:
			s = string(v)
		}
		if s == op {
			n++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return n
}

// The LIMIT half of the cap, pinned by the statement SQLite actually compiles
// rather than by its text (#185).
//
// Dropping `LIMIT ?` changes nothing a fixture can see: the Go loop stops
// materializing at the cap either way, so the caller gets the same slice and the
// only difference is that the statement is unbounded again — which is the thing
// the ticket was about. A text pin can hold that line, but a text pin can also be
// satisfied by a comment, a rename, or a clause that drifted below the window.
// This cannot: SQLite compiles a row limit into a DecrJumpZero (decrement the row
// counter, jump when it reaches zero) and compiles no limit into none, so the
// count says whether the executed statement is bounded.
//
// The self-check is what keeps it honest: every shape is also compiled with its
// LIMIT cut out, and if THAT still reported a counter the count would be telling
// us something other than the limit — so an engine whose opcodes differ fails
// here loudly instead of passing for nothing.
func TestFedServedBySourceExecutedStatementIsCapped(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedserved-statement-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// The read must run the statement the builder assembles: pinning the builder
	// while the read built its own query somewhere else would prove nothing.
	src, err := os.ReadFile("fedstats.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(goFuncBody(t, string(src), "FedServedBySource"), "fedServedBySourceQuery(") {
		t.Fatal("FedServedBySource no longer builds its query with fedServedBySourceQuery — the statement " +
			"pinned here is not the statement the read runs (#185)")
	}

	for _, c := range []struct{ name, until, fedUser string }{
		{"unscoped", "", ""},
		{"closed window", "2026-12-01T00:00:00Z", ""},
		{"scoped to one identity", "", "hub-alice"},
	} {
		q, args := fedServedBySourceQuery("2026-01-01T00:00:00Z", c.until, c.fedUser)
		if n := explainOpcodeCount(t, d, "DecrJumpZero", q, args...); n < 1 {
			t.Errorf("%s: the statement the read compiles has no row counter (DecrJumpZero ×%d) — the LIMIT is "+
				"gone. Every other store test still passes without it: the Go loop bounds the SLICE, only the "+
				"statement is unbounded again (#185)", c.name, n)
		}
		uncapped := strings.Replace(q, " LIMIT ?", "", 1)
		if uncapped == q {
			t.Fatalf("%s: the assembled statement has no `LIMIT ?` to remove — this pin cannot discriminate", c.name)
		}
		if n := explainOpcodeCount(t, d, "DecrJumpZero", uncapped, args[:len(args)-1]...); n != 0 {
			t.Errorf("%s: a statement with no LIMIT reports %d DecrJumpZero on this SQLite build, so the count says "+
				"nothing about the cap here and this pin must not be trusted (#185)", c.name, n)
		}
	}
}

// The ORDER BY half stays a text pin, because nothing else can see it: SQL makes
// no promise about the order GROUP BY emits, SQLite happens to emit groups in key
// order today, and so a dropped `ORDER BY fed_user` answers correctly on every
// fixture this repo can build — only the statement's shape shows it was there.
// (The LIMIT half moved up to the compiled-statement pin, which has a real
// substitute; this one has none.)
//
// This is a SHAPE pin, not a correctness check, and it carries one deliberate
// false positive: `ORDER BY 1` means exactly the same thing here (column 1 is
// fed_user) and fails it. That is the price of pinning group-then-order-by-the-
// same-key as ONE string instead of three independent contains-checks a
// half-finished edit can satisfy. If this ever fires on a rewrite you can show is
// equivalent, update the pin on purpose — do not read it as a caught bug.
func TestFedServedBySourceQueryIsOrderedAndCapped(t *testing.T) {
	src, err := os.ReadFile("fedstats.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	q := goFuncBody(t, s, "fedServedBySourceQuery")
	// Group, then order by the SAME key, as one clause: splitting these two is
	// what makes a capped read meaningless.
	if !strings.Contains(q, "GROUP BY fed_user ORDER BY fed_user") {
		t.Error("the read must group and order by the same key in one clause — a LIMIT without the " +
			"ORDER BY is an arbitrary subset that looks stable (#185)")
	}
	if !strings.Contains(q, "append(args, usageGroupCap+1)") {
		t.Error("the bound must be usageGroupCap+1: the extra probe row is the ONLY way truncation is " +
			"detectable, and the flag is the panel's only warning (#185). A +2 reads one more row and every " +
			"test still passes — the loop stops at the cap either way.")
	}
	body := goFuncBody(t, s, "FedServedBySource")
	if !strings.Contains(body, "if len(out) == usageGroupCap {") || !strings.Contains(body, "truncated = true") {
		t.Error("the materialization loop must stop AT the cap and set truncated — " +
			"the SQL bound alone does not bound the slice the caller gets (#185)")
	}
}
