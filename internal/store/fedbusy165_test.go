// Ticket #165: on a hub, one federated request is TWO usage_log rows (the
// primary leg plus the credit mirror, a literal copy of it — same ts, model_id
// and latency_ms), and busyBuckets summed every row for the model. The hub
// therefore read exactly 2× the busy time the serving spoke read for the same
// instants (measured live: hub 400% at 2 streams, spoke 200%), and a
// materialized federated model could be badged busy at half its real load.
//
// The rule the fix has to hold is ONE BUSY WINDOW PER PHYSICAL OCCUPATION — not
// "drop the served direction". A box that only routes, or a spoke that served
// the request itself, holds ONLY a served row for that traffic: dropping every
// served row loses a real busy window and under-reports in the other direction.
// So the pair is stamped (usage_log.fed_credit, migration 0043) and the busy
// query counts the primary leg. Every fixture below is one of the shapes a real
// writer produces.
package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// fedBusyWindow is the busy window the utilization poll uses (proxy.utilWindowMinutes).
const fedBusyWindow = 5

// busyRowTotal is the busy ms the row-keyed view (the per-row utilization
// verdict, and the pool verdict's per-member load) attributes to one model row.
func busyRowTotal(t *testing.T, d *sql.DB, modelID int64, now time.Time) int64 {
	t.Helper()
	rows, err := store.BusyByModelRows(context.Background(), d, &store.UsageFilter{AllUsers: true}, now, fedBusyWindow)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, v := range rows[modelID] {
		total += v
	}
	return total
}

// busyNameTotal is the same window's name-keyed view (the dashboard live graph).
func busyNameTotal(t *testing.T, d *sql.DB, name string, now time.Time) int64 {
	t.Helper()
	series, err := store.BusyByModel(context.Background(), d, &store.UsageFilter{AllUsers: true}, now, fedBusyWindow)
	if err != nil {
		t.Fatal(err)
	}
	for _, mb := range series {
		if mb.Model != name {
			continue
		}
		var total int64
		for _, v := range mb.Values {
			total += v
		}
		return total
	}
	return 0
}

// fedModel is one model row to hang usage rows on.
func fedModel(t *testing.T, d *sql.DB, name string) int64 {
	t.Helper()
	be, err := store.CreateBackend(d, "gpu-"+name, "http://gpu:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "up-"+name, name)
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

// insertFedRow writes one usage row exactly as given (the fed stamps are the
// caller's, so each fixture states the shape a real writer produces).
func insertFedRow(t *testing.T, d *sql.DB, e *store.UsageEvent) {
	t.Helper()
	if e.TS == "" {
		e.TS = time.Now().UTC().Format(time.RFC3339)
	}
	e.Endpoint = "chat"
	e.Status = 200
	if err := store.InsertUsage(d, e); err != nil {
		t.Fatal(err)
	}
}

// The reported bug: the hub's double entry for one peer-hosted request — a
// consumed row for the local consumer plus the credit mirror proxy.fedMirrorRow
// copies out of it (identical ts / model_id / latency_ms, stamped fed_credit) —
// must contribute ONE busy window, on both views of the window.
func TestBusyFedExchangeCountsOneWindow(t *testing.T) {
	d := migratedDB(t)
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	mdl := fedModel(t, d, "fed-model")
	peer := int64(7)
	const latency = 60_000 // one stream busy for a full minute

	primary := &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "fed-model",
		LatencyMS: latency, FedDirection: "consumed", FedPeerID: &peer}
	mirror := &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "fed-model",
		LatencyMS: latency, FedDirection: "served", FedPeerID: &peer, FedUser: "alice",
		FedCredit: true}
	insertFedRow(t, d, primary)
	insertFedRow(t, d, mirror)

	if got := busyRowTotal(t, d, mdl, now); got != latency {
		t.Errorf("row-keyed busy = %d ms, want %d (one window per occupation — the two legs of "+
			"one exchange must not stack, that is the hub's 2x, #165)", got, latency)
	}
	if got := busyNameTotal(t, d, "fed-model", now); got != latency {
		t.Errorf("name-keyed busy = %d ms, want %d (the dashboard live graph doubles the same way)", got, latency)
	}
}

