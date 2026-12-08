// #187: no federation stats read may outlive the reader that asked for it.
//
// The fairness pages run ~12 aggregates per load (AdminFedStats), each a
// range scan over the window, and the pool is 4 connections
// (internal/db/db.go). Four viewers reloading or navigating away were
// enough for four aggregates nobody wants to hold every connection while
// /v1 metering queued behind them. usage.go fixed exactly this for the
// Usage reads (scan2 #75/#76); these are the federation reads converted to
// the same contract.
//
// Two pins, because they catch different misses:
//
//   - the runtime pin below (the one-connection-pool idiom of
//     TestCursorLabelingNeverQueriesUnderAnOpenCursor, and of
//     TestInsertUsageContextHonorsCancel in usage.go's own pin): with the
//     sole connection held by an open tx, a read on a cancelled ctx must
//     come back with context.Canceled instead of joining the queue. A read
//     that still calls db.Query blocks on connection acquisition forever —
//     that is the hang this fails on, and it is the same hang four viewers
//     produced in production.
//   - the source pin: a cancelled ctx fails a read at its FIRST query, so
//     the runtime pin cannot see a second or third query inside the same
//     function. That is what the source scan is for — every converted
//     function's body must contain only *Context query calls, and at least
//     as many of them as that function has queries.
//
// What a cancelled read must NEVER do is answer (nil, nil) or a short list
// with a nil error: an empty ledger and a ledger nobody waited for are
// different facts, and the second one is an error. The runtime pin asserts
// the result is empty AND the error is context.Canceled, so neither
// confusion can be introduced quietly.
package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/db"
)

// fedStatsReads is the converted set: every read the fairness pages run,
// with the number of entries it returned so a partial answer is visible.
// A new federation stats read belongs here — the source pin below fails if
// a converted function is missing from this list.
var fedStatsReads = []struct {
	name string
	run  func(ctx context.Context, d *sql.DB) (int, error)
}{
	{"FedUserTotals", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := FedUserTotals(ctx, d, "2026-11-01T00:00:00Z", "", 0)
		return len(rows), err
	}},
	{"FedLocalOnlyUsers", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := FedLocalOnlyUsers(ctx, d, "2026-11-01T00:00:00Z", "", 0)
		return len(rows), err
	}},
	{"FedLedger", func(ctx context.Context, d *sql.DB) (int, error) {
		users, local, err := FedLedger(ctx, d, "2026-11-01T00:00:00Z", "", 0)
		return len(users) + len(local), err
	}},
	{"FedPeerTotals", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := FedPeerTotals(ctx, d, "2026-11-01T00:00:00Z", "")
		return len(rows), err
	}},
	{"FedServedBySource", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, _, err := FedServedBySource(ctx, d, "2026-11-01T00:00:00Z", "", "")
		return len(rows), err
	}},
	{"FedConsumedSlice", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := FedConsumedSlice(ctx, d, "2026-11-01T00:00:00Z", "", 0)
		return len(rows), err
	}},
	{"FedOwnUsageHub", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := FedOwnUsageHub(ctx, d, "2026-11-01T00:00:00Z", "", 0)
		return len(rows), err
	}},
	{"FedOwnUsageSpoke", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := FedOwnUsageSpoke(ctx, d, "2026-11-01T00:00:00Z", "", 0)
		return len(rows), err
	}},
	{"FedServerOwnedUsageHub", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := FedServerOwnedUsageHub(ctx, d, "2026-11-01T00:00:00Z", "", 0)
		return len(rows), err
	}},
	{"FedServerOwnedUsageSpoke", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := FedServerOwnedUsageSpoke(ctx, d, "2026-11-01T00:00:00Z", "", 0)
		return len(rows), err
	}},
	{"FedPerf", func(ctx context.Context, d *sql.DB) (int, error) {
		data, err := FedPerf(ctx, d, "2026-11-01T00:00:00Z", "2026-11-30T00:00:00Z", 60)
		if data != nil {
			return 1, err
		}
		return 0, err
	}},
	// The two name loads the ledger's labeler warms before its cursor opens.
	// They are on the stats path (FedUserTotals, and every Usage read that
	// labels under a cursor), they take a pooled connection, and they used
	// to be the FIRST thing FedUserTotals did — so an uncancellable pair
	// ahead of every converted query (#187).
	{"HubConnectionNames", func(ctx context.Context, d *sql.DB) (int, error) {
		m, err := HubConnectionNames(ctx, d)
		return len(m), err
	}},
	{"PeerLinkNames", func(ctx context.Context, d *sql.DB) (int, error) {
		m, err := PeerLinkNames(ctx, d)
		return len(m), err
	}},
}

