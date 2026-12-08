// The synthetic-member share gate (ticket #24 isolation point 2, hardened by
// #77, opened by #116): a materialized row is never servable to a spoke
// re-serving a frame, and never onward on a peering link. On the HUB the
// gate is no longer "everyone but the origin": the admin's flags decide
// (#116), so the hub case reads the row's enabled/fed_visibility/allowlist
// through store.FedBorrowVisible — the same verdict the relay filter
// advertises on, so serving can never outrun the advertisement.
package proxy

import (
	"context"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func syntheticMember(baseURL string, modelID int64) store.GroupMember {
	return store.GroupMember{Model: &store.Model{ID: modelID}, Backend: &store.Backend{BaseURL: baseURL}}
}

// #77: the synthetic branch must refuse a peering-link request on its own
// inputs. Today the only LinkID > 0 producer (fed/serve.go's servePeerFrame)
// also sets LocalOnly, so the refusal rides on that flag being set in another
// package — a link path that dropped LocalOnly ("LinkID already means partner
// traffic") would hand every synthetic member to the partner with zero
// share-list enforcement, silently.
func TestFedShareVisibleRefusesSyntheticOnALink(t *testing.T) {
	// db is nil on purpose: the link/spoke refusals answer before any read —
	// the #116 gate only runs on the hub path (below, with a real db).
	link := &FedServe{FedDirection: FedConsumed, LinkID: 3, OriginPeer: 0}
	for _, url := range []string{"peer://4", "hub://c2", "peer://c2.4"} {
		ok, err := fedShareVisible(context.Background(), nil, syntheticMember(url, 1), link)
		if err != nil {
			t.Fatalf("%s: %v", url, err)
		}
		if ok {
			t.Errorf("synthetic member %s visible to a link request (LinkID=3, LocalOnly=false), want refused", url)
		}
	}
	// LocalOnly alone still refuses (the spoke case, #24).
	spoke := &FedServe{FedDirection: FedServed, LocalOnly: true, FedUser: "someone"}
	if ok, err := fedShareVisible(context.Background(), nil, syntheticMember("hub://c1", 1), spoke); err != nil || ok {
		t.Errorf("spoke serving a materialized member = %v/%v, want refused", ok, err)
	}
}

// #116: on the hub, a materialized member is shareable to every peer except
// its own origin — AND the admin's flags must admit that peer (enabled AND
// fed_visibility all/allowlist-with-peer). The row's own state decides.
func TestFedShareVisibleHubBorrowedFlags(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/sharegate.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	mkPeer := func(name string) int64 {
		u, err := store.CreateUser(d, name, "", "hash", "user")
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := store.CreatePeer(d, name, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	dest := mkPeer("dest")
	origin := mkPeer("origin")
	be, err := store.CreateBackend(d, store.PeerBackendURL(origin), store.PeerBackendURL(origin), "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "up-shared", "shared")
	if err != nil {
		t.Fatal(err)
	}
	set := func(enabled int, vis string) {
		if _, err := d.Exec(`UPDATE models SET enabled=?, fed_visibility=? WHERE id=?`,
			enabled, vis, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	hub := &FedServe{FedDirection: FedConsumed, OriginPeer: dest}

	// The origin peer is refused before any read (unchanged #24 rule).
	set(1, "all")
	originReq := &FedServe{FedDirection: FedConsumed, OriginPeer: origin}
	if ok, err := fedShareVisible(context.Background(), d, syntheticMember(store.PeerBackendURL(origin), m.ID), originReq); err != nil || ok {
		t.Errorf("origin peer = %v/%v, want refused", ok, err)
	}

	cases := []struct {
		name    string
		enabled int
		vis     string
		allow   bool
		want    bool
	}{
		{"all", 1, "all", false, true},
		{"off", 1, "off", false, false},
		{"allowlist listed", 1, "allowlist", true, true},
		{"allowlist unlisted", 1, "allowlist", false, false},
		{"disabled", 0, "all", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := d.Exec(`DELETE FROM fed_peer_allowlist WHERE model_id=?`, m.ID); err != nil {
				t.Fatal(err)
			}
			set(tc.enabled, tc.vis)
			if tc.allow {
				if _, err := d.Exec(`INSERT INTO fed_peer_allowlist(model_id, peer_id) VALUES(?,?)`,
					m.ID, dest); err != nil {
					t.Fatal(err)
				}
			}
			ok, err := fedShareVisible(context.Background(), d, syntheticMember(store.PeerBackendURL(origin), m.ID), hub)
			if err != nil {
				t.Fatal(err)
			}
			if ok != tc.want {
				t.Errorf("visible = %v, want %v", ok, tc.want)
			}
		})
	}
}
