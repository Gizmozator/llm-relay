// Regression test for the scan-2 Go fix batch (db): the WAL sidecars are
// created by Migrate's FIRST write — after Open's chmod loop — so they
// inherit the process umask until ChmodSidecars runs again (#21).
package db

import (
	"os"
	"syscall"
	"testing"
)

func TestChmodSidecarsAfterMigrate(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)

	path := t.TempDir() + "/x.db"
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d); err != nil {
		t.Fatal(err)
	}
	wal := path + "-wal"
	fi, err := os.Stat(wal)
	if err != nil {
		t.Fatalf("the -wal sidecar must exist after Migrate's first write: %v", err)
	}
	if fi.Mode().Perm()&0o077 == 0 {
		t.Logf("sidecar already owner-only before the fix call (umask %v)", old)
	}
	if err := ChmodSidecars(path); err != nil {
		t.Fatal(err)
	}
	fi, err = os.Stat(wal)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("wal sidecar mode = %04o after ChmodSidecars, want owner-only", fi.Mode().Perm())
	}
}
