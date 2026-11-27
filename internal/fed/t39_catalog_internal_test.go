// Ticket #39 review: the hub push snapshot (hubPushData) must not lose
// attribution for an origin whose catalog lands between the snapshot and a
// destination's relay loop — pushHubCatalog re-reads cc.others per
// destination, so a mid-push arrival must be lazy-filled, not relayed
// ownerless.
package fed

import (
	"context"
	"io"
	"log"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/store"
)

func TestPushHubCatalogFillsMidPushOrigin(t *testing.T) {
	d := t39DB(t)
	owner, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	peerA, _, err := store.CreatePeer(d, "peerA", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	// peers.owner_user_id is NOT NULL + FK: the destination needs a real
	// owner row too.
	bob, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	peerB, _, err := store.CreatePeer(d, "peerB", bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer mgr.Close()

	// Live channel for the destination (registered directly: the test
	// drives pushHubCatalog itself, no handshake needed).
	ws, client := wsPair(t)
	client.SetReadLimit(ReadLimit)
	conn := NewConn(ws, Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	go conn.Serve(context.Background())
	defer conn.Close(websocket.StatusNormalClosure, "done")
	mgr.hub.register(&entry{conn: conn, info: PeerInfo{PeerID: peerB.ID, Name: "peerB"}})

	// The snapshot runs BEFORE peer A's catalog exists...
	pre := mgr.cats.hubPushData()
	if _, ok := pre.owners[peerA.ID]; ok {
		t.Fatal("snapshot unexpectedly contains peerA")
	}
	// ...and lands mid-push: others() will now include it, the snapshot
	// does not. The old hoist relayed it ownerless until the next push.
	mgr.cats.set(peerA.ID, []CatalogModel{{Name: "m1"}})
	mgr.cats.pushHubCatalog(peerB.ID, pre)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, data, err := client.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Decode(data)
	if err != nil {
		t.Fatalf("frame %s: %v", data, err)
	}
	cat, ok := f.(*Catalog)
	if !ok || cat.Origin != peerA.ID || len(cat.Models) != 1 {
		t.Fatalf("first frame = %v, want relayed catalog for origin %d", f, peerA.ID)
	}
	if cat.Models[0].Owner != "alice" {
		t.Fatalf("mid-push origin relayed ownerless: Owner=%q, want %q "+
			"(snapshot miss — the hoisted read set never saw this origin)",
			cat.Models[0].Owner, "alice")
	}
}
