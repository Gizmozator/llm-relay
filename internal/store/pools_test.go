// Provider pools (ticket #31): the expose_members visibility contract (join/
// leave/flip semantics), the spoke isolation guard against materialized
// members, and the pure min–max fold behind the price-range display.
package store_test

import (
	"database/sql"
	"errors"
	"testing"

	"llm-relay/internal/store"
)

func modelVis(t *testing.T, d *sql.DB, name string) string {
	t.Helper()
	var v string
	if err := d.QueryRow(`SELECT visibility FROM models WHERE name=?`, name).Scan(&v); err != nil {
		t.Fatalf("visibility of %q: %v", name, err)
	}
	return v
}

func TestExposeMembersVisibilitySemantics(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "qwen-up", "qwen-a")
	if err != nil {
		t.Fatal(err)
	}
	// Hand-hide BEFORE joining: the flag must override the pre-join value
	// both ways (join forces public; leaving does NOT restore 'internal').
	if _, err := d.Exec(`UPDATE models SET visibility='internal' WHERE id=?`, m.ID); err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "qwen-pool")
	if err != nil {
		t.Fatal(err)
	}

	// Join with the flag ON: member forced public (pool exposes it).
	if _, err := store.UpdateGroup(d, g.ID, nil, nil,
		[]store.GroupMemberInput{{ModelID: m.ID, Weight: 1}}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	if v := modelVis(t, d, "qwen-a"); v != "public" {
		t.Fatalf("member under expose_members = %q, want public", v)
	}
	// The flag persisted.
	got, _, err := store.GetGroup(d, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ExposeMembers {
		t.Errorf("GetGroup expose_members = false, want true")
	}

	// Leave with the flag ON: stays public — the pool exposed the row and
	// the exposure outlives the membership (NOT the prev_visibility
	// restore a hidden group would apply).
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{}); err != nil {
		t.Fatal(err)
	}
	if v := modelVis(t, d, "qwen-a"); v != "public" {
		t.Fatalf("departed member under expose_members = %q, want public", v)
	}

	// Re-join (flag still ON): public.
	if _, err := store.UpdateGroup(d, g.ID, nil, nil,
		[]store.GroupMemberInput{{ModelID: m.ID, Weight: 1}}); err != nil {
		t.Fatal(err)
	}
	if v := modelVis(t, d, "qwen-a"); v != "public" {
		t.Fatalf("re-joined member under expose_members = %q, want public", v)
	}

	// Flag flip OFF without a membership edit: current members hide again
	// (membership owns the rule while the row is a member).
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, nil, store.WithExposeMembers(false)); err != nil {
		t.Fatal(err)
	}
	if v := modelVis(t, d, "qwen-a"); v != "internal" {
		t.Fatalf("member after flag OFF = %q, want internal", v)
	}
	// Flag flip back ON: public again.
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, nil, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	if v := modelVis(t, d, "qwen-a"); v != "public" {
		t.Fatalf("member after flag ON = %q, want public", v)
	}

	// Deleting an expose pool does not hide its members.
	if err := store.DeleteGroup(d, g.ID); err != nil {
		t.Fatal(err)
	}
	if v := modelVis(t, d, "qwen-a"); v != "public" {
		t.Fatalf("member of deleted expose pool = %q, want public", v)
	}
}

