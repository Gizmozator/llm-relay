// Package testfixture gives a test binary ONE shared, pre-migrated SQLite
// template instead of a per-test Open+Migrate run (#220).
//
// The heavy fixtures in this repo (store, api, fed, proxy) each open a fresh
// database and apply all embedded migrations per test. The migration set is
// embedded and fixed, so the post-Migrate state of a fresh file is a pure
// function of it — the same 48-transaction build was being paid hundreds of
// times per suite run, and under -race (which instruments every memory
// access of modernc's pure-Go SQL engine) one Open+Migrate measured 627 ms
// on the 32-core dev box against 25 ms plain. That repetition, not the tests,
// was the bill.
//
// Migrated builds the template ONCE per test binary (sync.Once), then hands
// each caller a byte-copy of it inside the caller's own t.TempDir(): the
// starting state is the same freshly-migrated empty schema the per-test
// Migrate produced, the file is private to the caller, and nothing about what
// a test may mutate changes. Isolation is identical to building per test —
// only the build is shared, read-only.
//
// Tests that need a pre-migration, corrupt, specially-shaped, or seeded
// database must NOT use this — they keep building their own, exactly as
// before. internal/db's #207 fixtures have their own seeded-template helper
// in migration207_test.go for the same reason at 400k-row scale.
//
// Packages that use testfixture should call Cleanup from TestMain so repeated
// runs do not leak the template directory into the OS temp dir.
package testfixture

import (
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"llm-relay/internal/db"
)

var (
	once    sync.Once
	tmplDir string
	tmplDB  string
	tmplErr error
)

// build migrates one template file and folds its WAL into the main file, so a
// plain copy of the .db is the whole database.
func build() {
	dir, err := os.MkdirTemp("", "llm-relay-testfixture-")
	if err != nil {
		tmplErr = err
		return
	}
	path := filepath.Join(dir, "template.db")
	d, err := db.Open(path)
	if err != nil {
		os.RemoveAll(dir)
		tmplErr = err
		return
	}
	if err := db.Migrate(d); err != nil {
		d.Close()
		os.RemoveAll(dir)
		tmplErr = err
		return
	}
	// A clean Close of the last connection checkpoints the WAL, but making
	// the single-file property explicit keeps the copy honest even if a side
	//car survives: after TRUNCATE, -wal is empty and the .db carries everything.
	if _, err := d.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		d.Close()
		os.RemoveAll(dir)
		tmplErr = err
		return
	}
	if err := d.Close(); err != nil {
		os.RemoveAll(dir)
		tmplErr = err
		return
	}
	if _, err := os.Stat(path); err != nil {
		os.RemoveAll(dir)
		tmplErr = err
		return
	}
	tmplDir = dir
	tmplDB = path
}

// Migrated returns an open database at a fresh copy of the shared migrated
// template, in the caller's own temp dir, closed at test cleanup. name is the
// file name inside the caller's temp dir (kept for debuggability; it was the
// per-test file name before).
func Migrated(t testing.TB, name string) *sql.DB {
	t.Helper()
	once.Do(build)
	if tmplErr != nil {
		t.Fatalf("testfixture: building the migrated template: %v", tmplErr)
	}
	if name == "" {
		name = "test.db"
	}
	dst := filepath.Join(t.TempDir(), name)
	if err := copyFile(tmplDB, dst); err != nil {
		t.Fatalf("testfixture: copying template to %s: %v", dst, err)
	}
	d, err := db.Open(dst)
	if err != nil {
		t.Fatalf("testfixture: opening %s: %v", dst, err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Cleanup removes the template directory. Safe to call when no template was
// built (a test binary that never calls Migrated, or a re-exec'd child that
// takes an early branch, for example).
func Cleanup() {
	if tmplDir != "" {
		os.RemoveAll(tmplDir)
	}
}
