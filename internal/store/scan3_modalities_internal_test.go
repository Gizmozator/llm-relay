// Scan-3 store batch (#136), modalities internals: the panic-stack
// truncation must stay valid UTF-8 at the byte cap.
package store

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateFlatKeepsUTF8Valid(t *testing.T) {
	s := strings.Repeat("a", 4) + "äöü€" + strings.Repeat("b", 10)
	for max := 0; max <= len(s)+2; max++ {
		got := truncateFlat(s, max)
		if len(got) > max {
			t.Fatalf("max=%d: len(%q) = %d, want <= max", max, got, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("max=%d: %q is not valid UTF-8", max, got)
		}
	}
	if truncateFlat(s, len(s)) != s {
		t.Fatal("a string at the cap must pass through whole")
	}
}

// #136: an engine declaration that had to be thrown away must leave a trail
// when its direction ends up unfilled — the row silently falls through to
// the keyword/name tiers otherwise, the exact reason-less degradation the
// #129 docblock forbids.
func TestDetectEntryDroppedDeclarationIsReported(t *testing.T) {
	// Every token outside the fixed enum.
	in, _, degrade := DetectEntryModalities("plain-model",
		[]byte(`{"id":"plain-model","input_modalities":["file"]}`))
	if degrade == "" {
		t.Fatal("all-unknown declared tokens vanished without a trail")
	}
	if !strings.Contains(degrade, "file") {
		t.Errorf("degrade %q must name the dropped token", degrade)
	}
	if len(in) != 1 || in[0] != ModalityText {
		t.Errorf("in = %v, want the text fallback", in)
	}
	// A mixed array is a real declaration the crawler cannot honour.
	if _, _, degrade = DetectEntryModalities("plain-model",
		[]byte(`{"id":"plain-model","input_modalities":["text",42]}`)); degrade == "" {
		t.Fatal("mixed declared list vanished without a trail")
	}
	// Control: a clean declaration degrades nothing.
	if _, _, degrade = DetectEntryModalities("plain-model",
		[]byte(`{"id":"plain-model","input_modalities":["text"]}`)); degrade != "" {
		t.Fatalf("clean entry reported %q", degrade)
	}
	// Control: a dropped list whose direction a LATER rule filled is noise,
	// not a degradation.
	if _, _, degrade = DetectEntryModalities("plain-model",
		[]byte(`{"id":"plain-model","input_modalities":["file"],"supported_modalities":["text","image"]}`)); degrade != "" {
		t.Fatalf("filled direction must not report the earlier drop: %q", degrade)
	}
}

// #136: an EXCLUSIVE cue may delete the text floor, so a short token must
// not fire inside a longer word — "imagen" inside an ImageNet classifier's
// id is not a statement that the model generates images. The name tier may
// still ADD image to the floor; deleting text is reserved for a real cue.
func TestDetectEntryExclusiveCueAnchored(t *testing.T) {
	_, out, degrade := DetectEntryModalities("imagenet-classifier",
		[]byte(`{"id":"imagenet-classifier"}`))
	if degrade != "" {
		t.Fatalf("clean entry reported %q", degrade)
	}
	var hasText bool
	for _, m := range out {
		if m == ModalityText {
			hasText = true
		}
	}
	if !hasText {
		t.Fatalf("out = %v, want the text floor kept (the exclusive cue must not fire inside a longer word)", out)
	}
}
