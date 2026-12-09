// Catalog numerics at fed ingest (#244): concurrency_limit and
// busy_threshold_pct ride a peer's catalog frame into the models columns
// through UpsertFedModelGated's four write sites — the birth-gated INSERT,
// the #128 auto-accept INSERT (both via insertMaterializedModel), and the
// three UPDATE arms (price-pending, birth-gated re-push, plain apply). Every
// sibling field is quarantined at that seam (fast-pass, output limits,
// modalities, bench speed, identity); these two columns were not, so a lying
// or buggy partner could land values no local door would accept: the admin
// PATCH doors refuse a negative concurrency_limit ("values cannot be negative")
// and bound busy_threshold_pct to 0-10000 ("0 = default 80").
//
// Sentinel truth table, verified against the consumers before the fix:
//
//	concurrency_limit: schema default 0 (migration 0003), and 0 IS the
//	  local "undeclared" state — admission.go's Spec comment says "0 = no
//	  permanent gate" and every gate check is `> 0`, the utilization pool fold
//	  treats 0 as unknown. A NEGATIVE corrupts those: the pool sum subtracts
//	  it without setting the unknown flag, and no `> 0` check ever fires.
//	  Quarantine: < 0 -> 0. No ceiling: neither door states one.
//	busy_threshold_pct: 0 means "default" everywhere — the INSERT arms'
//	  orDefault(v, 80) fires on exactly v == 0, and all three
//	  deriveStatus call sites coerce thr <= 0 to the 80.0 proxy default.
//	  Quarantine: < 0 -> 0 (which keeps the orDefault/default path), > 10000
//	  -> 10000 (the admin door's ceiling). NOTE the deliberate asymmetry this
//	  preserves: the INSERT arms normalize through orDefault and store 80,
//	  while the UPDATE arms write the quarantined claim verbatim and store 0 —
//	  both read as the same default downstream, and 0-in-column is a state the
//	  admin PATCH itself writes ("0 = default 80").
package store_test

import (
	"database/sql"
	"testing"

	"llm-relay/internal/store"
)

// storedCapacity reads one row's two quarantined columns back as stored.
func storedCapacity(t *testing.T, d *sql.DB, name string) (int64, int64) {
	t.Helper()
	var conc, busy int64
	if err := d.QueryRow(`SELECT concurrency_limit, busy_threshold_pct FROM models WHERE name=?`,
		name).Scan(&conc, &busy); err != nil {
		t.Fatalf("read capacity numerics for %q: %v", name, err)
	}
	return conc, busy
}

// The birth-gated INSERT arm: a frame claiming concurrency_limit=-3 /
// busy_threshold_pct=-5 must not land the raw claims. Pre-fix the row stores
// -3 / -5 verbatim (orDefault fires only on 0, so -5 sails through it).
func TestUpsertFedModelIngestClampInsertArm(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/clamp-ins", UpstreamModel: "ins",
		PriceIn: 1, PriceOut: 2, ConcurrencyLimit: -3, BusyThresholdPct: -5}
	gate, err := store.UpsertFedModelGated(d, syn.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if gate != store.PriceGateBirth {
		t.Fatalf("gate = %v, want birth", gate)
	}
	conc, busy := storedCapacity(t, d, "hub/clamp-ins")
	if conc != 0 {
		t.Errorf("insert stored concurrency_limit=%d, want 0 (a negative cap is garbage that reads as undeclared)", conc)
	}
	if busy != 80 {
		t.Errorf("insert stored busy_threshold_pct=%d, want 80 (clamped 0 keeps the orDefault->80 path)", busy)
	}
}

// The birth-gated re-push UPDATE arm (#124): an equal-price re-push of a
// birth-gated row keeps the gate but still rewrites the non-price columns —
// so it must quarantine the same garbage the INSERT arm did. The insert left
// 80 (orDefault); this arm writes the quarantined claim verbatim, so 0 is the
// honest expectation here (0 = default at every reader), and the 80->0 move
// also proves THIS arm wrote rather than the row merely surviving.
func TestUpsertFedModelIngestClampBirthGateRepushArm(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/clamp-repush", UpstreamModel: "repush",
		PriceIn: 3, PriceOut: 4, ConcurrencyLimit: -3, BusyThresholdPct: -5}
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := d.QueryRow(`SELECT price_pending FROM models WHERE name='hub/clamp-repush'`).
		Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatal("a birth gate must survive an equal-price re-push (#124)")
	}
	conc, busy := storedCapacity(t, d, "hub/clamp-repush")
	if conc != 0 {
		t.Errorf("birth-gated re-push stored concurrency_limit=%d, want 0", conc)
	}
	if busy != 0 {
		t.Errorf("birth-gated re-push stored busy_threshold_pct=%d, want 0 (update arms write the quarantined claim verbatim; 0 = default at every reader)", busy)
	}
}

