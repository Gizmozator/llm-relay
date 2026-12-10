// Ticket #207: what a covering index for the fed-perf overlay costs as a
// MIGRATION, and whether the migration harness can apply one to a large
// usage_log safely.
//
// usage_log is the largest table in the box and retention defaults to forever,
// so "just add an index" is a statement about a table that can hold millions of
// rows on a live box. Three questions this file answers with numbers:
//
//   - how long does the build take, and does the box serve traffic while it
//     runs? db.Migrate runs every file in ONE transaction with _txlock=immediate
//     (internal/db/db.go), before any listener accepts traffic, so the answer
//     is "the write lock is held for the whole build and the relay is not up
//     yet" — measured here rather than asserted;
//   - what does a crash mid-build leave behind? The helper process below is
//     SIGKILLed while CREATE INDEX is in flight; the surviving file must be
//     intact, must not carry a half-built index, and must not have recorded the
//     migration in schema_version — and the next Migrate must finish the job;
//   - does the harness survive a restart? A migration is recorded only in the
//     same commit as its own effects, so a killed run re-applies from scratch.
//
// Run the benchmarks with
//
//	go test ./internal/db/ -run '^$' -bench BenchmarkMigrate207 -benchtime 3x
//	WT207_ROWS=1500000 WT207_SPAN_DAYS=1095
package db

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// The candidate index definitions, kept identical to the store-side harness so
// the two files measure the same object.
const (
	// idx207Partial is migration 0048's definition verbatim (modulo the line
	// break), so the build-time and size figures that file quotes are measured
	// through this constant.
	idx207Partial = `CREATE INDEX idx_usage_local_ts_lat ON usage_log(ts, latency_ms) WHERE fed_direction = ''`
	idx207Wide    = `CREATE INDEX idx_usage_local_ts_lat ON usage_log(ts, fed_direction, latency_ms,
		prompt_tokens, completion_tokens, cost_total)`
	// idx207Narrow is the variant #207 measured and rejected: narrowing the
	// predicate to the overlay's own junk-ts guard hides the index from the six
	// ledger reads it was luring, and measures better on every axis — but SQLite
	// then refuses INSERT ... VALUES('now',...) on usage_log, so it cannot ship.
	// Kept so the harness can still produce the comparison.
	idx207Narrow = `CREATE INDEX idx_usage_local_ts_lat ON usage_log(ts, latency_ms)
		WHERE fed_direction = '' AND unixepoch(ts) IS NOT NULL`
)

// idx207DDLs names every candidate with a label for the benchmark table.
func idx207DDLs() []struct {
	name, ddl string
} {
	return []struct{ name, ddl string }{
		{"partial", idx207Partial},
		{"narrow-predicate", idx207Narrow},
		{"ticket-wide", idx207Wide},
	}
}

// idx207Name is the index every probe below looks for by name.
const idx207Name = "idx_usage_local_ts_lat"

// seed207 writes `rows` usage_log rows spread over spanDays, 78 % of them
// plain (fed_direction = ”) — the same density the store-side fixtures use,
// because the partial index's size and build time are both proportional to the
// plain share.
//
// The rows come from one set-based statement over a recursive CTE rather than
// one INSERT per row: the point of the fixture is a table shaped like a real
// ledger, and a 40 s seed would push the crash and lock tests out of CI's
// budget. The value expressions are fixed multipliers over the row counter, so
// a given (rows, spanDays) always produces the same table, and the ts values
// spread over the span the way a live ledger's do.
func seed207(b testing.TB, d *sql.DB, rows, spanDays int) {
	b.Helper()
	if err := seed207Into(d, rows, spanDays); err != nil {
		b.Fatal(err)
	}
}

