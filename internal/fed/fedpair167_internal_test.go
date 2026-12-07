// Ticket #167, the transit half: meterTransit and meterTransitLink write their
// double entry as ONE transaction. The pin: when the consumed (primary) leg
// fails, the stamped credit leg must NOT survive — the old two-insert shape
// left it alone, and busyBuckets (fed_credit = 0 only) then read the request
// as ZERO busy windows for a real occupation. The failure is injected with a
// trigger that aborts the consumed leg; the assertion is on the PAIR (zero
// rows), not just the busy count.
package fed

import (
	"database/sql"
	"io"
	"log"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// transitFixture is the hub-side state the transit meters need: an origin
// peer with an owner and a target peer with an owner. The caller hangs the
// materialized model on the right backend (peer or link) itself.
func transitFixture(t *testing.T, d *sql.DB) (fromPeerID, targetPeerID int64) {
	t.Helper()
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
	return fromPeer.ID, targetPeer.ID
}

// linkModel hangs the model meterTransitLink resolves on the link's backend.
func linkModel(t *testing.T, d *sql.DB, linkID int64) {
	t.Helper()
	sb, err := store.EnsureSyntheticBackend(d, "link", store.PeerBackendURLLink(linkID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, sb.ID, "up-m", "m"); err != nil {
		t.Fatal(err)
	}
}

func countUsage(t *testing.T, d *sql.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM usage_log`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func abortConsumed(t *testing.T, d *sql.DB) {
	t.Helper()
	if _, err := d.Exec(`CREATE TRIGGER fail_consumed BEFORE INSERT ON usage_log
		WHEN NEW.fed_direction = 'consumed'
		BEGIN SELECT RAISE(ABORT, 'injected consumed-leg failure (#167 test)'); END`); err != nil {
		t.Fatal(err)
	}
}

// meterTransit: a failed consumed leg rolls the whole pair back — no orphan
// stamped credit leg.
func TestMeterTransitPairIsAtomic(t *testing.T) {
	d := scanDB(t)
	fromPeerID, targetPeerID := transitFixture(t, d)
	sb, err := store.EnsureSyntheticBackend(d, "target", store.PeerBackendURL(targetPeerID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, sb.ID, "up-m", "m"); err != nil {
		t.Fatal(err)
	}
	abortConsumed(t, d)

	m := &Manager{db: d, opts: Options{Log: log.New(io.Discard, "", 0)}}
	mt := &transitMeter{start: time.Now().Add(-2 * time.Second), path: "/v1/chat/completions",
		reqBody: []byte(`{"model":"m"}`)}
	mt.feed([]byte(`{"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	m.meterTransit(fromPeerID, targetPeerID, mt)

	if n := countUsage(t, d); n != 0 {
		t.Errorf("meterTransit left %d rows after the consumed leg failed, want 0 — a stamped "+
			"credit leg survived without its primary and the busy math reads the request as "+
			"zero windows (#167)", n)
	}
}

// meterTransitLink: same rule on the peering path.
func TestMeterTransitLinkPairIsAtomic(t *testing.T) {
	d := scanDB(t)
	fromPeerID, _ := transitFixture(t, d)
	linkModel(t, d, 7)
	abortConsumed(t, d)

	m := &Manager{db: d, opts: Options{Log: log.New(io.Discard, "", 0)}}
	mt := &transitMeter{start: time.Now().Add(-2 * time.Second), path: "/v1/chat/completions",
		reqBody: []byte(`{"model":"m"}`)}
	mt.feed([]byte(`{"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	m.meterTransitLink(fromPeerID, 7, mt)

	if n := countUsage(t, d); n != 0 {
		t.Errorf("meterTransitLink left %d rows after the consumed leg failed, want 0 — a "+
			"stamped credit leg survived without its primary (#167)", n)
	}
}

// The normal case still writes the full pair (the #165 stamping is intact):
// both legs land, the served leg stamped.
func TestMeterTransitPairLandsBothLegs(t *testing.T) {
	d := scanDB(t)
	fromPeerID, targetPeerID := transitFixture(t, d)
	sb, err := store.EnsureSyntheticBackend(d, "target", store.PeerBackendURL(targetPeerID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, sb.ID, "up-m", "m"); err != nil {
		t.Fatal(err)
	}

	m := &Manager{db: d, opts: Options{Log: log.New(io.Discard, "", 0)}}
	mt := &transitMeter{start: time.Now().Add(-2 * time.Second), path: "/v1/chat/completions",
		reqBody: []byte(`{"model":"m"}`)}
	mt.feed([]byte(`{"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	m.meterTransit(fromPeerID, targetPeerID, mt)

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
