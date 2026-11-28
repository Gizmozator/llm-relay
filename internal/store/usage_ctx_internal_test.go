// scan2 #76 store side: InsertUsageContext/TouchKeyContext must honor ctx
// cancellation while waiting for a pooled connection (the acquisition wait
// is the unbounded one under pool exhaustion).
package store

import (
	"context"
	"testing"

	"llm-relay/internal/db"
)

func TestInsertUsageContextHonorsCancel(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/ctx.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Sole conn held: the insert can only sit in conn acquisition, where a
	// canceled ctx releases it deterministically.
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := InsertUsageContext(ctx, d, &UsageEvent{TS: "2026-11-28T12:00:00Z"}); err == nil {
		t.Error("insert on a canceled ctx over an exhausted pool must fail")
	}
	if err := TouchKeyContext(ctx, d, 1, "2026-11-28T12:00:00Z"); err == nil {
		t.Error("touch on a canceled ctx over an exhausted pool must fail")
	}
}