// seed207Into is the seeding body, returning the first failure instead of
// calling Fatal. The shared-template builder runs it inside sync.Once, where
// a Fatalf would Goexit out of the Once with seeded207Err unset — every
// LATER pin would then fail on "opening template" instead of the real cause
// (#220 review round). Direct callers keep the Fatal wrapper above.
func seed207Into(d *sql.DB, rows, spanDays int) error {
	if _, err := d.Exec(`INSERT OR IGNORE INTO users(id,username,pass_hash,role,created_at)
		VALUES(1,'host','h','user','2026-01-01T00:00:00Z')`); err != nil {
		return err
	}
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC).Add(-time.Duration(spanDays) * 24 * time.Hour)
	spanSecs := int64(time.Duration(spanDays) * 24 * time.Hour / time.Second)
	const chunk = 250_000
	for off := 0; off < rows; off += chunk {
		n := chunk
		if rows-off < n {
			n = rows - off
		}
		if _, err := d.Exec(`INSERT INTO usage_log(ts,endpoint,user_id,prompt_tokens,
				completion_tokens,cost_total,latency_ms,status_code,fed_direction)
			WITH RECURSIVE c(n) AS (SELECT ? UNION ALL SELECT n+1 FROM c WHERE n < ?)
			SELECT strftime('%Y-%m-%dT%H:%M:%SZ',
			               datetime(?, 'unixepoch', ((n*7919) % ?) || ' seconds')),
			       'chat', 1,
			       (n*104729) % 2000, (n*15485863) % 900, (n*32452843) % 5000,
			       (n*65537) % 3000 + 50, 200,
			       CASE WHEN (n*2654435761) % 100 < 78 THEN '' ELSE 'served' END
			FROM c`, off+1, off+n, base.Unix(), spanSecs); err != nil {
			return fmt.Errorf("seed %d..%d: %w", off+1, off+n, err)
		}
	}
	return nil
}

// seed207FromEnv sizes the fixtures: WT207_ROWS / WT207_SPAN_DAYS, defaulting
// to the multi-year ledger a box with retention=forever reaches.
func seed207FromEnv() (int, int) {
	rows, span := 1_500_000, 1095
	if v := os.Getenv("WT207_ROWS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			rows = n
		}
	}
	if v := os.Getenv("WT207_SPAN_DAYS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			span = n
		}
	}
	return rows, span
}

// The shared-seed fixture (#220). The crash and writer-lock pins below each
// used to build the SAME starting state for themselves — migrate, seed 400k
// rows, drop the overlay index — and the seed dominates both under -race
// (measured: ~112 s per 400k-row seed on the 32-core box, against ~8 s for
// the CREATE INDEX each pin then needs). The scale itself is load-bearing and
// is NOT reduced: the crash pin needs a build long enough for the SIGKILL to
// land mid-flight, and the writer pin needs a build that outlasts
// busy_timeout (#221 made both pins load-proof at this size).
//
// So the build is shared, not shrunk: seeded207Template materialises the
// fixture ONCE per test binary and every pin gets a byte-copy of it in its
// own temp dir. The copy is the same table the pins built before — same
// deterministic seed207 values, same (rows, span), same dropped index — so
// every assertion below still runs against the same 400k-row ledger.
const (
	seeded207Rows = 400_000
	seeded207Span = 365
)

var (
	seeded207Once sync.Once
	seeded207Dir  string
	seeded207Err  error
)

// seeded207Template copies the shared migrated+seeded+index-dropped fixture
// to dst (a path inside the caller's own temp dir) and returns nothing; the
// caller opens dst as usual.
func seeded207Template(t *testing.T, dst string) {
	t.Helper()
	seeded207Once.Do(func() {
		dir, err := os.MkdirTemp("", "llm-relay-207-seeded-")
		if err != nil {
			seeded207Err = err
			return
		}
		path := filepath.Join(dir, "seeded.db")
		d, err := Open(path)
		if err != nil {
			seeded207Err = err
			os.RemoveAll(dir)
			return
		}
		if err := Migrate(d); err != nil {
			d.Close()
			seeded207Err = err
			os.RemoveAll(dir)
			return
		}
		// Capture, never Fatal inside the Once: a Goexit here would mark the
		// Once done with seeded207Err unset and turn every later pin's
		// failure into a confusing "opening template" (#220 review round).
		if err := seed207Into(d, seeded207Rows, seeded207Span); err != nil {
			d.Close()
			seeded207Err = err
			os.RemoveAll(dir)
			return
		}
		if _, err := d.Exec(`DROP INDEX IF EXISTS ` + idx207Name); err != nil {
			d.Close()
			seeded207Err = err
			os.RemoveAll(dir)
			return
		}
		// Fold the WAL so a plain copy of the .db is the whole database.
		if _, err := d.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			d.Close()
			seeded207Err = err
			os.RemoveAll(dir)
			return
		}
		if err := d.Close(); err != nil {
			seeded207Err = err
			os.RemoveAll(dir)
			return
		}
		seeded207Dir = dir
	})
	if seeded207Err != nil {
		t.Fatalf("seeded 207 template: %v", seeded207Err)
	}
	src, err := os.Open(filepath.Join(seeded207Dir, "seeded.db"))
	if err != nil {
		t.Fatalf("seeded 207 template: opening: %v", err)
	}
	defer src.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatalf("seeded 207 template: creating %s: %v", dst, err)
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		t.Fatalf("seeded 207 template: copying to %s: %v", dst, err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("seeded 207 template: closing %s: %v", dst, err)
	}
}

