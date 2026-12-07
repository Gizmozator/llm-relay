// Ticket #169 — the hub's relay must pass the origin's model identity
// through VERBATIM: model_uid is the origin's UUID, not the hub's (unlike
// Owner, which the hub restamps with the advertising peer's owner name and
// the spoke clears to avoid leaking usernames — a UUID is not a username).
// And the spoke's own frame builder must keep it while clearing Owner.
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

// TestRelayPassesModelUIDVerbatim: a relayed catalog frame (hub → another
// spoke) carries the ORIGIN's UUID untouched — the hub restamps Owner and
// GlobalName but never the identity (design test plan item 2).
func TestRelayPassesModelUIDVerbatim(t *testing.T) {
	d := t39DB(t)
	alice, err := store.CreateUser(d, "alice", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	peerA, _, err := store.CreatePeer(d, "peerA", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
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

	ws, client := wsPair(t)
	client.SetReadLimit(ReadLimit)
	conn := NewConn(ws, Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	go conn.Serve(context.Background())
	defer conn.Close(websocket.StatusNormalClosure, "done")
	mgr.hub.register(&entry{conn: conn, info: PeerInfo{PeerID: peerB.ID, Name: "peerB"}})

	// A's catalog as the hub remembers it (the relay source): the entry
	// carries the ORIGIN's UUID. No materialized row exists for it — a
	// frame that raced materialization relays as today.
	mgr.cats.set(peerA.ID, []CatalogModel{
		{Name: "m-a", ModelUID: "uid-origin-a"},
	})
	pre := mgr.cats.hubPushData()
	if !pre.adminOK {
		t.Fatal("admin flags read failed on a healthy db")
	}
	if !mgr.cats.pushHubCatalog(peerB.ID, pre) {
		t.Fatal("push failed")
	}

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
	if !ok || cat.Origin != peerA.ID {
		t.Fatalf("first frame = %v, want relay catalog for origin %d", f, peerA.ID)
	}
	if len(cat.Models) != 1 {
		t.Fatalf("relayed %d models, want 1", len(cat.Models))
	}
	if got := cat.Models[0].ModelUID; got != "uid-origin-a" {
		t.Errorf("relayed ModelUID = %q, want the origin's %q verbatim — "+
			"the hub must not restamp or drop the identity (#169)", got, "uid-origin-a")
	}
	// The Owner restamp still happens (the identity pass-through must not
	// have disturbed the attribution the relay exists for).
	if cat.Models[0].Owner != "alice" {
		t.Errorf("relayed Owner = %q, want alice (the relay restamp must survive)", cat.Models[0].Owner)
	}
}

// TestSpokeFrameKeepsModelUID: the spoke's own frame builder clears Owner
// (local usernames never leave the box) but keeps the identity — a UUID is
// not a username, and the hub needs it to tie the row back.
func TestSpokeFrameKeepsModelUID(t *testing.T) {
	d := t39DB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer mgr.Close()

	frame := mgr.cats.spokeFrame([]store.CatalogShareableModel{
		{Name: "m-a", UpstreamModel: "up", ModelUID: "uid-origin-a"},
	})
	if len(frame) != 1 {
		t.Fatalf("spokeFrame built %d entries, want 1", len(frame))
	}
	if frame[0].Owner != "" {
		t.Errorf("spoke frame Owner = %q, want cleared (usernames never leave)", frame[0].Owner)
	}
	if frame[0].ModelUID != "uid-origin-a" {
		t.Errorf("spoke frame ModelUID = %q, want the origin's UUID kept", frame[0].ModelUID)
	}
}
