package testfixture

import (
	"database/sql"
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
