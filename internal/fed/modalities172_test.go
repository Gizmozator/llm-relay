// #172 end to end over a live tunnel: the image-capable member of a shared
// group dies behind the spoke. The next probe flips the verdict, the debounced
// re-push lands the NARROWED union on the hub's borrowed row — the hub must
// stop advertising a capability nobody on the provider can serve — and the
// capability returns when the engine recovers, with no operator touching the
// group. The row itself is never withheld (the #113 stance).
package fed_test

import (
	"fmt"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func TestSpokeGroupUnionNarrowsWhenCapableMemberDies(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")
	wireHealth(spoke)
	shortHealthTTL(t)

	text := spoke.shareLocal("plain-a", "plain")
	eng := newToggleEngine(t)
	vision := shareOnEngine(t, spoke, "vision-b", eng)
	declareRow(t, spoke, "vision-b", []string{"image", "text"}, []string{"text"})
	makeGroup(t, spoke, "coder", text.ID, vision.ID)

	spoke.becomeSpoke(hub, tok)
	peerCond := fmt.Sprintf("= '%s'", store.PeerBackendURL(peer.ID))
	where := "m.alias='coder' AND b.base_url " + peerCond

	poll(t, "group published as one row carrying the member union", func() bool {
		if hubHasAlias(hub, peer.ID, "coder") != 1 {
			return false
		}
		in, _ := storedPair(t, hub.db, where)
		return strings.Contains(in, "image")
	})

	eng.down.Store(true)
	poll(t, "hub union narrows to text after the capable member dies", func() bool {
		probeNow(t, spoke)
		in, _ := storedPair(t, hub.db, where)
		return !strings.Contains(in, "image") && strings.Contains(in, "text")
	})
	if hubHasAlias(hub, peer.ID, "coder") != 1 {
		t.Error("the pooled row vanished when its capable member went down: an offline provider is flagged, never withheld")
	}

	eng.down.Store(false)
	poll(t, "hub union carries image again after recovery", func() bool {
		probeNow(t, spoke)
		in, _ := storedPair(t, hub.db, where)
		return strings.Contains(in, "image")
	})
}
