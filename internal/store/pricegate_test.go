// Price-acceptance gate (#59, reworked by #124), store layer: the BIRTH gate
// (a first materialization is born gated, invisible until accepted), the
// CHANGE-gate trigger matrix (each price field individually + multi-field),
// the gate's non-effects (name-only changes, non-price fields), the
// auto-clear on a compliant re-push, the accept flow, the serving/catalog/
// group/re-advertisement exclusion of a gated row, and the no-retro-gate
// rule (Decision 1). The gate lives in UpsertFedModelGated — the one choke
// point every materialization path (fed spoke, fed hub, peering link,
// relayed link) funnels through — so these store tests cover all of them.
package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"database/sql"

	"llm-relay/internal/store"
)

type gateEnv struct {
	d         *sql.DB
	backendID int64
	rowID     int64
}

// newGateEnv: a synthetic backend + one materialized row at known prices.
// Since #124 the first materialization is BORN gated — the env accepts that
// gate so the change-gate cases start from the accepted, serving baseline.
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
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatalf("accepting the birth gate: %v", err)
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

// auditCountChange counts gate audit lines for one target carrying the
// CHANGE shape ("in:old->new …"). The #124 birth line shares the action
// (model.price_pending) but not the shape ("first materialization …"), so
// the change-gate pins stay exact without ignoring the birth trail.
func auditCountChange(t *testing.T, d *sql.DB, target string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM audit_log
		WHERE action='model.price_pending' AND target=? AND detail LIKE 'in:%'`,
		target).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPriceGateBirthGate (#124): a first materialization is BORN gated —
// price_pending=1 with the proposal in BOTH the active and the pending
// columns (Decision 2) — not resolvable for serving, not listed, not
// group-eligible, not re-advertised, and the arrival is audited. Accept
// clears the flag (the active values were already the proposal) and the
// row serves.
func TestPriceGateBirthGate(t *testing.T) {
	e := newRawGateEnv(t)
	m := e.model(t)
	if !m.PricePending {
		t.Fatalf("birth row not gated: %+v", m)
	}
	// Decision 2: the proposal rides BOTH column sets — accept is a
	// flag-clear, never a half-priced limbo.
	if got := e.storedPrices(t); got != [4]int64{100, 200, 300, 400} {
		t.Fatalf("active prices = %v, want the frame's proposal", got)
	}
	pend, gated := e.pendingPrices(t)
	if !gated {
		t.Fatal("price_pending not set on birth")
	}
	want := [4]int64{100, 200, 300, 400}
	for i, p := range pend {
		if p == nil || *p != want[i] {
			t.Fatalf("pending[%d] = %v, want %d", i, p, want[i])
		}
	}
	// Not resolvable for serving (the disabled-model 404 shape).
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("birth-gated row resolvable: %v", err)
	}
	// Not listed on the public surfaces.
	if names := listNames(t, e.d); names["hub/alice/model"] {
		t.Fatal("birth-gated row on the public list")
	}
	// Not group-eligible: a group whose only member is this row cannot
	// resolve (the member cannot even be attached while gated — the store's
	// eligibility rule refuses ineligible members).
	g, err := store.CreateGroup(e.d, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.d, g.ID, nil, ptrTrue(),
		[]store.GroupMemberInput{{ModelID: e.rowID, Weight: 1, Position: 0}}); err == nil {
		if _, err := store.ResolveTarget(e.d, "pool"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("group of a birth-gated-only member resolved: %v", err)
		}
	}
	// Not re-advertised: the relay filter withholds it from every peer.
	withheld := relayWithheld(t, e.d, "hub/alice/model", 99)
	if !withheld {
		t.Fatal("birth-gated row not withheld from the relay")
	}
	// The arrival is audited (machine-side, names the awaiting prices).
	if n := auditCount(t, e.d, "model.price_pending", "hub/alice/model"); n != 1 {
		t.Fatalf("birth audit rows = %d, want 1", n)
	}
	// ACCEPT: the flag clears, the values stand (old == new), serving
	// resumes, and the re-advertisement ban lifts.
	pc, err := store.AcceptFedModelPrice(e.d, e.rowID)
	if err != nil {
		t.Fatal(err)
	}
	if pc.Old != pc.New {
		t.Fatalf("birth accept must carry old == new: %+v", pc)
	}
	m = e.model(t)
	if m.PricePending || m.PendingPriceIn != nil {
		t.Fatalf("gate not cleared by accept: %+v", m)
	}
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err != nil {
		t.Fatalf("accept did not restore serving: %v", err)
	}
	if relayWithheld(t, e.d, "hub/alice/model", 99) {
		t.Fatal("accepted row still withheld from the relay")
	}
}

// newRawGateEnv: like newGateEnv but WITHOUT accepting the birth gate —
// the birth-gate cases start from the raw first materialization.
func newRawGateEnv(t *testing.T) *gateEnv {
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

func listNames(t *testing.T, d *sql.DB) map[string]bool {
	t.Helper()
	ms, err := store.ListPublicModels(d)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, m := range ms {
		out[m.Name] = true
	}
	return out
}

// acceptBirthGate (#124): accepts a birth-gated materialized row (by name
// or alias) so tests about OTHER behavior start from a serving row. Every
// materialization is born gated now; these tests are not about the gate.
func acceptBirthGate(t *testing.T, d *sql.DB, name string) {
	t.Helper()
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name=? OR alias=?`, name, name).
		Scan(&id); err != nil {
		t.Fatalf("acceptBirthGate(%q): %v", name, err)
	}
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatalf("acceptBirthGate(%q): %v", name, err)
	}
}

