// #172: the published group union is folded over the members whose engine is
// currently reachable. An image capability that lives only on an OFFLINE
// member must not widen the pooled name — the hub would advertise it, admit
// the traffic, and the spoke would have nowhere to send it. Everything the
// fold merges BESIDES the modalities describes what the pool IS rather than
// what is up, so it is deliberately untouched by the health gate; that half is
// pinned here too, because "health-aware fold" read loosely would sweep the
// price and context folds with it.
package store_test

import (
	"database/sql"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func publishAs(t *testing.T, d *sql.DB, online func(int64) bool, group string) store.CatalogShareableModel {
	t.Helper()
	rep, err := store.SpokePublishReport(d, online)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Models {
		if m.Name == group {
			return m
		}
	}
	t.Fatalf("group %q did not publish: %v", group, rep.Problems)
	return store.CatalogShareableModel{}
}

func TestSpokePublishGroupUnionIsHealthAware(t *testing.T) {
	d := migratedDB(t)
	text := localShareable(t, d, "h-text", []string{"text"}, []string{"text"})
	vision := localShareable(t, d, "h-vision", []string{"image", "text"}, []string{"text"})
	newGroup(t, d, "h-pool", text.ID, vision.ID)

	backendOf := func(modelName string) int64 {
		t.Helper()
		var id int64
		if err := d.QueryRow(`SELECT backend_id FROM models WHERE name=?`, modelName).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	textBE, visBE := backendOf("h-text"), backendOf("h-vision")

	// The vision engine is down: the pooled name may only claim what the
	// member that is actually up can do.
	entry := publishAs(t, d, func(id int64) bool { return id == textBE }, "h-pool")
	if got := strings.Join(entry.InputModalities, ","); got != "text" {
		t.Errorf("vision member offline: input union = %q, want text", got)
	}

	// It comes back: the capability returns to the union (the spoke re-pushes
	// on the health flip, so the hub sees this without an operator touching
	// the group).
	entry = publishAs(t, d, func(id int64) bool { return id == visBE }, "h-pool")
	if got := strings.Join(entry.InputModalities, ","); got != "image,text" {
		t.Errorf("vision member online: input union = %q, want image,text", got)
	}

	// Nothing is up: the honest floor, never an empty set (the row stays
	// published — #113's stance is that a down provider is stamped, not
	// withheld).
	entry = publishAs(t, d, func(int64) bool { return false }, "h-pool")
	if got := strings.Join(entry.InputModalities, ","); got != "text" {
		t.Errorf("all members offline: input union = %q, want the text floor", got)
	}

	// No health cache wired (nil predicate): every member counts, byte for
	// byte the pre-#172 behaviour.
	entry = publishAs(t, d, nil, "h-pool")
	if got := strings.Join(entry.InputModalities, ","); got != "image,text" {
		t.Errorf("nil health predicate: input union = %q, want image,text", got)
	}
}

// The health gate touches the modality fold ONLY. Context (and the other
// merged numbers) keep folding over every shareable member: a member that is
// merely offline has not changed its context window, and letting health move
// the merged numbers would make the hub's copy of them flap with the engines.
func TestSpokePublishHealthGateMovesOnlyModalities(t *testing.T) {
	d := migratedDB(t)
	text := localShareable(t, d, "k-text", []string{"text"}, []string{"text"})
	vision := localShareable(t, d, "k-vision", []string{"image", "text"}, []string{"text"})
	big, small := int64(1000), int64(500)
	if _, err := store.UpdateModelPatch(d, text.ID, store.ModelPatch{ContextLength: &big}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, vision.ID, store.ModelPatch{ContextLength: &small}); err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "k-pool", text.ID, vision.ID)

	var visBE int64
	if err := d.QueryRow(`SELECT backend_id FROM models WHERE name='k-vision'`).Scan(&visBE); err != nil {
		t.Fatal(err)
	}
	// Vision offline: the union narrows to text, but the merged context is
	// still the min over BOTH members (500), not the online one's 1000.
	entry := publishAs(t, d, func(id int64) bool { return id != visBE }, "k-pool")
	if got := strings.Join(entry.InputModalities, ","); got != "text" {
		t.Errorf("input union = %q, want text", got)
	}
	if entry.ContextLength != 500 {
		t.Errorf("merged context = %d, want 500 (min over every shareable member, health is not a re-fold)",
			entry.ContextLength)
	}
}
