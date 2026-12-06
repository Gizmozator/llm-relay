// The borrowed-row paragraph about `server_owned` is part of this contract
// (#149 wrote it, #159 pins it). That paragraph's first draft had the mechanism
// exactly backwards — it blamed the reflection sweep, which never sees the
// field, and promised a silent drop where the endpoint answers 400 — and a
// sentence no test reads drifts back the same way twice. So the sentence is
// checked where the behaviour lives: the phrases below are the ones only the
// correct description produces, and the forbidden ones are the shapes the
// inverted description produces. Whitespace is collapsed, so a rewrap cannot
// break the pin and a paraphrase cannot hide.
package api_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// flattenDoc collapses every run of whitespace to one space: docs/api-contract.md
// is hard-wrapped, and a pin that breaks on a line break teaches nothing.
func flattenDoc(s string) string { return strings.Join(strings.Fields(s), " ") }

// readAPIContract returns the whole contract file, flattened.
func readAPIContract(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "api-contract.md"))
	if err != nil {
		t.Fatal(err)
	}
	return flattenDoc(string(b))
}

func TestServerOwnedDocNamesThePreSweepCheck(t *testing.T) {
	doc := readAPIContract(t)

	// The rule as it actually is: the field is on the wire but not in the
	// request struct, so the sweep is blind to it and the split outcome depends
	// on the rest of the body. The two quoted 400 phrases are built from the
	// same constants the behaviour test asserts (fedborrow_door_test.go), so one
	// string is pinned from both ends: reword the handler and the behaviour test
	// dies, reword the doc and this test dies.
	for _, want := range []string{
		"`server_owned` is the mirror case: provider-declared on the wire, but **not a field of this endpoint's request struct**",
		"so the reflection sweep never sees it and the decoder does not reject unknown fields",
		// alone → the pre-sweep refusal
		"it is refused `400 \"" + preSweepRefusal + "\"`",
		"that is the pre-sweep check firing because the body mentions **none** of the admin-owned fields, " +
			"not a provider-owned-field refusal",
		// riding along → dropped, 200
		"it is **silently dropped**: `200`, the alias lands, the flag is discarded without a word",
		// local row → no-op, because the rule is federated-only
		"On a local row the same field is a no-op `200`, because that pre-sweep check is federated-only",
		// and the sweep's own promise, plus which phrase belongs to which check
		"The freeze is a reflection sweep over the request struct, so a field added to this " +
			"endpoint is refused on a borrowed row the day it exists",
		"there are two `400` phrases",
		"`" + sweepRefusal + "` when it mixes an admin-owned field with a provider-owned one",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/api-contract.md lost %q — the server_owned rule internal/api implements (#159)", want)
		}
	}

	// The inverted description, in every shape it has arrived in: blaming the
	// sweep, claiming the field is a struct field, or swapping which case is the
	// 400. Matched against a lowercased copy so rewording has to change the
	// meaning, not the casing.
	lower := strings.ToLower(doc)
	for _, bad := range []string{
		"sweep refuses `server_owned`",
		"sweep refuses it",
		"refused by the sweep",
		"the reflection sweep sees",
		"is a field of this endpoint's request struct",
		"decoder rejects unknown fields",
		"provider-owned refusal",
		"alone it is `200`",
		"refused when it rides along",
		"the flag is applied",
		"server_owned is writable",
	} {
		if strings.Contains(lower, bad) {
			t.Errorf("docs/api-contract.md says %q again: `server_owned` is not a PATCH field, so the "+
				"sweep cannot refuse it — alone it is the pre-sweep 400, riding along it is dropped (#159)", bad)
		}
	}
}