// The plain-apply and price-pending UPDATE arms: after the birth price is
// accepted, a garbage re-push at the stored prices lands through the plain
// arm; a repricing garbage push lands through the price-pending arm (the
// non-price fields still apply while the price awaits acceptance, #59).
func TestUpsertFedModelIngestClampApplyAndPendingArms(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/clamp-arms", UpstreamModel: "arms",
		PriceIn: 1, PriceOut: 2, ConcurrencyLimit: 4, BusyThresholdPct: 55}
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/clamp-arms'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatal(err)
	}
	// Plain apply: same prices, garbage numerics.
	in.ConcurrencyLimit, in.BusyThresholdPct = -3, -5
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	conc, busy := storedCapacity(t, d, "hub/clamp-arms")
	if conc != 0 || busy != 0 {
		t.Errorf("plain-apply arm stored concurrency_limit=%d busy_threshold_pct=%d, want 0 / 0", conc, busy)
	}
	// Price-pending: a reprice arms the #59 gate, and the non-price columns
	// still carry the frame's (quarantined) claims. The 1e15 threshold pins
	// the ceiling on this arm too: the row must NOT keep the 0 the previous
	// push left, and must not carry the absurd claim either.
	in.PriceIn = 9
	in.ConcurrencyLimit, in.BusyThresholdPct = -9, 1_000_000_000_000_000
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := d.QueryRow(`SELECT price_pending FROM models WHERE name='hub/clamp-arms'`).
		Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatal("price gate did not arm")
	}
	conc, busy = storedCapacity(t, d, "hub/clamp-arms")
	if conc != 0 {
		t.Errorf("price-pending arm stored concurrency_limit=%d, want 0", conc)
	}
	if busy != 10000 {
		t.Errorf("price-pending arm stored busy_threshold_pct=%d, want 10000 (the admin door's ceiling)", busy)
	}
}

// The ceiling and the zero sentinel on the INSERT arm. The ceiling pin is
// RED pre-fix (1e15 lands verbatim); the zero-sentinel pins are GREEN both
// pre- and post-fix BY DESIGN — they document the semantics the clamp must
// preserve, not the defect: orDefault fires on exactly 0, so an explicit 0
// threshold stores as 80 and a 0 cap stores as undeclared, exactly as before.
func TestUpsertFedModelIngestClampCeilingAndZeroSentinel(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	ceil := store.FedModelInput{Name: "hub/ceil-ins", UpstreamModel: "ceil",
		PriceIn: 1, PriceOut: 2, ConcurrencyLimit: 7, BusyThresholdPct: 1_000_000_000_000_000}
	if _, err := store.UpsertFedModelGated(d, syn.ID, ceil); err != nil {
		t.Fatal(err)
	}
	conc, busy := storedCapacity(t, d, "hub/ceil-ins")
	if busy != 10000 {
		t.Errorf("insert stored busy_threshold_pct=%d, want 10000 (the admin door's ceiling)", busy)
	}
	if conc != 7 {
		t.Errorf("insert stored concurrency_limit=%d, want 7 (no ceiling: neither door states one)", conc)
	}
	sentinel := store.FedModelInput{Name: "hub/sentinel-ins", UpstreamModel: "sentinel",
		PriceIn: 1, PriceOut: 2, ConcurrencyLimit: 0, BusyThresholdPct: 0}
	if _, err := store.UpsertFedModelGated(d, syn.ID, sentinel); err != nil {
		t.Fatal(err)
	}
	conc, busy = storedCapacity(t, d, "hub/sentinel-ins")
	if busy != 80 {
		t.Errorf("explicit-zero threshold stored %d, want 80 (0 keeps the orDefault->80 path)", busy)
	}
	if conc != 0 {
		t.Errorf("explicit-zero cap stored %d, want 0 (0 = undeclared)", conc)
	}
}
