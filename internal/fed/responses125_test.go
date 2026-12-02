// #125: /v1/responses is NAMED by the fed transit meter (fedEndpointFor →
// EpResponses). Before this it was the meter's blind spot: the serve gate
// (HasPrefix "/v1/") happily served a tunneled responses request, but
// meterTransit answered "" and skipped — a spoke→spoke transit through a
// hub wrote NO fairness pair (the #118 hole, in a real feature). This is
// the metered-path pin the exception in TestEveryGenerationRouteMeteredOrRefused
// pointed at: a transited responses request must produce the hub's
// double-entry pair exactly like /v1/chat/completions does
// (TestSpokeToSpokeTransit is the chat idiom this mirrors).
package fed_test

import (
	"strings"
	"testing"
)

func TestSpokeToSpokeTransitResponses(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	pa, tokA := hub.enroll("spoke-a")
	pb, tokB := hub.enroll("spoke-b")
	hub.serveConnect()

	spokeB := newRelay(t, "spoke-b")
	spokeB.shareLocal("gamma", "spoke-b")
	spokeB.becomeSpoke(hub, tokB)
	poll(t, "B online", func() bool { return hub.mgr.Online(pb.ID) })

	spokeA := newRelay(t, "spoke-a")
	spokeA.becomeSpoke(hub, tokA)
	poll(t, "A online", func() bool { return hub.mgr.Online(pa.ID) })
	// #124: the hub's copy of gamma is BORN GATED and a gated row is
	// withheld from every downstream push — the hub must accept before A
	// can materialize the row at all (same ordering as the chat transit).
	poll(t, "gamma materialized on the hub", func() bool {
		var n int
		if err := hub.db.QueryRow(`SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE b.base_url LIKE 'peer://%' AND m.name LIKE '%gamma'`).Scan(&n); err != nil {
			return false
		}
		return n > 0
	})
	hub.acceptAllPrices(t)
	var global string
	poll(t, "gamma relayed to A under the hub's global name", func() bool {
		return spokeA.db.QueryRow(`SELECT m.name FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE b.base_url=? AND m.alias IS NULL`, relayedBase(t, spokeA, pb.ID)).Scan(&global) == nil
	})
	spokeA.acceptAllPrices(t)

	resp, body := spokeA.responses(global)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-b") {
		t.Fatalf("transit responses = %d %s", resp.StatusCode, body)
	}
	if n := spokeB.engineHits("gamma"); n != 1 {
		t.Errorf("B engine hits = %d, want 1", n)
	}
	// Hub ledger: the same double-entry pair the chat transit writes —
	// consumed (A's owner spent B's capacity)… endpoint='responses' is the
	// point of the pin: the meter must NAME the dialect, not just any row.
	poll(t, "hub consumed row", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested=?
			AND endpoint='responses' AND fed_direction='consumed' AND fed_peer_id=?
			AND prompt_tokens=10 AND completion_tokens=5`, global, pb.ID) == 1
	})
	// …and served (B's owner gave it — the served row credits the HOST B,
	// attributed to A's owner by name).
	poll(t, "hub served row", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested=?
			AND endpoint='responses' AND fed_direction='served' AND fed_peer_id=?
			AND fed_user='hub'`, global, pb.ID) == 1
	})
	// B's own box: served row with the hub-stamped identity and the
	// responses endpoint — the local metering was always there; the transit
	// side is what #125 fixed.
	poll(t, "B served row", func() bool {
		return countRows(spokeB.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='gamma'
			AND endpoint='responses' AND fed_direction='served' AND fed_user='hub'
			AND fed_peer_id IS NULL AND prompt_tokens=10 AND completion_tokens=5`) == 1
	})
	// A's own box: its local user's row stays plain (consumed-slice is
	// identified by the peer:// backend scheme, not by fed columns).
	poll(t, "A local row unstamped", func() bool {
		return countRows(spokeA.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested=?
			AND endpoint='responses' AND fed_direction=''`, global) == 1
	})
}
