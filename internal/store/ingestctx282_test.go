// context_length at fed ingest (#282, third column of the #244 family):
// a peer's context_length claim rides internal/fed/materialize.go:542
// verbatim into FedModelInput, and all four write arms of
// UpsertFedModelGated write in.ContextLength raw — the price-pending UPDATE
// (fedmaterialize.go:1065), the birth-gated re-push UPDATE (:1131), the
// plain-apply UPDATE (:1149) and both INSERT arms through the shared
// insertMaterializedModel builder (:1293; the ticket's :1065/:1132/:1150/
// :1297 numbering drifted with later merges). Every sibling field is
// quarantined at that seam (fast-pass, output limits, modalities, bench
// speed, identity, and since #244 concurrency_limit/busy_threshold_pct);
// this column was not, so a lying or buggy partner could land a value no
// local door would accept: both admin PATCH doors refuse a negative
// context_length ("values cannot be negative", admin.go:1222-1228,
// mirrored at usermodels.go:190-196 — the ticket's :1183-1188 numbering
// drifted). The wire door was the only door without a floor.
//
// Sentinel truth table, verified against the consumers before the fix
// (all anchors at ddc041ef):
//
//	context_length: schema default 0 (migration 0003 "NOT NULL DEFAULT 0"),
//	  and 0 IS the local "never stated" state — the spoke-publish fold
//	  documents "0 = ... context never stated" and only adopts ctx > 0
//	  (spokepublish.go:538-544), the benchmark prefill shrink skips
//	  m.ContextLength <= 0 (admin.go:2064-2066), and no routing, admission
//	  or pricing consumer reads the column at all (display + propagation
//	  only: the public DTOs, and the outbound relay frame at
//	  catalog.go:827). A NEGATIVE corrupts all of that: it renders as
//	  nonsense on every listing, rides outbound through the relay frame so
//	  a RECEIVING hub re-materializes it raw, and a single-member group
//	  seed is unconditional (spokepublish.go:513 minContext: ctx), so the
//	  garbage propagates across hub boundaries. Quarantine: < 0 -> 0.
//	  NO ceiling: neither admin door states one (both bound only the
//	  negative floor), so an upper bound would be new policy — the fix is
//	  door-parity-without-invention, per the ticket's default
//	  recommendation.
//
// Unlike #244's busy_threshold_pct, there is no orDefault here: the INSERT
// arms write the claim verbatim like every UPDATE arm, so 0-stores-0 is the
// uniform expectation on all four arms. The zero-sentinel and
// byte-for-byte passthrough pins below are GREEN pre- and post-fix BY
// DESIGN — they document the semantics the clamp must preserve, not the
// defect.
package store_test

import (
	"database/sql"
	"testing"

	"llm-relay/internal/store"
)

// storedContextLength reads one row's quarantined column back as stored.
func storedContextLength(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	var ctxLen int64
	if err := d.QueryRow(`SELECT context_length FROM models WHERE name=?`,
		name).Scan(&ctxLen); err != nil {
		t.Fatalf("read context_length for %q: %v", name, err)
	}
	return ctxLen
}

// The birth-gated INSERT arm: a frame claiming context_length=-1 must not
// land the raw claim. Pre-fix the row stores -1 verbatim (the column has no
// orDefault and no CHECK — migration 0003 has DEFAULT 0 only).
func TestUpsertFedModelIngestCtxInsertArm(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/ctx-ins", UpstreamModel: "ins",
		PriceIn: 1, PriceOut: 2, ContextLength: -1}
	gate, err := store.UpsertFedModelGated(d, syn.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if gate != store.PriceGateBirth {
		t.Fatalf("gate = %v, want birth", gate)
	}
	if got := storedContextLength(t, d, "hub/ctx-ins"); got != 0 {
		t.Errorf("insert stored context_length=%d, want 0 (a negative context length is garbage that reads as never-stated)", got)
	}
}

