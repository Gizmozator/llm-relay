// ocr-round regression tests (ticket #24 review): the owner segment on the
// hub's own catalog frame, the connection scope of the federated-group prune,
// the Reload failure path's ownership of the running dialers, and the live
// slug following a label edit. One test per finding; each names the failure
// mode it pins.
package fed_test

import (
	"context"
	"testing"

	"llm-relay/internal/store"
)

// Finding 1 (HIGH): catalogModels must copy Owner through. The hub's own
// Origin-0 frame is what a spoke builds <slug>/<owner>/<model> names from
// (hub-local rows carry no hub-built GlobalName) — dropping the owner made
// the model land two-segment while group-member resolution looked for the
// three-segment name, so every owned shared model silently fell out of its
// federated group on every spoke.
func TestHubLocalOwnerNamespacesOnSpoke(t *testing.T) {
	hub := newRelay(t, "hub")
	if err := store.PutFederationSettings(hub.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "alpha"}); err != nil {
		t.Fatal(err)
	}
	hub.mgr.Reload()
	_, tok := hub.enroll("spoke-o")
	hub.serveConnect()

	// An owned shared model (backend owner = the hub's user "hub") plus a
	// group pooling it: the group member must resolve the SAME name the
	// model row landed under.
	e := newEngine(t, "owned-eng", 0)
	b, err := store.CreateBackendWithOwner(hub.db, "owned-b", e.srv.URL, "", &hub.uid)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(hub.db, b.ID, "own-up", "own")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(hub.db, m.ID, store.FedVisAll, nil); err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(hub.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := store.UpdateGroup(hub.db, g.ID, nil, &yes,
		[]store.GroupMemberInput{{ModelID: m.ID}}); err != nil {
		t.Fatal(err)
	}
	hub.mgr.CatalogChanged()

	spoke := newRelay(t, "spoke-o")
	spoke.becomeSpoke(hub, tok)

	poll(t, "owned model lands under <slug>/<owner>/<model>", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models WHERE name='alpha/hub/own'`) == 1
	})
	if n := countRows(spoke.db, `SELECT COUNT(*) FROM models WHERE name='alpha/own'`); n != 0 {
		t.Errorf("model landed two-segment (owner lost on the wire): %d rows", n)
	}
	poll(t, "federated group resolves the owned member", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM model_groups g
			JOIN model_group_members gm ON gm.group_id=g.id
			WHERE g.name='alpha/pool' AND g.federated=1`) == 1
	})
}

