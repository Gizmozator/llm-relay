// Store-level tests for the per-request History queries (ticket #27):
// filter composition, paging bounds, user scoping and the export stream.
package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// historyDB seeds two users and five rows spread across user/key/model/
// session/time so every History filter has a discriminating row.
// Returns the db and the two user ids (alice, bob).
func historyDB(t *testing.T) (d *sql.DB, aliceID, bobID int64) {
	t.Helper()
	raw, err := db.Open(t.TempDir() + "/history.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(raw); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })

	alice, err := store.CreateUser(raw, "alice", "", "hash-a", "user")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(raw, "bob", "", "hash-b", "user")
	if err != nil {
		t.Fatal(err)
	}
	seed := func(ts string, uid, keyID int64, model, session string) {
		if err := store.InsertUsage(raw, &store.UsageEvent{
			TS: ts, UserID: uid, KeyID: keyID, Endpoint: "chat",
			ModelRequ: model, SessionID: session,
			Prompt: 10, Completion: 5, CostTotal: 7, Status: 200,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("2026-11-20T10:00:00Z", alice.ID, 11, "m1", "sess-a1")
	seed("2026-11-21T10:00:00Z", alice.ID, 11, "m1", "sess-a1")
	seed("2026-11-22T10:00:00Z", alice.ID, 12, "m2", "sess-a2")
	seed("2026-11-23T10:00:00Z", bob.ID, 21, "m1", "sess-b1")
	seed("2026-11-24T10:00:00Z", bob.ID, 21, "m3", "")
	return raw, alice.ID, bob.ID
}

func TestUsageRequestsFiltersCompose(t *testing.T) {
	d, aliceID, _ := historyDB(t)

	count := func(f *store.UsageFilter) int64 {
		t.Helper()
		total, rows, err := store.UsageRequests(context.Background(), d, f, 1, 100)
		if err != nil {
			t.Fatal(err)
		}
		if total != int64(len(rows)) {
			t.Fatalf("total %d != rows %d (page 1/100 must cover the set)", total, len(rows))
		}
		return total
	}

	all := func() *store.UsageFilter { return &store.UsageFilter{AllUsers: true} }
	if got := count(all()); got != 5 {
		t.Errorf("all users = %d, want 5", got)
	}
	if got := count(&store.UsageFilter{UserID: aliceID}); got != 3 {
		t.Errorf("alice = %d, want 3", got)
	}
	if got := count(&store.UsageFilter{AllUsers: true, KeyID: 11}); got != 2 {
		t.Errorf("key 11 = %d, want 2", got)
	}
	if got := count(&store.UsageFilter{AllUsers: true, Model: "m1"}); got != 3 {
		t.Errorf("model m1 = %d, want 3", got)
	}
	if got := count(&store.UsageFilter{AllUsers: true, Session: "sess-a1"}); got != 2 {
		t.Errorf("session sess-a1 = %d, want 2", got)
	}
	// A session that matches no row (and the NULL-session row must not
	// sneak in through a NULL comparison).
	if got := count(&store.UsageFilter{AllUsers: true, Session: "nope"}); got != 0 {
		t.Errorf("session nope = %d, want 0", got)
	}
	// Time window: inclusive both ends, day bounds.
	if got := count(&store.UsageFilter{AllUsers: true, From: "2026-11-21", To: "2026-11-22"}); got != 2 {
		t.Errorf("window 21..22 = %d, want 2", got)
	}
	// Filters compose with AND: alice + m1 + from the 21st → one row.
	if got := count(&store.UsageFilter{UserID: aliceID, Model: "m1", From: "2026-11-21"}); got != 1 {
		t.Errorf("alice+m1+from21 = %d, want 1", got)
	}
	// Contradiction: alice's key with bob's model → nothing.
	if got := count(&store.UsageFilter{UserID: aliceID, KeyID: 21}); got != 0 {
		t.Errorf("alice+key21 = %d, want 0", got)
	}
}

func TestUsageRequestsScoping(t *testing.T) {
	d, aliceID, bobID := historyDB(t)

	// A zero user scope without AllUsers is refused — the forgotten-scope
	// footgun guard must cover the History query too.
	if _, _, err := store.UsageRequests(context.Background(), d, &store.UsageFilter{}, 1, 10); err == nil {
		t.Error("zero scope without AllUsers: want error, got nil")
	}
	if _, err := store.CountUsageRequests(context.Background(), d, &store.UsageFilter{}); err == nil {
		t.Error("CountUsageRequests zero scope: want error, got nil")
	}
	if _, err := store.StreamUsageRequests(context.Background(), d, &store.UsageFilter{}, 10, func(*store.UsageRow) error { return nil }); err == nil {
		t.Error("StreamUsageRequests zero scope: want error, got nil")
	}

	// UserID scopes to exactly that user's rows.
	total, rows, err := store.UsageRequests(context.Background(), d, &store.UsageFilter{UserID: bobID}, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("bob = %d/%d, want 2/2", total, len(rows))
	}
	for _, r := range rows {
		if r.Username != "bob" {
			t.Errorf("bob query returned user %q", r.Username)
		}
	}
	_, rows, err = store.UsageRequests(context.Background(), d, &store.UsageFilter{UserID: aliceID}, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Username != "alice" {
			t.Errorf("alice query returned user %q", r.Username)
		}
	}
}

func TestUsageRequestsPaging(t *testing.T) {
	d, _, _ := historyDB(t)

	// Newest first, page size 2: 5 rows over 3 pages, then empty.
	wantTS := [][]string{
		{"2026-11-24T10:00:00Z", "2026-11-23T10:00:00Z"},
		{"2026-11-22T10:00:00Z", "2026-11-21T10:00:00Z"},
		{"2026-11-20T10:00:00Z"},
	}
	for page := 1; page <= 3; page++ {
		total, rows, err := store.UsageRequests(context.Background(), d, &store.UsageFilter{AllUsers: true}, page, 2)
		if err != nil {
			t.Fatal(err)
		}
		if total != 5 {
			t.Fatalf("page %d total = %d, want 5", page, total)
		}
		if len(rows) != len(wantTS[page-1]) {
			t.Fatalf("page %d rows = %d, want %d", page, len(rows), len(wantTS[page-1]))
		}
		for i, want := range wantTS[page-1] {
			if rows[i].TS != want {
				t.Errorf("page %d row %d ts = %s, want %s", page, i, rows[i].TS, want)
			}
		}
	}
	// Past the end: honest total, empty page.
	total, rows, err := store.UsageRequests(context.Background(), d, &store.UsageFilter{AllUsers: true}, 9, 2)
	if err != nil {
		t.Fatal(err)
	}
	if total != 5 || len(rows) != 0 {
		t.Errorf("page 9 = %d/%d, want 5/0", total, len(rows))
	}
	// page < 1 reads as page 1.
	_, rows, err = store.UsageRequests(context.Background(), d, &store.UsageFilter{AllUsers: true}, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].TS != "2026-11-24T10:00:00Z" {
		t.Errorf("page 0 = %+v, want page 1", rows)
	}
}

func TestUsageRequestsPageSizeDefaultAndCap(t *testing.T) {
	d, aliceID, _ := historyDB(t)
	// Bulk-fill alice to 600 rows (one statement: a recursive CTE; alice
	// already holds 3 of the 5 seeded rows).
	// NOTE: these rows carry a raw key id and no key_name, so they read
	// "(deleted key)" (0041). Fine for paging/cap counts — do NOT reuse them for
	// a key-name assertion; seed a named row via the helper above instead.
	_, err := d.Exec(`INSERT INTO usage_log (ts, user_id, api_key_id, endpoint, model_requested, status_code)
		WITH RECURSIVE cnt(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM cnt WHERE x < 597)
		SELECT '2026-11-25T10:00:00Z', ?, 11, 'chat', 'bulk', 200 FROM cnt`, aliceID)
	if err != nil {
		t.Fatal(err)
	}

	// Default page size (pageSize < 1 → RequestsDefaultPageSize = 100).
	total, rows, err := store.UsageRequests(context.Background(), d, &store.UsageFilter{UserID: aliceID}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 600 {
		t.Fatalf("total = %d, want 600", total)
	}
	if len(rows) != store.RequestsDefaultPageSize {
		t.Errorf("default page = %d rows, want %d", len(rows), store.RequestsDefaultPageSize)
	}
	// Oversized request is clamped to the explicit cap, not honored raw.
	_, rows, err = store.UsageRequests(context.Background(), d, &store.UsageFilter{UserID: aliceID}, 1, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != store.RequestsMaxPageSize {
		t.Errorf("oversized page = %d rows, want cap %d", len(rows), store.RequestsMaxPageSize)
	}
}

func TestStreamUsageRequests(t *testing.T) {
	d, _, _ := historyDB(t)

	// Limit below the total: exactly limit rows streamed, newest first,
	// and the caller can see truncation via total > streamed.
	var seen []string
	streamed, err := store.StreamUsageRequests(context.Background(), d, &store.UsageFilter{AllUsers: true}, 2, func(r *store.UsageRow) error {
		seen = append(seen, r.TS)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if streamed != 2 || len(seen) != 2 {
		t.Fatalf("streamed = %d, want 2", streamed)
	}
	if seen[0] != "2026-11-24T10:00:00Z" || seen[1] != "2026-11-23T10:00:00Z" {
		t.Errorf("stream order = %v, want newest first", seen)
	}
	total, err := store.CountUsageRequests(context.Background(), d, &store.UsageFilter{AllUsers: true})
	if err != nil {
		t.Fatal(err)
	}
	if !(int64(streamed) < total) {
		t.Errorf("truncation signal: streamed %d, total %d — want streamed < total", streamed, total)
	}

	// No cap (limit <= 0): every row.
	n, err := store.StreamUsageRequests(context.Background(), d, &store.UsageFilter{AllUsers: true}, 0, func(*store.UsageRow) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if n != int(total) {
		t.Errorf("uncapped stream = %d, want %d", n, total)
	}

	// A failing consumer stops the stream and surfaces its error.
	boom := errors.New("boom")
	_, err = store.StreamUsageRequests(context.Background(), d, &store.UsageFilter{AllUsers: true}, 0, func(*store.UsageRow) error {
		return boom
	})
	if !errors.Is(err, boom) {
		t.Errorf("consumer error = %v, want boom", err)
	}
}

// The export runs the stream on the request context: a client that hangs
// up must abort the scan instead of streaming every row into a dead socket
// (the SQLite pool is 4 connections — a stalled export starves the relay).
func TestStreamUsageRequestsContextCancel(t *testing.T) {
	d, _, _ := historyDB(t)

	// Cancelled before the query: nothing runs.
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	if n, err := store.StreamUsageRequests(dead, d, &store.UsageFilter{AllUsers: true}, 0,
		func(*store.UsageRow) error { t.Error("fn ran with a dead context"); return nil }); !errors.Is(err, context.Canceled) || n != 0 {
		t.Errorf("dead context: streamed %d, err %v; want 0/context.Canceled", n, err)
	}
	if _, err := store.CountUsageRequests(dead, d, &store.UsageFilter{AllUsers: true}); !errors.Is(err, context.Canceled) {
		t.Errorf("dead context count: err %v, want context.Canceled", err)
	}

	// Cancelled mid-stream (the consumer hangs up after the first row):
	// the loop stops early and surfaces the cancellation.
	ctx, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	n, err := store.StreamUsageRequests(ctx, d, &store.UsageFilter{AllUsers: true}, 0,
		func(*store.UsageRow) error {
			cancel2()
			return nil
		})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("mid-stream cancel: err %v, want context.Canceled", err)
	}
	if n >= 5 {
		t.Errorf("mid-stream cancel: streamed %d, want the loop to stop before all 5 rows", n)
	}
}