// The trap the naive fix walks into: a served row with NO local primary is a
// real occupation of this box's engines. This is a spoke that served a hub
// request (fed_peer_id and fed_link_id both NULL — the hub has no peers row on
// this box — fed_conn_id names the connection), and the same shape a hub holds
// when the consumed insert of a transit pair failed. Excluding
// fed_direction = 'served' from the busy math zeroes exactly these windows and
// under-reports in the opposite direction, so this fixture must keep counting.
func TestBusyServedRowWithoutLocalPrimaryStillCounts(t *testing.T) {
	d := migratedDB(t)
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	mdl := fedModel(t, d, "spoke-model")
	const latency = 45_000
	conn := int64(3)

	insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "spoke-model",
		LatencyMS: latency, FedDirection: "served", FedUser: "hub-user", FedConnID: &conn})

	if got := busyRowTotal(t, d, mdl, now); got != latency {
		t.Errorf("row-keyed busy = %d ms, want %d — a served row that is the only row this box has "+
			"for the request IS the occupation; dropping every served row loses it (#165)", got, latency)
	}
	if got := busyNameTotal(t, d, "spoke-model", now); got != latency {
		t.Errorf("name-keyed busy = %d ms, want %d (same, on the name-keyed view)", got, latency)
	}
}

// The hub's own transit pair (fed.meterTransit: this box routes, another spoke
// serves): both legs name the target peer, the served leg is the credit leg.
// One window — and the transit case is not the same thing as the transit-shaped
// fixture above, which has no primary to fold into.
func TestBusyHubTransitPairCountsOneWindow(t *testing.T) {
	d := migratedDB(t)
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	mdl := fedModel(t, d, "transit-model")
	target := int64(9)
	const latency = 30_000

	insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "transit-model",
		LatencyMS: latency, FedDirection: "consumed", FedPeerID: &target})
	insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "transit-model",
		LatencyMS: latency, FedDirection: "served", FedPeerID: &target, FedUser: "origin-owner",
		FedCredit: true})

	if got := busyRowTotal(t, d, mdl, now); got != latency {
		t.Errorf("transit pair busy = %d ms, want %d (one window per occupation)", got, latency)
	}
}

// The peering transit pair (fed.meterTransitLink) credits a PARTNER ORG on its
// virtual account and stamps fed_link_id, not fed_peer_id. Same rule, different
// stamp — the credit leg must not add a window either.
func TestBusyPeeringTransitPairCountsOneWindow(t *testing.T) {
	d := migratedDB(t)
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	mdl := fedModel(t, d, "link-model")
	link := int64(4)
	const latency = 20_000

	insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "link-model",
		LatencyMS: latency, FedDirection: "consumed"})
	insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "link-model",
		LatencyMS: latency, FedDirection: "served", FedLinkID: &link, FedUser: "partner",
		FedCredit: true})

	if got := busyRowTotal(t, d, mdl, now); got != latency {
		t.Errorf("peering transit pair busy = %d ms, want %d", got, latency)
	}
}

// The stamp's contract, stated as a failure: a credit leg is a CREDIT, not an
// occupation — alone on this box it contributes no window, because the writer
// that stamps is the writer that also wrote the primary leg. A writer that
// stamped a lone row would be the bug, and this is the pin that says so.
func TestBusyCreditLegAloneContributesNothing(t *testing.T) {
	d := migratedDB(t)
	now := time.Now()
	mdl := fedModel(t, d, "credit-only")
	peer := int64(7)

	insertFedRow(t, d, &store.UsageEvent{TS: now.UTC().Format(time.RFC3339), ModelID: mdl,
		ModelRequ: "credit-only", LatencyMS: 60_000, FedDirection: "served", FedPeerID: &peer,
		FedCredit: true})

	if got := busyRowTotal(t, d, mdl, now); got != 0 {
		t.Errorf("a lone credit leg contributed %d ms, want 0 — stamping means \"my primary "+
			"leg is on this box and already counts\" (#165)", got)
	}
}

