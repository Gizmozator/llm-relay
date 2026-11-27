// Audit trail tests (plan 2026-11-25-audit-log-v1): the store insert/query
// surface (filters, paging, newest-first) and the API read gate + a couple
// of instrumented flows.
package store_test

import (
	"context"
	"testing"

	"llm-relay/internal/store"
)

func TestAuditInsertQuery(t *testing.T) {
	d := migratedDB(t)
	for _, e := range []struct{ actor, action, target, detail string }{
		{"alice", "user.create", "bob", "role=user"},
		{"alice", "backend.create", "halogen", "http://x:1"},
		{"system", "fed.peer.connect", "spoke-a", "version=v0.1.0"},
		{"bob", "model.update", "qwen", "enabled=false"},
	} {
		if err := store.InsertAudit(d, e.actor, e.action, e.target, e.detail); err != nil {
			t.Fatal(err)
		}
	}

	all, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 || len(all) != 4 {
		t.Fatalf("total=%d len=%d, want 4", total, len(all))
	}
	// Newest first.
	if all[0].Action != "model.update" {
		t.Errorf("newest = %s, want model.update", all[0].Action)
	}
	if all[0].Actor != "bob" || all[0].Target != "qwen" {
		t.Errorf("newest row = %+v", all[0])
	}

	if page, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Category: "backend"}); err != nil ||
		total != 1 || page[0].Action != "backend.create" {
		t.Errorf("category filter: %d/%d %v", len(page), total, err)
	}
	if page, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Actor: "system"}); err != nil ||
		total != 1 || page[0].Action != "fed.peer.connect" {
		t.Errorf("actor filter: %d/%d %v", len(page), total, err)
	}
	if page, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Q: "spoke"}); err != nil ||
		total != 1 || page[0].Target != "spoke-a" {
		t.Errorf("q filter: %d/%d %v", len(page), total, err)
	}
	// Paging: total stays the full count, the page is the slice.
	page, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Limit: 2, Offset: 2})
	if err != nil || total != 4 || len(page) != 2 || page[0].Action != "backend.create" {
		t.Errorf("paging: %d/%d %v", len(page), total, err)
	}
}

// #40: LIKE wildcards in the filters are data, not pattern. A category of
// "%" must match the literal prefix "%." (nothing here), not every action;
// q="%" searches for a percent sign; "_" must not single-match.
func TestAuditFiltersEscapeWildcards(t *testing.T) {
	d := migratedDB(t)
	for _, e := range []struct{ actor, action, target, detail string }{
		{"alice", "user.create", "bob", "100% done"},
		{"alice", "backend.create", "halogen", "plain"},
	} {
		if err := store.InsertAudit(d, e.actor, e.action, e.target, e.detail); err != nil {
			t.Fatal(err)
		}
	}
	if page, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Category: "%"}); err != nil ||
		total != 0 || len(page) != 0 {
		t.Errorf("category=%%: %d/%d %v, want an empty match, not every action", len(page), total, err)
	}
	if page, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Q: "%"}); err != nil ||
		total != 1 || len(page) != 1 || page[0].Detail != "100% done" {
		t.Errorf("q=%%: %d/%d %v, want only the row literally containing %%", len(page), total, err)
	}
	if _, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Q: "100_"}); err != nil || total != 0 {
		t.Errorf("q=100_ (wildcard _): total=%d %v, want 0 — the underscore must match literally", total, err)
	}
	// A literal backslash in the filter also matches literally (the escape
	// char itself is doubled by the escaper).
	if err := store.InsertAudit(d, "a", "x.y", `c:\d`, ""); err != nil {
		t.Fatal(err)
	}
	if _, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Q: `c:\d`}); err != nil || total != 1 {
		t.Errorf("q with backslash: total=%d %v, want the literal match", total, err)
	}
}

// #40: paging bounds. An offset at or past the filtered total answers an
// empty page (no OFFSET walk), and a negative offset is clamped to 0
// instead of being read as "page 1" by SQLite.
func TestAuditOffsetBounds(t *testing.T) {
	d := migratedDB(t)
	for i := 0; i < 3; i++ {
		if err := store.InsertAudit(d, "a", "user.create", "t", ""); err != nil {
			t.Fatal(err)
		}
	}
	page, total, err := store.QueryAudit(context.Background(), d, store.AuditFilter{Limit: 10, Offset: 3})
	if err != nil || total != 3 || len(page) != 0 {
		t.Errorf("offset==total: %d/%d %v, want empty page, total 3", len(page), total, err)
	}
	page, total, err = store.QueryAudit(context.Background(), d, store.AuditFilter{Limit: 10, Offset: 1 << 40})
	if err != nil || total != 3 || len(page) != 0 {
		t.Errorf("absurd offset: %d/%d %v, want empty page, total 3", len(page), total, err)
	}
	page, total, err = store.QueryAudit(context.Background(), d, store.AuditFilter{Limit: 10, Offset: -5})
	if err != nil || total != 3 || len(page) != 3 {
		t.Errorf("negative offset: %d/%d %v, want clamp to 0 (full page)", len(page), total, err)
	}
}

func TestDeleteUser(t *testing.T) {
	d := migratedDB(t)
	hash := "hash"
	admin, _ := store.CreateUser(d, "root", "", hash, "admin")
	victim, _ := store.CreateUser(d, "victim", "", hash, "user")
	other, _ := store.CreateUser(d, "other", "", hash, "user")

	// The victim owns a key and a backend; other owns a peer.
	if _, err := store.CreateKey(d, victim.ID, "k", "hashabc", "hasha"); err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateBackendWithOwner(d, "owned", "http://x:1", "", &victim.ID)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := store.CreatePeer(d, "spoke-x", other.ID)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.DeleteUser(d, victim.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := store.UserByID(d, victim.ID); err != store.ErrNotFound {
		t.Error("victim still present")
	}
	// Keys die with the account.
	keys, err := store.ListKeys(d, victim.ID)
	if err != nil || len(keys) != 0 {
		t.Errorf("victim keys = %d (%v), want 0", len(keys), err)
	}
	// The backend survives, unowned.
	b2, err := store.BackendByID(d, b.ID)
	if err != nil || b2.OwnerUserID != nil {
		t.Errorf("backend owner = %v (%v), want cleared", b2.OwnerUserID, err)
	}
	// The last enabled admin cannot be deleted.
	if err := store.DeleteUser(d, admin.ID); err != store.ErrLastAdmin {
		t.Errorf("last admin delete = %v, want ErrLastAdmin", err)
	}
	// An owner of federation servers is refused.
	if err := store.DeleteUser(d, other.ID); err != store.ErrUserHasPeers {
		t.Errorf("peer-owner delete = %v, want ErrUserHasPeers", err)
	}
	// After the peer goes, the owner can go too.
	if err := store.DeletePeer(d, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteUser(d, other.ID); err != nil {
		t.Errorf("delete after peer removal: %v", err)
	}
}
