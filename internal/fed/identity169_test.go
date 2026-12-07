// Ticket #169 — the wire carriage of the model identity. CatalogModel's
// model_uid field must round-trip through the codec, and a frame from a
// pre-#169 sender (field absent) must encode/decode byte-for-byte as it
// did before the field existed: the wire is additive, no version pairing.
package fed_test

import (
	"encoding/json"
	"testing"

	"llm-relay/internal/fed"
)

// TestCatalogModelUIDRoundTrip: the origin's UUID rides the catalog frame
// and comes back intact (design test plan item 2).
func TestCatalogModelUIDRoundTrip(t *testing.T) {
	want := &fed.Catalog{T: fed.TCatalog, Models: []fed.CatalogModel{
		{Name: "hub/alice/llama", UpstreamModel: "llama-up", PriceIn: 100, PriceOut: 200,
			PriceCacheRead: 10, PriceCacheWrite: 120, ContextLength: 262144,
			ModelUID: "3f1c2a6e-0000-4000-8000-000000000001"},
	}}
	data, err := fed.Encode(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fed.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	cat, ok := got.(*fed.Catalog)
	if !ok {
		t.Fatalf("decoded %T, want *fed.Catalog", got)
	}
	if len(cat.Models) != 1 || cat.Models[0].ModelUID != want.Models[0].ModelUID {
		t.Errorf("round-trip ModelUID = %q, want %q", cat.Models[0].ModelUID, want.Models[0].ModelUID)
	}
}

// TestCatalogModelUIDAbsentIsByteIdentical: a frame whose model carries no
// identity (a pre-#169 sender, or a merged group entry) encodes WITHOUT
// the field — the exact bytes a pre-#169 peer would have sent — and decodes
// back to "". This is the "no forced version pairing" pin: an old receiver
// sees the same JSON it always did, and a new receiver falls back to
// name/alias/legacy matching.
func TestCatalogModelUIDAbsentIsByteIdentical(t *testing.T) {
	frame := &fed.Catalog{T: fed.TCatalog, Models: []fed.CatalogModel{
		{Name: "qwen", UpstreamModel: "qwen-up", PriceIn: 100, PriceOut: 200,
			PriceCacheRead: 10, PriceCacheWrite: 120, ContextLength: 262144},
	}}
	data, err := fed.Encode(frame)
	if err != nil {
		t.Fatal(err)
	}
	// The raw JSON must not mention the field at all (omitempty).
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	models, ok := raw["models"].([]any)
	if !ok || len(models) != 1 {
		t.Fatalf("frame models = %v", raw["models"])
	}
	m, ok := models[0].(map[string]any)
	if !ok {
		t.Fatalf("model entry = %v", models[0])
	}
	if _, exists := m["model_uid"]; exists {
		t.Errorf("frame carries model_uid for an identity-less model — "+
			"a pre-#169 peer must see the pre-#169 bytes: %s", data)
	}
	got, err := fed.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	cat := got.(*fed.Catalog)
	if cat.Models[0].ModelUID != "" {
		t.Errorf("decoded ModelUID = %q, want empty", cat.Models[0].ModelUID)
	}
}
