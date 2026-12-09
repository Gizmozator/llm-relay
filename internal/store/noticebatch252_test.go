// Hub-notice cache batch bound (ticket #252): ReplaceHubNotices keeps its
// own invariant AT THE STORE BOUNDARY. The wire cap (32 entries per push)
// lives in the fed package (noticesWireMax); until now the store's row-count
// invariant depended on that distant caller's clamp alone, contradicting the
// function's own "the identity guards live HERE" comment. These pins hold
// the mirror: an over-cap batch is REFUSED before anything is touched (the
// connID guard's shape — fail loudly, never silently mutate), the bound
// counts the INCOMING batch length, and a batch AT the cap still installs.
package store_test

import (
	"fmt"
	"testing"

	"llm-relay/internal/store"
)

// hubBatchCap mirrors noticesWireMax in internal/fed/notices.go — the single
// source of truth for what ONE inbound frame may carry. The number is
// hardcoded here ON PURPOSE: if the two caps ever drift, the fed-side clamp
// and the store-side guard disagree about what a legitimate batch is, and
// this pin fails loudly instead of that drift shipping quiet.
const hubBatchCap = 32

func batchItem(id int64, title string) store.HubNoticeItem {
	return store.HubNoticeItem{ID: id, Title: title, Severity: store.NoticeInfo,
		CreatedAt: "2026-01-01T00:00:00Z"}
}

// TestReplaceHubNoticesRejectsOverCapBatch: the RED arm for B.54. A batch
// of cap+1 distinct valid entries was installed verbatim pre-fix (the only
// bound lived in the fed package, ~40 lines up the call chain). Post-fix the
// store boundary refuses it, and — reject-before-touch, the same ordering as
// the connID guard — the refusal happens before the replace transaction, so
// the conn's previously installed set survives an attempted oversized push.
func TestReplaceHubNoticesRejectsOverCapBatch(t *testing.T) {
	d := migratedDB(t)
	if err := store.ReplaceHubNotices(d, 1, []store.HubNoticeItem{batchItem(99, "seed")}); err != nil {
		t.Fatal(err)
	}
	over := make([]store.HubNoticeItem, 0, hubBatchCap+1)
	for i := int64(1); i <= hubBatchCap+1; i++ {
		over = append(over, batchItem(i, fmt.Sprintf("flood %d", i)))
	}
	if err := store.ReplaceHubNotices(d, 1, over); err == nil {
		t.Fatalf("a %d-entry batch (cap %d) was accepted at the store boundary", len(over), hubBatchCap)
	}
	all, err := store.ListActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Title != "seed" {
		t.Fatalf("a refused batch must not touch the cache, got: %v", titles(all))
	}
}

// TestReplaceHubNoticesAtCapInstalls is the CONTROL (green pre-fix by
// design): a batch exactly AT the cap is the largest legitimate push and must
// install in full — the bound refuses OVER the cap, it does not shrink the
// allowed set.
func TestReplaceHubNoticesAtCapInstalls(t *testing.T) {
	d := migratedDB(t)
	at := make([]store.HubNoticeItem, 0, hubBatchCap)
	for i := int64(1); i <= hubBatchCap; i++ {
		at = append(at, batchItem(i, fmt.Sprintf("n%d", i)))
	}
	if err := store.ReplaceHubNotices(d, 1, at); err != nil {
		t.Fatalf("a %d-entry batch (== cap) must install: %v", hubBatchCap, err)
	}
	all, err := store.ListActiveNotices(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != hubBatchCap {
		t.Fatalf("installed %d rows, want %d", len(all), hubBatchCap)
	}
}

// TestReplaceHubNoticesBoundCountsRawEntries pins the bound's SUBJECT: the
// incoming batch length, not the post-dedup survivor count. A hostile caller
// must not dress a 33-entry claim as "32 distinct ids" by repeating one —
// the fed wire cap applies to raw frame entries too, and the store mirror
// counts the same way. (RED pre-fix like the over-cap arm: pre-fix nothing
// is refused at any size.)
func TestReplaceHubNoticesBoundCountsRawEntries(t *testing.T) {
	d := migratedDB(t)
	raw := make([]store.HubNoticeItem, 0, hubBatchCap+1)
	for i := int64(1); i <= hubBatchCap; i++ {
		raw = append(raw, batchItem(i, fmt.Sprintf("n%d", i)))
	}
	raw = append(raw, raw[4]) // repeat one id: 33 raw entries, 32 distinct
	if err := store.ReplaceHubNotices(d, 1, raw); err == nil {
		t.Fatal("a 33-entry batch with 32 distinct ids must be refused: the bound is the incoming length")
	}
}