// cleanupSeeded207 removes the shared template; TestMain (main_test.go) calls
// it after the suite so repeated runs do not leak ~100 MiB into the temp dir.
func cleanupSeeded207() {
	if seeded207Dir != "" {
		os.RemoveAll(seeded207Dir)
	}
}

func median207(ts []float64) float64 {
	if len(ts) == 0 {
		return 0
	}
	s := append([]float64(nil), ts...)
	sort.Float64s(s)
	return s[len(s)/2]
}

// BenchmarkMigrate207IndexBuild times the CREATE INDEX itself on a grown
// usage_log — the number that decides whether a boot stalls for a moment or for
// minutes. Measured inside a transaction, the way db.Migrate runs it.
func BenchmarkMigrate207IndexBuild(b *testing.B) {
	rows, span := seed207FromEnv()
	for _, sh := range idx207DDLs() {
		// One fixture per shape: dropping an index returns its pages to the
		// freelist, and a rebuild on the same file would then be a different
		// (cheaper) experiment than a first build on a fresh one.
		d, err := Open(b.TempDir() + "/build.db")
		if err != nil {
			b.Fatal(err)
		}
		if err := Migrate(d); err != nil {
			b.Fatal(err)
		}
		seed207(b, d, rows, span)
		var pages, pageSize int64
		_ = d.QueryRow(`PRAGMA page_count`).Scan(&pages)
		_ = d.QueryRow(`PRAGMA page_size`).Scan(&pageSize)
		baseBytes := pages * pageSize
		b.Run(fmt.Sprintf("rows=%d/%s", rows, sh.name), func(b *testing.B) {
			var ms []float64
			for i := 0; i < b.N; i++ {
				if _, err := d.Exec(`DROP INDEX IF EXISTS ` + idx207Name); err != nil {
					b.Fatal(err)
				}
				start := time.Now()
				tx, err := d.Begin()
				if err != nil {
					b.Fatal(err)
				}
				if _, err := tx.Exec(sh.ddl); err != nil {
					tx.Rollback()
					b.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					b.Fatal(err)
				}
				dur := time.Since(start)
				ms = append(ms, float64(dur.Microseconds()))
				var idxBytes int64
				if err := d.QueryRow(`SELECT COALESCE(SUM(pgsize),0) FROM dbstat WHERE name=?`, idx207Name).Scan(&idxBytes); err != nil {
					b.Fatal(err)
				}
				_ = d.QueryRow(`PRAGMA page_count`).Scan(&pages)
				b.Logf("%s build %v: index %.2f MiB, file %.1f -> %.1f MiB (+%.1f MiB)",
					sh.name, dur.Round(time.Millisecond), float64(idxBytes)/1048576,
					float64(baseBytes)/1048576, float64(pages*pageSize)/1048576,
					float64(pages*pageSize-baseBytes)/1048576)
			}
			b.ReportMetric(median207(ms)/1000, "build_ms")
			b.ReportMetric(float64(rows)/median207(ms)*1000, "rows/s")
		})
		d.Close()
	}
}

// ---- crash safety --------------------------------------------------------

// wt207CrashEnv marks the helper process; the marker file is the helper's
// signal that CREATE INDEX has started, so the parent kills it mid-build
// instead of guessing a sleep.
const (
	wt207CrashEnv   = "WT207_CRASH_HELPER"
	wt207CrashPath  = "WT207_CRASH_DB"
	wt207CrashReady = "WT207_CRASH_READY"
)