// relayWithheld asks the relay filter (the hoisted FedBorrowedAdmin read +
// WithheldFor) whether the row named name must be dropped from a frame
// headed to destPeer.
func relayWithheld(t *testing.T, d *sql.DB, name string, destPeer int64) bool {
	t.Helper()
	admin, err := store.FedBorrowedAdmin(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, byName := range admin {
		if f := byName[name]; f != nil {
			return f.WithheldFor(destPeer)
		}
	}
	t.Fatalf("no borrowed-row admin entry for %q (relay would relay it unfiltered)", name)
	return false
}

// TestPriceGateBirthRefresh: a provider re-push with DIFFERENT prices while
// birth-gated refreshes the pending columns and stays gated (active keeps
// the original proposal); ACCEPT then applies the LATEST proposal.
func TestPriceGateBirthRefresh(t *testing.T) {
	e := newRawGateEnv(t)
	in := gateInput(func(in *store.FedModelInput) { in.PriceIn = 777 })
	if out := e.push(t, in); out != store.PriceGatePending {
		t.Fatalf("re-push while birth-gated = %v, want pending", out)
	}
	m := e.model(t)
	if !m.PricePending {
		t.Fatal("refresh lifted the gate")
	}
	if got := e.storedPrices(t); got != [4]int64{100, 200, 300, 400} {
		t.Fatalf("active moved while gated: %v", got)
	}
	if m.PendingPriceIn == nil || *m.PendingPriceIn != 777 {
		t.Fatalf("proposal not refreshed: %+v", m)
	}
	pc, err := store.AcceptFedModelPrice(e.d, e.rowID)
	if err != nil {
		t.Fatal(err)
	}
	if pc.New[0] != 777 {
		t.Fatalf("accept applied %+v, want the latest proposal", pc)
	}
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err != nil {
		t.Fatalf("accept did not restore serving: %v", err)
	}
}

// TestPriceGateBirthSurvivesRepush: the pinned CLEAR RULE (#124 gate round).
// An equal-price re-push clears a CHANGE gate (the provider restored the
// agreed prices) and a legacy rejected row (no proposal — provider
// compliance is its recovery), but it must NEVER clear a BIRTH gate: the
// spoke dialer re-pushes its full, unchanged catalog on every post-connect,
// so clearing there would silently lift the gate on the next reconnect
// without the admin ever accepting — the gate would survive zero reconnects.
// Only ACCEPT clears a birth gate.
func TestPriceGateBirthSurvivesRepush(t *testing.T) {
	t.Run("birth gate survives the equal re-push", func(t *testing.T) {
		e := newRawGateEnv(t)
		if out := e.push(t, gateInput(func(*store.FedModelInput) {})); out != store.PriceGatePending {
			t.Fatalf("equal re-push of a birth-gated row = %v, want pending (still gated)", out)
		}
		m := e.model(t)
		if !m.PricePending {
			t.Fatal("equal re-push cleared the birth gate — reconnect would silently enable an unaccepted row")
		}
		if m.PendingPriceIn == nil || *m.PendingPriceIn != 100 {
			t.Fatalf("proposal lost on re-push: %+v", m)
		}
		if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err == nil {
			t.Fatal("equal re-push made a birth-gated row resolvable")
		}
		if n := auditCount(t, e.d, "model.price_cleared", "hub/alice/model"); n != 0 {
			t.Fatalf("clear audit rows = %d, want 0 (nothing was cleared)", n)
		}
	})
	t.Run("reconnect storm keeps the gate until accept", func(t *testing.T) {
		e := newRawGateEnv(t)
		// Simulate the dialer: ten post-connect pushes of the unchanged
		// catalog (hub restarts, blips, spoke restarts).
		for i := 0; i < 10; i++ {
			if out := e.push(t, gateInput(func(*store.FedModelInput) {})); out != store.PriceGatePending {
				t.Fatalf("re-push %d = %v, want pending", i, out)
			}
		}
		if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err == nil {
			t.Fatal("row served after a reconnect storm without acceptance")
		}
		// The admin accepts: serving resumes, and the SAME re-push after
		// acceptance is a plain no-op (gate already off).
		if _, err := store.AcceptFedModelPrice(e.d, e.rowID); err != nil {
			t.Fatal(err)
		}
		if out := e.push(t, gateInput(func(*store.FedModelInput) {})); out != store.PriceGateNone {
			t.Fatalf("re-push after accept = %v, want none", out)
		}
		if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err != nil {
			t.Fatalf("accepted row must serve: %v", err)
		}
	})
	t.Run("change gate keeps its restore-clear", func(t *testing.T) {
		e := newGateEnv(t) // accepted baseline
		e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceIn = 100000 }))
		// Provider insists on its proposal (≠ stored): re-proposed, gated.
		if out := e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceIn = 100000 })); out != store.PriceGatePending {
			t.Fatalf("proposal re-push = %v, want still pending", out)
		}
		// Provider restores the stored price: cleared (the #59 path).
		if out := e.push(t, gateInput(func(*store.FedModelInput) {})); out != store.PriceGateCleared {
			t.Fatalf("stored-price re-push = %v, want cleared", out)
		}
	})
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
			if n := auditCountChange(t, e.d, "hub/alice/model"); n != 1 {
				t.Fatalf("audit rows = %d, want 1", n)
			}
		})
	}
}

