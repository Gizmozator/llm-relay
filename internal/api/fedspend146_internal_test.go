// Source-pin (#146 review): the four fairness stats handlers must forward the
// store's bucket-cap flag into their payload. The cap is 10 000 spending
// accounts, so no end-to-end fixture here can reach the truncated branch (the
// store side is pinned in internal/store); what can drift is the wiring, and a
// dropped or hardcoded flag turns an uncomputable Total column into a silent
// "spent nothing" for every account on a big hub. Source-pin idiom, as for the
// catalog kick (#124).
package api

import (
	"os"
	"strings"
	"testing"
)

func TestFedStatsForwardSpendTruncated(t *testing.T) {
	src, err := os.ReadFile("federation.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	// Four call sites (admin hub + spoke, personal hub + spoke), each passing
	// the payload's own `until` — the window the ledger covers, not all
	// history (the end-to-end bound pins are TestFedStatsSpendHonoursWindowBound*).
	if n := strings.Count(s, "store.FedUserSpend(r.Context(), s.DB, since, until,"); n != 4 {
		t.Errorf("FedUserSpend call sites passing `until` = %d, want 4 (admin hub + spoke, personal hub + spoke)", n)
	}
	if n := strings.Count(s, `"spend_truncated": spendTruncated`); n != 4 {
		t.Errorf("payloads forwarding spendTruncated = %d, want 4 — a payload without the flag "+
			"lets an uncomputable Total column read as \"spent nothing\" (#146)", n)
	}
	if strings.Contains(s, `"spend_truncated": false`) {
		t.Error("a payload hardcodes spend_truncated: false — the store's verdict is what the panel needs")
	}
}
