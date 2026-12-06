// The docs are part of this contract (#146 OCR round): two drafts of the `spend`
// paragraph each got the served side wrong — first "a served row is in the
// host's Total", then "a served row belongs to the spender". Both are wrong in
// opposite directions, and a doc sentence no test reads is a doc sentence that
// drifts back. So the sentence is checked where it is written, with whitespace
// collapsed so a rewrap cannot break the pin (and a paraphrase cannot hide).
package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// flatten collapses every run of whitespace to one space: the contract file is
// hard-wrapped, and a pin that breaks on a line break teaches nothing.
func flatten(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestSpendDocNamesEveryRowWithThatID(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "api-contract.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := flatten(string(b))

	// The rule, stated as the rule is: the filter is `user_id` + window, so
	// Total is every row carrying that id — including the served rows the hub
	// mirrors in the host's own name, which the reconciliation identity needs.
	for _, want := range []string{
		"every row carrying their `user_id`",
		"the mirror row `proxy.fedMirrorRow` stamps `user_id = host`",
		"the served credit the ledger **derives** from another account's row",
		"cannot drift — stamped or derived, it is the same set of rows",
		"sorted by `user_id` ascending",
		"an account with no entry spent **nothing**",
		// The pass-1 sentence must agree with the `spend` paragraph, not
		// contradict it: pass 1's served row is a real row with the host's id.
		"which is why the host's `spend` below counts that served row",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/api-contract.md lost %q — the spend contract this package implements", want)
		}
	}

	// Both wrong drafts, in both directions, plus the SHAPE of the claim: a
	// paraphrase that only swapped "never" for "not", or moved the words around,
	// used to survive an exact-substring negative. Matching a lowercased copy
	// means rewording has to change the meaning, not the casing.
	lower := strings.ToLower(doc)
	for _, bad := range []string{
		"served-side rows included",
		"belongs to the **spender**",
		"total is never \"what this account's hardware served\"",
		"not your total",
		"never your total",
		"their spend, not yours",
		"never the host",
		"not the host",
		"the spender's money",
		"belongs to the spender",
	} {
		if strings.Contains(lower, bad) {
			t.Errorf("docs/api-contract.md says %q again: Total is every row carrying the id, which "+
				"includes a served row stamped with it (#146)", bad)
		}
	}
}
