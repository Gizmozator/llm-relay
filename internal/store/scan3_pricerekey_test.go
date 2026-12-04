// Scan-3 store batch (#136), fedmaterialize: the durable price-acceptance
// record (#128) must follow a row through the CHANGE-gate rename, keep its
// FULL history when it moves, and be forgotten when a prune frees its
// canonical name — the three gaps migration 0037's own rules imply but the
// code left open.
package store_test

import (
	"database/sql"
	"testing"

	"llm-relay/internal/store"
)

func acceptedCountRaw(t *testing.T, d *sql.DB, name string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM fed_price_accepted WHERE name=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPriceGateRenameMovesAcceptanceHistory(t *testing.T) {
	env := newGateEnv(t)
	// Give the row a wire alias (its plain model name — the alias arm only
	// renames rows whose name ends with it) so a later frame can match it through the
	// alias arm and rename it.
	env.push(t, gateInput(func(in *store.FedModelInput) { in.Alias = "model"; in.Owner = "alice" }))
	// An older accepted price the admin agreed to before (accept P, later
	// accept Q — both stay agreed).
	if _, err := env.d.Exec(`INSERT INTO fed_price_accepted(name, price_in, price_out,
		price_cache_read, price_cache_write) VALUES('hub/alice/model', 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	// The provider renames AND reprices: the change-gate arm parks the new
	// price and renames the row — the acceptance history must ride along.
	if out := env.push(t, gateInput(func(in *store.FedModelInput) {
		in.Name = "hub/alice/model2"
		in.Alias = "model"
		in.Owner = "alice"
		in.PriceIn = 999
	})); out != store.PriceGatePending {
		t.Fatalf("outcome = %v, want pending", out)
	}
	if n := acceptedCountRaw(t, env.d, "hub/alice/model2"); n != 2 {
		t.Fatalf("accepted rows under the new name = %d, want 2 (full history moved)", n)
	}
	if n := acceptedCountRaw(t, env.d, "hub/alice/model"); n != 0 {
		t.Fatalf("accepted rows under the stale name = %d, want 0", n)
	}
}

func TestPriceGateRekeyKeepsFullHistory(t *testing.T) {
	env := newGateEnv(t)
	env.push(t, gateInput(func(in *store.FedModelInput) { in.Alias = "model"; in.Owner = "alice" }))
	if _, err := env.d.Exec(`INSERT INTO fed_price_accepted(name, price_in, price_out,
		price_cache_read, price_cache_write) VALUES('hub/alice/model', 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	// Rename WITHOUT a price change: the clear arm rekeys the row. #136:
	// the move copies the whole history — the old code collapsed it to the
	// current quadruple, so a later walk-back to the older accepted price
	// across a restart would re-gate a decision the admin made.
	if out := env.push(t, gateInput(func(in *store.FedModelInput) {
		in.Name = "hub/alice/model2"
		in.Alias = "model"
		in.Owner = "alice"
	})); out != store.PriceGateNone {
		t.Fatalf("outcome = %v, want none", out)
	}
	if n := acceptedCountRaw(t, env.d, "hub/alice/model2"); n != 2 {
		t.Fatalf("accepted rows under the new name = %d, want 2 (walk-back price kept)", n)
	}
	if n := acceptedCountRaw(t, env.d, "hub/alice/model"); n != 0 {
		t.Fatalf("accepted rows under the stale name = %d, want 0", n)
	}
}

func TestPruneFreesAcceptedNames(t *testing.T) {
	env := newGateEnv(t)
	// The accepted row's canonical name carries a record (#128). Pruning
	// the row (the provider stopped advertising it) frees the name — and a
	// freed name must not keep an acceptance a stranger could later claim
	// (migration 0037: the permanent teardowns already forget records; the
	// prune was the gap).
	if n := acceptedCountRaw(t, env.d, "hub/alice/model"); n != 1 {
		t.Fatalf("pre-state accepted rows = %d, want 1", n)
	}
	if err := store.DeleteFedModelsNotIn(env.d, env.backendID, nil); err != nil {
		t.Fatal(err)
	}
	if n := acceptedCountRaw(t, env.d, "hub/alice/model"); n != 0 {
		t.Fatalf("accepted rows after prune = %d, want 0 (freed name forgotten)", n)
	}
}
