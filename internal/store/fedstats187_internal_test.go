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
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/testfixture"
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
	// The admin federation pages' own row reads: the link list, the hub
	// connection list and its single-row lookups. Not aggregates, but the
	// same pool and the same departed-reader problem — and each is one
	// handler's ONLY read, so nothing else would notice if it hung.
	{"ListPeerLinks", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := ListPeerLinks(ctx, d)
		return len(rows), err
	}},
	{"PeerLinkByID", func(ctx context.Context, d *sql.DB) (int, error) {
		l, err := PeerLinkByID(ctx, d, 1)
		if l != nil {
			return 1, err
		}
		return 0, err
	}},
	{"ListHubConnections", func(ctx context.Context, d *sql.DB) (int, error) {
		rows, err := ListHubConnections(ctx, d)
		return len(rows), err
	}},
	{"HubConnectionByID", func(ctx context.Context, d *sql.DB) (int, error) {
		c, err := HubConnectionByID(ctx, d, 1)
		if c != nil {
			return 1, err
		}
		return 0, err
	}},
	// #205: the /v1 serve gate. Not a stats read — it is the federation read
	// the PROXY waits on, and the last one whose caller had a request ctx and
	// did not pass it. For this entry the assertion that matters is the one
	// this list already makes: a cancelled ctx must come back as
	// context.Canceled, never as the (false, nil) that the caller reads as
	// "this model is not shared with you".
	{"PeerLinkSharesModel", func(ctx context.Context, d *sql.DB) (int, error) {
		ok, err := PeerLinkSharesModel(ctx, d, 1, 1)
		if ok {
			return 1, err
		}
		return 0, err
	}},
	// #204: the two red-limit ledger walks — the heaviest queries the PROXY
	// runs, in the singleflight runner shared by every waiter of one verdict.
	// Their ctx is the runner's deadline-bound context, never a waiter's, so
	// the pin's shape is the same as every other entry here: a cancelled ctx
	// must come back as context.Canceled, never as a verdict nobody waited
	// for — and never as a query parked on the pool after its deadline.
	{"FedRedCheck", func(ctx context.Context, d *sql.DB) (int, error) {
		blocked, _, err := FedRedCheck(ctx, d, FedRedLimitConfig{Limit: 0}, 1, time.Now())
		if blocked {
			return 1, err
		}
		return 0, err
	}},
	{"FedPeerRedCheck", func(ctx context.Context, d *sql.DB) (int, error) {
		blocked, _, err := FedPeerRedCheck(ctx, d, FedRedLimitConfig{Limit: 0}, 1, time.Now())
		if blocked {
			return 1, err
		}
		return 0, err
	}},
	// #292: the red-limit SETTINGS block behind the proxy's config flight.
	// The block has no rows to fold, so this entry's teeth are the
	// error-class leg alone: a cancelled ctx must come back
	// context.Canceled, never the (defaults, nil) that reads as "the
	// admin configured off/EUR/30d". The seeded-block variant lives in
	// fedredlimit_test.go's own pin, where the store call can be seeded
	// BEFORE the pool is wedged (this table's runs happen with the sole
	// connection already held, so a seed here would queue forever).
	{"GetFedRedLimitConfig", func(ctx context.Context, d *sql.DB) (int, error) {
		_, err := GetFedRedLimitConfig(ctx, d)
		return 0, err
	}},
}

