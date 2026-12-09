// #232 end-to-end: a peering handshake whose frame carries NO fed_name must
// not blank the partner identity already stored on the link row.
//
// Why this is an INTERNAL rig with a hand-built client instead of two relays
// (the newPeerPair shape): our own stack cannot EMIT an empty wire FedName —
// the save door refuses an unnamed hub (#90) and NewManager normalizes an
// empty InstanceName to the hostname (manager.go), so ownFedName() always
// has something to send. The empty-FedName handshake is real but EXTERNAL:
// the field is `omitempty` on the wire (frames.go) and a peer_hello without
// it decodes cleanly — TestPeerHelloFrameRoundTrip pins that legal shape —
// so any conforming-but-silent partner produces exactly this frame. The rig
// below therefore drives the REAL listener (ServePeerLink → proof verify →
// SanitizeVersion seam → publishPeerChannel → TouchPeerLink) with a client
// that speaks the real protocol: real TLS session binding, real
// proof-of-possession minted from the token this side issued, real frames.
// The identity strings ride OUTSIDE the proof (it verifies the token, not
// the names) — which is precisely why the frame's fed_name is unauthenticated
// data the store seam must absorb.
package fed

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/store"
)

func TestPeerHelloWithoutFedNameKeepsStoredPartner(t *testing.T) {
	d := scanDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	// The listener link carries a swapped-in partner token: the bootstrap
	// state (empty) is refused pre-stamp, and the path under test must be
	// the one that actually reaches the identity write.
	link, tokA, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(d, &Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour,
		HelloTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
		InstanceName: "relay-a", Version: "test"})
	defer mgr.Close()
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /federation/v1/peer-connect", mgr.ServePeerLink)
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// handshake runs one full listener-side dialogue as a conforming partner
	// and returns the ack plus the (caller-closed) channel. fedName/version
	// are reported as given; an empty fedName makes the field ride omitempty
	// and be ABSENT from the wire.
	handshake := func(fedName, version string) (*PeerHelloAck, *websocket.Conn) {
		t.Helper()
		ws, resp, err := websocket.Dial(ctx, srv.URL+"/federation/v1/peer-connect",
			&websocket.DialOptions{HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		bind, err := sessionBinding(resp.TLS)
		if err != nil {
			ws.CloseNow()
			t.Fatal(err)
		}
		nonce, err := newPeerNonce()
		if err != nil {
			ws.CloseNow()
			t.Fatal(err)
		}
		data, err := Encode(&PeerHello{T: TPeerHello, Proto: Protocol,
			Name: "ghost-box", Version: version, FedName: fedName,
			Nonce: nonce, Proof: peerProofMAC(peerProofKey(tokA), bind, nonce)})
		if err != nil {
			ws.CloseNow()
			t.Fatal(err)
		}
		if err := ws.Write(ctx, websocket.MessageText, data); err != nil {
			ws.CloseNow()
			t.Fatal(err)
		}
		_, raw, err := ws.Read(ctx)
		if err != nil {
			ws.CloseNow()
			t.Fatalf("peer_hello_ack: %v", err)
		}
		f, err := Decode(raw)
		if err != nil {
			ws.CloseNow()
			t.Fatal(err)
		}
		ack, ok := f.(*PeerHelloAck)
		if !ok {
			ws.CloseNow()
			t.Fatalf("first frame is not peer_hello_ack: %T", f)
		}
		return ack, ws
	}
	waitRow := func(what string, cond func(*store.PeerLink) bool) *store.PeerLink {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		var lastErr error
		for {
			l, err := store.PeerLinkByID(context.Background(), d, link.ID)
			lastErr = err
			if err == nil && cond(l) {
				return l
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s (last err=%v)", what, lastErr)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// Handshake 1 — named: the row lands holding the partner's identity.
	ack1, ws1 := handshake("peer-one", "v9-test")
	if ack1.FedName != "relay-a" {
		t.Fatalf("ack fed_name = %q, want relay-a (the listener's own identity)", ack1.FedName)
	}
	waitRow("named handshake stamped", func(l *store.PeerLink) bool {
		return l.State == store.PeerLinkConnected && l.PartnerName == "peer-one" && l.Version == "v9-test"
	})
	ws1.CloseNow()

	// Handshake 2 — the partner's federation name is GONE: the frame omits
	// fed_name entirely (and reports no version). Landing is detected on the
	// LIVE registry, which carries the wire truth (sanitized "", whatever the
	// row chooses to preserve): setPeerLinkConn publishes AFTER the identity
	// stamp in the same goroutine, so seeing it means the stamp has landed.
	// ws2 stays open until the assertions are read — its own teardown would
	// flip the registry back and mask the landing.
	ack2, ws2 := handshake("", "")
	defer ws2.CloseNow()
	if ack2.FedName != "relay-a" {
		t.Fatalf("anonymous handshake ack fed_name = %q, want relay-a", ack2.FedName)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		online, pname, _ := mgr.PeerLinkStatus(link.ID)
		if online && pname == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fed_name-less handshake never landed in the live registry")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// THE PIN (#232): the identity-less handshake preserved the stored row.
	// (state==connected is re-confirmed: the first channel's teardown may
	// still be unwinding behind the second channel's publish.)
	final := waitRow("anonymous handshake settled", func(l *store.PeerLink) bool {
		return l.State == store.PeerLinkConnected
	})
	if final.PartnerName != "peer-one" {
		t.Errorf("partner_name = %q after a fed_name-less handshake, want it PRESERVED as %q (#232 — the slug namespace moves otherwise)", final.PartnerName, "peer-one")
	}
	if final.Version != "v9-test" {
		t.Errorf("version = %q after a version-less handshake, want it PRESERVED as %q (#232)", final.Version, "v9-test")
	}
}
