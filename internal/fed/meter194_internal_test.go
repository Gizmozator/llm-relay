// Ticket #194, the transit half: a completed transit's double-entry pair is
// handed to the process usage recorder (SubmitPair) instead of being inserted
// synchronously on the transit pump's tail. The pump used to run
// InsertUsagePair — BEGIN IMMEDIATE + two inserts + COMMIT — before forwarding
// ResEnd, so every spoke→spoke transit paid the write-lock wait behind a
// retention purge or a fairness poll.
//
// These tests pin the async path against the laws the change must not break:
//   - the pair still lands, both legs, with the #165/#169 stamps intact;
//   - the pair stays ATOMIC through the recorder — a failed leg loses the WHOLE
//     pair, never one leg alone (the #167/#173 "one leg alone" defect class);
//   - exactly ONE write happens per transit request (no double-count);
//   - metering never blocks the requester's stream on the write lock.
package fed

import (
	"context"
	"database/sql"
	"io"
	"log"
	"testing"
	"time"

	"llm-relay/internal/store"
	"llm-relay/internal/usage"
)

// meteredFixture is the hub-side state a transit meter resolves: origin peer +
// owner, target peer + owner, and a materialized model on the target's backend.
// It returns the recorder-wired Manager and the two peer ids.
func meteredFixture(t *testing.T, d *sql.DB) (m *Manager, rec *usage.Recorder, fromPeerID, targetPeerID int64) {
	t.Helper()
	fromPeerID, targetPeerID = transitFixture(t, d)
	sb, err := store.EnsureSyntheticBackend(d, "target", store.PeerBackendURL(targetPeerID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, sb.ID, "up-m", "m"); err != nil {
		t.Fatal(err)
	}
	rec = usage.NewRecorder(d)
	rec.Start()
	t.Cleanup(func() { rec.Close(2 * time.Second) })
	m = &Manager{db: d, opts: Options{Log: log.New(io.Discard, "", 0)}, rec: rec}
	return m, rec, fromPeerID, targetPeerID
}

func chatTransitMeter() *transitMeter {
	mt := &transitMeter{start: time.Now().Add(-2 * time.Second),
		path: "/v1/chat/completions", reqBody: []byte(`{"model":"m"}`)}
	mt.feed([]byte(`{"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	return mt
}

// The pair handed to the recorder lands with both legs and the #165 credit
// stamp — the async path is not allowed to lose the stamping the synchronous
// insert produced.
func TestMeterTransitPairLandsViaRecorder(t *testing.T) {
	d := scanDB(t)
	m, rec, fromPeerID, targetPeerID := meteredFixture(t, d)
	m.meterTransit(fromPeerID, targetPeerID, chatTransitMeter())
	rec.Close(2 * time.Second) // drain: the recorder has flushed every row

	legs := readLegs(t, d) // fatals unless exactly 2 rows
	var consumed, served *fedLeg
	for i := range legs {
		switch legs[i].dir {
		case "consumed":
			consumed = &legs[i]
		case "served":
			served = &legs[i]
		}
	}
	if consumed == nil || served == nil {
		t.Fatalf("legs = %+v, want one consumed and one served row", legs)
	}
	if served.credit != 1 || consumed.credit != 0 {
		t.Errorf("stamps = consumed %d served %d, want 0/1 (#165)", consumed.credit, served.credit)
	}
}

// The load-bearing invariant: a pair handed to the recorder is NEVER split.
// With the consumed leg's insert aborted by a trigger, the recorder's batched
// write rolls the whole pair back and its per-event salvage replays it as one
// InsertUsagePair — which also fails — so ZERO rows land. A split pair (the
// stamped credit leg surviving without its primary) is the #167/#173 defect
// this ticket must not reopen; the recorder's queue cannot cause it.
func TestMeterTransitPairAtomicViaRecorder(t *testing.T) {
	d := scanDB(t)
	m, rec, fromPeerID, targetPeerID := meteredFixture(t, d)
	abortConsumed(t, d) // BEFORE INSERT trigger aborts the consumed leg

	m.meterTransit(fromPeerID, targetPeerID, chatTransitMeter())
	rec.Close(2 * time.Second) // drain: the failed pair is fully processed

	if n := countUsage(t, d); n != 0 {
		t.Errorf("recorder left %d rows after the consumed leg failed, want 0 — a stamped "+
			"credit leg survived without its primary, so the busy math reads the request as "+
			"zero windows (#167/#194)", n)
	}
}

// The peering transit path (meterTransitLink) goes through the recorder too and
// lands both legs with the credit stamp.
func TestMeterTransitLinkPairLandsViaRecorder(t *testing.T) {
	d := scanDB(t)
	fromPeerID, _ := transitFixture(t, d)
	linkModel(t, d, 7)
	rec := usage.NewRecorder(d)
	rec.Start()
	defer rec.Close(2 * time.Second)
	m := &Manager{db: d, opts: Options{Log: log.New(io.Discard, "", 0)}, rec: rec}

	m.meterTransitLink(fromPeerID, 7, chatTransitMeter())
	rec.Close(2 * time.Second)

	legs := readLegs(t, d)
	var served *fedLeg
	for i := range legs {
		if legs[i].dir == "served" {
			served = &legs[i]
		}
	}
	if served == nil || served.credit != 1 {
		t.Errorf("peering served leg = %+v, want present and credit-stamped (#165/#194)", served)
	}
}

// Exactly one write per transit request: the pair goes to the recorder and is
// NOT also inserted synchronously. If a change wrote both, four rows would land
// for one request — a double-count in the fairness ledger.
func TestMeterTransitWritesExactlyOnce(t *testing.T) {
	d := scanDB(t)
	m, rec, fromPeerID, targetPeerID := meteredFixture(t, d)
	m.meterTransit(fromPeerID, targetPeerID, chatTransitMeter())
	rec.Close(2 * time.Second) // drain: recorder rows are all in

	if n := countUsage(t, d); n != 2 {
		t.Errorf("one transit wrote %d rows, want exactly the pair (2) — a synchronous insert "+
			"alongside SubmitPair double-counts the request (#194)", n)
	}
}

// Metering must not block the requester's stream on the write lock. A second
// transaction holds the write lock (BEGIN IMMEDIATE via the DSN's
// _txlock=immediate); a synchronous InsertUsagePair would wait busy_timeout
// (5 s) for it. The recorder path hands the pair over and returns immediately
// — the reads it still does are WAL reads and proceed under the held lock.
func TestMeterTransitDoesNotBlockOnWriteLock(t *testing.T) {
	d := scanDB(t)
	m, _, fromPeerID, targetPeerID := meteredFixture(t, d)

	tx, err := d.Begin() // takes the write lock and holds it
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	start := time.Now()
	m.meterTransit(fromPeerID, targetPeerID, chatTransitMeter())
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("meterTransit blocked %v on a held write lock — the pair must go to the "+
			"recorder, not a synchronous insert (busy_timeout is 5 s) (#194)", el)
	}
}

// The pump-level proof the ticket asked for: with the write lock held, the
// transit pump still forwards ResEnd to the requester instead of parking on a
// synchronous metering insert. On the pre-#194 code the pump ran
// InsertUsagePair before from.Send, so the requester's stream sat open for the
// whole lock wait; here the pair goes to the recorder and ResEnd reaches the
// requester while the lock is still held.
func TestTransitPumpForwardsResEndUnderHeldLock(t *testing.T) {
	d := scanDB(t)
	m, rec, fromPeerID, targetPeerID := meteredFixture(t, d)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := NewHub(d, Options{Log: log.New(io.Discard, "", 0)}, "hub", "v")
	tws, _ := wsPair(t)
	target := NewConn(tws, hardenOpts())
	go target.Serve(ctx)
	hub.register(&entry{conn: target, info: PeerInfo{PeerID: targetPeerID}})
	rws, rclient := wsPair(t)
	from := NewConn(rws, hardenOpts())
	go from.Serve(ctx)
	hub.register(&entry{conn: from, info: PeerInfo{PeerID: fromPeerID}})
	m.hub = hub
	m.served = map[string]context.CancelFunc{}
	m.transit = map[string]*transitRoute{}

	_, release, err := hub.OpenRequest(targetPeerID, "r1")
	if err != nil {
		t.Fatal(err)
	}
	m.registerTransit("r1", targetPeerID)
	req := &Req{T: TReq, ID: "r1", TargetPeer: targetPeerID,
		Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)}
	ch := make(chan Frame, 4)
	ch <- &ResBody{T: TResBody, ID: "r1", Data: []byte(`{"usage":{"prompt_tokens":5,"completion_tokens":2}}`)}
	ch <- &ResEnd{T: TResEnd, ID: "r1"}

	tx, err := d.Begin() // hold the write lock the whole way
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	go m.pumpTransit(from, fromPeerID, req, ch, nil, nil, chatTransitMeter(), release)

	deadline := time.Now().Add(2 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("pump never forwarded ResEnd while the write lock was held — metering " +
				"blocked the requester's stream (#194)")
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_, data, rerr := rclient.Read(rctx)
		rcancel()
		if rerr != nil {
			continue
		}
		f, derr := Decode(data)
		if derr != nil {
			continue
		}
		if _, ok := f.(*ResEnd); ok {
			return // forwarded before the lock cleared
		}
	}
	_ = rec // recorder drained by the fixture's cleanup
}