// TestPriceGateNameOnlyChangeIgnored: a re-push that renames the row (slug
// change through the alias arm) with UNCHANGED prices is not a price event
// — the rename applies and no gate fires. (On a still-BIRTH-GATED row the
// same equal-price re-push does NOT clear the gate — pinned in
// TestPriceGateBirthSurvivesRepush; here the row starts accepted.)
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
	if _, err := store.AcceptFedModelPrice(d, rowID); err != nil {
		t.Fatalf("accepting the birth gate: %v", err)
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
	if n := auditCountChange(t, e.d, "hub/alice/model"); n != 0 {
		t.Fatalf("change audit rows = %d, want 0", n)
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

// TestPriceGateGroupPushExcludesGated (#124 re-advertisement audit): a
// gated borrowed member of a hub group must not be named in the group
// frames pushed to peers — ListHubGroups drops the member, and with it a
// group that has nothing left to publish. Accept restores the member.
func TestPriceGateGroupPushExcludesGated(t *testing.T) {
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
	listed := func() bool {
		t.Helper()
		groups, err := store.ListHubGroups(e.d)
		if err != nil {
			t.Fatal(err)
		}
		for _, cg := range groups {
			for _, mem := range cg.Members {
				if mem.ModelName == "hub/alice/model" {
					return true
				}
			}
		}
		return false
	}
	if !listed() {
		t.Fatal("baseline: accepted member missing from the hub group push")
	}
	e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceIn = 1 }))
	if listed() {
		t.Fatal("gated member still named in the hub group push")
	}
	if _, err := store.AcceptFedModelPrice(e.d, e.rowID); err != nil {
		t.Fatal(err)
	}
	if !listed() {
		t.Fatal("accepted member not restored to the group push")
	}
}

