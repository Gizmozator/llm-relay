// Scan-3 peering internal checks (#135): the delete purge slug must mirror
// the materializer's name fallback, or the rows live under one slug while
// the purge deletes another.
package api

import (
	"testing"

	"llm-relay/internal/store"
)

func TestPeerLinkPurgeSlugMirrorsWriterFallback(t *testing.T) {
	// Partner fed_name present: its slug (the materializer's primary name).
	if got := peerLinkPurgeSlug(&store.PeerLink{Name: "to-b", PartnerName: "relay-b"}); got != store.PeerLinkSlug("relay-b") {
		t.Errorf("with partner name: got %q, want %q", got, store.PeerLinkSlug("relay-b"))
	}
	// The handshake never persisted a fed name: the writer fell back to the
	// LINK name (store.PeerLinkPartnerName's rule), so the purge must use
	// the same fallback — the old PeerLinkSlug(link.PartnerName) hit the
	// bare "partner" bucket and left the link-name-namespaced rows routable.
	if got := peerLinkPurgeSlug(&store.PeerLink{Name: "to-b"}); got != store.PeerLinkSlug("to-b") {
		t.Errorf("empty partner name: got %q, want %q", got, store.PeerLinkSlug("to-b"))
	}
	// Neither survives: the honest "partner" bucket (unchanged).
	if got := peerLinkPurgeSlug(&store.PeerLink{}); got != "partner" {
		t.Errorf("both empty: got %q, want partner", got)
	}
}
