// #151: the hub echoes the hub-side identity a spoke's token maps to, so the
// spoke can recognise its own owner in a served row's fed_user stamp and keep
// that traffic out of its fairness ledger. The field is additive and optional,
// so these tests pin BOTH compatibility directions: a new spoke against an old
// hub (no field on the wire) and a new hub against an old spoke (an unknown
// field on the wire) must each behave exactly as before #151.
package fed_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

// TestHubHelloAckEchoesPeerOwner: the hub answers the handshake with the
// username its token maps to (peers.owner_user_id), and the wire shape stays
// readable by a pre-#151 spoke — the field rides alongside the old ones, so an
// old decoder with no member for it still parses the frame and the handshake
// completes exactly as it did before.
func TestHubHelloAckEchoesPeerOwner(t *testing.T) {
	e := newHubEnv(t, nil)
	e.setRole(t, store.FedRoleHub)
	c, err := wsDial(t, wsURL(e.srv), e.token, e.srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()

	ctx, cancel := context.WithTimeout(context.Background(), fedWaitTimeout)
	defer cancel()
	msg, _ := fed.Encode(&fed.Hello{T: fed.THello, Proto: fed.Protocol,
		Name: "test-spoke", Version: "testver"})
	if err := c.Write(ctx, websocket.MessageText, msg); err != nil {
		t.Fatal(err)
	}
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// The hub-side identity is on the wire, and it is the peer's OWNER — not
	// the peer's name, and not anything the spoke sent.
	var wire map[string]any
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("decode ack: %v", err)
	}
	if got, _ := wire["peer_owner"].(string); got != "alice" {
		t.Errorf("peer_owner = %v, want the peer owner username %q", wire["peer_owner"], "alice")
	}
	// A new spoke decoding the same frame sees the field too.
	f, err := fed.Decode(data)
	if err != nil {
		t.Fatalf("decode ack: %v", err)
	}
	ack, ok := f.(*fed.HelloAck)
	if !ok {
		t.Fatalf("first reply is %T, want hello_ack", f)
	}
	if ack.PeerOwner != "alice" {
		t.Errorf("decoded PeerOwner = %q, want alice", ack.PeerOwner)
	}

	// Old spoke (pre-#151 struct: no PeerOwner member) decoding a new hub's
	// ack: encoding/json ignores the unknown field, so the frame still parses
	// and every field the old spoke knows is intact.
	var oldSpoke struct {
		T       string `json:"t"`
		Proto   int    `json:"proto"`
		Name    string `json:"name"`
		Version string `json:"version"`
		FedName string `json:"fed_name"`
	}
	if err := json.Unmarshal(data, &oldSpoke); err != nil {
		t.Fatalf("old-spoke decode of a new hub's ack: %v", err)
	}
	if oldSpoke.T != fed.THelloAck || oldSpoke.Proto != fed.Protocol || oldSpoke.Name == "" {
		t.Errorf("old-spoke decode = %+v, want a complete pre-#151 ack", oldSpoke)
	}
	// The handshake completed: the hub registers the channel just after the
	// ack write, so give it the same convergence window every other hub test
	// uses rather than racing the write.
	deadline := time.Now().Add(fedWaitTimeout)
	for {
		if e.mgr.Hub().Online(e.peer.ID) {
			break
		}
		if time.Now().After(deadline) {
			t.Error("peer not registered after the #151 ack")
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestHubHelloAckOmitsEmptyPeerOwner: a hub with no owner name to echo sends
// the pre-#151 wire shape (the field is omitted, not sent empty), so an old
// spoke sees byte-for-byte what it used to see.
func TestHubHelloAckOmitsEmptyPeerOwner(t *testing.T) {
	data, err := fed.Encode(&fed.HelloAck{T: fed.THelloAck, Proto: fed.Protocol,
		Name: "hub-a", Version: "0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "peer_owner") {
		t.Errorf("an empty peer_owner must be omitted: %s", data)
	}
	data, err = fed.Encode(&fed.HelloAck{T: fed.THelloAck, Proto: fed.Protocol,
		Name: "hub-a", Version: "0.0.1", PeerOwner: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"peer_owner":"alice"`) {
		t.Errorf("peer_owner missing from the wire: %s", data)
	}
}

// spokeStub is a spoke dialing the stub hub, with its single (primary)
// connection row already created by the legacy settings path.
type spokeStub struct {
	mgr    *fed.Manager
	db     *sql.DB
	connID int64
}

func spokeAgainstStub(t *testing.T, stub *stubHub, srv *httptest.Server) *spokeStub {
	t.Helper()
	d := migratedDB(t)
	mgr := fed.NewManager(d, &fed.Options{
		Log:         log.New(io.Discard, "", 0),
		BackoffMin:  50 * time.Millisecond,
		BackoffMax:  200 * time.Millisecond,
		StableAfter: time.Hour,
	})
	t.Cleanup(mgr.Close)
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: srv.URL, HubToken: "fed-tok", HubPin: pinOf(srv),
	}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	connID, ok := store.PrimaryHubConnectionID(d)
	if !ok {
		t.Fatal("spoke settings created no hub connection row")
	}
	return &spokeStub{mgr: mgr, db: d, connID: connID}
}

// waitHubOwnerName polls the stored hub-side owner name until it equals want
// (the dialer writes it asynchronously after the handshake). "" means NULL.
func waitHubOwnerName(t *testing.T, s *spokeStub, want string) {
	t.Helper()
	deadline := time.Now().Add(fedWaitTimeout)
	for {
		got, err := store.HubConnectionOwnerName(s.db, s.connID)
		if err != nil {
			t.Fatal(err)
		}
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("stored hub owner name = %q, want %q", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestSpokeStoresHubOwnerName: the spoke persists what the hub echoed, and an
// ack WITHOUT the field clears it — the last handshake is the truth, so a hub
// that downgrades (or a peer whose owner changed) cannot leave a stale identity
// behind that would silently drop real consumption from the ledger.
func TestSpokeStoresHubOwnerName(t *testing.T) {
	stub, srv := newStubHub(t)
	owner := "alice"
	stub.peerOwner.Store(&owner)
	s := spokeAgainstStub(t, stub, srv)
	recv(t, stub.hellos, "first hello")
	waitHubOwnerName(t, s, "alice")

	// The hub stops echoing (a pre-#151 downgrade): the stored name goes with
	// it, and the fairness rule falls back to today's behaviour.
	empty := ""
	stub.peerOwner.Store(&empty)
	kick := recv(t, stub.kick, "kick channel")
	recv(t, stub.remoteClosed, "close watcher")
	close(kick)
	recv(t, stub.hellos, "reconnect hello")
	waitHubOwnerName(t, s, "")
}

// TestSpokeOldHubKeepsOwnerNameNull is the old-hub direction end to end: a hub
// that never sends peer_owner leaves the column NULL (so the self-use
// comparison can never match) and the channel behaves exactly as it did before
// #151 — the handshake is not gated on the new field.
func TestSpokeOldHubKeepsOwnerNameNull(t *testing.T) {
	stub, srv := newStubHub(t) // peerOwner never set → the pre-#151 ack shape
	s := spokeAgainstStub(t, stub, srv)
	recv(t, stub.hellos, "first hello")

	// The channel is up: the handshake succeeded without the field.
	deadline := time.Now().Add(fedWaitTimeout)
	for {
		if connected, _, _ := s.mgr.SpokeStatus(); connected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("spoke channel never came up against an old hub")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Give the post-handshake writes their turn, then assert nothing was
	// learned: NULL is the "behave as today" state.
	time.Sleep(150 * time.Millisecond)
	got, err := store.HubConnectionOwnerName(s.db, s.connID)
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Errorf("stored hub owner name = %q, want empty (NULL) against an old hub", got)
	}
}
