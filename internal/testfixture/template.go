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
// runs do not leak the template directory into the OS temp dir. Cleanup also
// RETIRES the cache: there are no rebuild semantics — sync.Once cannot be
// reset — so a mid-suite Cleanup makes later Migrated calls fail loudly with
// "template unavailable" instead of mysteriously reusing stale paths.
package testfixture

import (
	"database/sql"
	"fmt"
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
	// OpenAndMigrate owns the documented open ritual (#270): Migrate's first
	// write creates the WAL sidecars AFTER Open's chmod loop, inheriting the
	// process umask, so the follow-up ChmodSidecars must not be skipped by
	// hand-assembling the sequence. OpenAndMigrate closes the handle itself
	// on every failure path, so the cleanup below is the temp dir only.
	d, err := db.OpenAndMigrate(path)
	if err != nil {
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
	// Single-file property: the TRUNCATE checkpoint above folds the WAL back
	// into template.db, so after a clean Close neither sidecar may carry
	// content. A busy checkpoint leaves frames behind — and its status arrives
	// in a row this code discards — which would silently yield a template
	// missing migrated content (#220 round 4, OCR [3]). Fail loudly instead.
	if err := assertSingleFile(path); err != nil {
		os.RemoveAll(dir)
		tmplErr = err
		return
	}
	tmplDir = dir
	tmplDB = path
}

// assertSingleFile fails when a NON-EMPTY -wal/-shm sidecar survives next to
// path: those bytes belong in the main file once the checkpoint folded them,
// and copying path alone would lose them. Empty or absent sidecars are
// benign leftovers of the close sequence.
func assertSingleFile(path string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		if fi, err := os.Stat(path + suffix); err == nil && fi.Size() > 0 {
			return fmt.Errorf("%s survived non-empty (%d bytes) after checkpoint+Close — busy WAL; a copy of the main file alone would be an incomplete template", path+suffix, fi.Size())
		}
	}
	return nil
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
	if tmplDir == "" {
		// Cleanup has run: the cache is process-lifetime and sync.Once cannot
		// be reset, so there is nothing to rebuild from. Say exactly that —
		// falling through would surface as a misleading no-such-file from a
		// stale template path.
		t.Fatal("testfixture: template unavailable — Cleanup() has run; the cache is process-lifetime")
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

// Cleanup removes the template directory and RETIRES the cache: later
// Migrated calls fail loudly ("template unavailable") because sync.Once
// cannot be reset — there are deliberately no rebuild semantics. Idempotent,
// and safe to call when no template was ever built (a test binary that never
// calls Migrated, or a re-exec'd child that takes an early branch, for
// example). Call it from TestMain after m.Run(), never mid-suite.
func Cleanup() {
	if tmplDir != "" {
		os.RemoveAll(tmplDir)
	}
	tmplDir = ""
	tmplDB = ""
	// Retire a stale build error too (#270): Migrated checks tmplErr BEFORE
	// tmplDir == "", so leaving it set makes post-Cleanup calls report the
	// original build failure instead of the retirement message documented
	// above. Clearing here — rather than reordering Migrated's checks —
	// keeps the failed-build-without-Cleanup case honest: there the build
	// error IS the right thing to report, and a check reorder would mask it
	// behind "Cleanup() has run" when Cleanup never ran.
	tmplErr = nil
}
