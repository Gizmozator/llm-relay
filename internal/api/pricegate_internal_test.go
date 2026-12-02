// Audit-detail formatting for the accept door (#124 gate round): a BIRTH
// accept (old == new) must not render the arrow form — "in:100->100" reads
// as a no-op reprice, not a first-time acceptance.
package api

import (
	"os"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func TestPriceAuditDetailBirthForm(t *testing.T) {
	pc := &store.PriceChange{Old: [4]int64{100, 200, 300, 400}, New: [4]int64{100, 200, 300, 400}}
	if got := priceAuditDetail(pc); got != "first acceptance at in:100 out:200 cache_read:300 cache_write:400" {
		t.Errorf("birth accept audit = %q, want the PriceSet form", got)
	}
	pc.Old = [4]int64{1, 2, 3, 4}
	if got := priceAuditDetail(pc); got != "in:1->100 out:2->200 cache_read:3->300 cache_write:4->400" {
		t.Errorf("change accept audit = %q, want the arrow form", got)
	}
}

// The accept door must kick the catalog push (#124, reviewer round-2 note):
// an accepted row is no longer withheld from downstream destinations, and
// without the kick it would sit un-advertised to the spokes until the next
// unrelated push event. The harness kick lives in test code, so the
// production seam needs its own pin (source-pin idiom, as for main.go's
// route table).
func TestAcceptDoorKicksCatalog(t *testing.T) {
	src, err := os.ReadFile("pricegate.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "s.catalogChanged()") {
		t.Error("the accept handler does not call s.catalogChanged() — accepted rows would stay withheld from every spoke until the next push event (#124)")
	}
}
