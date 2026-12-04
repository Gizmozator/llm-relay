// Scan-3 store batch (#136), store.go internals: the CreateKey clock sample
// and the fast-pass master switch.
package store

import (
	"fmt"
	"testing"
)

// #136: the INSERT and the returned struct must carry the SAME timestamp —
// two now() samples straddling a second boundary made the create response
// disagree with the stored (and later listed) created_at.
func TestCreateKeySingleTimestamp(t *testing.T) {
	d := intMigratedDB(t)
	u, err := CreateUser(d, "u1", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	real := now
	ticks := 0
	now = func() string {
		ticks++
		return fmt.Sprintf("2026-12-05T00:00:%02dZ", ticks)
	}
	t.Cleanup(func() { now = real })
	k, err := CreateKey(d, u.ID, "k", "hash", "pre")
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := d.QueryRow(`SELECT created_at FROM api_keys WHERE id=?`, k.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != k.CreatedAt {
		t.Fatalf("returned CreatedAt %q != stored %q (the clock was sampled twice)", k.CreatedAt, stored)
	}
}

// #136: with fastpass_mode=off the schedule is an inert column the off
// branch clears — a stale stored value must not 400 the atomic "turn
// everything off" PATCH. Mode ON still validates it.
func TestFastpassOffIgnoresStaleSchedule(t *testing.T) {
	d := intMigratedDB(t)
	be, err := CreateBackend(d, "b", "http://b:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := CreateModel(d, be.ID, "u", "m")
	if err != nil {
		t.Fatal(err)
	}
	stale := `UPDATE models SET fastpass_schedule='not a schedule', concurrency_limit=4 WHERE id=?`
	if _, err := d.Exec(stale, m.ID); err != nil {
		t.Fatal(err)
	}
	off := "off"
	if _, err := UpdateModelPatch(d, m.ID, ModelPatch{FastpassMode: &off}); err != nil {
		t.Fatalf("off PATCH over a stale schedule = %v, want success (off wins)", err)
	}
	var sched string
	if err := d.QueryRow(`SELECT fastpass_schedule FROM models WHERE id=?`, m.ID).Scan(&sched); err != nil {
		t.Fatal(err)
	}
	if sched != "" {
		t.Fatalf("schedule = %q, want cleared by the off branch", sched)
	}
	// Control: the same stale value with mode ON is still refused.
	if _, err := d.Exec(stale, m.ID); err != nil {
		t.Fatal(err)
	}
	owner := "owner"
	if _, err := UpdateModelPatch(d, m.ID, ModelPatch{FastpassMode: &owner}); err == nil {
		t.Fatal("mode-on PATCH over an invalid schedule must still be refused")
	}
}
