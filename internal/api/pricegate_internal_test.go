// Audit-detail formatting for the accept door (#124 gate round): a BIRTH
// accept (old == new) must not render the arrow form — "in:100->100" reads
// as a no-op reprice, not a first-time acceptance.
package api

import (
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
