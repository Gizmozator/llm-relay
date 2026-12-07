// #158 — the utilization payload annotates each member row with the ENABLED
// group it belongs to, so a consumer (agent, MCP check_utilization, the
// dashboard) reads a member as a child of its pool instead of an independent
// consumer. The annotation is ADDITIVE: member rows are never removed (the
// payload is public), and it is SCOPED — a non-admin only ever sees a group
// name whose pool row is actually emitted. The group row's UtilizationPct
// stays the MAX per-member load: a fold over these rows must never sum the
// children (that double-counts the way #165 did for busy time).
package proxy_test

import (
	"testing"
	"time"

	"llm-relay/internal/store"
)

// TestUtilizationGroupAnnotationCarried pins that every row belonging to an
// enabled group carries the group name on BOTH views, and that the annotation
// is additive: the member rows are still there, and the pool row (which IS the
// group) carries no group of its own.
func TestUtilizationGroupAnnotationCarried(t *testing.T) {
	h := newHarness(t, agentUpstream())
	yes := true
	g, err := store.CreateGroup(h.db, "ann-pool")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(h.db, 1, "up-ann1", "ann-one")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(h.db, 1, "up-ann2", "ann-two")
	if err != nil {
		t.Fatal(err)
	}
	// Enabled + exposed: the members are forced public, so they keep a row of
	// their own beside the pool (the expose_members contract, #31).
	if _, err := store.UpdateGroup(h.db, g.ID, nil, &yes, []store.GroupMemberInput{
		{ModelID: m1.ID, Position: 0}, {ModelID: m2.ID, Position: 1},
	}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}

	// Admin: physical rows. Both members carry the group; the standalone
	// pub-model (no group) carries none; there is no synthetic pool row.
	adm := utilNames(t, h, adminKey(t, h))
	if got := adm["ann-one"]; len(got) != 1 || got[0].Group != "ann-pool" {
		t.Errorf("admin ann-one = %+v, want one row with Group ann-pool", got)
	}
	if got := adm["ann-two"]; len(got) != 1 || got[0].Group != "ann-pool" {
		t.Errorf("admin ann-two = %+v, want one row with Group ann-pool", got)
	}
	if got := adm["pub-model"]; len(got) != 1 || got[0].Group != "" {
		t.Errorf("admin pub-model = %+v, want no Group (not a member)", got)
	}
	if got := adm["ann-pool"]; len(got) != 0 {
		t.Errorf("admin invented a pool row: %v", got)
	}

	// Non-admin: the synthetic pool row (id -g.ID) carries NO group (it IS the
	// group); both public member rows carry it; the standalone does not.
	na := utilNames(t, h, h.key)
	if got := na["ann-pool"]; len(got) != 1 || got[0].ID != -g.ID || got[0].Group != "" {
		t.Errorf("non-admin pool row = %+v, want id %d and no Group", got, -g.ID)
	}
	if got := na["ann-one"]; len(got) != 1 || got[0].Group != "ann-pool" {
		t.Errorf("non-admin ann-one = %+v, want one row with Group ann-pool", got)
	}
	if got := na["ann-two"]; len(got) != 1 || got[0].Group != "ann-pool" {
		t.Errorf("non-admin ann-two = %+v, want one row with Group ann-pool", got)
	}
	if got := na["pub-model"]; len(got) != 1 || got[0].Group != "" {
		t.Errorf("non-admin pub-model = %+v, want no Group (not a member)", got)
	}
}

