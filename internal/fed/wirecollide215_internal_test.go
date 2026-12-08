// Ticket #215 — the relay stamp lookup's two keys, pinned at the unit level
// so the wiring under the live two-hops fixture (wirecollide215_test.go) has
// a named catcher of its own. The live fixture proves the collapse is gone
// end to end; these pins prove the LOOKUP RULE the fix rests on:
//
//   - an entry carrying an identity resolves through the identity map, even
//     when the wire map would hand it the SIBLING's canonical name — that
//     cross-answer is exactly the collapse (#208's shape one hop down);
//   - an entry carrying NO identity (a pre-#169 sender, a merged group
//     entry) still resolves through the wire map — the documented residual
//     shape keeps today's behaviour instead of silently losing its stamp.
//     This is the mutation catcher: keying on model_uid ALONE (a column
//     NULL on those shapes) drops their stamps here, where nothing else in
//     the suite would notice — the live fixture's rows all carry identities.
//   - a carried identity that MISSES the map does not fall back to the wire
//     key: the fallback would answer with the sibling's name in the
//     collision shape, re-creating the collapse one entry at a time.
package fed

import "testing"

func TestRelayStampLookupIdentityFirstWireFallback(t *testing.T) {
	g := relayGlobals{
		// The #208 shape on the hub: two rows, one wire name. The wire map
		// can only carry ONE of them (last writer wins — the collision is
		// the defect); the identity map carries both.
		byWire: map[string]string{"gamma": "hub/alice/gamma-2"},
		byUID: map[string]string{
			"uid-1": "hub/alice/gamma",
			"uid-2": "hub/alice/gamma-2",
		},
	}

	// Identity first, per entry — each entry reaches its OWN row's name
	// even though the wire key answers the same (wrong) name for both.
	if n, ok := g.globalName(CatalogModel{Name: "gamma", ModelUID: "uid-1"}); !ok || n != "hub/alice/gamma" {
		t.Errorf("uid-1 entry stamped %q (ok=%v), want hub/alice/gamma — the identity map "+
			"must beat the wire map's sibling answer", n, ok)
	}
	if n, ok := g.globalName(CatalogModel{Name: "gamma", ModelUID: "uid-2"}); !ok || n != "hub/alice/gamma-2" {
		t.Errorf("uid-2 entry stamped %q (ok=%v), want hub/alice/gamma-2", n, ok)
	}

	// No identity → the wire key stands in, exactly as before #215 (the
	// pre-#169 / merged-group residual keeps today's behaviour).
	if n, ok := g.globalName(CatalogModel{Name: "gamma"}); !ok || n != "hub/alice/gamma-2" {
		t.Errorf("identity-less entry stamped %q (ok=%v), want the wire map's hub/alice/gamma-2 "+
			"— dropping the wire fallback would silently unstamp every pre-#169 row", n, ok)
	}

	// A carried identity that misses does NOT fall back to the wire key:
	// in the collision shape the fallback answers with the sibling's name.
	if n, ok := g.globalName(CatalogModel{Name: "gamma", ModelUID: "uid-9"}); ok {
		t.Errorf("unknown-identity entry stamped %q, want NO stamp — the wire fallback would "+
			"hand it the sibling's canonical name and re-create the collapse at the destination", n)
	}

	// Neither key present → unstamped (the receiving spoke builds locally).
	if n, ok := g.globalName(CatalogModel{Name: "delta"}); ok {
		t.Errorf("unmatched entry stamped %q, want no stamp", n)
	}

	// A zero relayGlobals (a failed read relays without globals) is safe:
	// nil-map reads miss, nothing panics, everything stays unstamped.
	var zero relayGlobals
	if n, ok := zero.globalName(CatalogModel{Name: "gamma", ModelUID: "uid-1"}); ok {
		t.Errorf("zero globals stamped %q, want no stamp", n)
	}
}
