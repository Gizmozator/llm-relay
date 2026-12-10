package testfixture

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"llm-relay/internal/db"
)

// The 109 converted fixtures rest on two promises of Migrated (#220 round 4,
// OCR [4]): the copy is schema-identical to a directly migrated database, and
// each caller gets a PRIVATE file. Both are pinned here; neither depends on
// timing. The named mutant — "Migrated returns the shared template DB without
// copying" — must kill the isolation pin (it cannot kill the identity pin: an
// alias has the same schema), which is why the pins ship as a pair.
//
// The TestMain below is suite hygiene, not a pin: this package's own binary
// builds a template (the pins call Migrated), so without it every run would
// leak the template directory into /tmp — the round-2 finding, applied at
// home.

func TestMain(m *testing.M) {
	code := m.Run()
	Cleanup()
	os.Exit(code)
}

func tableNames(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("listing tables: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scanning table name: %v", err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating tables: %v", err)
	}
	return names
}

func schemaVersions(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT version FROM schema_version ORDER BY version`)
	if err != nil {
		t.Fatalf("listing schema_version: %v", err)
	}
	defer rows.Close()
	var vers []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scanning schema_version: %v", err)
		}
		vers = append(vers, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating schema_version: %v", err)
	}
	return vers
}

func assertCount(t *testing.T, d *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := d.QueryRow(query).Scan(&got); err != nil {
		t.Fatalf("counting (%s): %v", query, err)
	}
	if got != want {
		t.Fatalf("%s = %d, want %d", query, got, want)
	}
}

// Pin 1 — schema identity: a Migrated database is byte-for-byte the starting
// state a direct Open+Migrate produces: the same table set and the same
// schema_version rows (the migration ledger the schema was built from).
func TestMigratedMatchesDirectMigration(t *testing.T) {
	got := Migrated(t, "got.db")

	dir := t.TempDir()
	want, err := db.Open(filepath.Join(dir, "want.db"))
	if err != nil {
		t.Fatalf("opening direct-migration database: %v", err)
	}
	t.Cleanup(func() { want.Close() })
	if err := db.Migrate(want); err != nil {
		t.Fatalf("migrating direct database: %v", err)
	}

	if g, w := strings.Join(tableNames(t, got), "\n"), strings.Join(tableNames(t, want), "\n"); g != w {
		t.Fatalf("table sets differ:\ngot:\n%s\nwant:\n%s", g, w)
	}
	if g, w := strings.Join(schemaVersions(t, got), "\n"), strings.Join(schemaVersions(t, want), "\n"); g != w {
		t.Fatalf("schema_version rows differ:\ngot:\n%s\nwant:\n%s", g, w)
	}
}

// Pin 2 — cross-caller isolation: a write through one caller's database is
// invisible to the next caller's copy. The sanity assertions run FIRST, so
// the absence checks below cannot pass vacuously (a silently broken INSERT
// would make both callers look equally empty).
func TestMigratedCopiesAreIsolatedPerCaller(t *testing.T) {
	a := Migrated(t, "a.db")
	if _, err := a.Exec(`INSERT INTO users(id,username,pass_hash,role,created_at)
		VALUES(999999,'zz-isolation-probe','h','user','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("writing through caller a: %v", err)
	}
	if _, err := a.Exec(`CREATE TABLE zz_probe_marker(x INTEGER)`); err != nil {
		t.Fatalf("creating marker table through caller a: %v", err)
	}

	// Sanity: both writes ARE visible through the writing handle.
	assertCount(t, a, `SELECT COUNT(*) FROM users WHERE username='zz-isolation-probe'`, 1)
	assertCount(t, a, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='zz_probe_marker'`, 1)

	b := Migrated(t, "b.db")
	assertCount(t, b, `SELECT COUNT(*) FROM users WHERE username='zz-isolation-probe'`, 0)
	assertCount(t, b, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='zz_probe_marker'`, 0)
}

// Pin 3 — post-cleanup retirement beats the stale build error (#270 item 2).
// After a FAILED build followed by Cleanup(), Migrated must report the
// documented "template unavailable — Cleanup() has run" retirement, not the
// original build failure.
//
// The state machine is driven directly rather than through a real failing
// build: sync.Once cannot be reset inside a binary, and an injectable-open-
// error seam would ship failure-injection machinery into every consumer
// suite (73 files at the time of writing). The simulated state — tmplErr set,
// tmplDir/tmplDB empty — is exactly what a failed build() leaves behind,
// because build() assigns tmplDir/tmplDB only on its success path.
//
// Non-vacuity is proven by revert-kill: restoring Cleanup()'s old shape
// (leaving tmplErr set) turns phase B red on the stale-error message, and
// phase A stays green either way — the pair pins the ORDER, not just one
// branch: a build error with no Cleanup must still surface as a build error.
func TestMigratedAfterCleanupReportsRetirementNotStaleError(t *testing.T) {
	once.Do(build) // settle the shared build regardless of -run selection

	savedErr, savedDir, savedDB := tmplErr, tmplDir, tmplDB
	t.Cleanup(func() { tmplErr, tmplDir, tmplDB = savedErr, savedDir, savedDB })

	const sentinel = "simulated build failure"
	setFailedBuildState := func() {
		tmplErr = errors.New(sentinel)
		tmplDir = ""
		tmplDB = ""
	}

	// Phase A — failed build, Cleanup NOT yet run: the real build error must
	// surface, not the retirement message.
	setFailedBuildState()
	tbA := &recordingTB{}
	runMigratedCapturingFatal(t, tbA)
	wantA := "testfixture: building the migrated template: " + sentinel
	if len(tbA.fatals) != 1 || tbA.fatals[0] != wantA {
		t.Fatalf("failed-build (no Cleanup) report = %q, want exactly %q", tbA.fatals, wantA)
	}

	// Phase B — the same failed-build aftermath, then Cleanup(): the
	// retirement message must win over the stale error.
	setFailedBuildState()
	Cleanup()
	tbB := &recordingTB{}
	runMigratedCapturingFatal(t, tbB)
	if len(tbB.fatals) != 1 {
		t.Fatalf("post-Cleanup report = %q, want exactly one fatal", tbB.fatals)
	}
	if !strings.Contains(tbB.fatals[0], "template unavailable") || !strings.Contains(tbB.fatals[0], "Cleanup() has run") {
		t.Errorf("post-Cleanup report = %q, want the retirement message", tbB.fatals[0])
	}
	if strings.Contains(tbB.fatals[0], "building the migrated template") {
		t.Errorf("post-Cleanup report carries the stale build error: %q", tbB.fatals[0])
	}
}

// fatalStop unwinds Migrated the way runtime.Goexit does for the real
// testing.TB: its Fatal/Fatalf never return, so execution must not fall
// through to the copy/open path below the checked branches.
type fatalStop struct{}

// recordingTB captures Migrated's fatal reports without aborting the test.
// testing.TB is embedded nil: any method beyond Helper/Fatal/Fatalf would
// nil-panic, which cannot happen on the branches under test — both terminate
// at the fatal call before touching TempDir/Cleanup.
type recordingTB struct {
	testing.TB
	fatals []string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Fatal(args ...any) {
	r.fatals = append(r.fatals, fmt.Sprint(args...))
	panic(fatalStop{})
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.fatals = append(r.fatals, fmt.Sprintf(format, args...))
	panic(fatalStop{})
}

func runMigratedCapturingFatal(t *testing.T, tb *recordingTB) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(fatalStop); !ok {
				panic(r)
			}
		}
	}()
	Migrated(tb, "retired.db")
}