// TestPricePendingCount: the banner's number counts gated MATERIALIZED
// rows only — born-gated rows count, accepts drop the count, and local
// rows never enter it.
func TestPricePendingCount(t *testing.T) {
	e := newRawGateEnv(t)
	n, err := store.PricePendingCount(e.d)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("count = %d, want the one birth-gated row", n)
	}
	plain, err := store.CreateBackend(e.d, "local", "http://local:1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(e.d, plain.ID, "up2", "local2"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(e.d, e.rowID); err != nil {
		t.Fatal(err)
	}
	if n, err := store.PricePendingCount(e.d); err != nil || n != 0 {
		t.Fatalf("count after accept = %d (%v), want 0", n, err)
	}
	// Legacy pre-#124 reject state (gated, NO proposal): accept answers
	// 409 for it, so the banner must not count it — every counted row has
	// to be one the admin can actually accept.
	if _, err := e.d.Exec(`UPDATE models SET price_pending=1, pending_price_in=NULL,
		pending_price_out=NULL, pending_price_cache_read=NULL, pending_price_cache_write=NULL
		WHERE id=?`, e.rowID); err != nil {
		t.Fatal(err)
	}
	if n, err := store.PricePendingCount(e.d); err != nil || n != 0 {
		t.Fatalf("count with a legacy rejected row = %d (%v), want 0 (nothing to accept)", n, err)
	}
}

// TestPriceGateNoRetroGate (#124 Decision 1): the upgrade must not darken
// a working hub. A row that sits in the table with price_pending=0 — the
// pre-#124 materialization shape, every migration already applied — keeps
// serving and listing, and the banner count ignores it.
func TestPriceGateNoRetroGate(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "peer-fed", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "legacy/row")
	if err != nil {
		t.Fatal(err)
	}
	if m.PricePending {
		t.Fatal("pre-existing row born gated — the upgrade retro-gated it")
	}
	if _, _, err := store.ModelByName(d, "legacy/row"); err != nil {
		t.Fatalf("pre-existing row darkened: %v", err)
	}
	if !listNames(t, d)["legacy/row"] {
		t.Fatal("pre-existing row missing from the public list")
	}
	if n, err := store.PricePendingCount(d); err != nil || n != 0 {
		t.Fatalf("count = %d (%v), want 0 for pre-existing rows", n, err)
	}
}

// TestNoMigrationRetroGatesPrices: Decision 1 is permanent — no migration
// may ever UPDATE existing rows' price_pending (retro-gating would
// silently darken every existing hub on upgrade, the #119 backfill trap
// pointed the other way). The gate is written ONLY by UpsertFedModelGated
// at materialization time.
func TestNoMigrationRetroGatesPrices(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "db", "migrations", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no migration files found (wrong working directory?)")
	}
	retro := regexp.MustCompile(`(?i)UPDATE\s+models\s+SET[^;]*price_pending`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if retro.Match(b) {
			t.Errorf("%s mutates price_pending on existing rows — retroactive gating is forbidden (#124 Decision 1)",
				filepath.Base(f))
		}
	}
}

// ------------------------------------------------------------ #128 durable acceptance

