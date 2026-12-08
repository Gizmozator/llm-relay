package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"modernc.org/sqlite"
)

// wantDSNPragmas is the DSN's contract as SQLite itself reports it. A DSN
// parameter the driver ignores or misspells reads back as SQLite's own
// default, and the defaults are NOT what this relay wants: journal_mode would
// be "delete", busy_timeout 0, foreign_keys off, synchronous FULL. So the
// values are read back rather than trusted — the only proof a _pragma took
// effect is the pragma reporting it. #184 is the reason this pin exists:
// `synchronous` was never set, so the relay ran WAL at FULL for its whole life
// and nothing in the code said so.
var wantDSNPragmas = map[string]string{
	// journal_mode is the one pragma here that is NOT per-connection state:
	// WAL is recorded in the database file, so opening an existing WAL
	// database reads back "wal" even if the DSN stopped asking for it — the
	// "open existing" and OpenAndMigrate cases below would pass on a file
	// that merely inherited WAL. The pin still holds because the FRESH-CREATE
	// case runs first, on a file with no WAL to inherit, where a dropped
	// parameter reads back "delete". Do not delete that case as redundant.
	"journal_mode": "wal",
	"busy_timeout": "5000", // the wait _txlock=immediate depends on
	"foreign_keys": "1",    // SQLite leaves FK enforcement off
	"synchronous":  "1",    // NORMAL; 2 (FULL) is the SQLite default
}

// pragmaValue reads one PRAGMA off one connection. The numeric pragmas come
// back as int64 and journal_mode as a string, so the value is normalised with
// fmt.Sprint rather than guessing a Go type per name.
func pragmaValue(t *testing.T, c *sql.Conn, name string) string {
	t.Helper()
	var v any
	if err := c.QueryRowContext(context.Background(), "PRAGMA "+name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return fmt.Sprint(v)
}

// checkDSNPragmas asserts every pooled connection of d carries the DSN's
// pragmas. synchronous and foreign_keys are PER-CONNECTION state (they live in
// the connection handle, not the file), and the driver applies the DSN inside
// newConn — so a connection the pool opens later must carry them too. Holding
// MaxOpenConns connections at once forces the pool to hand out distinct ones;
// asking for a single Conn would only ever prove the first.
func checkDSNPragmas(t *testing.T, d *sql.DB, label string) {
	t.Helper()
	ctx := context.Background()
	n := d.Stats().MaxOpenConnections
	conns := make([]*sql.Conn, 0, n)
	for i := 0; i < n; i++ {
		c, err := d.Conn(ctx)
		if err != nil {
			t.Fatalf("%s: conn %d: %v", label, i, err)
		}
		conns = append(conns, c)
	}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i, c := range conns {
		for name, want := range wantDSNPragmas {
			if got := pragmaValue(t, c, name); got != want {
				t.Errorf("%s: connection %d PRAGMA %s = %s, want %s", label, i, name, got, want)
			}
		}
	}
}

// TestDSNPragmasAreEffective pins the effective pragma values on every path
// that opens the database: a fresh create, a database reopened after Migrate
// (a restart), and OpenAndMigrate, which is what the entrypoint calls.
func TestDSNPragmasAreEffective(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pragma.db")

	fresh, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	checkDSNPragmas(t, fresh, "fresh create")
	if err := Migrate(fresh); err != nil {
		t.Fatal(err)
	}
	checkDSNPragmas(t, fresh, "after Migrate")
	fresh.Close()

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	checkDSNPragmas(t, reopened, "open existing")

	boot, err := OpenAndMigrate(filepath.Join(t.TempDir(), "boot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer boot.Close()
	checkDSNPragmas(t, boot, "OpenAndMigrate")
}

// isBusyErr reports whether err is SQLite's "database is locked" code: the
// primary 5 (SQLITE_BUSY) or an extended variant of it — the driver reports
// extended codes, so a write shut out by another connection's read snapshot
// arrives as 515 (SQLITE_BUSY_SNAPSHOT). Both mean the same thing to the pin
// below: somebody else held the write lock. A generic error is NOT enough —
// even one whose message says "database is locked" — because the pin exists to
// prove _txlock took the write lock at Begin(), and only the driver's own
// result code proves that.
func isBusyErr(err error) bool {
	var serr *sqlite.Error
	return errors.As(err, &serr) && serr.Code()&0xff == 5 // SQLITE_BUSY family
}

// TestTxlockImmediateTakesTheWriteLockAtBegin pins _txlock=immediate
// deterministically, as a complement to TestWriteTxSerializeUnderConcurrentCommits
// (which can only show the bug when the interleaving happens to land). With
// _txlock=immediate, Begin() alone takes the write lock, so a second handle is
// shut out before the first tx has written anything. With the driver default
// (deferred) a read-only tx holds only a WAL read snapshot, which shuts
// nobody out — the second handle writes freely, and that is exactly the state
// that later fails the first tx's write with SQLITE_BUSY_SNAPSHOT. The second
// handle drops its own busy_timeout to 0 so contention fails at once instead
// of waiting out the DSN's 5000 ms, and the failure must be SQLITE_BUSY — not
// merely "some error" — so the pin can only pass for the reason it exists.
func TestTxlockImmediateTakesTheWriteLockAtBegin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "txlock.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}

	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM settings`).Scan(&n); err != nil {
		t.Fatal(err)
	}

	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	ctx := context.Background()
	c, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	_, err = c.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES('txlock','x')`)
	if err == nil {
		t.Fatal("a second handle wrote while an open tx held the database: " +
			"_txlock=immediate is not in effect, Begin() took no write lock")
	}
	// Failing is not enough — the failure has to BE the lock. A bare
	// err != nil would also be satisfied by a constraint violation, a schema
	// change or a closed handle, and the pin would go vacuous the day the
	// INSERT stops working for an unrelated reason.
	if !isBusyErr(err) {
		t.Fatalf("the second handle failed with %v, want SQLITE_BUSY: the write was shut "+
			"out for a reason other than the lock, which proves nothing about _txlock", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
