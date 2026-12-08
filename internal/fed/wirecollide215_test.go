// Ticket #215: the SAME defect class #208 closed, one hop down. A hub that
// relays a catalog to another spoke stamps every relayed entry's GlobalName
// from the origin's wire-name map — and #208 made two same-wire rows on one
// origin backend a legal shape (the alias yields to NULL, fed_wire_name
// carries the forwarding name on BOTH rows). The wire-keyed map collapses on
// exactly that shape: both relayed entries get the surviving row's canonical
// name, and the destination upserts them onto ONE row — one model where the
// origin advertised two.
//
// The live producer is the peering path: PeerLinkShareModels has no
// duplicate-name dedupe (unlike the spoke publish set, SpokePublishReport),
// so a partner hub sharing two same-named local rows (legal locally:
// UNIQUE(backend_id, name)) sends BOTH entries, and the relay hub
// materializes them under <partner>/gamma and <partner>/gamma-2. This test
// runs the real topology end to end — partner hub A, relay hub B, spoke C —
// because the collapse happens at the DESTINATION's resolution, where a unit
// test on the stamping function cannot see it.
//
// Every case runs both frame entry orders (the two origin rows created in
// either order, so the share frame carries them either way round) and
// requires: both models materialize at C under B's exact canonical strings,
// each carrying its OWN upstream, price and origin identity (never a
// mixture); a second relay round — an unshare that prunes C's row, then a
// re-share — restores the SAME row ids on B and C (#168 identity follows the
// prune; no churn).
package fed_test

