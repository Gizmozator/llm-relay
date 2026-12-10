// #262: the audit category filter's contract is EXACT-OR-DOT-BOUNDARY — a
// category matches an action when the action IS the category token or starts
// with "<category>." — and it never crosses a token boundary, so overlapping
// families ("peer" vs "peering") cannot swallow each other. Pristine main
// built the predicate as a bare LIKE '<cat>.%' (audit.go QueryAudit): right
// for today's fully-dotted actions, but blind to an action equal to the
// category, and one "simplification" (dropping the dot requirement) away
// from letting "peer" match "peering.*". These pins lock both halves; the
// dashboard-catalog census half lives in web/src/auditCatalog262.test.ts.
package store_test

import (
	"context"
	"sort"
	"testing"

	"llm-relay/internal/store"
)

// TestAuditCategoryMatchesBareActionExactly: an action equal to the category
// token itself must match. RED on pristine 86633788 — LIKE 'notice.%' needs
// the trailing dot and misses the bare row — GREEN post-fix via the
// exact-match arm of the predicate. Disclosed: no current emit site writes a
// dotless action (the census is fully "<category>.<verb>"), so this arm pins
// the contract half the ticket mandates, guarding the day a dotless action
// appears or the predicate is "simplified" back. The sibling-prefix noise row
// ("notices.create") must NOT match — the dot boundary holds in the other
// direction too.
func TestAuditCategoryMatchesBareActionExactly(t *testing.T) {
	d := migratedDB(t)
	for _, e := range []struct{ actor, action, target string }{
		{"system", "notice", "instance"},    // bare action == category token
		{"alice", "notice.create", "n-1"},   // ordinary family member
		{"alice", "notices.create", "typo"}, // sibling-prefix noise
	} {
		if err := store.InsertAudit(d, e.actor, e.action, e.target, ""); err != nil {
			t.Fatal(err)
		}
	}
	page, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Category: "notice"})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(page))
	for _, e := range page {
		got = append(got, e.Action)
	}
	sort.Strings(got)
	want := []string{"notice", "notice.create"}
	if total != len(want) || len(got) != len(want) {
		t.Fatalf("category=notice: total=%d page=%v, want exactly %v — the bare action is the category and must match, the sibling prefix must not", total, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("category=notice: page=%v, want %v", got, want)
		}
	}
}

// TestAuditCategoryNeverCrossesTokenBoundary: a category matches its own
// family and nothing else — "peer" returns the peer.* rows and never the
// peering.* ones, and each of the four families #262 adds to the dashboard
// catalog resolves to exactly its own rows. GREEN on pristine BY DESIGN
// (LIKE '<cat>.%' already respects the boundary for dotted actions); this is
// the named guard whose legs die if the predicate is ever loosened to a
// bare prefix (the swallow mutant: "peer" would collect peering.* too).
func TestAuditCategoryNeverCrossesTokenBoundary(t *testing.T) {
	d := migratedDB(t)
	for _, action := range []string{
		"peer.create", "peer.rotate",
		"peering.create", "peering.kick", "peering.share",
		"hubconn.create", "notice.retire", "invite.use",
	} {
		if err := store.InsertAudit(d, "alice", action, "t", ""); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		category string
		want     []string
	}{
		{"peer", []string{"peer.create", "peer.rotate"}},
		{"peering", []string{"peering.create", "peering.kick", "peering.share"}},
		{"hubconn", []string{"hubconn.create"}},
		{"notice", []string{"notice.retire"}},
		{"invite", []string{"invite.use"}},
	}
	for _, c := range cases {
		page, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Category: c.category})
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(page))
		for _, e := range page {
			got = append(got, e.Action)
		}
		sort.Strings(got)
		want := append([]string(nil), c.want...)
		sort.Strings(want)
		if total != len(want) || len(got) != len(want) {
			t.Fatalf("category=%s: total=%d page=%v, want exactly %v — a category must never cross its token boundary", c.category, total, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("category=%s: page=%v, want %v", c.category, got, want)
			}
		}
	}
}