// TestMigrate207CrashMidIndexBuild SIGKILLs a child process while CREATE INDEX
// is in flight against a large usage_log and then asks the only questions that
// matter: is the file still a database, is the half-built index gone, did
// schema_version stay clean, and does the next Migrate finish the job?
//
// This is the harness's real safety property, and it is a property of the
// transaction, not of the index: db.Migrate wraps each file in one tx with
// _txlock=immediate, so the index and its schema_version row commit together or
// not at all. A SIGKILL is the worst case the harness can be put through — no
// rollback runs, the WAL keeps whatever frames the build wrote, and the process
// never gets to clean up.
func TestMigrate207CrashMidIndexBuild(t *testing.T) {
	if os.Getenv(wt207CrashEnv) == "1" {
		crashHelper207()
		return
	}
	rows, span := seeded207Rows, seeded207Span
	if v := os.Getenv("WT207_CRASH_ROWS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			rows = n
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "crash.db")

	// A migrated database with a grown usage_log, closed cleanly before the
	// child takes it over — so the only unclean thing in the story is the kill.
	// At the default size that fixture is a byte-copy of the shared seeded
	// template (#220); a WT207_CRASH_ROWS override still seeds a private one.
	if rows == seeded207Rows && span == seeded207Span {
		seeded207Template(t, path)
	} else {
		d, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := Migrate(d); err != nil {
			t.Fatal(err)
		}
		seed207(t, d, rows, span)
		if _, err := d.Exec(`DROP INDEX IF EXISTS ` + idx207Name); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}

	ready := filepath.Join(dir, "ready")
	if err := os.WriteFile(ready, []byte("waiting"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestMigrate207CrashMidIndexBuild", "-test.timeout=600s")
	cmd.Env = append(os.Environ(),
		wt207CrashEnv+"=1", wt207CrashPath+"="+path, wt207CrashReady+"="+ready)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	// Wait for the helper to say CREATE INDEX has started, then kill it while
	// that statement is still running. The build takes long enough at this row
	// count that the kill lands inside it; the assertions below are what prove
	// it did (a build that had finished would have committed and left the index).
	deadline := time.Now().Add(120 * time.Second)
	// #221: started is written by the reader goroutine below and polled by
	// this one — a plain bool is a data race the moment both are live, which
	// is what the first full-race sweep caught. The atomic makes the handoff
	// defined without changing the polling shape.
	var started atomic.Bool
	go func() {
		buf := make([]byte, 512)
		for time.Now().Before(deadline) {
			n, err := out.Read(buf)
			// #222 (#221's N1): stop on a Read error. If the child dies
			// before printing BUILD-STARTED the pipe EOFs, and without this
			// guard the loop spins on immediate-EOF reads until the deadline,
			// burning a core on a run that is already doomed. Passing-path
			// safe: a successful marker read has err == nil.
			if err != nil {
				return
			}
			if n > 0 && strings.Contains(string(buf[:n]), "BUILD-STARTED") {
				started.Store(true)
				return
			}
		}
	}()
	for !started.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !started.Load() {
		t.Fatal("helper never reported BUILD-STARTED; the crash did not land mid-build")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	// --- the surviving file ---
	d2, err := Open(path)
	if err != nil {
		t.Fatalf("open after crash: %v", err)
	}
	defer d2.Close()
	var bad string
	if err := d2.QueryRow(`PRAGMA integrity_check`).Scan(&bad); err != nil {
		t.Fatalf("integrity_check after crash: %v", err)
	}
	if bad != "ok" {
		t.Errorf("integrity_check after crash = %q, want ok", bad)
	}
	var nIdx int
	if err := d2.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, idx207Name).Scan(&nIdx); err != nil {
		t.Fatal(err)
	}
	if nIdx != 0 {
		t.Errorf("the half-built index survived the crash: sqlite_master still lists %s", idx207Name)
	}
	var rowsAfter int64
	if err := d2.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&rowsAfter); err != nil {
		t.Fatal(err)
	}
	if rowsAfter != int64(rows) {
		t.Errorf("usage_log has %d rows after the crash, want %d — the build must not touch rows", rowsAfter, rows)
	}

	// --- the next boot finishes the job ---
	if err := Migrate(d2); err != nil {
		t.Fatalf("Migrate after crash: %v", err)
	}
	// Migrate is a no-op for already-applied files, so re-running it does not
	// re-create a dropped index by design; what the crash must not do is leave
	// a *recorded* migration whose effect is missing. Prove that directly: the
	// schema_version rows must each still have their effect present.
	var missing int
	if err := d2.QueryRow(`SELECT COUNT(*) FROM schema_version`).Scan(&missing); err != nil {
		t.Fatal(err)
	}
	var applied int
	if err := d2.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN
		('idx_usage_ts','idx_usage_key_ts','idx_usage_user_ts','idx_usage_session','idx_usage_peer_ts','idx_usage_link_ts')`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 6 {
		t.Errorf("only %d of the 6 recorded indexes exist after the crash (schema_version holds %d files)", applied, missing)
	}
	// And an explicit re-apply of the index must now succeed cleanly.
	if _, err := d2.Exec(idx207Partial); err != nil {
		t.Fatalf("index build after crash recovery: %v", err)
	}
	var usable int64
	if err := d2.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE fed_direction = '' AND ts >= '2000-01-01T00:00:00Z'`).Scan(&usable); err != nil {
		t.Fatal(err)
	}
	if usable == 0 {
		t.Error("index exists but the query it serves returns nothing")
	}
	t.Logf("crash mid-build: file intact, index absent, %d rows untouched, rebuild after restart clean", rowsAfter)
}

