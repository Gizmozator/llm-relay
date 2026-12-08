// Spoke groups over federation (ticket #30): an enabled spoke group
// publishes as ONE plain catalog entry — the hub materializes a transparent
// federated model row and never learns a group stands behind the name —
// and the publish validation holds back what it cannot share honestly
// (duplicate shared names, mixed-price groups), re-checking on every push.
package fed_test

import (
	"errors"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// makeGroup creates an enabled group over the given models (groups are
// born disabled; every caller here wants a live one).
func makeGroup(t *testing.T, r *relay, name string, memberIDs ...int64) {
	t.Helper()
	g, err := store.CreateGroup(r.db, name)
	if err != nil {
		t.Fatal(err)
	}
	members := make([]store.GroupMemberInput, 0, len(memberIDs))
	for i, id := range memberIDs {
		members = append(members, store.GroupMemberInput{ModelID: id, Position: i})
	}
	if _, err := store.UpdateGroup(r.db, g.ID, nil, nil, members); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := store.UpdateGroup(r.db, g.ID, nil, &yes, nil); err != nil {
		t.Fatal(err)
	}
	r.mgr.CatalogChanged()
}

// hubHasAlias reports how many ENABLED (advertised) materialized rows the hub
// carries whose wire alias is name (the spoke's plain catalog name). #168: a
// pruned row survives DISABLED instead of being deleted, so "the name is in
// the hub's catalog" is now "an enabled row exists", not "a row exists" —
// the count filters on enabled so a held-back / pruned name reads as absent.
func hubHasAlias(hub *relay, peerID int64, name string) int {
	return countRows(hub.db, `SELECT COUNT(*) FROM models m
		JOIN backends b ON b.id=m.backend_id
		WHERE m.alias=? AND b.base_url=? AND m.enabled=1`, name, store.PeerBackendURL(peerID))
}

// TestSpokeGroupOneRow proves the owner decision end to end: the group
// lands at the hub as ONE transparent plain row (no group ever), the
// members are never named, a hub request for the group name tunnels the
// NAME to the spoke where the group fans out to a local member, session
// affinity pins across the hop, and the spoke keeps per-member stats.
func TestSpokeGroupOneRow(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")

	e1 := newEngine(t, "member-1", 0)
	e2 := newEngine(t, "member-2", 0)
	m1 := spoke.shareLocalEngine("coder-a", e1)
	m2 := spoke.shareLocalEngine("coder-b", e2)
	makeGroup(t, spoke, "coder", m1.ID, m2.ID)
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online at hub", func() bool { return hub.mgr.Online(peer.ID) })
	pollLog(t, spoke, hub)("group published as one row", func() bool {
		return hubHasAlias(hub, peer.ID, "coder") == 1
	})
	hub.acceptAllPrices(t) // #124: the group row is born gated — accept so it serves

	// Transparency: no group row of any kind on the hub for this, and the
	// member names never crossed the wire.
	if n := countRows(hub.db, `SELECT COUNT(*) FROM model_groups WHERE federated=1`); n != 0 {
		t.Errorf("hub carries %d federated group rows, want 0 (a spoke group is one plain row)", n)
	}
	for _, member := range []string{"coder-a", "coder-b"} {
		if hubHasAlias(hub, peer.ID, member) != 0 {
			t.Errorf("member name %q materialized at the hub, want hidden behind the group", member)
		}
	}

	// A hub request for the group name resolves to the materialized row,
	// tunnels the plain name, and the spoke's group machinery picks a
	// local member.
	resp, body := hub.chat("coder", "sess-pin")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-member-") {
		t.Fatalf("group chat via hub = %d %s", resp.StatusCode, body)
	}
	resp, body = hub.chat("coder", "sess-pin")
	if resp.StatusCode != 200 {
		t.Fatalf("group chat 2 = %d %s", resp.StatusCode, body)
	}
	// Session stickiness across the hub hop: the same X-Session-Id must
	// land on the SAME member both times (the header survives the tunnel).
	h1, h2 := e1.hits.Load(), e2.hits.Load()
	if !(h1 == 2 && h2 == 0) && !(h2 == 2 && h1 == 0) {
		t.Errorf("session not pinned to one member: engine hits %d/%d, want 2/0 or 0/2", h1, h2)
	}

	// Per-member stats stay spoke-local: the served rows carry the member
	// model ids, not the group. Usage rows arrive via the async recorder,
	// so the counts poll (countRowsEventually).
	if n := countRowsEventually(t, spoke.db, 2, `SELECT COUNT(*) FROM usage_log
		WHERE fed_direction='served' AND model_id IN (?,?)`, m1.ID, m2.ID); n < 2 {
		t.Errorf("spoke served rows per member = %d, want >= 2", n)
	}
	if n := countRowsEventually(t, hub.db, 2, `SELECT COUNT(*) FROM usage_log WHERE fed_direction='consumed'`); n < 2 {
		t.Errorf("hub consumed rows = %d, want >= 2", n)
	}
}