// pool1DB opens a migrated database whose pool is ONE connection — the
// extreme form of the production pool of 4, where a single uncancellable
// read is already a stall.
func pool1DB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/fedstats187.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)
	t.Cleanup(func() { d.Close() })
	return d
}

// TestFedStatsReadsHonourACancelledContext is the runtime pin: the sole
// pooled connection is held by an open tx, so any read that reaches the
// pool can only queue for it. A cancelled ctx must take it out of that
// queue instead of sitting in it — which is precisely what a client that
// navigated away needs to hand the connection back.
//
// Fail-first: revert any function in fedStatsReads to db.Query and its
// case stops completing (it blocks in conn acquisition forever, so the
// deadline below is what fails the test rather than a wrong answer).
func TestFedStatsReadsHonourACancelledContext(t *testing.T) {
	for _, r := range fedStatsReads {
		r := r
		t.Run(r.name, func(t *testing.T) {
			d := pool1DB(t)
			// Hold the only connection: the read cannot do anything but
			// wait for it, which is where a ctx is the whole difference.
			tx, err := d.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()

			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			type result struct {
				n   int
				err error
			}
			done := make(chan result, 1)
			go func() {
				n, err := r.run(ctx, d)
				done <- result{n, err}
			}()

			select {
			case res := <-done:
				// An error that is NOT the cancellation is a different
				// failure mode (a bad signature would look like this too);
				// say which, because the ticket's whole point is that a
				// cancellation is not data loss.
				if !errors.Is(res.err, context.Canceled) {
					t.Fatalf("%s on a cancelled ctx: err = %v, want context.Canceled", r.name, res.err)
				}
				if res.n != 0 {
					t.Errorf("%s returned %d entries alongside %v: a cancelled read must "+
						"not hand back a partial ledger that could be read as the real one",
						r.name, res.n, res.err)
				}
			case <-time.After(5 * time.Second):
				// The read is still queued on the pool: it did not look at
				// the ctx at all. Leave the goroutine — d.Close() in the
				// cleanup would wait for it forever.
				t.Fatalf("%s outlived its cancelled ctx: it is still waiting for a pooled "+
					"connection, which is the starvation #187 is about", r.name)
			}
		})
	}
}

// TestFedStatsReadsCancelWhileQueuedForAConnection is the same property with
// the cancellation arriving AFTER the read started: the production shape is
// a client that hung up mid-flight, not one that was gone before the
// handler began. The wait for a free connection must be cancellable, not
// merely pre-checked.
func TestFedStatsReadsCancelWhileQueuedForAConnection(t *testing.T) {
	for _, r := range fedStatsReads {
		r := r
		t.Run(r.name, func(t *testing.T) {
			d := pool1DB(t)
			tx, err := d.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := r.run(ctx, d)
				done <- err
			}()

			time.Sleep(50 * time.Millisecond) // the read is now queued
			cancel()

			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("%s: err = %v, want context.Canceled", r.name, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s kept waiting for a connection after its ctx was cancelled", r.name)
			}
		})
	}
}

// TestCursorLabelerWarmUpHonoursCancel pins the one read on this path that
// cannot report a cancellation: NewCursorLabeler warms the two name tables
// and swallows every error, because a label must never fail a query. It can
// still refuse to BLOCK. With the sole connection held and the ctx
// cancelled, the warm-up must come back — decorated with fallback labels or
// not — instead of queueing for a connection the departed reader no longer
// owns.
func TestCursorLabelerWarmUpHonoursCancel(t *testing.T) {
	d := pool1DB(t)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan *UserLabeler, 1)
	go func() { done <- NewCursorLabeler(ctx, d) }()
	select {
	case l := <-done:
		// The fallback vocabulary, not a hang and not a panic: a labeler
		// whose names never arrived still answers every id.
		if got := l.Label(FedConnVirtualID(7), ""); got == "" {
			t.Error("labeler with an unloaded name table returned an empty label")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("NewCursorLabeler blocked warming its name tables on a cancelled ctx: " +
			"the ledger's first two reads are uncancellable again")
	}
}

// goFile returns a source file of this package. Test files run in the
// package directory, so the name is the path.
func goFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

// funcSource slices one top-level function out of a source file: from its
// signature line to the next top-level func (or EOF).
func funcSource(t *testing.T, src, fn string) string {
	t.Helper()
	start := strings.Index(src, "\nfunc "+fn+"(")
	if start < 0 {
		t.Fatalf("func %s not found", fn)
	}
	rest := src[start+1:]
	if next := strings.Index(rest, "\nfunc "); next > 0 {
		return rest[:next]
	}
	return rest
}

