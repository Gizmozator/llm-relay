// Spoke publish set (ticket #30): what a spoke shares with its hubs —
// groups merged to one entry, publish validation holding back what cannot
// be shared honestly.
package store_test

import (
	"database/sql"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// fedAll shares a model with the federation (fed_visibility='all').
func fedAll(t *testing.T, d *sql.DB, id int64) {
	t.Helper()
	if err := store.SetModelFedVisibility(d, id, store.FedVisAll, nil); err != nil {
		t.Fatal(err)
	}
}

// setPrices writes the four price columns (micro-units).
func setPrices(t *testing.T, d *sql.DB, id int64, in, out, cacheR, cacheW int64) {
	t.Helper()
	if _, err := store.UpdateModel(d, id, nil, nil,
		[4]*int64{&in, &out, &cacheR, &cacheW}); err != nil {
		t.Fatal(err)
	}
}

// newGroup creates an ENABLED group with the given member models (groups
// are born disabled; enabling is part of the setup unless a test says
// otherwise).
func newGroup(t *testing.T, d *sql.DB, name string, memberIDs ...int64) int64 {
	t.Helper()
	g, err := store.CreateGroup(d, name)
	if err != nil {
		t.Fatal(err)
	}
	members := make([]store.GroupMemberInput, 0, len(memberIDs))
	for i, id := range memberIDs {
		members = append(members, store.GroupMemberInput{ModelID: id, Position: i})
	}
	if len(members) > 0 {
		if _, err := store.UpdateGroup(d, g.ID, nil, nil, members); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, ptr(true), nil); err != nil {
		t.Fatal(err)
	}
	return g.ID
}

func names(models []store.CatalogShareableModel) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.Name)
	}
	return out
}

func hasStr(ss []string, want string) bool {
	for _, s := range ss {
		if strings.Contains(s, want) {
			return true
		}
	}
	return false
}

func TestSpokePublishSetPlainAndMerged(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "node-b", "http://127.0.0.1:2", "")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(bid int64, name string) *store.Model {
		m, err := store.CreateModel(d, bid, name+"-up", name)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	solo := mk(b1.ID, "solo")
	fedAll(t, d, solo.ID)

	// A shareable group: two same-price members, conservative merge.
	p1 := mk(b1.ID, "pool-a")
	p2 := mk(b2.ID, "pool-b")
	fedAll(t, d, p1.ID)
	fedAll(t, d, p2.ID)
	setPrices(t, d, p1.ID, 100, 200, 10, 20)
	setPrices(t, d, p2.ID, 100, 200, 10, 20)
	if err := store.UpdateModelMeta(d, p1.ID, ptr(int64(32768)), ptr(int64(4)), ptr(int64(70)), ptr(40.0), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateModelMeta(d, p2.ID, ptr(int64(8192)), ptr(int64(8)), ptr(int64(90)), ptr(60.0), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "pool", p1.ID, p2.ID)

	// A group whose members share nothing: absent, and NOT a problem line
	// (nothing was opted in).
	q1 := mk(b1.ID, "quiet-a")
	q2 := mk(b2.ID, "quiet-b")
	newGroup(t, d, "quiet", q1.ID, q2.ID)

	// A member left unshared: the group still publishes from its 'all'
	// members only — the merged numbers must ignore the unshared member
	// (a hub request can never reach it).
	m1 := mk(b1.ID, "half-a")
	m2 := mk(b2.ID, "half-b")
	fedAll(t, d, m1.ID)
	setPrices(t, d, m1.ID, 5, 6, 0, 0)
	setPrices(t, d, m2.ID, 5, 6, 0, 0)
	if err := store.UpdateModelMeta(d, m2.ID, ptr(int64(1024)), nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "half", m1.ID)

	models, problems, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
	got := names(models)
	want := []string{"half", "pool", "solo"} // sorted; members not named
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("published = %v, want %v", got, want)
	}
	var pool store.CatalogShareableModel
	for _, m := range models {
		if m.Name == "pool" {
			pool = m
		}
	}
	if pool.UpstreamModel != "pool" {
		t.Errorf("group upstream = %q, want the group name (the spoke resolves it)", pool.UpstreamModel)
	}
	if pool.ContextLength != 8192 || pool.BenchTokPerS != 40 ||
		pool.ConcurrencyLimit != 4 || pool.BusyThresholdPct != 70 {
		t.Errorf("merged metadata = ctx %d bench %v conc %d busy %d, want 8192/40/4/70 (conservative min)",
			pool.ContextLength, pool.BenchTokPerS, pool.ConcurrencyLimit, pool.BusyThresholdPct)
	}
	if pool.PriceIn != 100 || pool.PriceOut != 200 || pool.PriceCacheRead != 10 || pool.PriceCacheWrite != 20 {
		t.Errorf("merged prices = %d/%d/%d/%d, want 100/200/10/20",
			pool.PriceIn, pool.PriceOut, pool.PriceCacheRead, pool.PriceCacheWrite)
	}
	// "half" merged from its ONE shared member only: half-b (1024 ctx,
	// fed_visibility off) is unreachable for a hub request, so its
	// numbers must not drag the merged entry down.
	for _, m := range models {
		if m.Name == "half" && m.ContextLength != 0 {
			t.Errorf("half merged context = %d, want 0 (only the shared member counts)", m.ContextLength)
		}
	}
}

