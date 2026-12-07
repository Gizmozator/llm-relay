// Scan-3 store batch (#136), fedmaterialize: the durable price-acceptance
// record (#128) must follow a row through the CHANGE-gate rename and keep its
// FULL history when it moves. #168 changed the third rule: a prune no longer
// frees a canonical name (the row survives, disabled), so the acceptance is
// KEPT — only the permanent teardowns, which DO delete the rows and free the
// names, forget it.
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

func TestPruneKeepsAcceptedNames(t *testing.T) {
	env := newGateEnv(t)
	// The accepted row's canonical name carries a record (#128). #168: the
	// prune DISABLES the row instead of deleting it, so the name is NOT
	// freed — FedNameTaken still reserves it and a stranger cannot claim it
	// to inherit the approval. The acceptance record therefore survives the
	// prune; only the permanent teardowns (which delete the rows and free
	// the names) forget it.
	if n := acceptedCountRaw(t, env.d, "hub/alice/model"); n != 1 {
		t.Fatalf("pre-state accepted rows = %d, want 1", n)
	}
	if err := store.DisableFedModelsNotIn(env.d, env.backendID, nil); err != nil {
		t.Fatal(err)
	}
	if n := acceptedCountRaw(t, env.d, "hub/alice/model"); n != 1 {
		t.Fatalf("accepted rows after prune = %d, want 1 (the name is not freed, #168)", n)
	}
	// The row survived, disabled and marked pruned …
	var enabled, pruned int
	if err := env.d.QueryRow(`SELECT enabled, fed_pruned FROM models WHERE id=?`,
		env.rowID).Scan(&enabled, &pruned); err != nil {
		t.Fatalf("pruned row vanished: %v", err)
	}
	if enabled != 0 || pruned != 1 {
		t.Errorf("pruned row enabled/fed_pruned = %d/%d, want 0/1", enabled, pruned)
	}
	// … and still reserves its name, so the acceptance cannot be inherited.
	taken, err := store.FedNameTaken(env.d, "hub/alice/model", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !taken {
		t.Errorf("pruned row no longer reserves its name — a stranger could claim it and inherit the acceptance (#128)")
	}
}
