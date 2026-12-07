// Ticket #166, second-order: the seeded-weight refusal used to say "0 or
// omitted seeds from the model's benchmark speed" — circular on a MATERIALIZED
// (borrowed) row, whose benchmark is provider-owned, so "clear the field"
// re-fails and the working escape is never suggested. The refusal must name the
// escape that actually works on a borrowed row: type an explicit weight.
package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func TestSeededWeightRefusalNamesExplicitWeightEscape(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	m := newCatalogModel(t, e, "node-a", "seed-borrowed")
	// An absurd bench — the kind a pre-#166 wire path or a legacy row holds.
	// The admin model PATCH caps bench at the ceiling (#163), so it is written
	// straight to the store, the way a materialized borrowed row would carry it.
	if err := store.UpdateModelMeta(e.db, m.ID, nil, nil, nil, ptrF(1e21), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	g := createGroup(t, e, tok, "seedmsg")
	// A blank weight seeds from the absurd bench → refused, and the refusal
	// names the range AND the escape that works when the bench is not the
	// operator's to fix.
	code, msg := patchGroup(t, e, tok, g.ID, fmt.Sprintf(`[{"model_id":%d}]`, m.ID))
	if code != http.StatusBadRequest {
		t.Fatalf("seeded absurd bench = %d (%s), want 400", code, msg)
	}
	if !strings.Contains(msg, "out of range") {
		t.Errorf("message = %q, want the range refusal", msg)
	}
	if !strings.Contains(msg, "explicit weight") {
		t.Errorf("message = %q, want it to name the explicit-weight escape (#166)", msg)
	}
}
