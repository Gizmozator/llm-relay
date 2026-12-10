// #274: the unit-level teeth for the two ctx-aware store reads the
// dashboard hot path now uses (UserByIDContext, GetSettingContext).
//
// Position, disclosed exactly as #292's store pin discloses its own: these
// CANNOT compile against the pre-fix tree (the functions did not exist), so
// the fail-first evidence for the gap lives in internal/api's
// hotpath274_test.go pins — all six sites, behavioural, red on pristine.
// These pins are green at birth against the fix; their job is the mutation
// direction: revert either body to a bare db.QueryRow and every wedge arm
// below parks instead of answering.
//
// Shape: the #187/#292 pair minus the queued-cancel phase — that phase
// needs a sleep to order itself (#292 ships one), and #268's determinism
// law keeps sleeps out of these pins. The api-level cancel arms already
// cover the acquisition-queue wake end to end (pre-cancelled ctx against a
// real wedge IS the queued read's path), so nothing is lost by omission.
//
// Each phase seeds a real row FIRST, so "answered with data" is observable
// and a cancelled read that smuggles the seeded value back (the read that
// ran anyway) fails; the healthy control after the wedge lifts proves the
// earlier cancellations were the pool's doing, not a broken read.
package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestUserByIDContextHonoursCancellation(t *testing.T) {
	d := migratedDB(t)
	seeded, err := store.CreateUser(d, "hotpath274", "", "not-a-real-hash", "user")
	if err != nil {
		t.Fatal(err)
	}

	// Wedge the pool: one connection, held by an open tx — any read that
	// cannot be cancelled queues for it forever.
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		tx.Rollback()
		d.SetMaxOpenConns(4)
	}()

	// Cancelled before the read begins: context.Canceled at once, and never
	// the seeded row (a data answer alongside a cancellation would be the
	// read that ran anyway).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	type result struct {
		u   *store.User
		err error
	}
	done := make(chan result, 1)
	go func() {
		u, err := store.UserByIDContext(ctx, d, seeded.ID)
		done <- result{u, err}
	}()
	select {
	case res := <-done:
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("cancelled read: err = %v, want context.Canceled", res.err)
		}
		if res.u != nil {
			t.Error("cancelled read answered with the SEEDED row — it ran despite the cancellation")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("UserByIDContext outlived its cancelled ctx: still queued for a pooled connection (#274)")
	}

	// The control: wedge lifted, live ctx, the honest row back. A read
	// broken in the phase above cannot produce this.
	tx.Rollback()
	d.SetMaxOpenConns(4)
	got, err := store.UserByIDContext(context.Background(), d, seeded.ID)
	if err != nil {
		t.Fatalf("healthy read after recovery: %v", err)
	}
	if got == nil || got.ID != seeded.ID || got.Username != seeded.Username {
		t.Fatalf("healthy read = %+v, want the seeded %+v", got, seeded)
	}
}

func TestGetSettingContextHonoursCancellation(t *testing.T) {
	d := migratedDB(t)
	const key = "hotpath274_currency"
	if err := store.SetSetting(d, key, "EUR"); err != nil {
		t.Fatal(err)
	}

	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		tx.Rollback()
		d.SetMaxOpenConns(4)
	}()

	// Cancelled before the read begins: context.Canceled — and NOT
	// ErrNotFound. The two must stay distinguishable: a reader that folds
	// every error into ErrNotFound would tell the currency caller "unset
	// (default EUR)" where the truth is "the store did not answer", and
	// would hide the wedge from every fail-closed caller.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	type result struct {
		v   string
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := store.GetSettingContext(ctx, d, key)
		done <- result{v, err}
	}()
	select {
	case res := <-done:
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("cancelled read: err = %v, want context.Canceled (not ErrNotFound, not nil)", res.err)
		}
		if errors.Is(res.err, store.ErrNotFound) {
			t.Error("cancelled read folded into ErrNotFound — the wedge would be invisible to fail-closed callers")
		}
		if res.v != "" {
			t.Errorf("cancelled read answered with the seeded value %q — it ran despite the cancellation", res.v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GetSettingContext outlived its cancelled ctx: still queued for a pooled connection (#274)")
	}

	// The control: wedge lifted, live ctx, the seeded value back.
	tx.Rollback()
	d.SetMaxOpenConns(4)
	got, err := store.GetSettingContext(context.Background(), d, key)
	if err != nil {
		t.Fatalf("healthy read after recovery: %v", err)
	}
	if got != "EUR" {
		t.Fatalf("healthy read = %q, want EUR", got)
	}
}
