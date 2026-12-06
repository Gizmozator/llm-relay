// The docs are part of this contract (#146 OCR round): an earlier draft of the
// `spend` paragraph told the reader that a served row is part of the host's
// Total. It is not — the row's money belongs to the spender whose `user_id` it
// carries, and the host is credited through `backends.owner_user_id` — and a
// doc sentence no test reads is a doc sentence that drifts back. Same
// discipline as the source pins in internal/api: the sentence is checked where
// it is written.
package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpendDocNamesTheSpenderNotTheHost(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "api-contract.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	if strings.Contains(doc, "served-side rows included") {
		t.Error(`docs/api-contract.md still says a served row is "included" in the host's spend; ` +
			`that money belongs to the spender whose user_id the row carries (#146)`)
	}
	for _, want := range []string{
		"a served row belongs to the **spender**",
		"sorted by `user_id` ascending",
		"an account with no entry spent **nothing**",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/api-contract.md lost %q — the spend contract this package implements", want)
		}
	}
}