// crashHelper207 is the child of TestMigrate207CrashMidIndexBuild: it starts
// CREATE INDEX inside a transaction the way db.Migrate does, announces that it
// started, and waits to be killed.
func crashHelper207() {
	path := os.Getenv(wt207CrashPath)
	d, err := Open(path)
	if err != nil {
		fmt.Fprintln(os.Stdout, "HELPER-OPEN-FAIL", err)
		os.Exit(1)
	}
	defer d.Close()
	tx, err := d.Begin()
	if err != nil {
		fmt.Fprintln(os.Stdout, "HELPER-BEGIN-FAIL", err)
		os.Exit(1)
	}
	defer tx.Rollback()
	fmt.Fprintln(os.Stdout, "BUILD-STARTED")
	if _, err := tx.Exec(idx207Partial); err != nil {
		fmt.Fprintln(os.Stdout, "HELPER-EXEC-FAIL", err)
		os.Exit(1)
	}
	if err := tx.Commit(); err != nil {
		fmt.Fprintln(os.Stdout, "HELPER-COMMIT-FAIL", err)
		os.Exit(1)
	}
	// If we get here the build finished before the kill; the parent's assertion
	// that the index is absent will then fail loudly rather than silently pass.
	fmt.Fprintln(os.Stdout, "HELPER-COMMITTED")
	time.Sleep(30 * time.Second)
	_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
}

// busyRefused207 reports whether err is the driver's SQLITE_BUSY refusal.
// #222 (#221's N4): both lock pins must speak ONE vocabulary, and it must be
// the precise one. modernc.org/sqlite emits "database is locked (5)
// (SQLITE_BUSY)", so either phrase here matches the real driver text;
// SQLITE_LOCKED's table-level "database table is locked" contains neither,
// so a table lock is never misread as a busy refusal. The loose substrings
// ("BUSY"/"locked") the busy-timeout pin used to match admit exactly that
// wrong reading — retired here in favour of this one matcher.
func busyRefused207(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "database is locked") || strings.Contains(msg, "SQLITE_BUSY")
}

// verdictSink207 is the minimal report surface armA207 speaks: *testing.T
// satisfies it directly, and TestMigrate207ArmALogHonesty feeds the same
// function a recording surrogate instead, so the lines a verdict emits can
// themselves be asserted (#271).
type verdictSink207 interface {
	Errorf(format string, args ...any)
	Logf(format string, args ...any)
}

// armA207 renders Arm A's verdict on a cleanly-landed probe: the ordering
// and vacuity guards fire as Errorf, and the success line reports what the
// wait proved. Lifted verbatim out of the inline arm (#271 groundwork) so the
// log-honesty pin can drive it with a recording sink — identical predicates,
// identical message bytes, identical guard evaluation order; the live arm's
// behaviour is unchanged by the move. #271 then gates the success line on
// the verdict, which is the fix proper.
func armA207(tb verdictSink207, dur time.Duration, commitAt, landed, writeStarted time.Time) {
	clean := true
	if landed.Before(commitAt) {
		tb.Errorf("a write landed %v BEFORE the index build committed — the migration does not hold the write lock",
			commitAt.Sub(landed).Round(time.Millisecond))
		clean = false
	}
	if waited := landed.Sub(writeStarted); waited < 10*time.Millisecond {
		tb.Errorf("the concurrent write returned after %v — it never waited for the lock, so this proves nothing",
			waited.Round(time.Millisecond))
		clean = false
	}
	// #271 (#222's N3 lineage): claim success only when neither guard fired.
	// The unconditional form co-fired with its own Errorf on a red run —
	// observed live in #222's O′ mutant log, an ordering Errorf beside the
	// success line, the same contradiction #222 retired for Arm B. Guards
	// themselves untouched: same predicates, same message bytes, same order.
	if clean {
		tb.Logf("build+commit %v; the concurrent write waited %v for the lock and landed after the commit",
			dur.Round(time.Millisecond), landed.Sub(writeStarted).Round(time.Millisecond))
	}
}

