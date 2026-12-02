// Ticket #116 — the hub admin's flags on borrowed rows must actually steer
// the federation: the relay frame a hub sends to a spoke carries only what
// the admin shares to THAT spoke (enabled AND fed_visibility admitting the
// destination), and the transit forward gate refuses a request for a row
// withheld from the requesting peer. Both read the store's single verdict
// (fedBorrowVisible); these tests prove the frames and the wire answers
// agree with it.
package fed

import (
	"context"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/store"
)

// t116Setup: provider peer A (the origin), destination peer B, and a
// manager whose catalog cache carries A's frame.
func TestRelayFrameDropsWithheldRows(t *testing.T) {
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
	carl, err := store.CreateUser(d, "carl", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	peerC, _, err := store.CreatePeer(d, "peerC", carl.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Materialized rows on A's backend, one per admin state.
	be, err := store.CreateBackend(d, store.PeerBackendURL(peerA.ID), store.PeerBackendURL(peerA.ID), "")
	if err != nil {
		t.Fatal(err)
	}
	seed := func(name, wire string, enabled int, vis string, allowB, allowC bool) {
		t.Helper()
		m, err := store.CreateModel(d, be.ID, "up-"+name, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE models SET enabled=?, fed_visibility=?,
			fed_wire_name=? WHERE id=?`, enabled, vis, wire, m.ID); err != nil {
			t.Fatal(err)
		}
		for _, p := range []struct {
			id int64
			on bool
		}{{peerB.ID, allowB}, {peerC.ID, allowC}} {
			if p.on {
				if _, err := d.Exec(`INSERT INTO fed_peer_allowlist(model_id, peer_id) VALUES(?,?)`,
					m.ID, p.id); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	seed("m-all", "", 1, "all", false, false)
	seed("m-off", "", 1, "off", false, false)
	seed("m-dis", "", 0, "all", false, false)
	seed("m-alin", "", 1, "allowlist", true, false)
	seed("m-alout", "", 1, "allowlist", false, true)
	// Wire-named row: the frame entry carries the provider's wire name; the
	// filter must resolve it to the canonical row (here withheld 'off').
	seed("peerA/alice/wire", "wire", 1, "off", false, false)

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

	// A's catalog as the hub remembers it (the relay source). "m-race" has
	// NO materialized row: a frame that raced materialization relays.
	mgr.cats.set(peerA.ID, []CatalogModel{
		{Name: "m-all"}, {Name: "m-off"}, {Name: "m-dis"},
		{Name: "m-alin"}, {Name: "m-alout"}, {Name: "wire"}, {Name: "m-race"},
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
	got := map[string]bool{}
	for _, mdl := range cat.Models {
		got[mdl.Name] = true
	}
	want := map[string]bool{"m-all": true, "m-alin": true, "m-race": true}
	for name := range want {
		if !got[name] {
			t.Errorf("relayed frame dropped %q (admin shares it to peerB): %v", name, names(cat))
		}
	}
	for _, withheld := range []string{"m-off", "m-dis", "m-alout", "wire"} {
		if got[withheld] {
			t.Errorf("relayed frame leaked %q to peerB: %v", withheld, names(cat))
		}
	}
}

func names(c *Catalog) []string {
	out := []string{}
	for _, m := range c.Models {
		out = append(out, m.Name)
	}
	return out
}

// The transit forward gate: a spoke asking the hub to forward toward the
// provider of a withheld row is refused with the serve-gate phrasing; a
// shared row rides through to the (absent) target as before.
func TestTransitRefusesWithheldRow(t *testing.T) {
	d := t39DB(t)
	req1 := func(t *testing.T, body string) string {
		t.Helper()
		buf := &syncBuf{}
		hub := NewHub(d, Options{Log: log.New(buf, "", 0)}, "hub", "v")
		ws, client := wsPair(t)
		client.SetReadLimit(ReadLimit)
		from := NewConn(ws, hardenOpts())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go from.Serve(ctx)
		hub.register(&entry{conn: from, info: PeerInfo{PeerID: 9}})
		m := &Manager{db: d, hub: hub, opts: Options{Log: log.New(buf, "", 0)},
			served: map[string]context.CancelFunc{}, transit: map[string]*transitRoute{}}
		m.transitFrame(9, 1, &Req{T: TReq, ID: "r1", TargetPeer: 7,
			Path: "/v1/chat/completions", Body: []byte(body)})
		rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer rcancel()
		_, data, err := client.Read(rctx)
		if err != nil {
			t.Fatalf("read answer: %v", err)
		}
		f, err := Decode(data)
		if err != nil {
			t.Fatalf("decode %s: %v", data, err)
		}
		end, ok := f.(*ResEnd)
		if !ok {
			t.Fatalf("answer = %v, want ResEnd", f)
		}
		if m.takeTransit("r1") != nil {
			t.Error("transit route left behind")
		}
		return end.Error
	}

	// A withheld row (fed_visibility 'off') on a borrowed backend.
	owner, err := store.CreateUser(d, "prov", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	prov, _, err := store.CreatePeer(d, "prov", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	be, err := store.CreateBackend(d, store.PeerBackendURL(prov.ID), store.PeerBackendURL(prov.ID), "")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name, wire string, enabled int, vis string) {
		t.Helper()
		m, err := store.CreateModel(d, be.ID, "up-"+name, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE models SET enabled=?, fed_visibility=?, fed_wire_name=? WHERE id=?`,
			enabled, vis, wire, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	mk("peerP/prov/secret", "secwire", 1, "off")
	mk("peerP/prov/gone", "gone", 0, "all") // disabled: still FOUND + withheld
	mk("peerP/prov/open", "open", 1, "all")

	if msg := req1(t, `{"model":"peerP/prov/secret"}`); !strings.Contains(msg, "not shared with this peer") {
		t.Errorf("withheld row answer = %q, want the not-shared refusal", msg)
	}
	// The provider's wire name resolves to the same row.
	if msg := req1(t, `{"model":"secwire"}`); !strings.Contains(msg, "not shared") {
		t.Errorf("wire-name answer = %q", msg)
	}
	// A DISABLED borrowed row must not ride through on its wire name either.
	if msg := req1(t, `{"model":"gone"}`); !strings.Contains(msg, "not shared with this peer") {
		t.Errorf("disabled row answer = %q, want the not-shared refusal", msg)
	}
	// A shared row passes the gate: the refusal (if any) is the missing
	// target, never the share phrase.
	if msg := req1(t, `{"model":"open"}`); strings.Contains(msg, "not shared") {
		t.Errorf("shared row refused by the gate: %q", msg)
	}
	// An unparseable body names no model: it rides through (the target's own
	// 400/404 stays honest — same fail-open as the wire rewrite).
	if msg := req1(t, `not-json`); strings.Contains(msg, "not shared") {
		t.Errorf("unparseable body refused by the gate: %q", msg)
	}
}

// N1 (review #116), two halves: the hoisted admin-flag read must fail CLOSED
// end to end. Half one: a failed read marks adminOK=false and nothing else.
// Half two: with adminOK=false, pushHubCatalog must skip every relay frame —
// relaying unfiltered could leak a withheld row — while the hub's own frame
// still goes out, and the push reports failure so the debounce re-arm heals.
// The healthy path is pinned by TestRelayFrameDropsWithheldRows; these pin
// the failure branch that survived the builder's mutation round.
func TestRelayHoistFailureFlags(t *testing.T) {
	d := t39DB(t)
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	defer mgr.Close()
	// Break ONLY the hoisted admin read: fed_peer_allowlist is read by
	// nothing else inside hubPushData itself.
	if _, err := d.Exec(`DROP TABLE fed_peer_allowlist`); err != nil {
		t.Fatal(err)
	}
	pre := mgr.cats.hubPushData()
	if pre.adminOK {
		t.Fatal("adminOK true with the admin read's table gone")
	}
	if !pre.groupsOK {
		t.Fatal("the groups read must be unaffected by the admin failure")
	}
}

func TestRelayHoistFailureSkipsRelayFrames(t *testing.T) {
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
	// A live relay source: without the skip, a frame for THIS origin would
	// go out (m-any has no materialized row, so no flag could withhold it).
	mgr.cats.set(peerA.ID, []CatalogModel{{Name: "m-any"}})

	pre := mgr.cats.hubPushData()
	if !pre.adminOK {
		t.Fatal("healthy db must read admin flags")
	}
	pre.adminOK = false // the state half one proves a failed read produces
	if mgr.cats.pushHubCatalog(peerB.ID, pre) {
		t.Fatal("push reported success despite the failed admin read")
	}
	// The hub's own frame must still arrive, and NO frame may carry peerA's
	// origin (relay frames lead when sent, so the first frame is the test).
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, data, err := client.Read(ctx)
	if err != nil {
		t.Fatalf("own frame never arrived: %v", err)
	}
	f, err := Decode(data)
	if err != nil {
		t.Fatalf("frame %s: %v", data, err)
	}
	if cat, isCat := f.(*Catalog); isCat && cat.Origin == peerA.ID {
		t.Fatalf("relay frame pushed despite the failed admin read: %v", names(cat))
	}
}