// restartRePush simulates a hub/spoke restart: PurgeSynthetic (the startup
// sweep the fed Manager runs on every Reload) deletes the synthetic backend
// and its materialized rows, then the provider reconnects — EnsureSynthetic
// Backend re-creates the backend and the catalog re-push re-inserts the row.
// Returns the env repointed at the fresh backend and the re-materialized
// row's outcome.
func restartRePush(t *testing.T, e *gateEnv, mut func(*store.FedModelInput)) store.PriceGateOutcome {
	t.Helper()
	if err := store.PurgeSynthetic(e.d); err != nil {
		t.Fatal(err)
	}
	b, err := store.EnsureSyntheticBackend(e.d, "peer-fed", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	e.backendID = b.ID
	out := e.push(t, gateInput(mut))
	var id int64
	if err := e.d.QueryRow(`SELECT id FROM models WHERE name='hub/alice/model'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	e.rowID = id
	return out
}

// TestPriceGateAcceptSurvivesRestart (#128): the admin's acceptance must
// outlive the row it was made on. Materialize → accept → restart sweep →
// re-push at the SAME prices: the row is re-materialized UNGATED (no birth
// gate, no pending proposal), the banner count is empty, the row serves,
// and the auto-accept is audited. Without the durable fed_price_accepted
// record this re-push is born gated again — the exact restart re-gate #128
// reports.
func TestPriceGateAcceptSurvivesRestart(t *testing.T) {
	e := newRawGateEnv(t)
	if _, err := store.AcceptFedModelPrice(e.d, e.rowID); err != nil {
		t.Fatal(err)
	}
	if out := restartRePush(t, e, func(*store.FedModelInput) {}); out != store.PriceGateNone {
		t.Fatalf("re-materialization at the accepted price = %v, want none (must not be born gated)", out)
	}
	m := e.model(t)
	if m.PricePending {
		t.Fatalf("re-materialized row gated again: %+v", m)
	}
	if m.PendingPriceIn != nil || m.PendingPriceOut != nil ||
		m.PendingPriceCacheRead != nil || m.PendingPriceCacheWrite != nil {
		t.Fatalf("re-materialized row carries a pending proposal: %+v", m)
	}
	if got := e.storedPrices(t); got != [4]int64{100, 200, 300, 400} {
		t.Fatalf("prices = %v, want the accepted set", got)
	}
	if n, err := store.PricePendingCount(e.d); err != nil || n != 0 {
		t.Fatalf("pending count = %d (%v), want 0 after the restart re-push", n, err)
	}
	if _, _, err := store.ModelByName(e.d, "hub/alice/model"); err != nil {
		t.Fatalf("auto-accepted row does not serve: %v", err)
	}
	// The auto-accept is audited (loud, like every gate event) and the
	// restart re-push did NOT re-audit a birth arrival.
	if n := auditCount(t, e.d, "model.price_autoaccepted", "hub/alice/model"); n != 1 {
		t.Fatalf("auto-accept audit rows = %d, want 1", n)
	}
	if n := auditCount(t, e.d, "model.price_pending", "hub/alice/model"); n != 1 {
		t.Fatalf("birth audit rows = %d, want only the original birth (the restart must not re-gate)", n)
	}
}

// TestPriceGateRestartPriceChangeGates (#128 guard): the durable record
// matches the ACCEPTED price only. Accept at one price, restart, re-push at
// a DIFFERENT price: the admin never agreed to this one, so the row is born
// gated again and the banner counts it.
func TestPriceGateRestartPriceChangeGates(t *testing.T) {
	e := newRawGateEnv(t)
	if _, err := store.AcceptFedModelPrice(e.d, e.rowID); err != nil {
		t.Fatal(err)
	}
	if out := restartRePush(t, e, func(in *store.FedModelInput) { in.PriceIn = 999 }); out != store.PriceGateBirth {
		t.Fatalf("re-materialization at a new price = %v, want birth (never-accepted price must gate)", out)
	}
	if m := e.model(t); !m.PricePending {
		t.Fatalf("re-priced row not gated: %+v", m)
	}
	if n, err := store.PricePendingCount(e.d); err != nil || n != 1 {
		t.Fatalf("pending count = %d (%v), want 1 (the new price awaits acceptance)", n, err)
	}
	// Accepting the new price records it: a second restart at the NEW price
	// resumes serving without another round-trip.
	if _, err := store.AcceptFedModelPrice(e.d, e.rowID); err != nil {
		t.Fatal(err)
	}
	if out := restartRePush(t, e, func(in *store.FedModelInput) { in.PriceIn = 999 }); out != store.PriceGateNone {
		t.Fatalf("re-push at the newly accepted price = %v, want none", out)
	}
	if n, err := store.PricePendingCount(e.d); err != nil || n != 0 {
		t.Fatalf("pending count = %d (%v), want 0 after accepting the new price", n, err)
	}
}

// TestPriceGateRestartNeverAcceptedStillGates (#124 guard): the durable
// record is written ONLY by ACCEPT. A birth-gated row that was never
// accepted, purged and re-pushed at the same prices, must still be born
// gated — and so must a brand-new name that was never seen at all. Without
// this pin, "match the incoming price" could silently lift the birth gate
// on rows no admin ever decided on.
func TestPriceGateRestartNeverAcceptedStillGates(t *testing.T) {
	e := newRawGateEnv(t) // born gated, NEVER accepted
	if out := restartRePush(t, e, func(*store.FedModelInput) {}); out != store.PriceGateBirth {
		t.Fatalf("re-push of a never-accepted row = %v, want birth", out)
	}
	if m := e.model(t); !m.PricePending {
		t.Fatalf("never-accepted row not gated after restart: %+v", m)
	}
	// A brand-new name on the same backend: no record, born gated. (Fresh
	// upstream too: (backend_id, upstream_model) is unique per backend.)
	if out := e.push(t, gateInput(func(in *store.FedModelInput) {
		in.Name, in.UpstreamModel = "hub/alice/other", "up-other"
	})); out != store.PriceGateBirth {
		t.Fatalf("first materialization of a new name = %v, want birth", out)
	}
	if n, err := store.PricePendingCount(e.d); err != nil || n != 2 {
		t.Fatalf("pending count = %d (%v), want both gated rows counted", n, err)
	}
}

// TestPriceGateWalkBackRestartUngated (#128 fix round): a name remembers
// EVERY price it was ever accepted at. Accept P → provider reprices to Q →
// admin accepts Q → provider walks back to P → restart: the re-push at P
// must be UNGATED — the admin demonstrably agreed to P once. With the
// single-slot record (Q overwrote P) this re-push finds no match and is
// born gated again.
func TestPriceGateWalkBackRestartUngated(t *testing.T) {
	e := newRawGateEnv(t) // birth-gated at P = 100/200/300/400
	if _, err := store.AcceptFedModelPrice(e.d, e.rowID); err != nil {
		t.Fatal(err)
	}
	// Provider reprices to Q; the admin accepts the new price.
	if out := e.push(t, gateInput(func(in *store.FedModelInput) { in.PriceIn = 999 })); out != store.PriceGatePending {
		t.Fatalf("reprice to Q = %v, want pending", out)
	}
	if _, err := store.AcceptFedModelPrice(e.d, e.rowID); err != nil {
		t.Fatal(err)
	}
	// Provider walks back to P. While the row lives this is still a reprice
	// away from the stored Q, so it parks pending (#59) — the durable
	// question is what a RESTART does with a price accepted long ago.
	if out := e.push(t, gateInput(func(*store.FedModelInput) {})); out != store.PriceGatePending {
		t.Fatalf("walk-back to P while live = %v, want pending (stored is Q)", out)
	}
	if out := restartRePush(t, e, func(*store.FedModelInput) {}); out != store.PriceGateNone {
		t.Fatalf("restart re-push at the first accepted price = %v, want none (P was accepted)", out)
	}
	if m := e.model(t); m.PricePending {
		t.Fatalf("walk-back re-materialization is gated: %+v", m)
	}
	// Q stays accepted too: both prices live in the record.
	if out := restartRePush(t, e, func(in *store.FedModelInput) { in.PriceIn = 999 }); out != store.PriceGateNone {
		t.Fatalf("restart re-push at the second accepted price = %v, want none (Q was accepted)", out)
	}
	// And the history is not a rubber stamp: a third price nobody accepted
	// still gates.
	if out := restartRePush(t, e, func(in *store.FedModelInput) { in.PriceIn = 555 }); out != store.PriceGateBirth {
		t.Fatalf("restart re-push at a never-accepted price = %v, want birth", out)
	}
}

// acceptedRecords counts durable acceptance rows for one name (#128).
func acceptedRecords(t *testing.T, d *sql.DB, name string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM fed_price_accepted WHERE name=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPriceGateTeardownForgets (#128 fix round): a durable acceptance is
// FORGOTTEN when the provider is permanently removed — DeleteBackendCascade
// (peer delete), DeleteLinkSynthetic (peering link delete) and
// DeleteConnSynthetic (hub connection delete) each free the canonical name,
// and a stranger that later claims it must not inherit an approval made for
// someone else (the all-zero price makes name+price equality a very weak
// guard on its own). PurgeSynthetic must NOT forget — that restart keeps the
// decisions is pinned by TestPriceGateAcceptSurvivesRestart.
func TestPriceGateTeardownForgets(t *testing.T) {
	cases := []struct {
		name     string
		baseURL  string
		teardown func(t *testing.T, d *sql.DB, backendID int64)
	}{
		{"backend-cascade", store.PeerBackendURL(7), func(t *testing.T, d *sql.DB, id int64) {
			if err := store.DeleteBackendCascade(d, id); err != nil {
				t.Fatal(err)
			}
		}},
		{"link", store.PeerBackendURLLink(3), func(t *testing.T, d *sql.DB, _ int64) {
			if err := store.DeleteLinkSynthetic(d, 3); err != nil {
				t.Fatal(err)
			}
		}},
		{"conn", store.HubBackendURL(1), func(t *testing.T, d *sql.DB, _ int64) {
			if err := store.DeleteConnSynthetic(d, 1); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := migratedDB(t)
			b, err := store.EnsureSyntheticBackend(d, "fed", tc.baseURL)
			if err != nil {
				t.Fatal(err)
			}
			e := &gateEnv{d: d, backendID: b.ID}
			if out := e.push(t, gateInput(func(*store.FedModelInput) {})); out != store.PriceGateBirth {
				t.Fatalf("first materialization = %v, want birth", out)
			}
			var id int64
			if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/alice/model'`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			e.rowID = id
			if _, err := store.AcceptFedModelPrice(d, id); err != nil {
				t.Fatal(err)
			}
			if n := acceptedRecords(t, d, "hub/alice/model"); n != 1 {
				t.Fatalf("records after accept = %d, want 1", n)
			}
			tc.teardown(t, d, b.ID)
			if n := acceptedRecords(t, d, "hub/alice/model"); n != 0 {
				t.Fatalf("records after teardown = %d, want 0: a freed canonical name must not keep an approval made for the removed provider", n)
			}
			// The name is free again: a re-materialization at the forgotten
			// approval's exact quadruple is BORN GATED — the admin decides
			// again for whoever this provider turns out to be.
			b2, err := store.EnsureSyntheticBackend(d, "fed", tc.baseURL)
			if err != nil {
				t.Fatal(err)
			}
			e.backendID = b2.ID
			if out := e.push(t, gateInput(func(*store.FedModelInput) {})); out != store.PriceGateBirth {
				t.Fatalf("re-materialization after teardown = %v, want birth (acceptance forgotten with the provider)", out)
			}
		})
	}
}

