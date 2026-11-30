// The synthetic-member share gate (ticket #24 isolation point 2, hardened by
// #77): a materialized row is never servable to a spoke re-serving a frame,
// and never onward on a peering link.
package proxy

import (
	"testing"

	"llm-relay/internal/store"
)

func syntheticMember(baseURL string) store.GroupMember {
	return store.GroupMember{Model: &store.Model{ID: 7}, Backend: &store.Backend{BaseURL: baseURL}}
}

// #77: the synthetic branch must refuse a peering-link request on its own
// inputs. Today the only LinkID > 0 producer (fed/serve.go's servePeerFrame)
// also sets LocalOnly, so the refusal rides on that flag being set in another
// package — a link path that dropped LocalOnly ("LinkID already means partner
// traffic") would hand every synthetic member to the partner with zero
// share-list enforcement, silently.
func TestFedShareVisibleRefusesSyntheticOnALink(t *testing.T) {
	// db is nil on purpose: the synthetic branch answers without touching it.
	link := &FedServe{FedDirection: FedConsumed, LinkID: 3, OriginPeer: 0}
	for _, url := range []string{"peer://4", "hub://c2", "peer://c2.4"} {
		ok, err := fedShareVisible(nil, syntheticMember(url), link)
		if err != nil {
			t.Fatalf("%s: %v", url, err)
		}
		if ok {
			t.Errorf("synthetic member %s visible to a link request (LinkID=3, LocalOnly=false), want refused", url)
		}
	}
	// LocalOnly alone still refuses (the spoke case, #24).
	spoke := &FedServe{FedDirection: FedServed, LocalOnly: true, FedUser: "someone"}
	if ok, err := fedShareVisible(nil, syntheticMember("hub://c1"), spoke); err != nil || ok {
		t.Errorf("spoke serving a materialized member = %v/%v, want refused", ok, err)
	}
	// The hub case is unchanged: a materialized member is shareable to every
	// peer except its own origin (the merged pool).
	hub := &FedServe{FedDirection: FedConsumed, OriginPeer: 5}
	if ok, err := fedShareVisible(nil, syntheticMember("peer://4"), hub); err != nil || !ok {
		t.Errorf("materialized member of another peer = %v/%v, want visible to peer 5", ok, err)
	}
	if ok, err := fedShareVisible(nil, syntheticMember("peer://5"), hub); err != nil || ok {
		t.Errorf("materialized member of the ORIGIN peer = %v/%v, want refused", ok, err)
	}
}