// pool1DB opens a migrated database whose pool is ONE connection — the
// extreme form of the production pool of 4, where a single uncancellable
// read is already a stall.
func pool1DB(t *testing.T) *sql.DB {
	t.Helper()
	d := testfixture.Migrated(t, "fedstats187.db")
	d.SetMaxOpenConns(1)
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

// TestGetHubFedNameDoesNotBlockOnACancelledContext is the same property for
// the one read AdminFedStats' spoke branch does between two ctx-aware
// aggregates. It cannot assert context.Canceled: its documented contract is
// that a failed read reads as "no name", because the value only decorates a
// label. What it must never do is sit in the pool's queue for a reader that
// has already gone, so the assertion is that it comes back.
func TestGetHubFedNameDoesNotBlockOnACancelledContext(t *testing.T) {
	d := pool1DB(t)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan string, 1)
	go func() { done <- GetHubFedName(ctx, d) }()
	select {
	case got := <-done:
		if got != "" {
			t.Errorf("GetHubFedName on a cancelled ctx returned %q: a read that never ran "+
				"must not report a name it did not read", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GetHubFedName blocked on a cancelled ctx with the pool held: the spoke stats " +
			"page still costs a pooled connection to a reader that is gone (#187)")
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
	// Not stats, but reads an HTTP handler waits on — the peering share
	// editor, the link list, and the hub-connection reads behind
	// /api/admin/federation/connections*. They are on this side of the #187
	// line for the same reason the stats reads are: a reader that navigates
	// away must give its pooled connection back. What is NOT here is listed,
	// with its reason, in bareQueryExceptions below — that list is the whole
	// claim, so it is checked in both directions.
	{"peering.go", "PeerLinkShare", 2, ""},
	{"peering.go", "PeerLinkShareCandidates", 2, ""},
	{"peering.go", "PeerLinkSharedRows", 2, ""},
	// #205: the /v1 serve gate — the one federation read behind the PROXY
	// instead of an admin handler, and the last one here whose caller had a
	// request ctx and was not passing it. Its exception line is gone from
	// bareQueryExceptions, so both pins must keep it honest.
	{"peering.go", "PeerLinkSharesModel", 1, ""},
	{"peering.go", "ListPeerLinks", 1, ""},
	{"peering.go", "PeerLinkByID", 1, ""},
	// #204: the red-limit ledger walks behind the proxy's singleflight. The
	// runner's deadline-bound ctx must reach EVERY query in both — the
	// runtime pin only sees the first statement of each, and a Background()
	// re-introduced into the totals fold would compile, look converted and
	// hold a pooled connection past its deadline exactly like #204's original.
	{"fedredlimit.go", "FedRedCheck", 1, "FedUserTotals(ctx, "},
	// #292: the settings block behind the same gate — the config flight's
	// own deadline-bound ctx must reach its one query, and the file's bare
	// read is converted, not excepted: a read two HTTP handlers AND the
	// proxy gate wait on can never earn a bareQueryExceptions line.
	{"fedredlimit.go", "GetFedRedLimitConfig", 1, ""},
	{"peering.go", "FedPeerRedCheck", 2, ""},
	{"hubconns.go", "ListHubConnections", 1, ""},
	{"hubconns.go", "HubConnectionByID", 1, ""},
	{"hubconns.go", "GetHubFedName", 1, ""},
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

// pooledQueryPatterns are the calls that take a connection out of the pool
// for one read: db (the *sql.DB) and q (the helpers typed as an interface so
// they can take a DB or a Tx — a bare one of those is the same starvation,
// and it is invisible to a grep for db.Query). tx is deliberately absent: a
// transaction has already acquired its connection, so a ctx on a tx query
// releases nothing this pin cares about.
//
// #239 adds two delegated forms: a bare store helper that takes the *sql.DB
// directly acquires the same pooled connection as a db.QueryRow does, but a
// caller whose body holds no literal query line was invisible to the
// line-pattern scan — FedPeerOwner ran its reads through PeerByID/UserByID
// under the :37 contract without ever being named here or below. The helpers
// have no ctx variants, so every `helper(db, ` call site is a pooled
// acquisition and must belong to a function bareQueryExceptions names.
var pooledQueryPatterns = []string{"db.Query(", "db.QueryRow(", "q.Query(", "q.QueryRow(",
	"PeerByID(db,", "UserByID(db,"}

// bareQueryExceptions is the sweep's whole claim written out: every pooled
// query that may stay without a ctx in a file this ticket owns, named by the
// function that owns it, with the reason it is not a read an HTTP handler
// waits on.
//
// It is checked in BOTH directions, because an exception list that only ever
// shrinks failures is how a stale one hides a live read: a pooled query in an
// unlisted function fails (a new uncancellable read), and a listed function
// with no pooled query left fails too (the exception is stale — the read got
// converted, so delete the line).
var bareQueryExceptions = map[string]map[string]string{
	"fedperf.go": {}, "fedown.go": {}, "fedserverowned.go": {}, "userlabel.go": {},
	// #292: fedredlimit.go joins the sweep. Its one bare pooled read —
	// GetFedRedLimitConfig, awaited by two admin handlers AND the proxy's
	// settings flight — is the ticket's conversion target; the empty
	// exception set is the claim the fix must make true (a read an HTTP
	// handler waits on can never earn an exception line: that is this
	// registry's own criterion). PutFedRedLimitConfig's tx forms are
	// outside the scanned patterns by design (a tx owns its connection).
	"fedredlimit.go": {},
	"fedstats.go": {
		"FedPeerModel": "its only production caller is the federation transit path (internal/fed/serve.go), which has no request ctx to hand it",
		// #239: the same class, reached by delegation instead of a literal
		// query line — see the pooledQueryPatterns comment.
		"FedPeerOwner": "metering enrichment for the proxy's mirrored served row (internal/proxy/proxy.go fedMirrorRow): runs after the response is written, when the request ctx is dead or beside the point — cancelling it would drop the ledger's credit leg, losing data instead of releasing a departed waiter",
	},
	"peering.go": {
		"PeerLinkOwnHash":       "peering handshake proof-of-possession (internal/fed) — runs before any reader exists",
		"PeerLinkPeerToken":     "dial-side handshake proof (internal/fed)",
		"ListDialablePeerLinks": "the peering dialer reconcile set (internal/fed Reload), which belongs to no request",
		"SetPeerLinkState":      "channel connect/offline bookkeeping (internal/fed), lifecycle not request",
		"PeerLinkAuthState":     "the ≤30 s revocation sweep (internal/fed), no reader",
		"PeerLinkShareModels":   "catalog push (internal/fed)",
		"PeerLinkShareGroups":   "catalog push (internal/fed)",
		"LinkGlobalNames":       "catalog push (internal/fed)",
		"LinkModel":             "transit resolve (internal/fed)",
		"PeerLinkPartnerName":   "channel attach (internal/fed)",
		"peerLinkByIDQ":         "shared with the write transactions (its callers are the peering CRUD paths) and a tx already owns its connection; the read handlers wait on is PeerLinkByID, which is ctx-aware",
		"checkLinkSlugFree":     "slug validation inside the create/update transaction",
	},
	"hubconns.go": {
		"ListDialableHubConnections": "the spoke dialer reconcile set (internal/fed Reload), which belongs to no request",
		"HubConnectionOwnerName":     "no production caller (tests only)",
		"PrimaryHubConnectionID":     "no production caller (tests only)",
		"HubConnectionCount":         "no production caller (tests only)",
		"insertHubConnection":        "the create path's read-back, inside its own transaction",
		"uniqueSlug":                 "slug allocation inside the create/update transaction, plus the dial-time slug backfill",
		"checkConnSlugFree":          "slug validation inside the create/update transaction",
	},
}

// funcNameRe matches a top-level func signature, with or without a receiver.
var funcNameRe = regexp.MustCompile(`^func (?:\([^)]*\) )?([A-Za-z0-9_]+)\(`)

// funcNameAt returns the top-level function whose body contains line `line`
// (0-based) of src; "" for anything before the first func.
func funcNameAt(src string, line int) string {
	name := ""
	for i, l := range strings.Split(src, "\n") {
		if i > line {
			break
		}
		if m := funcNameRe.FindStringSubmatch(l); m != nil {
			name = m[1]
		}
	}
	return name
}

// TestFedStatsFilesHaveNoBareQueries is the file-level sweep: no federation
// read in the files this ticket owns may take a pooled connection without a
// ctx, unless bareQueryExceptions names the function and says why it is not
// a read a handler waits on.
func TestFedStatsFilesHaveNoBareQueries(t *testing.T) {
	for _, file := range []string{"fedperf.go", "fedown.go", "fedserverowned.go",
		"fedredlimit.go", "fedstats.go", "userlabel.go", "peering.go", "hubconns.go"} {
		file := file
		except := bareQueryExceptions[file]
		t.Run(file, func(t *testing.T) {
			src := goFile(t, file)
			lines := strings.Split(src, "\n")
			seen := map[string]int{}
			for i, line := range lines {
				bare := false
				for _, p := range pooledQueryPatterns {
					if strings.Contains(line, p) {
						bare = true
						break
					}
				}
				if !bare {
					continue
				}
				fn := funcNameAt(src, i)
				if _, ok := except[fn]; ok {
					seen[fn]++
					continue
				}
				t.Errorf("%s:%d takes a pooled connection with no ctx in %s(): %s — convert it to QueryContext or add a named, justified exception to bareQueryExceptions (#187)",
					file, i+1, fn, strings.TrimSpace(line))
			}
			for fn, reason := range except {
				if seen[fn] == 0 {
					t.Errorf("%s: exception %q (%s) has no pooled query left — the read is ctx-aware now, so the exception must be deleted (#187)",
						file, fn, reason)
				}
			}
		})
	}
}

// labelerFactories are the constructors that bind a ctx to a labeler for the
// life of a read: NewCursorLabeler warms the two name tables before its
// cursor opens, and NewUserLabeler is what every label lookup runs. A
// detached ctx here is invisible to the runtime pin — the read itself is
// ctx-aware and passes — while the labeler's own warm-up queues
// uncancellably on the pool, which is the exact bug #187 found. So the pin
// is on the call sites: the first argument is the read's ctx, by name.
var labelerFactories = []string{"NewCursorLabeler", "NewUserLabeler", "UserLabel"}

func TestLabelerFactoriesNeverGetADetachedContext(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	bound := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		for i, line := range strings.Split(goFile(t, f), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "func ") {
				continue // the definitions themselves
			}
			for _, fn := range labelerFactories {
				for _, m := range labelerCallSites(line, fn) {
					bound++
					if m != "ctx" {
						t.Errorf("%s:%d calls %s with %q as its context — a labeler built on a "+
							"detached ctx queues its warm-up on the pool uncancellably, so the read "+
							"it decorates cannot release the connection when its reader leaves (#187)",
							f, i+1, fn, m)
					}
				}
			}
		}
	}
	if bound == 0 {
		t.Fatal("no labeler call sites found — the scan is broken, not the code")
	}
}

// labelerCallSites returns the first argument of every call to fn on this
// line, "" when the line only names it. Matched with a word boundary so
// ReservedUserLabel is not read as a call to UserLabel.
func labelerCallSites(line, fn string) []string {
	out := []string{}
	for i := 0; i < len(line); {
		j := strings.Index(line[i:], fn+"(")
		if j < 0 {
			break
		}
		i += j
		if i > 0 {
			c := line[i-1]
			if c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
				i += len(fn) + 1
				continue
			}
		}
		out = append(out, strings.TrimSpace(firstArgAt(line, i+len(fn)+1)))
		i += len(fn) + 1
	}
	return out
}

// firstArgAt returns the first argument of the call whose "(" ends at index
// open: up to the first "," at depth 1, so context.Background() is reported
// whole and not cut at its own paren.
func firstArgAt(text string, open int) string {
	depth := 1
	for i := open; i < len(text); i++ {
		switch text[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return text[open:i]
			}
		case ',':
			if depth == 1 {
				return text[open:i]
			}
		}
	}
	return text[open:]
}
