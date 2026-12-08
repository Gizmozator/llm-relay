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

// publishSet is the tests' narrow view of the publish report: the entries
// that go out and the hold lines. Tests that care about the per-group
// verdict (#145) call store.SpokePublishReport directly.
func publishSet(t *testing.T, d *sql.DB) ([]store.CatalogShareableModel, []string) {
	t.Helper()
	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	return rep.Models, rep.Problems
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
	poolID := newGroup(t, d, "pool", p1.ID, p2.ID)

	// A group whose members share nothing: the #145 silent wall — absent
	// from the frame AND an actionable problem line (it used to vanish
	// without a word).
	q1 := mk(b1.ID, "quiet-a")
	q2 := mk(b2.ID, "quiet-b")
	quietID := newGroup(t, d, "quiet", q1.ID, q2.ID)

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
	halfID := newGroup(t, d, "half", m1.ID)

	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	models, problems := rep.Models, rep.Problems
	got := names(models)
	want := []string{"half", "pool", "solo"} // sorted; members not named
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("published = %v, want %v", got, want)
	}
	// #145: the quiet group is the visible hold now — exactly its line,
	// and a held state in the report carrying the same string.
	if len(problems) != 1 || !hasStr(problems, "Group quiet has no member set to Share=all") {
		t.Fatalf("problems = %v, want exactly the quiet group's Share=all line", problems)
	}
	if st := rep.Groups[quietID]; st.Published || st.Problem == "" {
		t.Errorf("quiet verdict = %+v, want held with the line above", st)
	}
	if st := rep.Groups[poolID]; !st.Published {
		t.Errorf("pool verdict = %+v, want published", st)
	}
	if st := rep.Groups[halfID]; !st.Published {
		t.Errorf("half verdict = %+v, want published", st)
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
	// #216 moved the PUBLISHED concurrency from the conservative min to the
	// sum over the members' declared limits (nil predicate: both count, so
	// 4+8=12). Everything else on the entry keeps the conservative-min rule
	// — asserted right here, unchanged.
	if pool.ContextLength != 8192 || pool.BenchTokPerS != 40 ||
		pool.ConcurrencyLimit != 12 || pool.BusyThresholdPct != 70 {
		t.Errorf("merged metadata = ctx %d bench %v conc %d busy %d, want 8192/40/12/70 (ctx/bench/busy conservative min; capacity the summed declared limits, #216)",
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

// TestSpokePublishSetCapacitySum (#216) — the merged entry's PUBLISHED
// concurrency is the pool's capacity: the unweighted SUM over the ONLINE
// members that DECLARE a limit, not the min over every eligible member.
// The operator-reported shape: four enabled members on four local backends
// declaring 4/4/4/8; with only the limit-8 backend healthy the hub must see
// 8 (the old min fold, offline included, advertised 4 — the weakest
// sibling's limit instead of what the pool can serve). A nil predicate
// counts every member (no health cache wired). Undeclared members (legacy
// 0 = never stated a limit) contribute nothing; when NO member declares,
// the published capacity is 0 exactly as before.
func TestSpokePublishSetCapacitySum(t *testing.T) {
	d := migratedDB(t)
	// mkMember: one shareable member on its OWN backend (so the online
	// predicate can name a single member precisely), uniform price, and an
	// optional declared concurrency (0 = never stated).
	mkMember := func(name string, conc int64) (int64, int64) {
		t.Helper()
		b, err := store.CreateBackend(d, "b-"+name, "http://127.0.0.1:0", "")
		if err != nil {
			t.Fatal(err)
		}
		m, err := store.CreateModel(d, b.ID, name+"-up", name)
		if err != nil {
			t.Fatal(err)
		}
		fedAll(t, d, m.ID)
		setPrices(t, d, m.ID, 100, 200, 10, 20)
		if conc > 0 {
			if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{ConcurrencyLimit: fn(conc)}); err != nil {
				t.Fatal(err)
			}
		}
		return b.ID, m.ID
	}
	mkGroup := func(name string, weighted [][2]int64) int64 {
		t.Helper()
		g, err := store.CreateGroup(d, name)
		if err != nil {
			t.Fatal(err)
		}
		members := make([]store.GroupMemberInput, 0, len(weighted))
		for _, w := range weighted {
			members = append(members, store.GroupMemberInput{ModelID: w[0], Weight: float64(w[1])})
		}
		if _, err := store.UpdateGroup(d, g.ID, nil, ptr(true), members); err != nil {
			t.Fatal(err)
		}
		return g.ID
	}
	// published runs the report and returns the named group's entry.
	published := func(pred func(int64) bool, group string) store.CatalogShareableModel {
		t.Helper()
		rep, err := store.SpokePublishReport(d, pred)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rep.Models {
			if m.Name == group {
				return m
			}
		}
		t.Fatalf("%s not published (problems: %v)", group, rep.Problems)
		return store.CatalogShareableModel{}
	}
	all := func(int64) bool { return true }
	none := func(int64) bool { return false }

	// The operator shape: members 4/4/4/8, only the limit-8 backend online.
	_, m1 := mkMember("cap-a", 4)
	_, m2 := mkMember("cap-b", 4)
	_, m3 := mkMember("cap-c", 4)
	b4, m4 := mkMember("cap-d", 8)
	capID := mkGroup("capool", [][2]int64{{m1, 1}, {m2, 1}, {m3, 1}, {m4, 1}})
	if got := published(func(bid int64) bool { return bid == b4 }, "capool").ConcurrencyLimit; got != 8 {
		t.Errorf("published capacity with only the limit-8 member online = %d, want 8 (the sum over online declared members; the old min fold said 4)", got)
	}
	if got := published(all, "capool").ConcurrencyLimit; got != 20 {
		t.Errorf("published capacity with every member online = %d, want 20 (4+4+4+8)", got)
	}
	if got := published(nil, "capool").ConcurrencyLimit; got != 20 {
		t.Errorf("published capacity with no health cache (nil predicate) = %d, want 20 (every member counts)", got)
	}
	// The group still publishes its verdict in the report.
	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st := rep.Groups[capID]; !st.Published {
		t.Errorf("capool verdict = %+v, want published", st)
	}

	// UNWEIGHTED: weights skew request distribution, not capacity — a 1 and
	// a 3 over 4 and 8 still publish 12, never 4*1+8*3.
	_, wm1 := mkMember("w-a", 4)
	_, wm2 := mkMember("w-b", 8)
	mkGroup("wpool", [][2]int64{{wm1, 1}, {wm2, 3}})
	if got := published(all, "wpool").ConcurrencyLimit; got != 12 {
		t.Errorf("weighted members 4(w1)+8(w3) published %d, want 12 (the sum is unweighted)", got)
	}

	// LEGACY ZEROS: a member that never stated a limit is not on offer —
	// excluded from the sum, and the group still publishes (no hold, no
	// migration): 4 + (unset) + 8 = 12.
	_, zm1 := mkMember("z-a", 4)
	_, zm2 := mkMember("z-b", 0)
	_, zm3 := mkMember("z-c", 8)
	mkGroup("zpool", [][2]int64{{zm1, 1}, {zm2, 1}, {zm3, 1}})
	if got := published(all, "zpool").ConcurrencyLimit; got != 12 {
		t.Errorf("legacy-zero member in 4/(unset)/8 published %d, want 12 (zeros are excluded, never unlimited)", got)
	}
	// Zero ONLINE members: the entry still publishes, with capacity 0 —
	// consistent with "no declared member → 0" (nothing is on offer right
	// now; the fold's other numbers keep describing what the pool IS).
	if got := published(none, "zpool").ConcurrencyLimit; got != 0 {
		t.Errorf("published capacity with zero online members = %d, want 0 (no declared member is on offer)", got)
	}

	// NO member declares: publish 0 exactly as today — no hold, no refusal.
	_, nm1 := mkMember("n-a", 0)
	_, nm2 := mkMember("n-b", 0)
	mkGroup("npool", [][2]int64{{nm1, 1}, {nm2, 1}})
	if got := published(all, "npool").ConcurrencyLimit; got != 0 {
		t.Errorf("all-undeclared group published %d, want 0 (nothing stated, nothing to sum)", got)
	}

	// DECISION-1 DIVERGENCE PIN (#216): the published capacity and the
	// fast-pass gate do NOT have to agree. X (owner mode, declares a
	// permanent limit of 4) is OFFLINE; Y (owner mode, never declares a
	// permanent limit — its gate is the armed dynamic fastpass_limit, the
	// only shape local PATCH validation allows without one) is online. The
	// min fold still counts X — offline included — so the gate is 4 > 0 and
	// the uniform owner claim survives, while the capacity sum is 0 (X
	// offline, Y undeclared). A gate wired to the sum would drop the claim
	// here (gate <= 0), so this pin dies on that mutation; per decision 1
	// the honesty pass keeps reading the min fold byte-for-byte.
	_, xm := mkMember("fp-x", 4)
	if _, err := store.UpdateModelPatch(d, xm, store.ModelPatch{FastpassMode: fp("owner")}); err != nil {
		t.Fatal(err)
	}
	by, ym := mkMember("fp-y", 0)
	if _, err := store.UpdateModelPatch(d, ym, store.ModelPatch{FastpassMode: fp("owner"), FastpassLimit: fn(3)}); err != nil {
		t.Fatal(err)
	}
	mkGroup("fppool", [][2]int64{{xm, 1}, {ym, 1}})
	fpp := published(func(bid int64) bool { return bid == by }, "fppool")
	if fpp.FastpassMode != "owner" || fpp.ConcurrencyLimit != 0 {
		t.Errorf("fppool = mode %q conc %d, want mode owner conc 0 (the gate reads the MIN fold — offline declarer keeps the claim alive — while capacity sums only the online declared members)",
			fpp.FastpassMode, fpp.ConcurrencyLimit)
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

	models, problems := publishSet(t, d)
	if strings.Join(names(models), ",") != "solo" {
		t.Fatalf("published = %v, want only solo (both gamma rows held back)", names(models))
	}
	if !hasStr(problems, "2 models share the name gamma — create a model group to share them as one") {
		t.Fatalf("problems = %v, want the actionable group advice", problems)
	}

	// The advice works: grouping the two rows publishes ONE entry and the
	// problem clears.
	newGroup(t, d, "gamma-pool", x1.ID, x2.ID)
	models, problems = publishSet(t, d)
	if len(problems) != 0 {
		t.Fatalf("problems after grouping = %v, want none", problems)
	}
	if strings.Join(names(models), ",") != "gamma-pool,solo" {
		t.Fatalf("published after grouping = %v, want gamma-pool,solo", names(models))
	}
}

// #145: when a group's merged entry is dropped for a duplicate name, the
// group's own report state flips to held with the rename line — the verdict
// the group views show must match the entries that actually went out. The
// reachable shape: an internal Share=all model named X (the group-name gate
// blocks only PUBLIC model names) plus a group named X.
func TestSpokePublishSetDuplicateNameGroupState(t *testing.T) {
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

	// The plain model is born FIRST (a public same-name model would collide
	// with the group either direction), then goes internal — which frees the
	// name for the group while the model keeps sharing with the federation.
	plain := mk(b1.ID, "X")
	if _, err := store.UpdateModelVisibility(d, plain.ID, "internal"); err != nil {
		t.Fatal(err)
	}
	fedAll(t, d, plain.ID)

	// A publishable group of the same name: uniform-price shareable members.
	p1 := mk(b1.ID, "x-a")
	p2 := mk(b2.ID, "x-b")
	fedAll(t, d, p1.ID)
	fedAll(t, d, p2.ID)
	setPrices(t, d, p1.ID, 100, 200, 10, 20)
	setPrices(t, d, p2.ID, 100, 200, 10, 20)
	gid := newGroup(t, d, "X", p1.ID, p2.ID)

	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hasStr(names(rep.Models), "X") {
		t.Errorf("published = %v, want the duplicate name dropped entirely", names(rep.Models))
	}
	if rep.Groups[gid].Published {
		t.Errorf("group state = published, want held — its entry was dropped")
	}
	if !strings.Contains(rep.Groups[gid].Problem, "rename so each shared name is unique") {
		t.Errorf("group problem = %q, want the rename line", rep.Groups[gid].Problem)
	}
	if !hasStr(rep.Problems, "2 shared entries share the name X — rename so each shared name is unique") {
		t.Errorf("problems = %v, want the shared-entries rename line", rep.Problems)
	}

	// Fixing the collision republishes the group: the verdict flips back to
	// published with no problem — the same fix-the-line-and-it-republishes
	// contract as every other hold.
	if _, err := store.UpdateModel(d, plain.ID, ptr("X-plain"), nil, [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	rep, err = store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Groups[gid].Published {
		t.Errorf("after rename: group state = %+v, want published", rep.Groups[gid])
	}
	if !hasStr(names(rep.Models), "X") {
		t.Errorf("after rename: published = %v, want the group entry back", names(rep.Models))
	}
	if len(rep.Problems) != 0 {
		t.Errorf("after rename: problems = %v, want none", rep.Problems)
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
	gid := newGroup(t, d, "mixpool", m1.ID, m2.ID)

	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Models) != 0 {
		t.Fatalf("published = %v, want nothing (mixed-price group held back, members not individually shareable)", names(rep.Models))
	}
	if !hasStr(rep.Problems, "Group mixpool members have different prices — align them or pick one member as the hub price") {
		t.Fatalf("problems = %v, want the hold line (#145 rewording)", rep.Problems)
	}
	if st := rep.Groups[gid]; st.Published || st.Problem == "" {
		t.Errorf("mixpool verdict = %+v, want held with the line above", st)
	}

	// #145: picking a hub price member lifts the hold — the entry carries
	// THAT member's price, mixed members and all.
	if _, err := store.UpdateGroup(d, gid, nil, nil, nil, store.WithPriceSource(&m2.ID)); err != nil {
		t.Fatal(err)
	}
	rep, err = store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Problems) != 0 {
		t.Fatalf("problems with a price source = %v, want none", rep.Problems)
	}
	var mix store.CatalogShareableModel
	for _, m := range rep.Models {
		if m.Name == "mixpool" {
			mix = m
		}
	}
	if mix.PriceIn != 3 || mix.PriceOut != 2 {
		t.Errorf("published prices = %d/%d, want 3/2 (the source member's price)", mix.PriceIn, mix.PriceOut)
	}
	if st := rep.Groups[gid]; !st.Published {
		t.Errorf("mixpool verdict with a source = %+v, want published", st)
	}

	// The entry rides the SOURCE member's price: editing that member's
	// price changes what publishes (the hub sees it through its existing
	// change gate — no new machinery on the spoke side).
	setPrices(t, d, m2.ID, 7, 2, 0, 0)
	rep, err = store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Models {
		if m.Name == "mixpool" && m.PriceIn != 7 {
			t.Errorf("published price_in = %d, want 7 (the source member's new price)", m.PriceIn)
		}
	}

	// Clearing the source falls back to the uniformity rule — the mixed
	// prices hold again, with the line.
	if _, err := store.UpdateGroup(d, gid, nil, nil, nil, store.WithPriceSource(nil)); err != nil {
		t.Fatal(err)
	}
	rep, err = store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Models) != 0 || !hasStr(rep.Problems, "align them or pick one member as the hub price") {
		t.Fatalf("after clearing the source: %v / %v, want held with the hold line", names(rep.Models), rep.Problems)
	}

	// Aligning prices publishes it (no source needed — the next read/push
	// re-checks).
	setPrices(t, d, m2.ID, 1, 2, 0, 0)
	rep, err = store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Problems) != 0 || strings.Join(names(rep.Models), ",") != "mixpool" {
		t.Fatalf("after aligning: %v / %v, want mixpool / no problems", names(rep.Models), rep.Problems)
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
	models, _ := publishSet(t, d)
	if len(models) != 1 || models[0].Name != "benchpool" || models[0].BenchTokPerS != 50 {
		t.Fatalf("merged = %+v, want benchpool with bench 50 (unset member must not win)", models)
	}

	// Once both state a number, the minimum is the conservative claim.
	if err := store.UpdateModelMeta(d, a.ID, nil, nil, nil, ptr(30.0), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	models, _ = publishSet(t, d)
	if models[0].BenchTokPerS != 30 {
		t.Fatalf("merged bench = %v, want 30 (min of stated values)", models[0].BenchTokPerS)
	}

	// All members unbenchmarked: 0 stays 0 (nothing stated, nothing to hide).
	c := mk("zero-a")
	e := mk("zero-b")
	newGroup(t, d, "zeropool", c.ID, e.ID)
	models, _ = publishSet(t, d)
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

	models, _ := publishSet(t, d)
	if strings.Join(names(models), ",") != "lifepool" {
		t.Fatalf("published = %v, want lifepool", names(models))
	}

	// All members down (disabled) → the name drops from the catalog: a
	// group that cannot serve must not be advertised (same rule as
	// ListPublicCatalog locally).
	if _, err := store.UpdateModel(d, m1.ID, nil, ptr(false), [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	models, problems := publishSet(t, d)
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
	models, _ = publishSet(t, d)
	if strings.Join(names(models), ",") != "life-a" {
		t.Fatalf("group disabled: %v, want the member individually again", names(models))
	}
}

// TestSpokePublishSetHoldsGroupWithNonLocalMember is this file's
// TestSpokePublishSetIgnoresSyntheticMembers, retargeted by #217: it used
// to PIN the partial-merge behaviour — the fixture's group published its
// merged entry from the local member alone (context 8192, the borrowed
// member's 1024 dropped row-by-row) with `want none` for problems, i.e.
// the silent shrink the ticket exists to kill. The isolation intent
// ("a borrowed row must never be part of what THIS spoke shares — not even
// through the merged entry") is kept and strengthened: the group now
// publishes NOTHING and the hold is reported, group and offender named
// (whole or not at all). Scope edges — synthetic-only groups, disabled
// groups, federated=1 groups — are pinned in nonlocalshare217_test.go.
func TestSpokePublishSetHoldsGroupWithNonLocalMember(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	// A borrowed (materialized) row on a synthetic backend: it may join a
	// spoke-local group only as hub-era legacy — on a spoke it makes the
	// WHOLE group unshareable (#217), never merely excluded from the fold.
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
	gid := newGroup(t, d, "mixpool", local.ID, borrowed.ID)

	models, problems := publishSet(t, d)
	if len(models) != 0 {
		t.Fatalf("published = %v, want nothing — a group with a non-local member publishes whole or not at all", names(models))
	}
	if len(problems) != 1 || !hasStr(problems, "mixpool") || !hasStr(problems, "borrowed") {
		t.Fatalf("problems = %v, want exactly one line naming mixpool and borrowed", problems)
	}
	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st := rep.Groups[gid]; st.Published || st.Problem != problems[0] {
		t.Errorf("mixpool verdict = %+v, want held with the report's line", st)
	}
}

// TestSpokePublishSetPriceSourceUnshared checks decision 7 of the #145
// plan: the hub-price source may be ANY member — shareability governs who
// may SERVE, the price is the operator's label. A group whose only
// Share=all member prices differently from its unshared source publishes
// at the SOURCE price.
func TestSpokePublishSetPriceSourceUnshared(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	src, err := store.CreateModel(d, b.ID, "up-src", "src-model")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := store.CreateModel(d, b.ID, "up-srv", "srv-model")
	if err != nil {
		t.Fatal(err)
	}
	// src stays at the default fed_visibility (off — not shareable); srv
	// is the shareable server.
	fedAll(t, d, srv.ID)
	setPrices(t, d, src.ID, 5, 5, 0, 0)
	setPrices(t, d, srv.ID, 9, 9, 0, 0)
	gid := newGroup(t, d, "labelpool", src.ID, srv.ID)

	// No source: the group publishes at the shareable member's own price.
	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Models) != 1 || rep.Models[0].Name != "labelpool" ||
		rep.Models[0].PriceIn != 9 || rep.Models[0].PriceOut != 9 {
		t.Fatalf("published = %+v, want labelpool at 9/9 (the shareable member's price)", rep.Models)
	}

	// Source = the unshared member: the label wins — the entry carries the
	// unshared member's price, and the group stays published.
	if _, err := store.UpdateGroup(d, gid, nil, nil, nil, store.WithPriceSource(&src.ID)); err != nil {
		t.Fatal(err)
	}
	rep, err = store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Models) != 1 || rep.Models[0].PriceIn != 5 || rep.Models[0].PriceOut != 5 {
		t.Fatalf("published = %+v, want labelpool at 5/5 (the unshared source's price)", rep.Models)
	}
	if len(rep.Problems) != 0 {
		t.Fatalf("problems = %v, want none", rep.Problems)
	}
	if st := rep.Groups[gid]; !st.Published {
		t.Errorf("labelpool verdict = %+v, want published", st)
	}
}

// TestSpokePublishSetPriceSourceDeleted checks the fallback chain: the FK
// (ON DELETE SET NULL) clears the source when the member's model row is
// deleted, publish falls back to the uniformity rule — and with mixed
// survivors the hold becomes visible again with the line.
func TestSpokePublishSetPriceSourceDeleted(t *testing.T) {
	d := migratedDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string, in int64) *store.Model {
		m, err := store.CreateModel(d, b.ID, name+"-up", name)
		if err != nil {
			t.Fatal(err)
		}
		fedAll(t, d, m.ID)
		setPrices(t, d, m.ID, in, 2, 0, 0)
		return m
	}
	m1 := mk("del-a", 1)
	m2 := mk("del-b", 3) // the source
	m3 := mk("del-c", 5)
	gid := newGroup(t, d, "delpool", m1.ID, m2.ID, m3.ID)

	// Source set: the mixed members publish at the source's price.
	if _, err := store.UpdateGroup(d, gid, nil, nil, nil, store.WithPriceSource(&m2.ID)); err != nil {
		t.Fatal(err)
	}
	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Models) != 1 || rep.Models[0].PriceIn != 3 || len(rep.Problems) != 0 {
		t.Fatalf("with source: %v / %v, want delpool at 3 and no problems", names(rep.Models), rep.Problems)
	}

	// Deleting the source model's row NULLs the column — publish falls
	// back to the uniformity rule: the survivors (1 and 5) are mixed, so
	// the group is held with the line again.
	if err := store.DeleteModel(d, m2.ID); err != nil {
		t.Fatal(err)
	}
	rep, err = store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Models) != 0 || !hasStr(rep.Problems, "align them or pick one member as the hub price") {
		t.Fatalf("after source deletion: %v / %v, want held with the hold line", names(rep.Models), rep.Problems)
	}
	if st := rep.Groups[gid]; st.Published || st.Problem == "" {
		t.Errorf("delpool verdict = %+v, want held", st)
	}
}