// TestUtilizationGroupAnnotationScoping pins the reachability rule: a non-admin
// never sees a row annotated with a group it cannot reach. A disabled group
// emits no pool row, so its member — still public under expose_members, so the
// row IS emitted — stays unannotated. An admin sees the annotation for every
// ENABLED group's members, and only those.
func TestUtilizationGroupAnnotationScoping(t *testing.T) {
	h := newHarness(t, agentUpstream())
	yes := true
	// Reachable: enabled + exposed.
	gOn, err := store.CreateGroup(h.db, "scope-on")
	if err != nil {
		t.Fatal(err)
	}
	mOn, err := store.CreateModel(h.db, 1, "up-on", "scope-mem")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(h.db, gOn.ID, nil, &yes, []store.GroupMemberInput{
		{ModelID: mOn.ID, Position: 0},
	}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	// Unreachable: exposed (member forced public) then DISABLED. The member row
	// is still emitted (public, enabled, backend up) but the group is not.
	gOff, err := store.CreateGroup(h.db, "scope-off")
	if err != nil {
		t.Fatal(err)
	}
	mOff, err := store.CreateModel(h.db, 1, "up-off", "scope-off-mem")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(h.db, gOff.ID, nil, &yes, []store.GroupMemberInput{
		{ModelID: mOff.ID, Position: 0},
	}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	no := false
	if _, err := store.UpdateGroup(h.db, gOff.ID, nil, &no, nil); err != nil {
		t.Fatal(err)
	}

	// Non-admin: the reachable member is annotated; the unreachable one is not,
	// and the disabled group emits no pool row at all.
	na := utilNames(t, h, h.key)
	if got := na["scope-mem"]; len(got) != 1 || got[0].Group != "scope-on" {
		t.Errorf("non-admin scope-mem = %+v, want Group scope-on", got)
	}
	if got := na["scope-off-mem"]; len(got) != 1 || got[0].Group != "" {
		t.Errorf("non-admin scope-off-mem = %+v, want no Group (disabled group is unreachable)", got)
	}
	if got := na["scope-off"]; len(got) != 0 {
		t.Errorf("non-admin leaks a pool row for the disabled group: %v", got)
	}

	// Admin: the enabled group's member is annotated; the disabled group's is
	// not — only ENABLED groups are ever named.
	adm := utilNames(t, h, adminKey(t, h))
	if got := adm["scope-mem"]; len(got) != 1 || got[0].Group != "scope-on" {
		t.Errorf("admin scope-mem = %+v, want Group scope-on", got)
	}
	if got := adm["scope-off-mem"]; len(got) != 1 || got[0].Group != "" {
		t.Errorf("admin scope-off-mem = %+v, want no Group (disabled)", got)
	}
}

// TestUtilizationGroupRowIsMaxNotSum pins the figure a fold must NOT turn into
// a total: the pool row's UtilizationPct is the MAX per-member load, never the
// sum of the members. Member 1 serves ≈90 % of the window, member 2 ≈45 %; the
// pool reads ≈90 (MAX), and the ≈135 sum would be the #165 double-count. The
// member rows keep their OWN readings and carry the group annotation, so the
// dashboard's children stay individual.
func TestUtilizationGroupRowIsMaxNotSum(t *testing.T) {
	h := newHarness(t, agentUpstream())
	yes := true
	g, err := store.CreateGroup(h.db, "max-pool")
	if err != nil {
		t.Fatal(err)
	}
	m1, err := store.CreateModel(h.db, 1, "up-max1", "max-one")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(h.db, 1, "up-max2", "max-two")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(h.db, g.ID, nil, &yes, []store.GroupMemberInput{
		{ModelID: m1.ID, Position: 0}, {ModelID: m2.ID, Position: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// The row stamps the SERVING member's model_id (row-keyed attribution,
	// scan2 #56): 270 s ≈ 90 % of the 5-min window, 135 s ≈ 45 %.
	busy := func(modelID int64, name string, ms int64) {
		if err := store.InsertUsage(h.db, &store.UsageEvent{
			TS: time.Now().UTC().Format(time.RFC3339), UserID: 1, KeyID: 1,
			Endpoint: "/v1/chat/completions", ModelRequ: name, ModelID: modelID,
			LatencyMS: ms, Status: 200,
		}); err != nil {
			t.Fatal(err)
		}
	}
	busy(m1.ID, "max-one", 270_000)
	busy(m2.ID, "max-two", 135_000)

	// Non-admin: the pool row is the MAX member load (≈90), never the ≈135 sum.
	rows := utilNames(t, h, h.key)["max-pool"]
	if len(rows) != 1 {
		t.Fatalf("max-pool rows = %v, want one", rows)
	}
	if rows[0].UtilizationPct < 85.0 || rows[0].UtilizationPct > 120.0 {
		t.Errorf("pool pct = %.1f, want ≈90 (MAX member), not the ≈135 sum", rows[0].UtilizationPct)
	}

	// Admin: each member row keeps its OWN reading and carries the group.
	adm := utilNames(t, h, adminKey(t, h))
	if got := adm["max-one"]; len(got) != 1 || got[0].Group != "max-pool" || got[0].UtilizationPct < 85.0 {
		t.Errorf("admin max-one = %+v, want Group max-pool and pct ≈90", got)
	}
	if got := adm["max-two"]; len(got) != 1 || got[0].Group != "max-pool" ||
		got[0].UtilizationPct < 40.0 || got[0].UtilizationPct > 60.0 {
		t.Errorf("admin max-two = %+v, want Group max-pool and pct ≈45", got)
	}
}