// The birth-gated re-push UPDATE arm (#124): an equal-price re-push keeps
// the gate but still rewrites the non-price columns — so it must quarantine
// the same garbage the INSERT arm did. The seed stores a plausible 32768, so
// a stored 0 after the re-push proves THIS arm wrote rather than the row
// merely surviving.
func TestUpsertFedModelIngestCtxBirthGateRepushArm(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/ctx-repush", UpstreamModel: "repush",
		PriceIn: 3, PriceOut: 4, ContextLength: 32768}
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if got := storedContextLength(t, d, "hub/ctx-repush"); got != 32768 {
		t.Fatalf("seed stored context_length=%d, want 32768 (in-range claims pass through)", got)
	}
	in.ContextLength = -1
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := d.QueryRow(`SELECT price_pending FROM models WHERE name='hub/ctx-repush'`).
		Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatal("a birth gate must survive an equal-price re-push (#124)")
	}
	if got := storedContextLength(t, d, "hub/ctx-repush"); got != 0 {
		t.Errorf("birth-gated re-push stored context_length=%d, want 0 (the quarantined claim, written verbatim)", got)
	}
}

// The plain-apply and price-pending UPDATE arms: after the birth price is
// accepted, a garbage re-push at the stored prices lands through the plain
// arm; a repricing garbage push lands through the price-pending arm (the
// non-price fields still apply while the price awaits acceptance, #59).
func TestUpsertFedModelIngestCtxApplyAndPendingArms(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/ctx-arms", UpstreamModel: "arms",
		PriceIn: 1, PriceOut: 2, ContextLength: 262144}
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/ctx-arms'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatal(err)
	}
	// Plain apply: same prices, garbage context length.
	in.ContextLength = -9
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if got := storedContextLength(t, d, "hub/ctx-arms"); got != 0 {
		t.Errorf("plain-apply arm stored context_length=%d, want 0", got)
	}
	// Price-pending: a reprice arms the #59 gate, and the non-price columns
	// still carry the frame's (quarantined) claim — even a huge-magnitude
	// negative, which is still just garbage on the same floor.
	in.PriceIn = 9
	in.ContextLength = -1_000_000
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := d.QueryRow(`SELECT price_pending FROM models WHERE name='hub/ctx-arms'`).
		Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatal("price gate did not arm")
	}
	if got := storedContextLength(t, d, "hub/ctx-arms"); got != 0 {
		t.Errorf("price-pending arm stored context_length=%d, want 0", got)
	}
}

// The zero sentinel and the byte-for-byte passthrough on the INSERT arm.
// Both pins are GREEN pre-fix BY DESIGN: they document the semantics the
// clamp must preserve, not the defect. Explicit 0 stays 0 everywhere (0 is
// the legitimate never-stated/unlimited sentinel — treating it as invalid
// would kill this pin), and an in-range claim lands exactly as the frame
// carried it (no ceiling: neither admin door states one).
func TestUpsertFedModelIngestCtxZeroAndPassthrough(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	zero := store.FedModelInput{Name: "hub/ctx-zero", UpstreamModel: "zero",
		PriceIn: 1, PriceOut: 2, ContextLength: 0}
	if _, err := store.UpsertFedModelGated(d, syn.ID, zero); err != nil {
		t.Fatal(err)
	}
	if got := storedContextLength(t, d, "hub/ctx-zero"); got != 0 {
		t.Errorf("explicit-zero context_length stored %d, want 0 (0 = never stated, the legitimate sentinel)", got)
	}
	pass := store.FedModelInput{Name: "hub/ctx-pass", UpstreamModel: "pass",
		PriceIn: 1, PriceOut: 2, ContextLength: 262144}
	if _, err := store.UpsertFedModelGated(d, syn.ID, pass); err != nil {
		t.Fatal(err)
	}
	if got := storedContextLength(t, d, "hub/ctx-pass"); got != 262144 {
		t.Errorf("in-range context_length stored %d, want 262144 byte-for-byte (no ceiling: neither door states one)", got)
	}
}
