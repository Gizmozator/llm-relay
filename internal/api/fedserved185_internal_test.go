// Source-pin (#185): the spoke admin stats handler must forward the store's
// bucket-cap flag for `served_by_source` into its payload.
//
// The cap is 10 000 hub identities, so no end-to-end fixture here can reach the
// truncated branch (the store side is pinned in internal/store); what can drift
// is the wiring. A dropped flag turns a partial "Served to hub users" list into
// a silent "everyone we served", and a hardcoded one is worse: it promises the
// list is complete on exactly the box where it is not. Same idiom as the #146
// spend_truncated pin next door.
package api

import (
	"os"
	"strings"
	"testing"
)

func TestFedStatsForwardServedBySourceTruncated(t *testing.T) {
	src, err := os.ReadFile("federation.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	// One call site (the spoke admin payload): the scoped personal payload has
	// no served_by_source at all — served rows belong to the box, not to a
	// session user — so a second site would mean the flag leaked somewhere the
	// panel cannot read it.
	if n := strings.Count(s, "store.FedServedBySource(s.DB, since, until,"); n != 1 {
		t.Errorf("FedServedBySource call sites passing `until` = %d, want 1 (spoke admin) — "+
			"a handler that drops `until` widens the window the cap counts", n)
	}
	if n := strings.Count(s, `"served_by_source_truncated": servedTruncated`); n != 1 {
		t.Errorf("payloads forwarding servedTruncated = %d, want 1 — a payload without the flag "+
			"lets a capped hub-identity list read as the complete one (#185)", n)
	}
	if strings.Contains(s, `"served_by_source_truncated": false`) {
		t.Error("a payload hardcodes served_by_source_truncated: false — the store's verdict is " +
			"what the panel needs (#185)")
	}
	// The flag must travel with the list it describes, not somewhere else in the
	// payload: both keys are written by the same writeJSON call.
	i, j := strings.Index(s, `"served_by_source": served`), strings.Index(s, `"served_by_source_truncated": servedTruncated`)
	if i < 0 || j < 0 {
		t.Fatal("served_by_source or its flag is missing from the payload")
	}
	if d := j - i; d > 120 {
		t.Errorf("the flag sits %d bytes from the list it describes — keep them in one payload literal", d)
	}
}
