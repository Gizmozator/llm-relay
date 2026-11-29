// Price-change approval gate (#59), store layer: the trigger matrix (each
// price field individually + multi-field), the gate's non-effects (name-only
// changes, non-price fields, first materialization), the auto-clear on a
// compliant re-push, the accept/reject flows, and the serving/catalog
// exclusion of a gated row. The gate lives in UpsertFedModelGated — the one
// choke point every materialization path (fed spoke, fed hub, peering link,
// relayed link) funnels through — so these store tests cover all of them.
package store_test

import (
	"context"
	"errors"
	"testing"

	"database/sql"

	"llm-relay/internal/store"
)

type gateEnv struct {
	d         *sql.DB
	backendID int64
	rowID     int64
}

// newGateEnv: a synthetic backend + one materialized row at known prices
// (first materialization — the ungated baseline every case starts from).
func newGateEnv(t *testing.T) *gateEnv {
	t.Helper()
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "peer-fed", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertFedModel(d, b.ID, gateInput(func(*store.FedModelInput) {})); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/alice/model'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return &gateEnv{d: d, backendID: b.ID, rowID: id}
}

func gateInput(mut func(*store.FedModelInput)) store.FedModelInput {
	in := store.FedModelInput{
		Name: "hub/alice/model", UpstreamModel: "up",
		PriceIn: 100, PriceOut: 200, PriceCacheRead: 300, PriceCacheWrite: 400,
		ContextLength: 1000,
	}
	mut(&in)
	return in
}