// Finding 2 (HIGH): the federated-group prune must be scoped to the pushing
// connection's slug namespace. Each hub's frame only knows its OWN groups —
// an unscoped sweep let hub1's re-push delete hub2's federated groups (and
// vice versa) on a two-connection spoke.
func TestSpokeGroupPruneScopedToConnection(t *testing.T) {
	setupHub := func(name, fedName, model string) (*relay, string) {
		h := newRelay(t, name)
		if err := store.PutFederationSettings(h.db, store.FederationSettings{
			Role: store.FedRoleHub, FedName: fedName}); err != nil {
			t.Fatal(err)
		}
		h.mgr.Reload()
		_, tok := h.enroll("spoke-p")
		h.serveConnect()
		m := h.shareLocal(model, name+"-"+model)
		g, err := store.CreateGroup(h.db, "pool")
		if err != nil {
			t.Fatal(err)
		}
		yes := true
		if _, err := store.UpdateGroup(h.db, g.ID, nil, &yes,
			[]store.GroupMemberInput{{ModelID: m.ID}}); err != nil {
			t.Fatal(err)
		}
		h.mgr.CatalogChanged()
		return h, tok
	}
	hub1, tok1 := setupHub("hub1", "alpha", "one")
	hub2, tok2 := setupHub("hub2", "beta", "two")

	spoke := newRelay(t, "spoke-p")
	spoke.becomeSpoke(hub1, tok1) // legacy triple → primary connection
	if _, err := store.CreateHubConnection(spoke.db, "second", hub2.srv.URL, tok2, hub2.pin, true); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.Reload()

	poll(t, "hub1 group materializes", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM model_groups WHERE name='alpha/pool' AND federated=1`) == 1
	})
	poll(t, "hub2 group materializes", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM model_groups WHERE name='beta/pool' AND federated=1`) == 1
	})

	// Hub1 drops its group and re-pushes: its frame's keep set no longer
	// contains alpha/pool, so the prune MUST run (that is what the poll
	// below waits for) — and it must stop at the alpha/ namespace.
	g1, err := store.GroupByName(hub1.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGroup(hub1.db, g1.ID); err != nil {
		t.Fatal(err)
	}
	hub1.mgr.CatalogChanged()
	poll(t, "hub1 prune removed its own group", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM model_groups WHERE name='alpha/pool'`) == 0
	})
	if n := countRows(spoke.db, `SELECT COUNT(*) FROM model_groups
		WHERE name='beta/pool' AND federated=1`); n != 1 {
		t.Errorf("hub1's re-push deleted hub2's federated group: beta/pool rows = %d, want 1", n)
	}
}

// Finding 3 (HIGH): a Reload that fails AFTER swapping m.dialers orphaned
// every running dialer — untracked, unreachable to Close and to the next
// Reload, dialing forever. The reads now run before any live state moves, so
// a failed Reload leaves the dialers owned: the next reconcile (here: the
// move to standalone) still tears the channel down.
func TestReloadFailureKeepsDialersReachable(t *testing.T) {
	hub := newRelay(t, "hub-r")
	if err := store.PutFederationSettings(hub.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "alpha"}); err != nil {
		t.Fatal(err)
	}
	hub.mgr.Reload()
	p, tok := hub.enroll("spoke-r")
	hub.serveConnect()
	hub.shareLocal("one", "hub-one")

	spoke := newRelay(t, "spoke-r")
	spoke.becomeSpoke(hub, tok)
	poll(t, "channel up", func() bool { return hub.mgr.Online(p.ID) })

	// Force Reload's spoke-branch reads to fail: move the slug out from
	// under the store (direct write), then block every hub_connections
	// UPDATE so EnsureConnectionSlugs cannot repair it.
	if _, err := spoke.db.Exec(`UPDATE hub_connections SET slug='stale'`); err != nil {
		t.Fatal(err)
	}
	if _, err := spoke.db.Exec(`CREATE TRIGGER block_upd BEFORE UPDATE ON hub_connections
		BEGIN SELECT RAISE(ABORT, 'boom: writes blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if err := spoke.mgr.Reload(); err == nil {
		t.Fatal("Reload succeeded despite blocked slug writes")
	}
	// The failed Reload must be a true no-op: the channel is still up...
	if connected, _, _ := spoke.mgr.SpokeStatus(); !connected {
		t.Fatal("channel dropped by the failed Reload")
	}
	// ...and the NEXT reconcile still owns the dialer: moving to standalone
	// must tear the channel down. Pre-fix the failed Reload had swapped the
	// dialer set to empty, so the leaked goroutine kept dialing forever.
	if _, err := spoke.db.Exec(`DROP TRIGGER block_upd`); err != nil {
		t.Fatal(err)
	}
	if err := store.PutFederationSettings(spoke.db, store.FederationSettings{Role: store.FedRoleStandalone}); err != nil {
		t.Fatal(err)
	}
	if err := spoke.mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	poll(t, "channel down after role change", func() bool {
		connected, _, _ := spoke.mgr.SpokeStatus()
		return !connected
	})
}

// Finding 5 (MED): a label edit moves the connection slug while the channel
// stays up (Reload reuses the dialer — sameDial). The live spoke state must
// pick the new slug up, or every subsequent frame materializes under the
// stale namespace forever.
func TestLiveSlugFollowsLabelEdit(t *testing.T) {
	hub := newRelay(t, "hub-s")
	hub.becomeHub() // NO federation name: the slug comes from the label
	_, tok := hub.enroll("spoke-s")
	hub.serveConnect()
	hub.shareLocal("one", "hub-one")

	spoke := newRelay(t, "spoke-s")
	spoke.becomeSpoke(hub, tok)
	id, ok := store.PrimaryHubConnectionID(spoke.db)
	if !ok {
		t.Fatal("spoke has no primary connection")
	}
	slug1 := func() string {
		c, err := store.HubConnectionByID(context.Background(), spoke.db, id)
		if err != nil {
			t.Fatal(err)
		}
		return c.Slug
	}
	oldSlug := slug1()
	if oldSlug == "" {
		t.Fatal("primary connection has no slug")
	}
	poll(t, "first model under the label slug", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models WHERE name=?`, oldSlug+"/one") == 1
	})

	// Label edit while the channel stays up, then a re-push.
	newLabel := "renamed"
	if _, err := store.UpdateHubConnection(spoke.db, id, store.HubConnectionPatch{Label: &newLabel}); err != nil {
		t.Fatal(err)
	}
	if err := spoke.mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	if slug1() != "renamed" {
		t.Fatalf("label edit did not move the slug: %q", slug1())
	}
	hub.shareLocal("two", "hub-two")
	poll(t, "re-pushed models land under the NEW slug", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models WHERE name='renamed/two'`) == 1 &&
			countRows(spoke.db, `SELECT COUNT(*) FROM models WHERE name='renamed/one'`) == 1
	})
	if n := countRows(spoke.db, `SELECT COUNT(*) FROM models WHERE name LIKE ?`, oldSlug+"/%"); n != 0 {
		t.Errorf("%d rows still under the stale slug %q/", n, oldSlug)
	}
}
