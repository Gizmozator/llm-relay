// fedAttribFor charge-zeroing matrix (ticket #47): the attribution decision
// for every (role × traffic origin × backend ownership) cell, without a
// live tunnel. The free rule: a server-owned model (backend with no
// fairness owner) is free within the OWNING server's federation family —
// the hub serving its own server-owned model to a peer writes no consumed
// stamp (and accrues no credit); everything else keeps today's attribution.
package proxy

import (
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

type roleFed struct{ hub bool }

func (f roleFed) RoundTripFed(*http.Request) (*http.Response, error) { return nil, nil }
func (f roleFed) IsHub() bool                                        { return f.hub }

func owned() *store.Backend {
	u := int64(5)
	return &store.Backend{BaseURL: "http://gpu:8080", OwnerUserID: &u}
}
func serverOwned() *store.Backend { return &store.Backend{BaseURL: "http://srv:8080"} }
func peerBackend() *store.Backend { return &store.Backend{BaseURL: store.PeerBackendURL(7)} }
func hubBackend() *store.Backend  { return &store.Backend{BaseURL: store.HubBackendURL(1)} }

func TestFedAttribForMatrix(t *testing.T) {
	standalone := &Handler{}
	hub := &Handler{Fed: roleFed{hub: true}}
	spoke := &Handler{Fed: roleFed{hub: false}}

	consumed := &FedServe{FedDirection: FedConsumed, OriginPeer: 7}
	served := &FedServe{FedDirection: FedServed, FedUser: "hub-alice", FedConnID: 3}
	noDir := &FedServe{}

	cases := []struct {
		name    string
		h       *Handler
		fs      *FedServe
		backend *store.Backend
		// want nil = plain row; otherwise the expected direction.
		wantDir    string
		wantMirror bool
	}{
		// Standalone: no federation, nothing is ever stamped. The model is
		// simply free for the box's own users (the ledger never sees
		// unstamped rows on unowned backends).
		{"standalone/local/server-owned", standalone, nil, serverOwned(), "", false},
		{"standalone/local/user-owned", standalone, nil, owned(), "", false},
		// Hub local users: hub hardware rows stay plain (server-owned is
		// free; user-owned cross-user credit is a query-time pass); spoke
		// hardware rows are consumed + mirrored to the peer owner.
		{"hub/local/server-owned", hub, nil, serverOwned(), "", false},
		{"hub/local/user-owned", hub, nil, owned(), "", false},
		{"hub/local/spoke-model", hub, nil, peerBackend(), FedConsumed, true},
		// Hub serving PEER traffic: the #47 change — its own server-owned
		// model is free for the family (no consumed stamp, no credit);
		// user-owned hub hardware and spoke-hosted members are unchanged.
		{"hub/peer/server-owned", hub, consumed, serverOwned(), "", false},
		{"hub/peer/user-owned", hub, consumed, owned(), FedConsumed, false},
		{"hub/peer/spoke-model", hub, consumed, peerBackend(), FedConsumed, true},
		// Spoke serving the hub: served rows ride on regardless of backend
		// ownership (the #12 credit for a server-owned spoke model is the
		// hub-side mirror, not a spoke-side stamp).
		{"spoke/serve-hub/server-owned", spoke, served, serverOwned(), FedServed, false},
		{"spoke/serve-hub/user-owned", spoke, served, owned(), FedServed, false},
		// Spoke local user on a hub:// row: plain row (the spoke-side free
		// rule is the ledger pass-4 exemption over models.server_owned,
		// not a write-time stamp).
		{"spoke/local/hub-row", spoke, nil, hubBackend(), "", false},
		// A FedServe with no direction never stamps (defensive default).
		{"hub/undirected", hub, noDir, serverOwned(), "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.h.fedAttribFor(tc.backend, tc.fs, "alice")
			if tc.wantDir == "" {
				if a != nil {
					t.Fatalf("attribution = %+v, want nil (plain row)", a)
				}
				return
			}
			if a == nil {
				t.Fatalf("attribution = nil, want direction %q", tc.wantDir)
			}
			if a.direction != tc.wantDir {
				t.Errorf("direction = %q, want %q", a.direction, tc.wantDir)
			}
			if (a.mirror != nil) != tc.wantMirror {
				t.Errorf("mirror present = %v, want %v", a.mirror != nil, tc.wantMirror)
			}
		})
	}
}
