// Internal (package fed) regression tests for the scan-2 Go fix batch:
// the abandoned-transit-consumer grace arm in routeInflight (#32) and the
// degraded-catalog-frame prune guard in applyModels (#44).
package fed

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/db"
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

// [39] When the name-free check itself fails, the candidate is UNVERIFIED:
// the uniquify loop must not hand it out (two entries of one frame would
// share one GlobalName and the second upsert would silently overwrite the
// first's row). The entry is dropped for this frame — the degraded prune
// keeps its existing row and the next frame retries. Dropping model_groups
// fails FedNameTaken exactly like a transient DB error.
func TestStampGlobalNameCheckFailureDropsEntry(t *testing.T) {
	d := scanDB(t)
	u, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := store.CreatePeer(d, "spoke1", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DROP TABLE model_groups`); err != nil {
		t.Fatal(err)
	}
	m := &materializer{db: d, logf: func(string, ...any) {}}
	out, ok := m.stampGlobal(42, p.ID, []CatalogModel{
		{Name: "gamma", UpstreamModel: "g1"},
		{Name: "gamma", UpstreamModel: "g2"},
	})
	if ok {
		t.Fatal("a frame whose name-free check failed must report degraded")
	}
	if len(out) != 0 {
		t.Fatalf("unverified candidates must be dropped this frame, got %v", out)
	}
}

// [38] removePeer must serialize with materialization (the materializer
// mutex): a pump stalled inside peerBackend can re-create the peer://<id>
// backend after the delete cascaded it away — a permanent orphan whose
// names reserve the global namespace forever.
func TestRemovePeerSerializesWithMaterialization(t *testing.T) {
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
	m.peerBackend(p.ID, "spoke1", &Catalog{Models: []CatalogModel{{Name: "gamma"}}})

	m.mu.Lock()
	done := make(chan struct{})
	go func() {
		m.removePeer(p.ID)
		close(done)
	}()
	select {
	case <-done:
		m.mu.Unlock()
		t.Fatal("removePeer ran without the materializer lock")
	case <-time.After(100 * time.Millisecond):
	}
	m.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("removePeer never completed after the lock was released")
	}
	if _, err := store.BackendByBaseURL(d, store.PeerBackendURL(p.ID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("peer backend survived removePeer: %v", err)
	}
}

// [35] quiesceWait's 2s margin must cover the handler it waits for: a
// materialization statement is bounded by the DSN's busy_timeout (5s), so
// ONE contended write exceeds the whole margin — CloseAllAndWait declares a
// HEALTHY pump stuck, and Reload's PurgeSynthetic then races the
// materialization the quiesce was supposed to prove finished (resurrected
// rows under a transition marked done). Reproduction: a pump parked on a
// write whose lock is held ~3.8s — past the old 3s bound, inside the 5s
// busy_timeout.
func TestCloseAllAndWaitCoversBusyTimeout(t *testing.T) {
	dir := t.TempDir()
	d, err := db.Open(dir + "/q.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	d2, err := db.Open(dir + "/q.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	tx, err := d2.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO settings(key, value) VALUES('hold', '1')`); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(3800 * time.Millisecond)
		_ = tx.Rollback()
	}()

	var buf bytes.Buffer
	server, client := wsPair(t)
	h := NewHub(d, Options{Log: log.New(&buf, "", 0)}, "hub", "v")
	c := NewConn(server, Options{})
	inside := make(chan struct{})
	doneWrite := make(chan error, 1)
	c.On(TStatus, func(*Conn, Frame) {
		close(inside)
		_, err := d.Exec(`INSERT INTO settings(key, value) VALUES('pump', '1')`)
		doneWrite <- err
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Serve(ctx)
	h.mu.Lock()
	h.entries[7] = &entry{conn: c, info: PeerInfo{PeerID: 7}}
	h.mu.Unlock()
	data, err := Encode(&Status{T: TStatus, PeerID: 7})
	if err != nil {
		t.Fatal(err)
	}
	wctx, wcancel := context.WithTimeout(context.Background(), waitTimeout)
	defer wcancel()
	if err := client.Write(wctx, websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
	<-inside
	time.Sleep(150 * time.Millisecond) // the pump is now parked in the busy wait

	start := time.Now()
	h.CloseAllAndWait("test")
	if err := <-doneWrite; err != nil {
		t.Fatalf("pump write failed (lock release mistimed?): %v", err)
	}
	if el := time.Since(start); strings.Contains(buf.String(), "did not quiesce") {
		t.Fatalf("healthy pump (one contended write, waited %v) declared stuck:\n%s", el, buf.String())
	}
	select {
	case <-c.Done():
	default:
		t.Fatal("CloseAllAndWait returned while the pump was still materializing")
	}
}

// [ocr 9] connRemoved is the sibling teardown of removePeer and carries the
// identical orphan race: a spoke pump stalled between
// EnsureSyntheticBackend(HubBackendURL(connID)) and its upserts can
// re-create the hub://c<conn> row right after the delete — an orphan with
// no hub_connections row left to ever prune it. It must serialize with
// materialization on the same mutex.
func TestScan2ConnRemovedSerializesWithMaterialization(t *testing.T) {
	d := scanDB(t)
	m := &materializer{db: d, logf: func(string, ...any) {}}
	if _, err := store.EnsureSyntheticBackend(d, "federation: hub1", store.HubBackendURL(7)); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	done := make(chan struct{})
	go func() {
		m.connRemoved(7, "")
		close(done)
	}()
	select {
	case <-done:
		m.mu.Unlock()
		t.Fatal("connRemoved ran without the materializer lock")
	case <-time.After(100 * time.Millisecond):
	}
	m.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("connRemoved never completed after the lock was released")
	}
	if _, err := store.BackendByBaseURL(d, store.HubBackendURL(7)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("conn synthetic backend survived connRemoved: %v", err)
	}
}

// [ocr 8] A Cancel that lands while transitFrame is still in its DB reads
// must MARK the route (the target drops a Cancel for a request it has not
// seen yet — the post-send re-check re-forwards in order). Before the fix
// the route did not exist yet at that point and the cancel was dropped.
func TestScan2TransitCancelMarksRoute(t *testing.T) {
	hub := NewHub(nil, Options{}, "hub", "v")
	m := &Manager{hub: hub, served: map[string]context.CancelFunc{}, transit: map[string]*transitRoute{}}
	route := m.registerTransit("r1", 7)
	// Peer 7 is not connected: the forward fails and is ignored — what
	// matters is the flag the re-check after the Send reads.
	m.onCancel(&Cancel{T: TCancel, ID: "r1"})
	if !route.canceled.Load() {
		t.Fatal("onCancel did not mark the transit route canceled")
	}
	// Unknown ids stay dropped (no panic, no route).
	m.onCancel(&Cancel{T: TCancel, ID: "nope"})
}
