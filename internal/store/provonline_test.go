// Provider health on materialized rows (#113): the catalog frame's
// per-model online stamp persists to models.fed_provider_online — absent
// (pre-#113 sender) = assume online, explicit false = the provider's engine
// is down (the row stays VISIBLE, flagged), a later true or a later absent
// frame restores the optimistic default. The price-gate arm applies the
// stamp too (it is a non-price field).
package store_test

import (
	"testing"

	"llm-relay/internal/store"
)

func TestUpsertFedModelProviderOnline(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	col := func(name string) int {
		t.Helper()
		var v int
		if err := d.QueryRow(`SELECT fed_provider_online FROM models WHERE name=?`, name).Scan(&v); err != nil {
			t.Fatalf("read flag for %q: %v", name, err)
		}
		return v
	}
	in := store.FedModelInput{Name: "hub/terom", UpstreamModel: "terom"}

	// Absent claim (old sender): the row lands online — today's behaviour.
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if col("hub/terom") != 1 {
		t.Fatalf("flag after absent-claim insert = 0, want 1 (absent = assume online)")
	}

	// Explicit false lands 0: the row stays, flagged.
	in.ProviderOnline = ptr(false)
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if col("hub/terom") != 0 {
		t.Fatal("flag after offline frame = 1, want 0")
	}

	// Recovery: explicit true re-arms the badge (the engine-reload case).
	in.ProviderOnline = ptr(true)
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if col("hub/terom") != 1 {
		t.Fatal("flag after recovery frame = 0, want 1")
	}

	// Down again, then a frame from an OLD sender (no claim): absent means
	// "assume online", so the optimistic default returns — the same rule
	// the insert arm applies, kept identical across arms on purpose.
	in.ProviderOnline = ptr(false)
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if col("hub/terom") != 0 {
		t.Fatal("flag after second offline frame = 1, want 0")
	}
	in.ProviderOnline = nil
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if col("hub/terom") != 1 {
		t.Fatal("flag after absent-claim re-push = 0, want 1 (no claim = assume online)")
	}
}

// The #59 price gate holds the PRICES but every non-price field still
// applies (the documented rule) — the #113 health stamp must ride the gated
// UPDATE too, or a repricing-while-offline frame would silently restore the
// optimistic badge on a dead engine.
func TestUpsertFedModelProviderOnlinePriceGate(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/gated", UpstreamModel: "gated",
		PriceIn: 100, PriceOut: 200}
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	in.PriceIn = 50 // reprice → gate arms
	in.ProviderOnline = ptr(false)
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	var pending, flag int
	if err := d.QueryRow(`SELECT price_pending, fed_provider_online FROM models WHERE name='hub/gated'`).
		Scan(&pending, &flag); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatal("price gate did not arm")
	}
	if flag != 0 {
		t.Fatal("gated update dropped the offline stamp (non-price fields must still apply)")
	}
}
