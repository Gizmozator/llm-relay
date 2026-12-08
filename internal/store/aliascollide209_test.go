// Tickets #208 + #209 at the store boundary. The per-backend unique index on
// models.alias (0022) makes the frame's plain name a claim only one row on a
// backend can hold, and two catalog entries sharing that plain name used to
// resolve it by losing one of them: either the second insert died on the index
// (#209) or the alias-arm match renamed the FIRST entry's row onto the second
// entry's uniquified name (#208 — the -2 suffix the fed layer had just handed
// out got undone and the survivor's contents followed the frame order).
//
// Since #52 the alias is a convenience: fed_wire_name is what carries the
// forwarding name. So a row that cannot have the alias keeps NULL and still
// materializes, and the alias arm may not rename a row whose name the frame
// deliberately walked past (a uniquified sibling).
package store_test

import (
	"testing"

	"llm-relay/internal/store"
)

// Two rows on one backend whose frame entries share the plain name: both must
// materialize, the second must carry a NULL alias (it does not own the plain
// name), and both must keep the wire name their upstream serves them under.
func TestUpsertFedModelAliasCollisionLeavesNullAlias(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: spoke", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	in := func(name, owner, up string, price int64) store.FedModelInput {
		return store.FedModelInput{Name: name, Alias: "gamma", LegacyName: "gamma",
			Owner: owner, UpstreamModel: up, PriceIn: price, PriceOut: 2}
	}
	if err := store.UpsertFedModel(d, b.ID, in("hub/alice/gamma", "alice", "g1", 100)); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, b.ID, in("hub/alice/gamma-2", "alice", "g2", 200)); err != nil {
		t.Fatalf("the second entry's row must materialize despite the taken alias: %v", err)
	}

	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE name='hub/alice/gamma' AND upstream_model='g1'`).
		Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("the first entry's row was renamed or rewritten (rows named hub/alice/gamma carrying g1: %d)", n)
	}
	type row struct {
		aliasNull bool
		wire      string
		price     int64
	}
	got := map[string]row{}
	rows, err := d.Query(`SELECT name, alias IS NULL, fed_wire_name, price_in FROM models ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, wire string
		var isNull, price int64
		if err := rows.Scan(&name, &isNull, &wire, &price); err != nil {
			t.Fatal(err)
		}
		got[name] = row{aliasNull: isNull == 1, wire: wire, price: price}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("rows = %v, want both entries materialized", got)
	}
	if got["hub/alice/gamma"].aliasNull {
		t.Errorf("the first row's alias claim was dropped: %v", got)
	}
	if !got["hub/alice/gamma-2"].aliasNull {
		t.Errorf("the second row must give up the alias the first row holds: %v", got)
	}
	if got["hub/alice/gamma-2"].wire != "gamma" {
		t.Errorf("the second row's wire name = %q, want gamma — forwarding depends on it, "+
			"not on the alias column", got["hub/alice/gamma-2"].wire)
	}
	if got["hub/alice/gamma"].price != 100 || got["hub/alice/gamma-2"].price != 200 {
		t.Errorf("entry data mixed between the rows: %v", got)
	}
}

// Re-pushing the same two entries must be a no-op: each entry finds its own row
// (the alias-less one through its wire name) and neither row's alias or
// contents move.
func TestUpsertFedModelAliasCollisionStableAcrossRepush(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: spoke", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	in := func(name, up string, price int64) store.FedModelInput {
		return store.FedModelInput{Name: name, Alias: "gamma", LegacyName: "gamma",
			Owner: "alice", UpstreamModel: up, PriceIn: price, PriceOut: 2}
	}
	for i := 0; i < 3; i++ {
		if err := store.UpsertFedModel(d, b.ID, in("hub/alice/gamma", "g1", 100)); err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if err := store.UpsertFedModel(d, b.ID, in("hub/alice/gamma-2", "g2", 200)); err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE name='hub/alice/gamma' AND alias='gamma'
		AND upstream_model='g1' AND price_in=100`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("the plain-name row drifted across re-pushes (matches %d)", n)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE name='hub/alice/gamma-2' AND alias IS NULL
		AND fed_wire_name='gamma' AND upstream_model='g2' AND price_in=200`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("the alias-less row drifted across re-pushes (matches %d)", n)
	}
}

// The #208 hijack at the store boundary: the frame's canonical name is the
// uniquified sibling of the row the alias arm found (same owner, same alias,
// <row name>-2). Renaming that row would undo the uniquifier's work and steal
// the first entry's row, so the match is refused — and refusing it must no
// longer mean losing the model: the entry gets its own row with a NULL alias.
func TestUpsertFedModelAliasArmRefusesUniquifiedSibling(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: spoke", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	first := store.FedModelInput{Name: "hub/alice/gamma", Alias: "gamma", Owner: "alice",
		UpstreamModel: "g1", PriceIn: 1, PriceOut: 2}
	if err := store.UpsertFedModel(d, b.ID, first); err != nil {
		t.Fatal(err)
	}
	var idBefore int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/alice/gamma'`).Scan(&idBefore); err != nil {
		t.Fatal(err)
	}
	second := store.FedModelInput{Name: "hub/alice/gamma-2", Alias: "gamma", Owner: "alice",
		UpstreamModel: "g2", PriceIn: 3, PriceOut: 4}
	if err := store.UpsertFedModel(d, b.ID, second); err != nil {
		t.Fatalf("the sibling entry must materialize as its own row: %v", err)
	}
	var idAfter int64
	var up string
	if err := d.QueryRow(`SELECT id, upstream_model FROM models WHERE name='hub/alice/gamma'`).
		Scan(&idAfter, &up); err != nil {
		t.Fatalf("the first row was renamed away: %v", err)
	}
	if idAfter != idBefore || up != "g1" {
		t.Errorf("the alias arm renamed/rewrote the sibling's row: id %d→%d upstream %q",
			idBefore, idAfter, up)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM models WHERE name='hub/alice/gamma-2'
		AND alias IS NULL AND upstream_model='g2'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("the sibling entry's row is missing (matches %d)", n)
	}
}