// TestPriceGateRenameAfterAccept (#128 fix round): an accepted row renamed
// through the legacy-name arm (a hub that upgraded to global naming) must
// carry its durable acceptance to the new name — if the record stays under
// the stale name, the next restart's re-push under the new name finds no
// match and re-gates a price the admin already accepted.
func TestPriceGateRenameAfterAccept(t *testing.T) {
	d := migratedDB(t)
	b, err := store.EnsureSyntheticBackend(d, "peer-fed", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	e := &gateEnv{d: d, backendID: b.ID}
	// Pre-namespacing arrival: the plain name, accepted.
	if out := e.push(t, gateInput(func(in *store.FedModelInput) { in.Name = "plain/model" })); out != store.PriceGateBirth {
		t.Fatalf("first materialization = %v, want birth", out)
	}
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='plain/model'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	e.rowID = id
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatal(err)
	}
	// The hub upgrades to global naming: the frame arrives with the new
	// canonical name plus the legacy plain name at the SAME prices — the row
	// moves in place through the legacy arm of the ungated clear path.
	if out := e.push(t, gateInput(func(in *store.FedModelInput) {
		in.Name, in.LegacyName = "hub/alice/model", "plain/model"
	})); out != store.PriceGateNone {
		t.Fatalf("rename re-push = %v, want none", out)
	}
	var rowID int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/alice/model'`).Scan(&rowID); err != nil {
		t.Fatalf("row was not renamed: %v", err)
	}
	if rowID != id {
		t.Fatalf("rename changed the row id (%d → %d)", id, rowID)
	}
	// Restart: the re-push arrives under the NEW name at the accepted price.
	if err := store.PurgeSynthetic(d); err != nil {
		t.Fatal(err)
	}
	b2, err := store.EnsureSyntheticBackend(d, "peer-fed", store.PeerBackendURL(7))
	if err != nil {
		t.Fatal(err)
	}
	e.backendID = b2.ID
	if out := e.push(t, gateInput(func(in *store.FedModelInput) { in.Name = "hub/alice/model" })); out != store.PriceGateNone {
		t.Fatalf("re-push under the renamed accepted row = %v, want none (the acceptance must follow the rename)", out)
	}
	// The stale name holds nothing any more: a stranger claiming the old name
	// cannot ride the moved acceptance.
	if out := e.push(t, gateInput(func(in *store.FedModelInput) {
		in.Name, in.UpstreamModel = "plain/model", "up-other"
	})); out != store.PriceGateBirth {
		t.Fatalf("re-push under the stale name = %v, want birth (the record moved with the row)", out)
	}
}
