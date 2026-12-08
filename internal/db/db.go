// Package db opens the SQLite database and applies embedded migrations.
package db

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Open opens the database at path with WAL mode and sane busy handling.
// The parent directory is created if missing (fresh installs, scratch images).
func Open(path string) (*sql.DB, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("db dir %s: %w", dir, err)
		}
	}
	// _txlock=immediate: every Begin() starts BEGIN IMMEDIATE, taking the
	// write lock up front so busy_timeout(5000) waits out contention. With
	// the default deferred mode a tx that reads before writing (all guard
	// checks here) takes a read snapshot first; a commit on another
	// connection — the relay writes usage rows on every request — then
	// fails the write with SQLITE_BUSY_SNAPSHOT, which the busy handler
	// does NOT wait out. All Begin() users are write paths; plain
	// Query/QueryRow calls outside txs are unaffected and keep WAL
	// read concurrency.
	//
	// synchronous(NORMAL): WAL's standard pairing, and the one durability
	// trade this relay makes on purpose. SQLite's default is FULL, which
	// fsyncs the WAL at every commit that wrote anything, and until #193 the
	// usage recorder committed twice per proxied request (the usage row, then
	// the key touch) — so that fsync was the ceiling on sustained write
	// throughput. It now commits once per batch of up to 64 events, and
	// measured against this DSN FULL and OFF cost the same on this box
	// (usage-and-retention.md → What the batching is worth), which is the
	// point of the trade rather than a contradiction of it: NORMAL is what
	// makes the remaining commits cheap. What _txlock=immediate does and does
	// not cost: a tx that writes nothing writes no WAL frames and pays no
	// fsync (measured: a read-only tx costs the same under FULL and NORMAL), so
	// the forced BEGIN IMMEDIATE is not itself the bill. It matters because it
	// makes every guard-checked WRITE tx a write tx from the start, so those
	// commits pay the fsync instead of only the ones that got as far as a
	// write. NORMAL fsyncs only at checkpoints: nothing is lost on a process
	// crash or a clean restart (the OS still has the bytes), and the
	// database cannot corrupt — only an OS crash or power loss can drop the
	// transactions since the last WAL checkpoint. Those would be billing and
	// fairness rows, and the operator who loses them loses less than the
	// relay that pays an fsync per commit. Deliberate, not an oversight: see
	// docs/userguide/deployment.md.
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("db open: %w", err)
	}
	// One writer at a time keeps SQLite happy; a few readers may run in
	// parallel against the WAL snapshot.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("db ping: %w", err)
	}
	// The DB holds password hashes, API keys and backend credentials: keep it
	// owner-only even if the file or an earlier umask left it world-readable.
	if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		db.Close()
		return nil, fmt.Errorf("db chmod %s: %w", path, err)
	}
	// The WAL sidecars carry the same secrets as the main file (uncommitted
	// and un-checkpointed transactions ride in -wal; -shm indexes it), so
	// they get the same owner-only mode. They may not exist yet on a fresh
	// database — that is not an error; the FIRST write (Migrate) creates
	// them, inheriting the process umask, so callers must run ChmodSidecars
	// again after Migrate — or just call OpenAndMigrate, which owns the
	// whole ordering.
	if err := ChmodSidecars(path); err != nil {
		db.Close()
		// ChmodSidecars already names the failing path (the sidecar, not
		// the main file) — wrapping it with the same prefix again would
		// double the message and blame the wrong file.
		return nil, err
	}
	return db, nil
}

// OpenAndMigrate owns the full open ritual: Open → Migrate → ChmodSidecars.
// Migrate's first write creates the WAL sidecars AFTER Open's chmod loop,
// inheriting the process umask — a caller that runs Migrate without the
// follow-up chmod ships a group/world-readable -wal holding hashes and API
// keys for the process's whole life. Entrypoints must use this (or repeat
// the chmod themselves) rather than hand-assembling the sequence.
func OpenAndMigrate(path string) (*sql.DB, error) {
	db, err := Open(path)
	if err != nil {
		return nil, err
	}
	if err := Migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := ChmodSidecars(path); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// ChmodSidecars applies the owner-only mode to the WAL sidecars of path,
// ignoring the fresh-database case where they do not exist yet. On a fresh
// database -wal/-shm are created by the FIRST write — Migrate's schema
// insert, after Open's chmod loop — and inherit the process umask, so
// callers must run this again right after a successful Migrate; without
// that, the sidecar carrying un-checkpointed hashes and keys stays
// group/world-readable for the process's whole life.
func ChmodSidecars(path string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("db chmod %s: %w", path+suffix, err)
		}
	}
	return nil
}

// Migrate applies embedded .sql files in filename order, each in a
// transaction, tracked in schema_version. Re-running is a no-op.
func Migrate(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (
		version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("schema_version: %w", err)
	}

	files, err := migrations.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		content, err := migrations.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("begin %s: %w", name, err)
		}
		// The applied-check runs INSIDE the tx (#40). Outside, two
		// processes booting against one file both read exists==0 and both
		// apply: the second aborts on the DDL ("table already exists") or
		// on the schema_version PRIMARY KEY, and its startup dies on a
		// migration that already succeeded. The DSN sets _txlock=immediate,
		// so Begin takes the write lock here: the second process blocks,
		// then reads exists==1 after the first commits and skips cleanly.
		var exists int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM schema_version WHERE version = ?`, name).Scan(&exists); err != nil {
			tx.Rollback()
			return fmt.Errorf("check %s: %w", name, err)
		}
		if exists > 0 {
			tx.Rollback()
			continue
		}
		if _, err := tx.Exec(string(content)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_version(version, applied_at) VALUES (?, strftime('%Y-%m-%dT%H:%M:%SZ','now'))`, name); err != nil {
			tx.Rollback()
			return fmt.Errorf("record %s: %w", name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit %s: %w", name, err)
		}
		log.Printf("migration applied: %s", name)
	}
	return nil
}
