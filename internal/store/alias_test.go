// The compat alias (ticket #24): a globally unique second name per model.
// Resolution is exact-canonical-then-alias; every write path that could make
// a name ambiguous (set alias, rename, create) must answer ErrConflict (409)
// — including collisions with GROUP names, which shadow alias resolution.
package store_test

import (
	"errors"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestAliasResolutionAndCollisions(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/alias.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "eng2", "http://127.0.0.1:2", "")
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := store.CreateModel(d, b.ID, "up-a", "hub-slug/owner/alpha")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := store.CreateModel(d, b2.ID, "up-b", "beta")
	if err != nil {
		t.Fatal(err)
	}

	set := func(id int64, alias string) error {
		_, err := store.UpdateModelPatch(d, id, store.ModelPatch{Alias: &alias})
		return err
	}

	// Set + resolve by alias.
	if err := set(canonical.ID, "alpha"); err != nil {
		t.Fatalf("set alias: %v", err)
	}
	m, _, err := store.ModelByName(d, "alpha")
	if err != nil {
		t.Fatalf("resolve by alias: %v", err)
	}
	if m.ID != canonical.ID {
		t.Fatalf("alias resolved to model %d, want %d", m.ID, canonical.ID)
	}
	if m.Alias != "alpha" {
		t.Errorf("scanned alias = %q, want alpha", m.Alias)
	}

	// Exact canonical wins over any alias: "beta" is a canonical name; an
	// alias may never land on it, so resolution stays unambiguous by
	// construction — and asking for the canonical name of the aliased row
	// finds the same row either way.
	if err := set(plain.ID, "alpha"); !errors.Is(err, store.ErrConflict) {
		t.Errorf("alias onto another row's alias = %v, want ErrConflict", err)
	}
	if err := set(plain.ID, "hub-slug/owner/alpha"); !errors.Is(err, store.ErrConflict) {
		t.Errorf("alias onto another row's name = %v, want ErrConflict", err)
	}
	if err := set(canonical.ID, "hub-slug/owner/alpha"); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("alias = own name = %v, want ErrInvalid", err)
	}
	// A rename may not step onto a live alias either.
	if _, err := store.UpdateModelPatch(d, plain.ID,
		store.ModelPatch{Name: ptrStr("alpha")}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("rename onto an alias = %v, want ErrConflict", err)
	}
	// Creating a model whose name is a live alias is the same collision.
	if _, err := store.CreateModel(d, b.ID, "up-c", "alpha"); !errors.Is(err, store.ErrConflict) {
		t.Errorf("create onto an alias = %v, want ErrConflict", err)
	}

	// Clearing writes NULL and any number of rows may be alias-less.
	clear := ""
	if err := set(canonical.ID, clear); err != nil {
		t.Fatalf("clear alias: %v", err)
	}
	if err := set(plain.ID, clear); err != nil {
		t.Fatalf("clear alias (2): %v", err)
	}
	if _, _, err := store.ModelByName(d, "alpha"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("cleared alias still resolves: %v", err)
	}
}

// A group owns its public name: ResolveTarget resolves the group before any
// model name or alias, so an alias landing on a NON-EMPTY group's name would
// be a dead alias at best. The guard is the assertAliasFree group arm —
// same 409 family as model-name and alias collisions. An EMPTY group
// deliberately reserves nothing (mirrors assertNoGroupName).
func TestAliasGroupCollision(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/aliasgroup.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "solo")
	if err != nil {
		t.Fatal(err)
	}
	member, err := store.CreateModel(d, b.ID, "up-m", "member")
	if err != nil {
		t.Fatal(err)
	}

	set := func(alias string) error {
		_, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{Alias: &alias})
		return err
	}

	g, err := store.CreateGroup(d, "pool")
	if err != nil {
		t.Fatal(err)
	}
	// Empty group: reserves nothing — the alias is free.
	if err := set("pool"); err != nil {
		t.Fatalf("alias onto an empty group = %v, want allowed", err)
	}
	if err := set(""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	// Give the group a member: now it owns the name.
	if _, err := store.UpdateGroup(d, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{{ModelID: member.ID, Weight: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := set("pool"); !errors.Is(err, store.ErrConflict) {
		t.Errorf("alias onto a non-empty group = %v, want ErrConflict", err)
	}
}

func ptrStr(s string) *string { return &s }
func ptrBool(b bool) *bool    { return &b }