func (e *gateEnv) model(t *testing.T) *store.Model {
	t.Helper()
	m, err := store.ModelByID(e.d, e.rowID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (e *gateEnv) push(t *testing.T, in store.FedModelInput) store.PriceGateOutcome {
	t.Helper()
	out, err := store.UpsertFedModelGated(e.d, e.backendID, in)
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	return out
}

// storedPrices reads the row's four price columns RAW (not through the
// Model struct) so a test cannot be fooled by a scan-plumbing mistake.
func (e *gateEnv) storedPrices(t *testing.T) [4]int64 {
	t.Helper()
	var p [4]int64
	err := e.d.QueryRow(`SELECT price_in, price_out, price_cache_read, price_cache_write
		FROM models WHERE id=?`, e.rowID).Scan(&p[0], &p[1], &p[2], &p[3])
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *gateEnv) pendingPrices(t *testing.T) ([4]*int64, bool) {
	t.Helper()
	m := e.model(t)
	return [4]*int64{m.PendingPriceIn, m.PendingPriceOut, m.PendingPriceCacheRead,
		m.PendingPriceCacheWrite}, m.PricePending
}

func auditCount(t *testing.T, d *sql.DB, action, target string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action=? AND target=?`,
		action, target).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPriceGateFirstShareUngated(t *testing.T) {
	e := newGateEnv(t)
	m := e.model(t)
	if m.PricePending || m.PendingPriceIn != nil {
		t.Fatalf("first materialization gated: %+v", m)
	}
	if got := e.storedPrices(t); got != [4]int64{100, 200, 300, 400} {
		t.Fatalf("first-share prices = %v, want the frame's", got)
	}
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err != nil {
		t.Fatalf("first share must serve: %v", err)
	}
}

// TestPriceGateTriggerMatrix: each price field on its own, then all four.
// Every case proves the full gate contract: stored prices untouched, the
// frame's values parked in pending, price_pending set, serving refused, the
// audit line landed, and a NON-price field in the same frame still applied.
func TestPriceGateTriggerMatrix(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*store.FedModelInput)
	}{
		{"price_in", func(in *store.FedModelInput) { in.PriceIn = 100000 }},
		{"price_out", func(in *store.FedModelInput) { in.PriceOut = 100000 }},
		{"price_cache_read", func(in *store.FedModelInput) { in.PriceCacheRead = 100000 }},
		{"price_cache_write", func(in *store.FedModelInput) { in.PriceCacheWrite = 100000 }},
		{"all four", func(in *store.FedModelInput) {
			in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite = 1, 2, 3, 4
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newGateEnv(t)
			in := gateInput(tc.mut)
			in.ContextLength = 2000 // non-price field rides the gated frame
			if out := e.push(t, in); out != store.PriceGatePending {
				t.Fatalf("outcome = %v, want pending", out)
			}
			if got := e.storedPrices(t); got != [4]int64{100, 200, 300, 400} {
				t.Fatalf("stored prices = %v, gate must not apply the frame's", got)
			}
			pend, gated := e.pendingPrices(t)
			if !gated {
				t.Fatal("price_pending not set")
			}
			want := [4]int64{in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite}
			for i, p := range pend {
				if p == nil || *p != want[i] {
					t.Fatalf("pending[%d] = %v, want %d", i, p, want[i])
				}
			}
			if m := e.model(t); m.ContextLength != 2000 {
				t.Fatalf("non-price field did not apply while pending: %d", m.ContextLength)
			}
			if _, _, err := store.ModelByName(e.d, "hub/alice/model"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("gated row resolvable for serving: %v", err)
			}
			if n := auditCount(t, e.d, "model.price_pending", "hub/alice/model"); n != 1 {
				t.Fatalf("audit rows = %d, want 1", n)
			}
		})
	}
}

// TestPriceGateNameOnlyChangeIgnored: a re-push that renames the row (slug
// change through the alias arm) with UNCHANGED prices is not a price event
// — the rename applies and no gate fires.
func TestPriceGateNameOnlyChangeIgnored(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "peer-fed", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	first := store.FedModelInput{Name: "hub1/gamma", UpstreamModel: "up",
		PriceIn: 100, Alias: "gamma"}
	if err := store.UpsertFedModel(d, b.ID, first); err != nil {
		t.Fatal(err)
	}
	var rowID int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub1/gamma'`).Scan(&rowID); err != nil {
		t.Fatal(err)
	}
	renamed := store.FedModelInput{Name: "hub2/gamma", UpstreamModel: "up",
		PriceIn: 100, Alias: "gamma"}
	out, err := store.UpsertFedModelGated(d, b.ID, renamed)
	if err != nil {
		t.Fatal(err)
	}
	if out != store.PriceGateNone {
		t.Fatalf("name-only change gated: %v", out)
	}
	var name string
	var pending int
	if err := d.QueryRow(`SELECT name, price_pending FROM models WHERE id=?`, rowID).
		Scan(&name, &pending); err != nil {
		t.Fatal(err)
	}
	if name != "hub2/gamma" || pending != 0 {
		t.Fatalf("row after rename = %q pending=%d", name, pending)
	}
}

// TestPriceGateNonPriceChangeNotGated: same prices + changed meta → plain
// update, no gate, no audit.
func TestPriceGateNonPriceChangeNotGated(t *testing.T) {
	e := newGateEnv(t)
	in := gateInput(func(in *store.FedModelInput) { in.ContextLength = 4242 })
	if out := e.push(t, in); out != store.PriceGateNone {
		t.Fatalf("outcome = %v, want none", out)
	}
	if m := e.model(t); m.ContextLength != 4242 || m.PricePending {
		t.Fatalf("row = %+v", m)
	}
	if n := auditCount(t, e.d, "model.price_pending", "hub/alice/model"); n != 0 {
		t.Fatalf("audit rows = %d, want 0", n)
	}
}

// TestPriceGateAutoClearOnRevert: the provider re-pushes the stored prices →
// the gate lifts by itself (this is also the reject-recovery path), serving
// resumes, and the clearing is audited.
func TestPriceGateAutoClearOnRevert(t *testing.T) {
	e := newGateEnv(t)
	e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceIn = 100000 }))
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("gated row serves: %v", err)
	}
	if out := e.push(t, gateInput(func(*store.FedModelInput) {})); out != store.PriceGateCleared {
		t.Fatalf("outcome = %v, want cleared", out)
	}
	m := e.model(t)
	if m.PricePending || m.PendingPriceIn != nil {
		t.Fatalf("gate not cleared: %+v", m)
	}
	if got := e.storedPrices(t); got != [4]int64{100, 200, 300, 400} {
		t.Fatalf("prices = %v after revert", got)
	}
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err != nil {
		t.Fatalf("serving not restored: %v", err)
	}
	if n := auditCount(t, e.d, "model.price_cleared", "hub/alice/model"); n != 1 {
		t.Fatalf("clear audit rows = %d, want 1", n)
	}
}

func TestPriceGateAccept(t *testing.T) {
	e := newGateEnv(t)
	e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceIn = 100000 }))
	pc, err := store.AcceptFedModelPrice(e.d, e.rowID)
	if err != nil {
		t.Fatal(err)
	}
	if pc.Name != "hub/alice/model" || pc.Old != [4]int64{100, 200, 300, 400} ||
		pc.New != [4]int64{100000, 200, 300, 400} {
		t.Fatalf("proposal = %+v", pc)
	}
	if got := e.storedPrices(t); got != pc.New {
		t.Fatalf("stored = %v, want the accepted %v", got, pc.New)
	}
	m := e.model(t)
	if m.PricePending || m.PendingPriceIn != nil {
		t.Fatalf("gate not cleared after accept: %+v", m)
	}
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err != nil {
		t.Fatalf("serving not restored: %v", err)
	}
	// Nothing left to accept: a second accept (and an accept on a never-
	// gated row) is ErrInvalid, not a silent no-op.
	if _, err := store.AcceptFedModelPrice(e.d, e.rowID); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("second accept = %v, want ErrInvalid", err)
	}
	if _, err := store.AcceptFedModelPrice(e.d, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("accept missing row = %v, want ErrNotFound", err)
	}
}

