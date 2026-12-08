// Fast-pass fold honesty (ticket #33 reviewer round, findings 4/5/6): the
// merged spoke-group entry may only advertise what EVERY shareable member
// actually honors — schedule disagreement drops the claim ("" means ALL
// DAY, so intersecting windows to "" would over-claim), a folded limit or
// slots that violates the local PATCH invariants is dropped rather than
// published, and the 0-semantics of the two number columns are folded
// explicitly (limit 0 = "never squeeze" is the conservative claim and
// wins; slots 0 = unlimited imposes no cap and never wins).
package store_test

import (
	"testing"

	"llm-relay/internal/store"
)

func TestSpokePublishFastpassFold(t *testing.T) {
	d := migratedDB(t)
	b1, err := store.CreateBackend(d, "node-a", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(d, "node-b", "http://127.0.0.1:2", "")
	if err != nil {
		t.Fatal(err)
	}
	// mk: a shareable member (fed_visibility=all, uniform price).
	mk := func(name string, b *store.Backend) *store.Model {
		m, err := store.CreateModel(d, b.ID, name+"-up", name)
		if err != nil {
			t.Fatal(err)
		}
		fedAll(t, d, m.ID)
		setPrices(t, d, m.ID, 100, 200, 10, 20)
		return m
	}
	patch := func(m *store.Model, p store.ModelPatch) {
		t.Helper()
		if _, err := store.UpdateModelPatch(d, m.ID, p); err != nil {
			t.Fatalf("patch %s: %v", m.Name, err)
		}
	}

	// g-ok: uniform owner + identical schedule; limit min over stated (2),
	// slots min over STATED (1 — the other member's 0 never wins).
	a := mk("ok-a", b1)
	b := mk("ok-b", b2)
	patch(a, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner"),
		FastpassSchedule: fp("08:00-17:00"), FastpassLimit: fn(2), FastpassSlots: fn(1)})
	patch(b, store.ModelPatch{ConcurrencyLimit: fn(8), FastpassMode: fp("owner"),
		FastpassSchedule: fp("08:00-17:00"), FastpassLimit: fn(3), FastpassSlots: fn(0)})
	newGroup(t, d, "g-ok", a.ID, b.ID)

	// g-sched: different windows → the merged entry cannot honor either →
	// the whole fast-pass claim is dropped (finding 4).
	c := mk("sch-a", b1)
	e := mk("sch-b", b2)
	patch(c, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner"),
		FastpassSchedule: fp("08:00-17:00")})
	patch(e, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner"),
		FastpassSchedule: fp("09:00-17:00")})
	newGroup(t, d, "g-sched", c.ID, e.ID)

	// g-empty-sched: "" (all day) vs a window — the empty-vs-window
	// mismatch is the exact inversion finding 4 names: "" must never be
	// published as the "intersection".
	f := mk("emp-a", b1)
	g := mk("emp-b", b2)
	patch(f, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner")})
	patch(g, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner"),
		FastpassSchedule: fp("08:00-17:00")})
	newGroup(t, d, "g-empty-sched", f.ID, g.ID)

	// g-ab-repro: finding 5's A/B repro (A conc 10 limit 8, B conc 4
	// limit 0) — under the corrected fold the 0 wins, so the merged entry
	// claims limit 0 (no squeeze) at conc 4: honest, and the claim
	// survives. The post-fold invariant pass (the finding 5 backstop) is
	// exercised by g-slots-over below: with the 0-wins rule a folded
	// limit > merged conc is unreachable from individually-valid members
	// (min stated limit ≤ every stated conc), but a folded slots CAN
	// exceed the merged conc, and that combination is dropped.
	h := mk("ab-a", b1)
	i := mk("ab-b", b2)
	patch(h, store.ModelPatch{ConcurrencyLimit: fn(10), FastpassMode: fp("owner"), FastpassLimit: fn(8)})
	patch(i, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner")})
	newGroup(t, d, "g-ab-repro", h.ID, i.ID)

	// g-limitzero: finding 6 — a member with limit 0 (dynamic off) cannot
	// honor a squeeze claim, so 0 wins and the claim SURVIVES (off is the
	// conservative claim).
	j := mk("lz-a", b1)
	k := mk("lz-b", b2)
	patch(j, store.ModelPatch{ConcurrencyLimit: fn(10), FastpassMode: fp("owner"), FastpassLimit: fn(8)})
	patch(k, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner")})
	newGroup(t, d, "g-limitzero", j.ID, k.ID)

	// g-slots: slots 0 = unlimited imposes NO cap, so it cannot invalidate
	// a stated cap: min over stated (2) survives, ≤ merged conc 4.
	l := mk("sl-a", b1)
	m := mk("sl-b", b2)
	patch(l, store.ModelPatch{ConcurrencyLimit: fn(10), FastpassMode: fp("owner"), FastpassSlots: fn(2)})
	patch(m, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner")})
	newGroup(t, d, "g-slots", l.ID, m.ID)

	// g-slots-over: the conc fold can sink the gate under a stated cap
	// (conc 4 < slots 8) → the combination is unsendable → dropped.
	n := mk("so-a", b1)
	o := mk("so-b", b2)
	patch(n, store.ModelPatch{ConcurrencyLimit: fn(10), FastpassMode: fp("owner"), FastpassSlots: fn(8)})
	patch(o, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner")})
	newGroup(t, d, "g-slots-over", n.ID, o.ID)

	// g-mixed-mode: owner + allowlist — the allowlist side cannot cross
	// the wire, so the merged claim would be a lie → dropped.
	p := mk("mix-a", b1)
	q := mk("mix-b", b2)
	patch(p, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("owner")})
	patch(q, store.ModelPatch{ConcurrencyLimit: fn(4), FastpassMode: fp("allowlist"), FastpassUserIDs: fids(1)})
	newGroup(t, d, "g-mixed-mode", p.ID, q.ID)

	models, _ := publishSet(t, d)
	byName := map[string]store.CatalogShareableModel{}
	for _, cm := range models {
		byName[cm.Name] = cm
	}
	// #216: the conc column is the PUBLISHED capacity — the sum over the
	// members' declared limits (publishSet's nil predicate counts every
	// member) — while mode/schedule/limit/slots stay the min/AND honesty
	// folds they always were. A case whose fast-pass verdict changed would
	// be a regression, not an expectation update.
	for _, tc := range []struct {
		group              string
		mode, schedule     string
		limit, slots, conc int64
	}{
		{"g-ok", "owner", "08:00-17:00", 2, 1, 12},
		{"g-sched", "off", "", 0, 0, 8},
		{"g-empty-sched", "off", "", 0, 0, 8},
		{"g-ab-repro", "owner", "", 0, 0, 14},
		{"g-limitzero", "owner", "", 0, 0, 14},
		{"g-slots", "owner", "", 0, 2, 14},
		{"g-slots-over", "off", "", 0, 0, 14},
		{"g-mixed-mode", "off", "", 0, 0, 8},
	} {
		cm, ok := byName[tc.group]
		if !ok {
			t.Fatalf("%s not published", tc.group)
		}
		if cm.FastpassMode != tc.mode || cm.FastpassSchedule != tc.schedule ||
			cm.FastpassLimit != tc.limit || cm.FastpassSlots != tc.slots ||
			cm.ConcurrencyLimit != tc.conc {
			t.Fatalf("%s fold = mode %q sched %q limit %d slots %d conc %d, want mode %q sched %q limit %d slots %d conc %d",
				tc.group, cm.FastpassMode, cm.FastpassSchedule, cm.FastpassLimit,
				cm.FastpassSlots, cm.ConcurrencyLimit,
				tc.mode, tc.schedule, tc.limit, tc.slots, tc.conc)
		}
	}
}

// The materialization sanitizer (finding 8): a peer frame must never put a
// materialized row into a state the local admin PATCH would refuse. Both
// arms (INSERT and UPDATE) run through sanitizeFedFastpass.
func TestUpsertFedModelFastpassSanitize(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "federation: spoke", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) (mode, sched string, limit, slots int64) {
		t.Helper()
		err := d.QueryRow(`SELECT fastpass_mode, fastpass_schedule, fastpass_limit,
			fastpass_slots FROM models WHERE name=?`, name).Scan(&mode, &sched, &limit, &slots)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	in := func(name, mode, sched string, limit, slots, conc int64) store.FedModelInput {
		return store.FedModelInput{Name: name, UpstreamModel: name, Owner: "alice",
			FastpassMode: mode, FastpassSchedule: sched, FastpassLimit: limit,
			FastpassSlots: slots, ConcurrencyLimit: conc}
	}
	// INSERT arm sanitization, one case per rule.
	if err := store.UpsertFedModel(d, b.ID, in("fed/bad-mode", "bogus", "08:00-17:00", 2, 1, 4)); err != nil {
		t.Fatal(err)
	}
	if mode, _, _, _ := read("fed/bad-mode"); mode != "off" {
		t.Fatalf("unknown mode: %q want off", mode)
	}
	if err := store.UpsertFedModel(d, b.ID, in("fed/bad-sched", "owner", "8:00-17:00", 0, 0, 4)); err != nil {
		t.Fatal(err)
	}
	if mode, sched, _, _ := read("fed/bad-sched"); mode != "owner" || sched != "" {
		t.Fatalf("unparseable schedule: mode %q sched %q, want owner/blanked", mode, sched)
	}
	if err := store.UpsertFedModel(d, b.ID, in("fed/neg", "owner", "", -3, -1, 4)); err != nil {
		t.Fatal(err)
	}
	if _, _, limit, slots := read("fed/neg"); limit != 0 || slots != 0 {
		t.Fatalf("negatives not clamped: limit %d slots %d", limit, slots)
	}
	if err := store.UpsertFedModel(d, b.ID, in("fed/over", "owner", "", 8, 0, 2)); err != nil {
		t.Fatal(err)
	}
	if mode, _, limit, _ := read("fed/over"); mode != "off" || limit != 0 {
		t.Fatalf("limit>conc claim not dropped: mode %q limit %d", mode, limit)
	}
	if err := store.UpsertFedModel(d, b.ID, in("fed/nogate", "owner", "", 0, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if mode, _, _, _ := read("fed/nogate"); mode != "off" {
		t.Fatalf("gateless claim not dropped: %q", mode)
	}
	if err := store.UpsertFedModel(d, b.ID, in("fed/off-junk", "off", "08:00-17:00", 3, 2, 4)); err != nil {
		t.Fatal(err)
	}
	if mode, sched, limit, slots := read("fed/off-junk"); mode != "off" || sched != "" || limit != 0 || slots != 0 {
		t.Fatalf("off must zero the satellites: %q %q %d %d", mode, sched, limit, slots)
	}
	if err := store.UpsertFedModel(d, b.ID, in("fed/good", "owner", "08:00-17:00", 2, 1, 4)); err != nil {
		t.Fatal(err)
	}
	if mode, sched, limit, slots := read("fed/good"); mode != "owner" || sched != "08:00-17:00" ||
		limit != 2 || slots != 1 {
		t.Fatalf("valid claim mangled: %q %q %d %d", mode, sched, limit, slots)
	}
	// UPDATE arm: a later frame must sanitize the same way (the row above
	// was valid; now poison it — the row must land clean, not keep the
	// old values either). Per-field fixes keep the claim (allowlist is a
	// valid mode; garbage schedule blanks; -5 clamps to 0; slots 3 ≤ 4).
	if err := store.UpsertFedModel(d, b.ID, in("fed/good", "allowlist", "garbage", -5, 3, 4)); err != nil {
		t.Fatal(err)
	}
	if mode, sched, limit, slots := read("fed/good"); mode != "allowlist" || sched != "" ||
		limit != 0 || slots != 3 {
		t.Fatalf("UPDATE arm unsanitized: %q %q %d %d", mode, sched, limit, slots)
	}
	// A frame whose claim violates the gate rules is dropped WHOLE on the
	// UPDATE arm too (slots 9 > conc 4): off + zeroed satellites.
	if err := store.UpsertFedModel(d, b.ID, in("fed/good", "owner", "", 0, 9, 4)); err != nil {
		t.Fatal(err)
	}
	if mode, _, _, slots := read("fed/good"); mode != "off" || slots != 0 {
		t.Fatalf("UPDATE arm over-gate claim not dropped: %q slots %d", mode, slots)
	}
}