func TestSpokePublishSetDuplicateNames(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "node-b", "http://127.0.0.1:2", "")
	if err != nil {
		t.Fatal(err)
	}
	// Two public rows, same name, different backends — legal locally,
	// unsharable by name.
	x1, err := store.CreateModel(d, b1.ID, "up-1", "gamma")
	if err != nil {
		t.Fatal(err)
	}
	x2, err := store.CreateModel(d, b2.ID, "up-2", "gamma")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, x1.ID)
	fedAll(t, d, x2.ID)
	solo, err := store.CreateModel(d, b1.ID, "up-3", "solo")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, solo.ID)

	models, problems, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names(models), ",") != "solo" {
		t.Fatalf("published = %v, want only solo (both gamma rows held back)", names(models))
	}
	if !hasStr(problems, "2 models share the name gamma — create a model group to share them as one") {
		t.Fatalf("problems = %v, want the actionable group advice", problems)
	}

	// The advice works: grouping the two rows publishes ONE entry and the
	// problem clears.
	newGroup(t, d, "gamma-pool", x1.ID, x2.ID)
	models, problems, err = store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems after grouping = %v, want none", problems)
	}
	if strings.Join(names(models), ",") != "gamma-pool,solo" {
		t.Fatalf("published after grouping = %v, want gamma-pool,solo", names(models))
	}
}

func TestSpokePublishSetMixedPrices(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "node-b", "http://127.0.0.1:2", "")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(d, b1.ID, "up-1", "mix-a")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(d, b2.ID, "up-2", "mix-b")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, m1.ID)
	fedAll(t, d, m2.ID)
	setPrices(t, d, m1.ID, 1, 2, 0, 0)
	setPrices(t, d, m2.ID, 3, 2, 0, 0) // price_in differs
	newGroup(t, d, "mixpool", m1.ID, m2.ID)

	models, problems, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 0 {
		t.Fatalf("published = %v, want nothing (mixed-price group held back, members not individually shareable)", names(models))
	}
	if !hasStr(problems, "Group mixpool members have different prices — align them to share") {
		t.Fatalf("problems = %v, want the align-prices advice", problems)
	}

	// Aligning prices publishes it (no restart, no re-push needed — the
	// next read/push re-checks).
	setPrices(t, d, m2.ID, 1, 2, 0, 0)
	models, problems, err = store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 || strings.Join(names(models), ",") != "mixpool" {
		t.Fatalf("after aligning: %v / %v, want mixpool / no problems", names(models), problems)
	}
}