// TestSpokeGroupPublishValidation walks the validation matrix over one live
// channel: an undeclared grouping is refused at the door (#219), duplicate
// names are held back with the group advice, grouping (once the members
// declare their capacities) fixes it, mixed prices hold the group back,
// aligning fixes it, and all members down drops the name from the hub's
// catalog.
func TestSpokeGroupPublishValidation(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")

	// Two rows, same name, different backends: legal locally, unsharable.
	e1 := newEngine(t, "g1", 0)
	e2 := newEngine(t, "g2", 0)
	g1 := spoke.shareLocalEngine("gamma", e1)
	b2, err := store.CreateBackend(spoke.db, "engine-g2", e2.srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	g2, err := store.CreateModel(spoke.db, b2.ID, "gamma-up", "gamma")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(spoke.db, g2.ID, store.FedVisAll, nil); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.CatalogChanged()
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online at hub", func() bool { return hub.mgr.Online(peer.ID) })
	pollLog(t, spoke, hub)("dup-name problem logged", func() bool {
		return spoke.logs.has("2 models share the name gamma — create a model group to share them as one")
	})
	if hubHasAlias(hub, peer.ID, "gamma") != 0 {
		t.Fatal("duplicate name materialized at the hub, want held back")
	}

	// #219 moves this fixture: it used to pin grouping two members that
	// never stated a capacity, and the spoke door now refuses exactly that
	// write — the published capacity is a SUM of member declarations (#216),
	// so an undeclared pool would under-report the hub's admission number.
	// What the test protects — the publish validation matrix — is kept whole
	// below, and the declaration contract is RE-PINNED here: an undeclared
	// grouping cannot even be written on a spoke.
	refuseG, err := store.CreateGroup(spoke.db, "gamma-undeclared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(spoke.db, refuseG.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: g1.ID}, {ModelID: g2.ID},
	}); !errors.Is(err, store.ErrUnsetMemberConcurrency) {
		t.Fatalf("grouping undeclared members on a spoke = %v, want ErrUnsetMemberConcurrency", err)
	}
	if err := store.DeleteGroup(spoke.db, refuseG.ID); err != nil {
		t.Fatal(err)
	}
	// Declare what each engine contributes — the limit a real operator sets
	// before pooling it — and the same write goes through.
	for _, id := range []int64{g1.ID, g2.ID} {
		if _, err := store.UpdateModelPatch(spoke.db, id, store.ModelPatch{ConcurrencyLimit: ptrI(4)}); err != nil {
			t.Fatal(err)
		}
	}

	// The advice works: grouping publishes one entry.
	makeGroup(t, spoke, "gamma-pool", g1.ID, g2.ID)
	pollLog(t, spoke, hub)("group row materialized", func() bool {
		return hubHasAlias(hub, peer.ID, "gamma-pool") == 1
	})

	// Mixed prices: the group goes back out, with the align advice.
	if _, err := store.UpdateModel(spoke.db, g2.ID, nil, nil,
		[4]*int64{ptrI(9), ptrI(9), ptrI(0), ptrI(0)}); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.CatalogChanged()
	pollLog(t, spoke, hub)("mixed-price problem logged", func() bool {
		return spoke.logs.has("Group gamma-pool members have different prices — align them or pick one member as the hub price") &&
			hubHasAlias(hub, peer.ID, "gamma-pool") == 0
	})

	// Aligning re-publishes (continuous re-check, no restart).
	if _, err := store.UpdateModel(spoke.db, g2.ID, nil, nil,
		[4]*int64{ptrI(0), ptrI(0), ptrI(0), ptrI(0)}); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.CatalogChanged()
	pollLog(t, spoke, hub)("group back after aligning", func() bool {
		return hubHasAlias(hub, peer.ID, "gamma-pool") == 1
	})

	// All members down: the name drops from the hub's catalog (a group
	// that cannot serve must not be advertised).
	if _, err := store.UpdateModel(spoke.db, g1.ID, nil, ptrFalse(), [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModel(spoke.db, g2.ID, nil, ptrFalse(), [4]*int64{}); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.CatalogChanged()
	pollLog(t, spoke, hub)("all-down pruned at hub", func() bool {
		return hubHasAlias(hub, peer.ID, "gamma-pool") == 0
	})
}

func ptrI(v int64) *int64 { return &v }
func ptrFalse() *bool     { f := false; return &f }
