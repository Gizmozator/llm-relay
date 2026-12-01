// The single #31 visibility predicate (package proxy): memberNamesVisible.
// The three consumers — the X-Relay-Backend/Model chat echo, the attribution
// echo and the chat 502 enrichment — all route through it, so their pins
// (chat_test.go, pools_test.go, upstreamerr_test.go) prove the behavior; this
// test pins the truth table of the predicate itself.
package proxy

import (
	"testing"

	"llm-relay/internal/store"
)

func TestMemberNamesVisibleTruthTable(t *testing.T) {
	cases := []struct {
		name string
		tgt  *store.Target
		want bool
	}{
		{"plain model: no membership to hide",
			&store.Target{Kind: store.TargetModel, Name: "m"}, true},
		{"group, expose_members on",
			&store.Target{Kind: store.TargetGroup, Name: "pool",
				Group: &store.Group{Name: "pool", ExposeMembers: true}}, true},
		{"group, expose_members off (hidden membership)",
			&store.Target{Kind: store.TargetGroup, Name: "pool",
				Group: &store.Group{Name: "pool", ExposeMembers: false}}, false},
		{"group with nil Group (defensive: stays hidden)",
			&store.Target{Kind: store.TargetGroup, Name: "pool"}, false},
	}
	for _, tc := range cases {
		if got := memberNamesVisible(tc.tgt); got != tc.want {
			t.Errorf("%s: memberNamesVisible = %v, want %v", tc.name, got, tc.want)
		}
	}
}
