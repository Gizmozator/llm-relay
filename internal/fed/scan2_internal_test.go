// Internal (package fed) regression tests for the scan-2 Go fix batch:
// the abandoned-transit-consumer grace arm in routeInflight (#32) and the
// degraded-catalog-frame prune guard in applyModels (#44).
package fed

import (
	"database/sql"
	"io"
	"log"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/store"
)

// [32] A transit pump that exits (requester died → deferred release) while
// the hub's read pump is parked on that request's FULL frame channel must
// not take the SHARED channel down: the grace wait needs a consumer-gone
// arm. Without it the parked delivery waits the whole PongTimeout and then
// Closes the healthy hub↔target channel, killing every unrelated stream on
// it. PongTimeout is set far beyond the test bound: with the bug the Close
// lands after it and the delivery never returns in time.
func TestRouteInflightConsumerGoneKeepsChannel(t *testing.T) {
	ws, _ := wsPair(t)
	conn := NewConn(ws, Options{
		Log:          log.New(io.Discard, "", 0),
		PingInterval: time.Hour,
		PongTimeout:  5 * time.Second,
	})
	defer conn.Close(websocket.StatusNormalClosure, "done")

	_, release, err := conn.OpenRequest("r1")
	if err != nil {
		t.Fatal(err)
	}
	// Fill the per-request buffer through the registry entry (in-package):
	// nobody reads it, so the next delivery parks in the grace wait.
	conn.mu.Lock()
	route := conn.inflight["r1"]
	conn.mu.Unlock()
	for i := 0; i < cap(route.ch); i++ {
		route.ch <- &ResBody{T: TResBody, ID: "r1"}
	}
	parked := make(chan bool, 1)
	go func() {
		parked <- conn.routeInflight("r1", "res_body",
			[]byte(`{"t":"res_body","id":"r1","data":"eA=="}`))
	}()
	time.Sleep(250 * time.Millisecond) // let the delivery park in the grace wait
	release()                          // the consumer abandons the stream
	select {
	case ok := <-parked:
		if !ok {
			t.Fatal("routeInflight lost the registration before the grace wait")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("routeInflight still parked after the consumer deregistered (grace has no gone arm)")
	}
	time.Sleep(200 * time.Millisecond)
	if conn.Closed() {
		t.Fatal("shared channel torn down for an abandoned consumer")
	}
}

// modelNamesOnBackend lists the model rows materialized on one backend.
func modelNamesOnBackend(t *testing.T, d *sql.DB, backendID int64) []string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM models WHERE backend_id=? ORDER BY name`, backendID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// [44] A hub-side catalog frame whose stamping degraded (transient store
// error → entries carry no GlobalName) must NOT be treated as
// authoritative: its plain names cannot name the rows already migrated to
// their canonical names. Before the fix the degraded frame upserted a
// duplicate plain row (alias/legacy empty → name-only match) and the prune
// then deleted the migrated namespaced row — or, when the plain name
// collided with a local model, deleted it outright. The stamping contract
// ("transient failures leave entries unstamped, the next frame migrates")
// requires the degraded frame to leave the rows alone.
func TestPeerBackendDegradedFrameKeepsMigratedRows(t *testing.T) {
	d := scanDB(t)
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := store.CreatePeer(d, "spoke1", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := &materializer{db: d, logf: func(string, ...any) {}}
	cat := &Catalog{Models: []CatalogModel{{Name: "gamma", UpstreamModel: "g"}}}

	// Healthy frame: the row lands under the canonical namespaced name
	// with the plain frame name kept as the alias.
	m.peerBackend(p.ID, "spoke1", cat)
	b, err := store.BackendByBaseURL(d, store.PeerBackendURL(p.ID))
	if err != nil {
		t.Fatal(err)
	}
	if got := modelNamesOnBackend(t, d, b.ID); len(got) != 1 || got[0] != "hub/alice/gamma" {
		t.Fatalf("healthy frame rows = %v, want [hub/alice/gamma]", got)
	}

	// A local public model now claims the plain name: a degraded frame
	// that names rows by the plain name would collide, skip, and (with the
	// prune) delete the migrated row outright. Direct insert: the store's
	// AddModels alias guard would (rightly) refuse the colliding name.
	lb, err := store.CreateBackend(d, "local", "https://local.example", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO models(backend_id, upstream_model, name) VALUES(?,?,?)`,
		lb.ID, "lg", "gamma"); err != nil {
		t.Fatal(err)
	}

	// Degrade stamping: HubOwnSlug reads the settings table; dropping it
	// makes every stampGlobal call fail exactly like a transient DB error.
	if _, err := d.Exec(`DROP TABLE settings`); err != nil {
		t.Fatal(err)
	}
	m.peerBackend(p.ID, "spoke1", cat)

	if got := modelNamesOnBackend(t, d, b.ID); len(got) != 1 || got[0] != "hub/alice/gamma" {
		t.Fatalf("degraded frame must leave the migrated row alone, got %v", got)
	}
}
