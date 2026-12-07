// Ticket #165, the transit half: a spoke→spoke request that this hub routes is
// metered as a pair (fed.meterTransit), and the served leg is the CREDIT leg —
// the consumed leg is this box's primary leg and already carries the busy
// window. If the served leg is not stamped, the hub's utilization of a transit
// model reads 2× what the serving spoke reads.
//
// The pair must also stay byte-identical on the fields the busy reconstruction
// reads (ts, model_id, latency_ms): the two legs differ in WHO the ledger
// credits, never in WHEN the box was busy.
package fed

import (
	"database/sql"
	"io"
	"log"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// fedLeg is one row of a metered pair, with exactly the fields the busy
// reconstruction reads plus the #165 stamp and the #169 identity stamp.
type fedLeg struct {
	dir      string
	credit   int
	ts       string
	modelID  int64
	latency  int64
	peer     int64
	link     int64
	modelUID string
}

// runTransit meters one spoke→spoke request through meterTransit over a real
// hub db and returns the two rows it wrote, in insertion order, plus the
// identity the served model was born with (#169).
func runTransit(t *testing.T) ([]fedLeg, string) {
	t.Helper()
	d := scanDB(t)
	fromU, err := store.CreateUser(d, "origin", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	toU, err := store.CreateUser(d, "host", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	fromPeer, _, err := store.CreatePeer(d, "spokeA", fromU.ID)
	if err != nil {
		t.Fatal(err)
	}
	targetPeer, _, err := store.CreatePeer(d, "spokeB", toU.ID)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := store.EnsureSyntheticBackend(d, "peer 7", store.PeerBackendURL(targetPeer.ID))
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, sb.ID, "up-m", "m")
	if err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{db: d, opts: Options{Log: log.New(io.Discard, "", 0)}}
	mt := &transitMeter{start: time.Now().Add(-2 * time.Second), path: "/v1/chat/completions",
		reqBody: []byte(`{"model":"m"}`)}
	mt.feed([]byte(`{"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	mgr.meterTransit(fromPeer.ID, targetPeer.ID, mt)
	return readLegs(t, d), m.ModelUID
}

func readLegs(t *testing.T, d *sql.DB) []fedLeg {
	t.Helper()
	rows, err := d.Query(`SELECT fed_direction, fed_credit, ts, model_id, latency_ms,
			COALESCE(fed_peer_id,0), COALESCE(fed_link_id,0), COALESCE(model_uid,'') FROM usage_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var legs []fedLeg
	for rows.Next() {
		var l fedLeg
		if err := rows.Scan(&l.dir, &l.credit, &l.ts, &l.modelID, &l.latency, &l.peer, &l.link, &l.modelUID); err != nil {
			t.Fatal(err)
		}
		legs = append(legs, l)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(legs) != 2 {
		t.Fatalf("meterTransit wrote %d rows, want the consumed+served pair", len(legs))
	}
	return legs
}

// The transit pair contributes ONE busy window: the consumed leg carries it,
// the served (credit) leg is stamped so it does not add a second one.
func TestMeterTransitStampsCreditLeg(t *testing.T) {
	legs, _ := runTransit(t)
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
	if served.credit != 1 {
		t.Error("the transit served leg is unstamped: the hub would count this request's busy " +
			"window twice (#165)")
	}
	if consumed.credit != 0 {
		t.Error("the consumed leg is the primary leg — stamping it would drop the window entirely")
	}
	// The legs must stay byte-identical where the busy math and the ledger's
	// reconciliation read them (#146): stamping is an extra field, never a
	// divergence of a shared one.
	if served.ts != consumed.ts || served.modelID != consumed.modelID || served.latency != consumed.latency {
		t.Errorf("legs diverged: consumed(ts=%s model=%d lat=%d) served(ts=%s model=%d lat=%d) — "+
			"the pair must stay byte-identical on ts/model_id/latency_ms (#146)",
			consumed.ts, consumed.modelID, consumed.latency, served.ts, served.modelID, served.latency)
	}
	// Both legs name the hosting peer (the uniform convention fedperf reads).
	if served.peer == 0 || consumed.peer != served.peer {
		t.Errorf("peer stamps = consumed %d served %d, want both naming the host", consumed.peer, served.peer)
	}
}

// TestMeterTransitStampsModelUID (#169): meterTransit stamps the resolved
// model's identity onto BOTH legs of the transit pair, so a usage row written
// for transit traffic re-attributes to the model after a row death. The pair
// is two struct copies of one base event, so one stamp covers both legs.
func TestMeterTransitStampsModelUID(t *testing.T) {
	legs, uid := runTransit(t)
	if uid == "" {
		t.Fatal("the served model was created without an identity (#169)")
	}
	for _, l := range legs {
		if l.modelUID != uid {
			t.Errorf("the %s leg stamped model_uid=%q, want the model's identity %q — "+
				"meterTransit must stamp usage_log.model_uid (#169)", l.dir, l.modelUID, uid)
		}
	}
}