func TestSpokePublishSetBenchMerge(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) *store.Model {
		m, err := store.CreateModel(d, b1.ID, name+"-up", name)
		if err != nil {
			t.Fatal(err)
		}
		fedAll(t, d, m.ID)
		return m
	}

	// A member that was never benchmarked (bench 0 = UNSET) must not drag
	// the merged bench to 0 — the same "0 never wins over a stated value"
	// rule the concurrency arm applies. All-unset stays 0.
	a := mk("bench-a")
	b := mk("bench-b")
	// Stated member FIRST: a naive min would take 50 then let the unset
	// member's 0 overwrite it — the order that hides the bug must fail too.
	newGroup(t, d, "benchpool", b.ID, a.ID)
	if err := store.UpdateModelMeta(d, b.ID, nil, nil, nil, ptr(50.0), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	models, _, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].Name != "benchpool" || models[0].BenchTokPerS != 50 {
		t.Fatalf("merged = %+v, want benchpool with bench 50 (unset member must not win)", models)
	}

	// Once both state a number, the minimum is the conservative claim.
	if err := store.UpdateModelMeta(d, a.ID, nil, nil, nil, ptr(30.0), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	models, _, err = store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if models[0].BenchTokPerS != 30 {
		t.Fatalf("merged bench = %v, want 30 (min of stated values)", models[0].BenchTokPerS)
	}

	// All members unbenchmarked: 0 stays 0 (nothing stated, nothing to hide).
	c := mk("zero-a")
	e := mk("zero-b")
	newGroup(t, d, "zeropool", c.ID, e.ID)
	models, _, err = store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range models {
		if m.Name == "zeropool" && m.BenchTokPerS != 0 {
			t.Errorf("all-unset merged bench = %v, want 0", m.BenchTokPerS)
		}
	}
}

func TestSpokePublishSetLifecycle(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(d, b1.ID, "up-1", "life-a")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, m1.ID)
	newGroup(t, d, "lifepool", m1.ID)

	models, _, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names(models), ",") != "lifepool" {
		t.Fatalf("published = %v, want lifepool", names(models))
	}

	// All members down (disabled) → the name drops from the catalog: a
	// group that cannot serve must not be advertised (same rule as
	// ListPublicCatalog locally).
	if _, err := store.UpdateModel(d, m1.ID, nil, ptr(false), [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	models, problems, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 0 || len(problems) != 0 {
		t.Fatalf("all-down: %v / %v, want nothing published, no problem line", names(models), problems)
	}
	if _, err := store.UpdateModel(d, m1.ID, nil, ptr(true), [4]*int64{}); err != nil {
		t.Fatal(err)
	}

	// Disabling the GROUP unshares the name but frees the member: its own
	// fed_visibility decides again (disabling a pool must not silently
	// unshare the models inside it).
	gid := func() int64 {
		gs, err := store.ListGroups(d)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range gs {
			if g.Name == "lifepool" {
				return g.ID
			}
		}
		t.Fatal("group gone")
		return 0
	}()
	if _, err := store.UpdateGroup(d, gid, nil, ptr(false), nil); err != nil {
		t.Fatal(err)
	}
	models, _, err = store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names(models), ",") != "life-a" {
		t.Fatalf("group disabled: %v, want the member individually again", names(models))
	}
}

func TestSpokePublishSetIgnoresSyntheticMembers(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	// A borrowed (materialized) row on a synthetic backend: it may join a
	// spoke-local group, but it must never be part of what THIS spoke
	// shares (isolation point 1) — not even through the merged entry.
	sb, err := store.CreateBackend(d, "federation: peer 7", "peer://7", "")
	if err != nil {
		t.Fatal(err)
	}
	local, err := store.CreateModel(d, b1.ID, "up-1", "own-a")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, local.ID)
	if err := store.UpdateModelMeta(d, local.ID, ptr(int64(8192)), nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	borrowed, err := store.CreateModel(d, sb.ID, "up-2", "borrowed")
	if err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, borrowed.ID)
	if err := store.UpdateModelMeta(d, borrowed.ID, ptr(int64(1024)), nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "mixpool", local.ID, borrowed.ID)

	models, problems, err := store.SpokePublishSet(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
	if strings.Join(names(models), ",") != "mixpool" {
		t.Fatalf("published = %v, want mixpool", names(models))
	}
	for _, m := range models {
		if m.Name == "mixpool" && m.ContextLength != 8192 {
			t.Errorf("merged context = %d, want 8192 (the synthetic member's 1024 must not count)", m.ContextLength)
		}
	}
}