// TestPriceGateReject: reject keeps the OLD price and KEEPS the row gated
// (the mismatch persists — the provider must comply); the proposal is
// discarded, so a re-push of the rejected prices re-proposes, and a re-push
// of the stored prices is the recovery path.
func TestPriceGateReject(t *testing.T) {
	e := newGateEnv(t)
	e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceOut = 777 }))
	pc, err := store.RejectFedModelPrice(e.d, e.rowID)
	if err != nil {
		t.Fatal(err)
	}
	if pc.New[1] != 777 {
		t.Fatalf("reject returned %+v", pc)
	}
	if got := e.storedPrices(t); got != [4]int64{100, 200, 300, 400} {
		t.Fatalf("reject changed stored prices: %v", got)
	}
	m := e.model(t)
	if !m.PricePending {
		t.Fatal("row must stay gated after reject")
	}
	if m.PendingPriceOut != nil {
		t.Fatalf("proposal not discarded: %+v", m)
	}
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rejected row serves: %v", err)
	}
	// Rejecting twice has nothing to discard the second time.
	if _, err := store.RejectFedModelPrice(e.d, e.rowID); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("second reject = %v, want ErrInvalid", err)
	}
	// Provider insists on the rejected price → re-proposed, still gated.
	if out := e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceOut = 777 })); out != store.PriceGatePending {
		t.Fatalf("re-push of rejected price = %v, want pending", out)
	}
	// Provider complies → auto-clear, serving back.
	if out := e.push(t, gateInput(func(*store.FedModelInput) {})); out != store.PriceGateCleared {
		t.Fatalf("compliant re-push = %v, want cleared", out)
	}
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err != nil {
		t.Fatalf("serving not restored after compliance: %v", err)
	}
}

// TestPriceGateCatalogExclusion: a gated row is neither advertised on the
// public model list nor the group-aware catalog (advertised ⇔ resolvable).
func TestPriceGateCatalogExclusion(t *testing.T) {
	e := newGateEnv(t)
	names := func(ms []store.Model) map[string]bool {
		out := map[string]bool{}
		for _, m := range ms {
			out[m.Name] = true
		}
		return out
	}
	base, err := store.ListPublicModels(e.d)
	if err != nil {
		t.Fatal(err)
	}
	if !names(base)["hub/alice/model"] {
		t.Fatal("baseline: row missing from public list")
	}
	e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceIn = 1 }))
	gatedList, err := store.ListPublicModels(e.d)
	if err != nil {
		t.Fatal(err)
	}
	if names(gatedList)["hub/alice/model"] {
		t.Fatal("gated row still on the public list")
	}
	cat, err := store.ListPublicCatalog(e.d)
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range cat {
		if ent.Name == "hub/alice/model" {
			t.Fatal("gated row still in the public catalog")
		}
	}
}

func ptrTrue() *bool { b := true; return &b }

// TestPriceGateGroupEligibility: a group whose ONLY member is gated cannot
// serve (ResolveTarget falls through to the model lookup, which also
// refuses); a group with a healthy second member still resolves.
func TestPriceGateGroupEligibility(t *testing.T) {
	e := newGateEnv(t)
	g, err := store.CreateGroup(e.d, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.d, g.ID, nil, nil,
		[]store.GroupMemberInput{{ModelID: e.rowID, Weight: 1, Position: 0}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.d, g.ID, nil, ptrTrue(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveTarget(e.d, "pool"); err != nil {
		t.Fatalf("baseline resolve: %v", err)
	}
	e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceIn = 1 }))
	if _, err := store.ResolveTarget(e.d, "pool"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("gated-only group resolved: %v", err)
	}
	// A second, healthy member keeps the group servable.
	plain, err := store.CreateBackend(e.d, "local", "http://local:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(e.d, plain.ID, "up2", "local2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.d, g.ID, nil, nil,
		[]store.GroupMemberInput{{ModelID: e.rowID, Weight: 1, Position: 0},
			{ModelID: m2.ID, Weight: 1, Position: 1}}); err != nil {
		t.Fatal(err)
	}
	tgt, err := store.ResolveTarget(e.d, "pool")
	if err != nil {
		t.Fatalf("group with a healthy member must resolve: %v", err)
	}
	if tgt.Kind != store.TargetGroup {
		t.Fatalf("target kind = %v", tgt.Kind)
	}
}

// TestPriceGateAuditTrail: the machine-side lines carry the actor "system"
// and the old→new detail, under the "model." category the audit UI filters.
func TestPriceGateAuditTrail(t *testing.T) {
	e := newGateEnv(t)
	e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceIn = 100000 }))
	entries, _, err := store.QueryAudit(context.Background(), e.d,
		store.AuditFilter{Category: "model", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, en := range entries {
		if en.Action == "model.price_pending" && en.Actor == store.AuditSystem &&
			en.Target == "hub/alice/model" && en.Detail == "in:100->100000 out:200->200 cache_read:300->300 cache_write:400->400" {
			found = true
		}
	}
	if !found {
		t.Fatalf("gate audit line missing/wrong: %+v", entries)
	}
}
