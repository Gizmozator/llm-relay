// #232: TouchPeerLink is the ONLY writer of partner_name (the admin API
// never patches it), and every caller feeds it SanitizeVersion of the
// partner's handshake-reported fed_name — which is "" whenever the frame
// omits the field (it is omitempty on the wire) or reports nothing
// sanitizable. The identity columns must follow the empty-means-UNCHANGED
// rule inside the write statement: one handshake from a partner that drops
// its fed_name must not blank a previously stored name (the link's slug —
// PeerLinkSlug(partner_name) — namespaces every materialized row and the
// relayed global names re-derive from it on the next push), nor blank the
// last-known partner version.
package store_test

import (
	"context"
	"testing"

	"llm-relay/internal/store"
)

func TestTouchPeerLinkEmptyKeepsStoredIdentity(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	touch := func(ts, version, partner string) {
		t.Helper()
		if err := store.TouchPeerLink(d, link.ID, ts, version, partner); err != nil {
			t.Fatal(err)
		}
	}
	read := func() *store.PeerLink {
		t.Helper()
		l, err := store.PeerLinkByID(context.Background(), d, link.ID)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	// A landed handshake stamps both identity fields.
	touch("2026-12-01T00:00:00Z", "v1.2.3", "peer-one")
	if l := read(); l.PartnerName != "peer-one" || l.Version != "v1.2.3" {
		t.Fatalf("after first touch: partner=%q version=%q, want peer-one/v1.2.3", l.PartnerName, l.Version)
	}

	// THE PIN (#232): a handshake that reports nothing keeps the stored
	// identity. Pre-fix this wipes both columns to "" — the slug moves off
	// peer-one/ and the next push renames every materialized entry.
	touch("2026-12-02T00:00:00Z", "", "")
	l := read()
	if l.PartnerName != "peer-one" {
		t.Errorf("partner_name = %q after an empty-name touch, want it PRESERVED as %q (#232)", l.PartnerName, "peer-one")
	}
	if l.Version != "v1.2.3" {
		t.Errorf("version = %q after an empty-version touch, want it PRESERVED as %q (#232)", l.Version, "v1.2.3")
	}
	// Liveness bookkeeping still flows on an identity-less touch — the
	// preserve rule must not degenerate into a no-op UPDATE.
	if l.LastSeen != "2026-12-02T00:00:00Z" {
		t.Errorf("last_seen = %q, want the empty-touch timestamp (liveness must still land)", l.LastSeen)
	}

	// Control: a NON-empty report still overwrites — the rule is
	// empty-means-unchanged, not frozen-forever.
	touch("2026-12-03T00:00:00Z", "v2.0.0", "peer-two")
	if l := read(); l.PartnerName != "peer-two" || l.Version != "v2.0.0" {
		t.Fatalf("after non-empty touch: partner=%q version=%q, want peer-two/v2.0.0", l.PartnerName, l.Version)
	}

	// A link that never landed a name stays empty: the rule must not
	// MINT a placeholder (the "partner" fallback lives in PeerLinkSlug,
	// never in the stored row).
	fresh, _, err := store.CreatePeerLink(d, "to-c", "https://relay-c.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.TouchPeerLink(d, fresh.ID, "2026-12-04T00:00:00Z", "", ""); err != nil {
		t.Fatal(err)
	}
	fl, err := store.PeerLinkByID(context.Background(), d, fresh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fl.PartnerName != "" || fl.Version != "" {
		t.Errorf("never-named link after empty touches: partner=%q version=%q, want both empty (no minted placeholder)", fl.PartnerName, fl.Version)
	}
}
