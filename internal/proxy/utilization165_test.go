// Ticket #165 at the surface an agent reads: GET /v1/utilization on a HUB read
// exactly 2× the busy percentage the serving spoke reported (400 % at two
// streams, 600 % at three), because the hub's double entry writes two usage
// rows per request and the busy math summed both legs. `utilization_pct` also
// drives the busy badge (`busy_threshold_pct`, default 80), so a hub badged a
// half-idle federated model as busy and every consumer that reads the badge
// delegated away from a model that was free.
//
// The pair of tests below is the whole point of the fix and the trap it must not
// fall into: the exchange must count ONE window (not two), and a served row
// that is the only row this box has must still count (not zero).
package proxy_test

import (
	"testing"
	"time"

	"llm-relay/internal/store"
)

// utilWindowMinutes is proxy's averaging window; the fixtures size their
// latency against the same window the handler will use.
const utilWindowMinutes = 5

// utilElapsed reproduces proxy.Utilization's divisor: the fixed window minus
// the still-running part of the last bucket.
func utilElapsed(now time.Time) time.Duration {
	start := now.UTC().Truncate(time.Minute).Add(-(utilWindowMinutes - 1) * time.Minute)
	return now.Sub(start)
}

// insertFed inserts one federation usage row on the harness db.
func insertFedRow165(t *testing.T, h *harness, modelID int64, ts string, latency int64,
	dir string, peer, conn *int64, credit bool) {
	t.Helper()
	if err := store.InsertUsage(h.db, &store.UsageEvent{
		TS: ts, UserID: 1, Endpoint: "chat", ModelID: modelID, ModelRequ: "util-fed",
		LatencyMS: latency, Status: 200, FedDirection: dir, FedPeerID: peer, FedConnID: conn,
		FedCredit: credit,
	}); err != nil {
		t.Fatal(err)
	}
}

// One federated exchange (the hub's consumed row plus its credit mirror, same
// ts / model_id / latency_ms) must read as ONE stream's worth of busy, not two.
// The fixture is sized so the honest figure sits under the busy threshold and
// the doubled one sits over it: the badge is the blast radius, so the test has
// to be able to tell the two apart.
func TestUtilizationFedExchangeNotDoubled(t *testing.T) {
	h := newHarness(t, agentUpstream())
	m, err := store.CreateModel(h.db, 1, "up-util-fed", "util-fed")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	latency := utilElapsed(now).Milliseconds() / 2 // one stream ≈ 50 % of the window
	peer := int64(7)

	insertFedRow165(t, h, m.ID, ts, latency, "consumed", &peer, nil, false)
	insertFedRow165(t, h, m.ID, ts, latency, "served", &peer, nil, true)

	rows := utilNames(t, h, adminKey(t, h))["util-fed"]
	if len(rows) != 1 {
		t.Fatalf("util-fed rows = %d, want 1: %+v", len(rows), rows)
	}
	got := rows[0]
	if got.UtilizationPct < 40 || got.UtilizationPct > 60 {
		t.Errorf("utilization_pct = %.1f, want ≈50 (one stream) — ≈100 means the hub counted both "+
			"legs of the exchange, the 2x this ticket is about (#165)", got.UtilizationPct)
	}
	if got.Status != "free" {
		t.Errorf("status = %s, want free — a half-idle federated model must not badge busy (#165)", got.Status)
	}
}

// The trap: a served row with no local primary is this box's OWN occupation (a
// spoke serving a hub request names no local peer or link). Excluding
// fed_direction = 'served' from the busy math — the naive reading of "don't
// count the mirror twice" — zeroes exactly these rows and reports a saturated
// model as idle, which is worse than the bug being fixed.
func TestUtilizationServedRowStillCounts(t *testing.T) {
	h := newHarness(t, agentUpstream())
	m, err := store.CreateModel(h.db, 1, "up-spoke-fed", "spoke-fed")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	// Longer than the window: the busy span covers it end to end, so the honest
	// reading is a saturated model.
	latency := utilElapsed(now).Milliseconds() + 60_000
	conn := int64(3)

	insertFedRow165(t, h, m.ID, ts, latency, "served", nil, &conn, false)

	rows := utilNames(t, h, adminKey(t, h))["spoke-fed"]
	if len(rows) != 1 {
		t.Fatalf("spoke-fed rows = %d, want 1: %+v", len(rows), rows)
	}
	got := rows[0]
	if got.UtilizationPct < 80 {
		t.Errorf("utilization_pct = %.1f, want ≈100 — a served row that is the only row this box has "+
			"for the request must still count; dropping every served row reads a busy model as idle (#165)",
			got.UtilizationPct)
	}
	if got.Status != "busy" {
		t.Errorf("status = %s, want busy (the box is saturated by federated traffic it served itself)", got.Status)
	}
}