// The other way the fix could have been faked: dedupe the busy rows on
// (ts, model_id, latency_ms). Two genuinely concurrent identical requests are
// two occupations and must stack — utilization is ALLOWED to exceed 100 %
// because parallel streams stack, so a collapse would hide real load.
func TestBusyConcurrentIdenticalRequestsBothCount(t *testing.T) {
	d := migratedDB(t)
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	mdl := fedModel(t, d, "twins")
	const latency = 30_000

	for i := 0; i < 2; i++ {
		insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "twins",
			LatencyMS: latency})
	}
	if got := busyRowTotal(t, d, mdl, now); got != 2*latency {
		t.Errorf("two identical concurrent rows gave %d ms, want %d — they are two occupations; "+
			"deduping on (ts, model_id, latency_ms) would collapse them (#165)", got, 2*latency)
	}
}

// A plain non-federated request is untouched by the fix: one row, one window,
// and two of them stack as before.
func TestBusyPlainLocalTrafficUnaffected(t *testing.T) {
	d := migratedDB(t)
	now := time.Now()
	mdl := fedModel(t, d, "local-model")
	const latency = 25_000

	insertFedRow(t, d, &store.UsageEvent{TS: now.UTC().Format(time.RFC3339), ModelID: mdl,
		ModelRequ: "local-model", LatencyMS: latency})
	if got := busyRowTotal(t, d, mdl, now); got != latency {
		t.Fatalf("plain row busy = %d ms, want %d", got, latency)
	}
	insertFedRow(t, d, &store.UsageEvent{TS: now.UTC().Format(time.RFC3339), ModelID: mdl,
		ModelRequ: "local-model", LatencyMS: latency})
	if got := busyRowTotal(t, d, mdl, now); got != 2*latency {
		t.Errorf("two plain rows busy = %d ms, want %d", got, 2*latency)
	}
}

// The group/pool path: a pool row's verdict reads the ROW-keyed busy of each
// member (proxy.Utilization, scan2 #56), and a federated member's exchange
// lands both legs on the member's model row — so the pool verdict must see one
// window per exchange too, not a member that looks busy at half its load.
func TestBusyPoolMemberRowNotDoubled(t *testing.T) {
	d := migratedDB(t)
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	member := fedModel(t, d, "pool-member")
	g, err := store.CreateGroup(d, "fed-pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{{ModelID: member, Weight: 1}}); err != nil {
		t.Fatal(err)
	}
	peer := int64(7)
	const latency = 40_000

	insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: member, ModelRequ: "pool-member",
		LatencyMS: latency, FedDirection: "consumed", FedPeerID: &peer})
	insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: member, ModelRequ: "pool-member",
		LatencyMS: latency, FedDirection: "served", FedPeerID: &peer, FedCredit: true})

	if got := busyRowTotal(t, d, member, now); got != latency {
		t.Errorf("member row busy = %d ms, want %d — the pool verdict reads this map, so a "+
			"doubled member doubles the pool's utilization_pct (#165)", got, latency)
	}
}

// FedPerf (the federation perf page) reconstructs busy windows by the same
// idiom, so the ticket asked whether it doubles too. It does not: it selects
// exactly ONE leg per peer-hosted request (fed_direction = 'served' AND
// fed_peer_id > 0) and excludes the consumed row by direction. Pinned here so
// nobody "fixes" the same doubling into it — and so nobody applies the
// fed_credit filter to it, which would empty its dataset instead.
func TestFedPerfFedExchangeIsOneRequestNotTwo(t *testing.T) {
	d := migratedDB(t)
	owner, err := store.CreateUser(d, "host", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(d, "spoke-a", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	mdl := fedModel(t, d, "perf-model")
	const latency = 60_000

	insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "perf-model",
		LatencyMS: latency, FedDirection: "consumed", FedPeerID: &peer.ID})
	insertFedRow(t, d, &store.UsageEvent{TS: ts, ModelID: mdl, ModelRequ: "perf-model",
		LatencyMS: latency, FedDirection: "served", FedPeerID: &peer.ID, FedCredit: true})

	since := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	perf, err := store.FedPerf(context.Background(), d, since, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(perf.Peers) != 1 {
		t.Fatalf("peers = %d, want 1: %+v", len(perf.Peers), perf.Peers)
	}
	p := perf.Peers[0]
	if p.Requests != 1 {
		t.Errorf("requests = %d, want 1 — the pair is one request, and FedPerf reads the "+
			"served leg alone on purpose", p.Requests)
	}
	if p.Peak != 1 {
		t.Errorf("peak concurrency = %d, want 1 (one stream, not two legs)", p.Peak)
	}
}
