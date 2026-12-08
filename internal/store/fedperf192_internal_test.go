// Guard tests for the fed-perf window-row cap (ticket #192). These are
// in-package because the bound is a var the tests shrink, exactly like the
// fed-leg row guard above them.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
)

// fedPerf192Open returns a migrated database and its first user's id.
func fedPerf192Open(t *testing.T) (*sql.DB, int64) {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/fedperf192.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	hash, _ := auth.HashPassword("pass1234")
	owner, err := CreateUser(d, "owner", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	return d, owner.ID
}

// fedPerf192Seed inserts one plain (non-fed) usage row at ts.
func fedPerf192Seed(t *testing.T, d *sql.DB, ts string) {
	t.Helper()
	if err := InsertUsage(d, &UsageEvent{
		TS: ts, Endpoint: "chat", LatencyMS: 10, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
}

// The cap counts the WINDOW, not the table: rows before `since` and at/after
// `until` are free, a window sitting exactly on the bound passes, and one row
// more refuses. The `>=` / `<` boundary is the whole test — widen either bound
// by one row and the "exactly at the cap" case starts refusing.
func TestFedPerfWindowRowGuardCountsTheWindow(t *testing.T) {
	d, _ := fedPerf192Open(t)
	const since = "2026-11-28T00:00:00Z"
	const until = "2026-11-29T00:00:00Z"

	old := fedPerfMaxWindowRows
	fedPerfMaxWindowRows = 5
	defer func() { fedPerfMaxWindowRows = old }()

	// Five rows inside the window: exactly at the cap.
	for i := 0; i < 5; i++ {
		fedPerf192Seed(t, d, fmt.Sprintf("2026-11-28T1%d:00:00Z", i))
	}
	// Outside the window on both sides: the lower bound is inclusive and the
	// upper exclusive, so neither may count.
	fedPerf192Seed(t, d, "2026-11-27T23:59:59Z")
	fedPerf192Seed(t, d, until) // == until → excluded

	if _, err := FedPerf(context.Background(), d, since, until, 60); err != nil {
		t.Fatalf("a window sitting exactly on the cap must be served, got %v", err)
	}

	fedPerf192Seed(t, d, "2026-11-28T15:30:00Z") // the 6th row inside
	_, err := FedPerf(context.Background(), d, since, until, 60)
	if !errors.Is(err, ErrFedPerfWindow) {
		t.Fatalf("window past the cap = %v, want ErrFedPerfWindow", err)
	}

	// Narrowing the range drops the same rows out of the count: the guard is
	// a bound on the work the requested window asks for, not a row budget on
	// the ledger.
	if _, err := FedPerf(context.Background(), d, "2026-11-28T11:00:00Z", until, 60); err != nil {
		t.Errorf("narrower window refused: %v", err)
	}
	// And an open-ended window (until = "") counts to the end of the table.
	if _, err := FedPerf(context.Background(), d, since, "", 1440); err == nil {
		t.Error("open-ended window past the cap accepted, want ErrFedPerfWindow")
	}
}

// A cancelled request is a departure, not a too-wide window: the handler
// distinguishes the two (#187), so the guard must surface the ctx error and
// never dress it up as ErrFedPerfWindow. The cap is set to zero on purpose: a
// guard that ran on a detached context would sail past it, find rows over the
// bound, and answer "window too large" to someone who simply left.
func TestFedPerfWindowRowGuardHonoursContext(t *testing.T) {
	d, _ := fedPerf192Open(t)
	fedPerf192Seed(t, d, "2026-11-28T10:00:00Z")

	old := fedPerfMaxWindowRows
	fedPerfMaxWindowRows = 0
	defer func() { fedPerfMaxWindowRows = old }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := FedPerf(ctx, d, "2026-11-28T00:00:00Z", "2026-11-29T00:00:00Z", 60)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrFedPerfWindow) {
		t.Fatalf("a cancelled read must never read as a too-large window: %v", err)
	}
}

// The guard runs before either pass, so a window that would trip BOTH guards
// refuses without doing the fed scan first. Pinned by shrinking both bounds:
// the window guard is the smaller number and wins.
func TestFedPerfWindowRowGuardRunsBeforeTheFedLeg(t *testing.T) {
	d, owner := fedPerf192Open(t)
	peer, _, err := CreatePeer(d, "spoke-a", owner)
	if err != nil {
		t.Fatal(err)
	}
	oldW, oldR := fedPerfMaxWindowRows, fedPerfMaxRows
	fedPerfMaxWindowRows, fedPerfMaxRows = 3, 100
	defer func() { fedPerfMaxWindowRows, fedPerfMaxRows = oldW, oldR }()

	base := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		p := peer.ID
		if err := InsertUsage(d, &UsageEvent{
			TS:       base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
			Endpoint: "chat", LatencyMS: 5, Status: 200,
			FedDirection: "served", FedPeerID: &p,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := FedPerf(context.Background(), d, "2026-11-28T00:00:00Z", "2026-11-29T00:00:00Z", 60); !errors.Is(err, ErrFedPerfWindow) {
		t.Fatalf("4 rows past a 3-row window guard = %v, want ErrFedPerfWindow", err)
	}
}