func TestSpokeRejectsFederatedMembers(t *testing.T) {
	d := migratedDB(t)
	lb, err := store.CreateBackend(d, "local", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	lm, err := store.CreateModel(d, lb.ID, "up-l", "local-m")
	if err != nil {
		t.Fatal(err)
	}
	// #219: a spoke pools its OWN machines and each member must state the
	// capacity it contributes — declare it up front so the guard arms below
	// exercise the federated-member refusal, not the declaration door.
	if _, err := store.UpdateModelPatch(d, lm.ID, store.ModelPatch{ConcurrencyLimit: fn(8)}); err != nil {
		t.Fatal(err)
	}
	sb, err := store.EnsureSyntheticBackend(d, "peer-1", store.PeerBackendURL(1))
	if err != nil {
		t.Fatal(err)
	}
	sm, err := store.CreateModel(d, sb.ID, "up-p", "peer-m")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "pool")
	if err != nil {
		t.Fatal(err)
	}

	// Spoke role: a materialized row is the HUB's copy — pooling it locally
	// is impossible, so the write is rejected and rolls back whole.
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleSpoke); err != nil {
		t.Fatal(err)
	}
	_, err = store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{{ModelID: sm.ID, Weight: 1}})
	if !errors.Is(err, store.ErrSpokeFedMember) {
		t.Fatalf("spoke + federated member err = %v, want ErrSpokeFedMember", err)
	}
	if _, members, _ := store.GetGroup(d, g.ID); len(members) != 0 {
		t.Errorf("rejected write left %d members, want rollback to 0", len(members))
	}
	// Mixed write rolls back too: the local member must not survive alone.
	_, err = store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: lm.ID, Weight: 1}, {ModelID: sm.ID, Weight: 1}})
	if !errors.Is(err, store.ErrSpokeFedMember) {
		t.Fatalf("spoke + mixed members err = %v, want ErrSpokeFedMember", err)
	}
	if _, members, _ := store.GetGroup(d, g.ID); len(members) != 0 {
		t.Errorf("rejected mixed write left %d members, want rollback to 0", len(members))
	}
	// The spoke's own rows are fine.
	if _, err := store.UpdateGroup(d, g.ID, nil, nil,
		[]store.GroupMemberInput{{ModelID: lm.ID, Weight: 1}}); err != nil {
		t.Fatalf("spoke + local member: %v", err)
	}

	// Hub role: pooling peers is the point of a provider pool.
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleHub); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil,
		[]store.GroupMemberInput{{ModelID: sm.ID, Weight: 1}}); err != nil {
		t.Fatalf("hub + federated member: %v", err)
	}
}

func TestComputeGroupRanges(t *testing.T) {
	mem := func(name string, in, out int64, tg float64) store.GroupMember {
		return store.GroupMember{
			// The fold only reads Model fields; the healthy predicate
			// is the caller's business (keyed on the name below).
			Model:  &store.Model{Name: name, PriceIn: in, PriceOut: out, BenchTokPerS: tg},
			Weight: 1,
		}
	}
	healthy := func(sick string) func(store.GroupMember) bool {
		return func(m store.GroupMember) bool { return m.Model.Name != sick }
	}
	members := []store.GroupMember{
		mem("a", 100, 200, 40),
		mem("b", 300, 200, 60),
		mem("sick", 50, 999, 1),
	}
	r := store.ComputeGroupRanges(members, healthy("sick"))
	if r.Count != 2 {
		t.Errorf("Count = %d, want 2 (healthy members only)", r.Count)
	}
	if r.PriceIn.Min != 100 || r.PriceIn.Max != 300 {
		t.Errorf("PriceIn = %+v, want {100 300}", r.PriceIn)
	}
	if r.PriceOut.Min != 200 || r.PriceOut.Max != 200 {
		t.Errorf("PriceOut = %+v, want {200 200} (all agree)", r.PriceOut)
	}
	if r.BenchTokPerS.Min != 40 || r.BenchTokPerS.Max != 60 {
		t.Errorf("BenchTokPerS = %+v, want {40 60}", r.BenchTokPerS)
	}
	// All-unhealthy falls back to ALL members: the pool is still advertised
	// and still bills at these prices when capacity recovers.
	all := store.ComputeGroupRanges(members, func(store.GroupMember) bool { return false })
	if all.PriceIn.Min != 50 || all.PriceIn.Max != 300 {
		t.Errorf("all-unhealthy fallback PriceIn = %+v, want {50 300}", all.PriceIn)
	}
	// Single member: min == max (the UI renders one number).
	single := store.ComputeGroupRanges(members[:1], nil)
	if single.PriceIn.Min != 100 || single.PriceIn.Max != 100 {
		t.Errorf("single PriceIn = %+v, want {100 100}", single.PriceIn)
	}
	// No members: all-zero AND Count 0 — the client must dash, because a
	// zero range with nothing counted is NOT a free pool (review #7).
	empty := store.ComputeGroupRanges(nil, nil)
	if empty != (store.GroupRanges{}) {
		t.Errorf("empty ranges = %+v, want zero", empty)
	}
	// Free pool: Count > 0 with all-zero prices — renders 0.00, not a dash.
	free := store.ComputeGroupRanges([]store.GroupMember{mem("f", 0, 0, 0)}, nil)
	if free.Count != 1 || free.PriceIn.Min != 0 || free.PriceIn.Max != 0 {
		t.Errorf("free pool = %+v, want Count 1 with zero prices", free)
	}
}