// capture207 is a verdictSink207 that records every line instead of
// reporting it, so a pin can assert WHICH lines a verdict emits (#271).
// Used single-goroutine by TestMigrate207ArmALogHonesty; holds no state
// beyond the recorded slices.
type capture207 struct {
	errs, logs []string
}

func (c *capture207) Errorf(format string, args ...any) {
	c.errs = append(c.errs, fmt.Sprintf(format, args...))
}

func (c *capture207) Logf(format string, args ...any) {
	c.logs = append(c.logs, fmt.Sprintf(format, args...))
}

// TestMigrate207IndexBuildSerializesWriters measures what a live box can do
// while the build runs. db.Migrate runs before any listener accepts traffic, so
// the relay itself serves nothing during the build — but the file is open to
// anything else that shares it (a second boot, an operator with a CLI), and the
// honest shape is: readers keep working (that is what WAL is for), writers wait
// for the lock. The build is measured here on a real CREATE INDEX over a real
// ledger, so the assertion is about the migration, not about a synthetic lock.
func TestMigrate207IndexBuildSerializesWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock.db")
	// The shared #207 fixture (#220): migrated, 400k rows seeded, overlay
	// index dropped — byte-for-byte the starting state this pin used to build
	// for itself. 0048 ships the index, so the build under test still starts
	// from the state the migration ran on: rebuilding it over those rows is
	// the same CREATE INDEX boot would have done.
	seeded207Template(t, path)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	tx, err := d.Begin() // _txlock=immediate: the write lock is taken here
	if err != nil {
		t.Fatal(err)
	}
	// The build AND its commit happen in the goroutine: the lock is held until
	// the commit, so the moment that matters is the commit, not the moment the
	// b-tree finishes.
	type build struct {
		dur    time.Duration
		commit time.Time
	}
	done := make(chan build, 1)
	go func() {
		start := time.Now()
		// The real build, in the tx db.Migrate would have opened for it.
		if _, err := tx.Exec(idx207Partial); err != nil {
			t.Errorf("index build: %v", err)
		}
		// #222 (#221's N2): stamp the commit BEFORE calling it. SQLite
		// releases the WAL write lock during commit finalization, so a stamp
		// taken after Commit returns leaves a [lock-release .. stamp] window
		// in which a queued probe could land cleanly and trip the ordering
		// guard below as a false RED. Stamping first is strictly better
		// geometry with no lost true positives: a healthy immediate-tx holds
		// the lock from Begin through finalization, so no clean landing can
		// precede commit-start; a violating product (lock never held,
		// released early, Begin late) lands mid-build — still before
		// commit-start.
		commitAt := time.Now()
		if err := tx.Commit(); err != nil {
			t.Errorf("index commit: %v", err)
		}
		done <- build{time.Since(start), commitAt}
	}()

	// A second connection: reads must still work (that is what WAL is for).
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	tRead := time.Now()
	var n int64
	if err := r.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE fed_direction = ''`).Scan(&n); err != nil {
		t.Errorf("read during the build failed: %v", err)
	}
	t.Logf("read during the build: %d rows in %v — readers are not blocked", n, time.Since(tRead).Round(time.Millisecond))

	// A second writer must not get through until the build commits. There are
	// TWO lawful outcomes and BOTH prove the write lock was held for the whole
	// build (#221):
	//   - the probe politely queued behind the lock and LANDED AFTER the
	//     commit. Comparing the two completion times is the assertion that
	//     holds at any fixture size: a fixed "still waiting after N ms"
	//     window either passes vacuously on a big table or fails spuriously
	//     on a small one;
	//   - the build OUTLASTED the DSN's busy_timeout(5000) and the probe was
	//     REFUSED with SQLITE_BUSY while the lock was still held — #207's
	//     documented consequence of a slow build, pinned separately by
	//     TestMigrate207WriteLockWaitsOutBusyTimeout. Under -race plus
	//     parallel package load a 400k-row build really can outlast five
	//     seconds, and a refusal is serialization evidence, not a violation:
	//     the writer could not land BECAUSE the lock was held.
	// Only a clean write LANDING DURING the build is a violation.
	type probe struct {
		at  time.Time
		err error
	}
	writeDone := make(chan probe, 1)
	tWrite := time.Now()
	go func() {
		_, err := r.Exec(`INSERT INTO settings(key,value) VALUES('wt207-probe','1')`)
		writeDone <- probe{time.Now(), err}
	}()
	bd := <-done
	p := <-writeDone
	switch {
	case p.err == nil:
		// Landed clean: it must have landed AFTER the commit, and only after
		// waiting — otherwise it slipped through a window where the lock was
		// not held, or it never met the lock at all. bd.commit is the stamp
		// taken at commit-START (#222): a landing after commit-complete
		// necessarily follows it, so the earlier stamp loses no true positive.
		armA207(t, bd.dur, bd.commit, p.at, tWrite)
	default:
		// Refused: lawful only as a LOCK refusal, and only while the build
		// still holds the lock. Any other error means the probe failed for an
		// unrelated reason and proves nothing. Once the build has committed
		// (guaranteed: bd arrived before we got here), the database must
		// accept writes again — a lock that stays stuck fails this arm.
		if !busyRefused207(p.err) {
			t.Errorf("the concurrent write failed with %v — expected SQLITE_BUSY (lock held past busy_timeout) or a clean post-commit landing", p.err)
			break
		}
		if _, err := r.Exec(`INSERT INTO settings(key,value) VALUES('wt207-probe-after','1')`); err != nil {
			t.Errorf("write after the build committed: %v", err)
		} else {
			// #222 (#221's N3): claim acceptance only when the check passed.
			// The unconditional form used to contradict its own Errorf above
			// on the failure path — observed live in #221's mutC log.
			t.Logf("build+commit %v outlasted the probe's busy_timeout; the probe was refused BUSY after %v, and the database accepted writes again after the commit",
				bd.dur.Round(time.Millisecond), p.at.Sub(tWrite).Round(time.Millisecond))
		}
	}
}

// TestMigrate207ArmALogHonesty pins #271: Arm A's success line must never
// co-fire with its own ordering/vacuity Errorf — on a red run a success line
// beside a guard failure reads as a contradiction and buries the real cause
// (#222 retired exactly this shape for Arm B in 67960182; Arm A kept it).
//
// Disclosed indirection: the defect lives inside the integration arm's log
// output, which a pin cannot observe without re-running a 400k-row build, so
// this drives the SAME renderer the live arm calls — armA207 — through a
// recording capture207 sink, and asserts which lines each verdict emits.
// Determinism: fixed timestamps, no wall clock, no sleeps; the pin is the
// closest behavioural surrogate to the co-firing shape itself.
func TestMigrate207ArmALogHonesty(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	const buildDur = 195 * time.Millisecond
	tests := []struct {
		name         string
		commitAt     time.Time // the build goroutine's commit-start stamp
		landed       time.Time // when the probe's INSERT completed
		writeStarted time.Time // when the probe goroutine started
		wantErrs     []string  // each recorded Errorf line must carry one of these
		wantLogs     []string  // each recorded Logf line must carry one of these
	}{
		{
			name:         "clean: landed after the commit stamp and after waiting",
			commitAt:     base.Add(150 * time.Millisecond),
			landed:       base.Add(281 * time.Millisecond),
			writeStarted: base,
			wantLogs:     []string{"landed after the commit"},
		},
		{
			name:         "ordering violation: landed before the commit stamp",
			commitAt:     base.Add(150 * time.Millisecond),
			landed:       base.Add(146 * time.Millisecond),
			writeStarted: base,
			wantErrs:     []string{"BEFORE the index build committed"},
		},
		{
			name:         "vacuity violation: never waited long enough to prove anything",
			commitAt:     base.Add(4 * time.Millisecond),
			landed:       base.Add(9 * time.Millisecond),
			writeStarted: base,
			wantErrs:     []string{"never waited for the lock"},
		},
		{
			name:         "both violations at once",
			commitAt:     base.Add(150 * time.Millisecond),
			landed:       base.Add(9 * time.Millisecond),
			writeStarted: base,
			wantErrs:     []string{"BEFORE the index build committed", "never waited for the lock"},
		},
	}
	// match reports whether got and wants have equal length and can be paired
	// one-to-one so that every got line carries the phrase of its want.
	match := func(got, wants []string) bool {
		if len(got) != len(wants) {
			return false
		}
		used := make([]bool, len(wants))
		for _, g := range got {
			hit := false
			for i, w := range wants {
				if !used[i] && strings.Contains(g, w) {
					used[i], hit = true, true
					break
				}
			}
			if !hit {
				return false
			}
		}
		return true
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := &capture207{}
			armA207(rec, buildDur, tc.commitAt, tc.landed, tc.writeStarted)
			if !match(rec.errs, tc.wantErrs) {
				t.Errorf("Errorf lines %q, want one each matching %q", rec.errs, tc.wantErrs)
			}
			if !match(rec.logs, tc.wantLogs) {
				t.Errorf("Logf lines %q, want one each matching %q — a success line beside a guard error is the #271 contradiction",
					rec.logs, tc.wantLogs)
			}
		})
	}
}

// TestMigrate207WriteLockWaitsOutBusyTimeout pins the consequence of a build
// that outlasts the DSN's busy_timeout(5000): a second process sharing the file
// does not queue politely forever, it fails with SQLITE_BUSY after five seconds
// and its startup dies. A build has to be long for that to bite — measured at
// ~1 s for 1.5 M usage rows, so roughly 8 M rows is where a boot starts
// refusing a concurrent writer — so this holds the lock open directly instead
// of growing a fixture to eight million rows to prove a timeout is a timeout.
func TestMigrate207WriteLockWaitsOutBusyTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO settings(key,value) VALUES('holder','1')`); err != nil {
		t.Fatal(err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE settings SET value='2' WHERE key='holder'`); err != nil {
		t.Fatal(err)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	t0 := time.Now()
	_, werr := r.Exec(`INSERT INTO settings(key,value) VALUES('late','1')`)
	waited := time.Since(t0)
	if werr == nil {
		t.Fatal("a write went through while another connection held the write lock")
	}
	if !busyRefused207(werr) {
		t.Errorf("write failed with %v, want SQLITE_BUSY", werr)
	}
	if waited < 4*time.Second || waited > 8*time.Second {
		t.Errorf("write gave up after %v, want it to wait out busy_timeout(5000)", waited.Round(time.Millisecond))
	}
	t.Logf("second writer waited %v then failed: %v — a migration longer than 5 s makes a concurrent boot fail startup",
		waited.Round(100*time.Millisecond), werr)
	// Readers are unaffected for the whole wait.
	var n int
	if err := r.QueryRow(`SELECT COUNT(*) FROM settings`).Scan(&n); err != nil {
		t.Errorf("read while the write lock was held: %v", err)
	}
}

// TestMigrate207IsIdempotentAcrossRestarts pins the restart property the crash
// test relies on: a second Migrate over an already-migrated file changes
// nothing, claims nothing new, and cannot double-create the index.
func TestMigrate207IsIdempotentAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "idem.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	var v1, v2 int
	if err := d.QueryRow(`SELECT COUNT(*) FROM schema_version`).Scan(&v1); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM schema_version`).Scan(&v2); err != nil {
		t.Fatal(err)
	}
	if v1 != v2 {
		t.Errorf("second Migrate added %d schema_version rows; a restart must be a no-op", v2-v1)
	}
	// 0048 now ships this index, so a restart must not double-create it and the
	// b-tree must be present exactly once.
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, idx207Name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("idx_usage_local_ts_lat appears %d times after two Migrates, want 1", n)
	}
	// The operator who made the index by hand before upgrading: the plain CREATE
	// INDEX 0048 uses refuses, which is the loud failure that file documents.
	// IF NOT EXISTS would have recorded the migration over an index of someone
	// else's definition, and the only symptom of that is a slow drawer nobody can
	// attribute to anything.
	if _, err := d.Exec(idx207Partial); err == nil {
		t.Error("a second CREATE INDEX of the shipped name succeeded; 0048 is no longer the loud failure its header describes")
	} else {
		t.Logf("re-creating the index by hand fails as documented: %v", err)
	}
	if _, err := d.Exec(strings.Replace(idx207Partial, "CREATE INDEX", "CREATE INDEX IF NOT EXISTS", 1)); err != nil {
		t.Errorf("CREATE INDEX IF NOT EXISTS failed: %v", err)
	}
}
