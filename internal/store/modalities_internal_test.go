// The heuristics table pin (ticket #119 owner addendum: "the table lives in
// ONE place and every entry is test-pinned"). This is the LITERAL pin —
// entry by entry, marker/direction/modality — so a marker added, removed or
// retyped fails here even when its behavior is subsumed by another entry
// ("sdxl" ⊂ "sd": no model id can hit one without the other, so no behavior
// case can single it out; only the table itself can). The behavioral matrix
// lives in modalities_test.go; this file pins the table as written.
package store

import "testing"

func TestModalityHeuristicsTable(t *testing.T) {
	want := []struct {
		marker, direction, modality string
	}{
		{"whisper", "in", "audio"},
		{"-vision", "in", "image"},
		{"vl", "in", "image"},
		{"tts", "out", "audio"},
		{"-audio", "out", "audio"},
		{"speech", "out", "audio"},
		{"sd", "out", "image"},
		{"sdxl", "out", "image"},
		{"flux", "out", "image"},
		{"dall-e", "out", "image"},
		{"imagen", "out", "image"},
	}
	if len(modalityHeuristics) != len(want) {
		t.Fatalf("table has %d entries, want %d — the table is pinned exactly",
			len(modalityHeuristics), len(want))
	}
	for i, w := range want {
		h := modalityHeuristics[i]
		if h.marker != w.marker || h.direction != w.direction || h.modality != w.modality {
			t.Errorf("entry %d = %q/%q/%q, want %q/%q/%q",
				i, h.marker, h.direction, h.modality, w.marker, w.direction, w.modality)
		}
	}
}
