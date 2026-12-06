// Unit pin for #154. `ResolvedBounds` is what the panels print, and `where()`
// is what the query sums; they must be the same computation, or a page labels
// one interval and bills another. The From/To × Since/Until intersection is the
// half no HTTP handler exercises today (the Usage route sets days, the fed
// routes set RFC3339 — never both), so it is pinned here directly rather than
// left as correct-but-unreached code that a future caller would inherit
// untested.
package store_test

import (
	"testing"

	"llm-relay/internal/store"
)

func TestResolvedBoundsIsTheIntersectedQueryWindow(t *testing.T) {
	cases := []struct {
		name                 string
		f                    store.UsageFilter
		wantSince, wantUntil string
	}{
		{"fully open stays open", store.UsageFilter{}, "", ""},
		// Days are local midnights at offset 0, and `To` is inclusive so its
		// exclusive bound is the NEXT day.
		{"days only", store.UsageFilter{From: "2026-11-06", To: "2026-12-06"},
			"2026-11-06T00:00:00Z", "2026-12-07T00:00:00Z"},
		// The federation shape: RFC3339 in, echoed unchanged.
		{"rfc only", store.UsageFilter{Since: "2026-11-01T00:00:00Z", Until: "2026-12-01T00:00:00Z"},
			"2026-11-01T00:00:00Z", "2026-12-01T00:00:00Z"},
		// Both shapes at once = the intersection `where()` ANDs: the later
		// start wins, the earlier end wins. Neither bound may be dropped.
		{"both, rfc narrower on the right", store.UsageFilter{
			From: "2026-11-06", To: "2026-12-06",
			Since: "2026-11-05T22:00:00Z", Until: "2026-12-06T22:00:00Z"},
			"2026-11-06T00:00:00Z", "2026-12-06T22:00:00Z"},
		{"both, rfc narrower on the left", store.UsageFilter{
			From: "2026-11-06", To: "2026-12-06",
			Since: "2026-11-06T12:00:00Z", Until: "2026-12-07T12:00:00Z"},
			"2026-11-06T12:00:00Z", "2026-12-07T00:00:00Z"},
		// One-sided: an open bound never blocks the intersection.
		{"open start, rfc end", store.UsageFilter{Until: "2026-12-01T00:00:00Z"},
			"", "2026-12-01T00:00:00Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			since, until := tc.f.ResolvedBounds()
			if since != tc.wantSince || until != tc.wantUntil {
				t.Errorf("ResolvedBounds() = (%q, %q), want (%q, %q)",
					since, until, tc.wantSince, tc.wantUntil)
			}
		})
	}
}