// fedStatsQueryShape is the source pin: per converted function, the file it
// lives in, how many queries it must run through a ctx, and (for the
// wrappers) the inner call that must receive that ctx.
var fedStatsQueryShape = []struct {
	file string
	fn   string
	// ctxQueries is the minimum number of *Context query calls the body
	// must contain — its real query count, so dropping the ctx on any one
	// of them (the loop case) drops the count and fails here.
	ctxQueries int
	// delegates names an inner read the body must hand its ctx to.
	delegates string
}{
	{"fedstats.go", "FedUserTotals", 5, ""},
	{"fedstats.go", "FedLocalOnlyUsers", 1, ""},
	{"fedstats.go", "FedLedger", 0, "FedUserTotals(ctx, "},
	{"fedstats.go", "FedPeerTotals", 2, ""},
	{"fedstats.go", "FedServedBySource", 1, ""},
	{"fedstats.go", "FedConsumedSlice", 1, ""},
	{"fedperf.go", "FedPerf", 2, ""},
	{"fedown.go", "FedOwnUsageHub", 0, "fedOwnUsage(ctx, "},
	{"fedown.go", "FedOwnUsageSpoke", 0, "fedOwnUsage(ctx, "},
	{"fedown.go", "fedOwnUsage", 1, ""},
	{"fedserverowned.go", "FedServerOwnedUsageHub", 0, "fedServerOwnedUsage(ctx, "},
	{"fedserverowned.go", "FedServerOwnedUsageSpoke", 0, "fedServerOwnedUsage(ctx, "},
	{"fedserverowned.go", "fedServerOwnedUsage", 1, ""},
	{"hubconns.go", "HubConnectionNames", 1, ""},
	{"peering.go", "PeerLinkNames", 1, ""},
	{"userlabel.go", "NewCursorLabeler", 0, "l := &UserLabeler{ctx: ctx, db: db}"},
	// The peering share editor's reads: not stats, but reads an HTTP handler
	// calls, so they are on this side of the #187 line (the rest of peering.go
	// is reached only from internal/fed and internal/proxy).
	{"peering.go", "PeerLinkShare", 2, ""},
	{"peering.go", "PeerLinkShareCandidates", 2, ""},
	{"peering.go", "PeerLinkSharedRows", 2, ""},
}

func TestFedStatsReadsQueryWithContext(t *testing.T) {
	seen := map[string]bool{}
	for _, m := range fedStatsQueryShape {
		m := m
		name := m.file + ":" + m.fn
		seen[m.fn] = true
		t.Run(name, func(t *testing.T) {
			body := funcSource(t, goFile(t, m.file), m.fn)
			if n := strings.Count(body, "db.Query(") + strings.Count(body, "db.QueryRow("); n > 0 {
				t.Errorf("%s runs %d query/queries with no ctx — a bare db.Query cannot be "+
					"cancelled, so a reader who navigates away keeps the pooled connection until "+
					"the aggregate finishes (#187)", name, n)
			}
			if got := strings.Count(body, "db.QueryContext(") + strings.Count(body, "db.QueryRowContext("); got < m.ctxQueries {
				t.Errorf("%s has %d ctx-aware queries, want at least %d — one of this function's "+
					"queries lost its ctx (#187)", name, got, m.ctxQueries)
			}
			if m.delegates != "" && !strings.Contains(body, m.delegates) {
				t.Errorf("%s no longer passes its ctx through %q — a wrapper that drops the ctx "+
					"makes the read uncancellable again (#187)", name, m.delegates)
			}
		})
	}
	// Every read in the runtime pin must also be pinned here, or the two
	// halves drift and a converted function is covered by neither.
	for _, r := range fedStatsReads {
		if !seen[r.name] {
			t.Errorf("%s is in the runtime pin but not the source pin — add it to fedStatsQueryShape", r.name)
		}
	}
}

// TestFedStatsFilesHaveNoBareQueries is the file-level sweep. fedstats.go
// keeps exactly one documented exception: FedPeerModel, whose only
// production caller is the federation transit path (internal/fed), which
// this ticket does not own. The exception is pinned to THAT function, so a
// new bare query anywhere else in the file fails, and converting
// FedPeerModel later only needs the exception removed.
//
// The same rule one level down for userlabel.go: the labeler's two name
// reads are ctx-aware now, so nothing in that file may reach for a bare
// db.Query again.
func TestFedStatsFilesHaveNoBareQueries(t *testing.T) {
	for _, file := range []string{"fedperf.go", "fedown.go", "fedserverowned.go", "fedstats.go", "userlabel.go"} {
		file := file
		t.Run(file, func(t *testing.T) {
			src := goFile(t, file)
			for i, line := range strings.Split(src, "\n") {
				if !strings.Contains(line, "db.Query(") && !strings.Contains(line, "db.QueryRow(") {
					continue
				}
				if file == "fedstats.go" && strings.Contains(funcSource(t, src, "FedPeerModel"), line) {
					continue
				}
				t.Errorf("%s:%d still has a bare query: %s", file, i+1, strings.TrimSpace(line))
			}
		})
	}
}
