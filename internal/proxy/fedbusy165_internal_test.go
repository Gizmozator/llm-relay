// Ticket #165, the writer side: proxy.fedMirrorRow copies the primary event to
// build the hub's credit row, so both legs carry the same ts / model_id /
// latency_ms and busyBuckets used to fold two busy windows out of one remote
// stream — the hub read 400 % where the spoke read 200 %.
//
// Two things are pinned here, and they pull in opposite directions:
//
//  1. the mirror must be STAMPED as the credit leg, so the busy math counts one
//     window (the fix); and
//  2. the mirror must stay BYTE-IDENTICAL to the primary on ts / model_id /
//     latency_ms, because the fairness ledger's reconciliation is built on that
//     copy (#146). Stamping is an extra field, not a licence to diverge a shared
//     one — a fix that "solved" the doubling by zeroing the mirror's latency
//     would break the ledger instead of the metric.
package proxy

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

// mirrorFixture is a hub with a spoke whose owner earns the served credit, plus
// the primary (consumed) event the hub just recorded for one request.
func mirrorFixture(t *testing.T) (*Handler, *store.UsageEvent, int64) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "fedbusy.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	host, err := store.CreateUser(d, "host", "", "h-host", "user")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := store.CreateUser(d, "alice", "", "h-alice", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateKey(d, consumer.ID, "laptop", "h-key", "sk-key"); err != nil {
		t.Fatal(err)
	}
	peer, _, err := store.CreatePeer(d, "spoke-a", host.ID)
	if err != nil {
		t.Fatal(err)
	}
	be, err := store.CreateBackend(d, "spoke-a-gpu", "http://spoke:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	mdl, err := store.CreateModel(d, be.ID, "up", "fed-model")
	if err != nil {
		t.Fatal(err)
	}
	ev := &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), UserID: consumer.ID,
		Endpoint: "chat", ModelID: mdl.ID, ModelRequ: "fed-model",
		LatencyMS: 60_000, Status: 200,
		FedDirection: FedConsumed,
	}
	return &Handler{DB: d}, ev, peer.ID
}

// The mirror is the credit leg: stamped, and identical to the primary on every
// field the busy reconstruction and the ledger read.
func TestFedMirrorRowIsStampedCreditLeg(t *testing.T) {
	h, ev, peerID := mirrorFixture(t)
	mir := h.fedMirrorRow(&fedMirror{hostPeer: peerID, originPeer: 0, consumer: "alice"}, ev)
	if mir == nil {
		t.Fatal("mirror row is nil, want the credited served row")
	}
	if !mir.FedCredit {
		t.Error("the mirror is not stamped as the credit leg: the hub counts this request's busy " +
			"window twice and reads 2x the serving spoke (#165)")
	}
	if ev.FedCredit {
		t.Error("the primary leg must stay unstamped — it is the leg that carries the window")
	}
	if mir.TS != ev.TS || mir.ModelID != ev.ModelID || mir.LatencyMS != ev.LatencyMS {
		t.Errorf("mirror diverged from the primary: ts %q/%q model %d/%d latency %d/%d — the ledger's "+
			"reconciliation depends on this copy (#146), fix the metric with the stamp, not here",
			mir.TS, ev.TS, mir.ModelID, ev.ModelID, mir.LatencyMS, ev.LatencyMS)
	}
}

// The end-to-end shape at store level: write the pair exactly as the recorder
// would (primary, then the mirror this handler builds) and the busy window the
// utilization poll reads holds ONE occupation. This is the pin that dies if the
// writer ever stops stamping, even if the query rule stays in place.
func TestFedMirrorPairYieldsOneBusyWindow(t *testing.T) {
	h, ev, peerID := mirrorFixture(t)
	mir := h.fedMirrorRow(&fedMirror{hostPeer: peerID, originPeer: 0, consumer: "alice"}, ev)
	if mir == nil {
		t.Fatal("mirror row is nil")
	}
	if err := store.InsertUsage(h.DB, ev); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(h.DB, mir); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	rows, err := store.BusyByModelRows(context.Background(), h.DB,
		&store.UsageFilter{AllUsers: true}, now, 5)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, v := range rows[ev.ModelID] {
		total += v
	}
	if total != ev.LatencyMS {
		t.Errorf("busy = %d ms, want %d — one federated exchange is one busy window (#165)",
			total, ev.LatencyMS)
	}
}