import (
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// wireRow is one materialized row as the two-hops pins see it: the name it
// answers to, its upstream and price (the two fields that must never mix
// between same-wire entries), the origin identity it carries, and its id (the
// churn pin).
type wireRow struct {
	ID       int64
	Name     string
	Upstream string
	PriceIn  int64
	UID      string
	Wire     string
}

func wireRows(t *testing.T, d *sql.DB) []wireRow {
	t.Helper()
	rows, err := d.Query(`SELECT id, name, upstream_model, price_in,
		COALESCE(model_uid,''), fed_wire_name FROM models
		WHERE name IN ('relay-a/gamma','relay-a/gamma-2') ORDER BY name`)
	if err != nil {
		t.Fatalf("wire rows: %v", err)
	}
	defer rows.Close()
	var out []wireRow
	for rows.Next() {
		var r wireRow
		if err := rows.Scan(&r.ID, &r.Name, &r.Upstream, &r.PriceIn, &r.UID, &r.Wire); err != nil {
			t.Fatalf("wire rows scan: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("wire rows end: %v", err)
	}
	return out
}

func wireByID(rows []wireRow) map[string]wireRow {
	out := map[string]wireRow{}
	for _, r := range rows {
		out[r.Name] = r
	}
	return out
}

// TestRelayedSameWirePairSurvivesTwoHops: partner hub A shares TWO same-named
// models (two backends, one wire name "gamma") over a peering link to hub B;
// spoke C rides B. Before #215's fix C collapsed the pair into one model at
// the destination; both must materialize, each with its own data, in either
// entry order, and survive a prune/re-advertise cycle without churn.
func TestRelayedSameWirePairSurvivesTwoHops(t *testing.T) {
	for _, order := range []string{"g1-first", "g2-first"} {
		t.Run(order, func(t *testing.T) {
			a, b, linkA, _ := newPeerPair(t)

			// Two engines, two backends on A, BOTH rows named "gamma" —
			// legal locally (name is UNIQUE per backend), and the peering
			// share list publishes both: that path has no dedupe.
			e1 := newEngine(t, "eng1", 0)
			e2 := newEngine(t, "eng2", 0)
			b1, err := store.CreateBackend(a.db, "engine-g1", e1.srv.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			b2, err := store.CreateBackend(a.db, "engine-g2", e2.srv.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			mk := func(backendID int64, upstream string, price int64) *store.Model {
				t.Helper()
				m, err := store.CreateModel(a.db, backendID, upstream, "gamma")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.UpdateModel(a.db, m.ID, nil, nil,
					[4]*int64{ptrI(price), ptrI(0), ptrI(0), ptrI(0)}); err != nil {
					t.Fatal(err)
				}
				return m
			}
			var g1, g2 *store.Model
			if order == "g1-first" {
				g1, g2 = mk(b1.ID, "gamma-up-1", 100), mk(b2.ID, "gamma-up-2", 200)
			} else {
				g2, g1 = mk(b2.ID, "gamma-up-2", 200), mk(b1.ID, "gamma-up-1", 100)
			}
			a.shareToLink(linkA.ID, g1.ID, g2.ID)

			// Hop 1 (A → B): #208's shape lands — both rows materialize on
			// the link backend under the partner namespace, each with the
			// origin's identity, both answering to the wire name "gamma".
			poll(t, "both same-wire rows on B", func() bool {
				return countRows(b.db, `SELECT COUNT(*) FROM models
					WHERE name IN ('relay-a/gamma','relay-a/gamma-2')`) == 2
			})
			b.acceptAllPrices(t) // #124: born gated — a gated row is withheld from the relay
			hub := wireByID(wireRows(t, b.db))
			if len(hub) != 2 {
				t.Fatalf("B carries %d of the pair, want 2", len(hub))
			}
			for _, r := range hub {
				if r.Wire != "gamma" {
					t.Errorf("B row %q: wire name %q, want gamma — both same-wire rows "+
						"answer to the frame's plain name (#208 shape)", r.Name, r.Wire)
				}
				if r.UID == "" {
					t.Errorf("B row %q carries no model_uid — the origin mints one per row (#169)", r.Name)
				}
			}

			// Hop 2 (B → C): spoke C connects after the pair is accepted.
			pc, tokC := b.enroll("spoke-c")
			b.serveConnect()
			c := newRelay(t, "spoke-c")
			c.becomeSpoke(b, tokC)
			poll(t, "C online", func() bool { return b.mgr.Online(pc.ID) })

			// THE HEADLINE: both models materialize at the destination.
			// Pre-fix the wire-keyed stamp handed both relayed entries the
			// SAME canonical name and C's upsert merged them into one row.
			deadline := time.Now().Add(fedWaitTimeout)
			for countRows(c.db, `SELECT COUNT(*) FROM models
				WHERE name IN ('relay-a/gamma','relay-a/gamma-2')`) != 2 {
				if time.Now().After(deadline) {
					t.Fatalf("C did not materialize both same-wire models — the pair "+
						"collapsed at the destination; C holds: %+v", wireRows(t, c.db))
				}
				time.Sleep(20 * time.Millisecond)
			}
			spoke := wireByID(wireRows(t, c.db))
			if len(spoke) != 2 {
				t.Fatalf("C collapsed the pair: %d rows, want 2: %+v", len(spoke), spoke)
			}
			for name, want := range hub {
				got := spoke[name]
				if got.Upstream != want.Upstream || got.PriceIn != want.PriceIn {
					t.Errorf("C row %q carries %s/%d, want %s/%d — the pair mixed at the "+
						"destination", name, got.Upstream, got.PriceIn, want.Upstream, want.PriceIn)
				}
				if got.UID != want.UID {
					t.Errorf("C row %q carries model_uid %q, want the origin's %q — the "+
						"identity must ride the relay verbatim (#169)", name, got.UID, want.UID)
				}
				// On a spoke the canonical name IS the wire name for a
				// verbatim-stamped row (frameNames: alias stays empty).
				if got.Wire != name {
					t.Errorf("C row %q: wire name %q, want the canonical name itself", name, got.Wire)
				}
			}
			bIDs := map[string]int64{}
			for name, r := range hub {
				bIDs[name] = r.ID
			}

			// STABILITY, non-vacuous: unshare g2 → the frame prunes C's row
			// (proof frames flow); re-share → both boxes re-advertise it and
			// the #168 prune semantics must restore the SAME row ids on B and
			// C, pairings intact. A destination that re-drew names (or a
			// stamp that churned) fails here.
			a.shareToLink(linkA.ID, g1.ID)
			poll(t, "C pruned the unshared row", func() bool {
				return countRows(c.db, `SELECT COUNT(*) FROM models
					WHERE name='relay-a/gamma-2' AND enabled=0 AND fed_pruned=1`) == 1
			})
			a.shareToLink(linkA.ID, g1.ID, g2.ID)
			poll(t, "C restored both rows", func() bool {
				return countRows(c.db, `SELECT COUNT(*) FROM models
					WHERE name IN ('relay-a/gamma','relay-a/gamma-2') AND enabled=1`) == 2
			})
			after := wireByID(wireRows(t, c.db))
			if len(after) != 2 {
				t.Fatalf("the re-share churned C's rows: %+v", after)
			}
			for name, want := range spoke {
				got := after[name]
				if got.ID != want.ID {
					t.Errorf("C row %q changed id across the prune/re-advertise cycle: %d → %d",
						name, want.ID, got.ID)
				}
				if got.Upstream != want.Upstream || got.PriceIn != want.PriceIn || got.UID != want.UID {
					t.Errorf("C row %q changed contents across the cycle: %+v → %+v", name, want, got)
				}
			}
			hubAfter := wireByID(wireRows(t, b.db))
			if len(hubAfter) != 2 {
				t.Fatalf("the re-share churned B's rows: %+v", hubAfter)
			}
			for name, id := range bIDs {
				if r := hubAfter[name]; r.ID != id {
					t.Errorf("B row %q changed id across the cycle: %d → %d", name, id, r.ID)
				}
			}
		})
	}
}
