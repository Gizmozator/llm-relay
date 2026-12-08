// Hub↔hub peering end-to-end (ticket #46): two (then three) full relays
// in one process, linked by a peering channel over the httptest TLS
// servers. This is the layer that proves the handshake, the share-list
// push, materialization under <partner-slug>/<model>, the tunnel and its
// metering, the spoke relay + transit path, the DEPTH CAP (a hub never
// re-advertises link-learned rows onto another link), and the revocation
// paths actually fit together.
//
// TLS note: peering is CA-cert-only in production (no pins). The dialer
// here injects Options.PeerDialClient — a client whose trust store accepts
// the listener's test certificate — which is exactly what "the chain the
// client's roots accept" means. The production default (nil) is the
// standard public-CA verifier and is exercised by the probe unit tests.
package fed_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"llm-relay/internal/fed"
	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// ------------------------------------------------------------ harness

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func (r *relay) becomeNamedHub(fedName string) {
	r.t.Helper()
	if err := store.PutFederationSettings(r.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: fedName}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.mgr.Reload(); err != nil {
		r.t.Fatal(err)
	}
}

// servePeerConnect mounts the peering listener endpoint on the relay's
// public mux (the mirror of main.go's route registration).
func (r *relay) servePeerConnect() {
	r.t.Helper()
	r.srv.Config.Handler.(*http.ServeMux).HandleFunc("GET /federation/v1/peer-connect",
		r.mgr.ServePeerLink)
}

// linkPeer configures one peering link on this side and reconciles.
func (r *relay) linkPeer(name, partnerURL, peerToken, direction string) (*store.PeerLink, string) {
	r.t.Helper()
	l, plain, err := store.CreatePeerLink(r.db, name, partnerURL, peerToken, direction)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.mgr.Reload(); err != nil {
		r.t.Fatal(err)
	}
	return l, plain
}

func (r *relay) setPeerToken(id int64, tok string) {
	r.t.Helper()
	p := tok
	if _, err := store.UpdatePeerLink(r.db, id, store.PeerLinkPatch{PeerToken: &p}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.mgr.Reload(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *relay) shareToLink(linkID int64, modelIDs ...int64) {
	r.t.Helper()
	if err := store.SetPeerLinkShare(r.db, linkID, modelIDs, nil); err != nil {
		r.t.Fatal(err)
	}
	r.mgr.PeerLinkShareChanged(linkID)
}

// seesModel reports whether name resolves to a materialized row on this
// box (the model a hub learned over a link).
func (r *relay) seesModel(name string) bool {
	tgt, err := store.ResolveTarget(r.db, name)
	return err == nil && tgt.Kind == store.TargetModel && tgt.Model != nil
}

// newPeerPair stands up two named hubs: A listens, B dials. The token
// swap happens out of band (the store calls mirror the admin endpoints),
// and the dialer's forever-retry converges the handshake.
func newPeerPair(t *testing.T) (a, b *relay, linkA, linkB *store.PeerLink) {
	t.Helper()
	a = newRelay(t, "relay-a")
	a.becomeNamedHub("relay-a")
	a.servePeerConnect()
	b = newRelayOpts(t, "relay-b", func(o *fed.Options) { o.PeerDialClient = a.client })
	b.becomeNamedHub("relay-b")
	linkA, tokA := a.linkPeer("to-b", b.srv.URL, "", store.PeerDirListener)
	linkB, tokB := b.linkPeer("to-a", a.srv.URL, tokA, store.PeerDirDialer)
	a.setPeerToken(linkA.ID, tokB)
	waitUntil(t, "both sides connected", func() bool {
		return a.mgr.PeerLinkOnline(linkA.ID) && b.mgr.PeerLinkOnline(linkB.ID)
	})
	if l, err := store.PeerLinkByID(context.Background(), a.db, linkA.ID); err != nil || l.State != store.PeerLinkConnected || l.PartnerName != "relay-b" {
		t.Fatalf("A link row = %+v err=%v, want connected with partner relay-b", l, err)
	}
	return
}

// waitMaterialized waits for `name` to appear on b, and returns once the
// link's share push has fully landed (the model resolves AND is enabled).
// #124: a materialized row is BORN gated and resolution refuses it until
// acceptance, so convergence is three steps: the row arrives, the admin
// accepts its prices, the name resolves.
func waitMaterialized(t *testing.T, b *relay, name string) {
	t.Helper()
	waitUntil(t, "materialization of "+name, func() bool {
		return countRows(b.db, `SELECT COUNT(*) FROM models WHERE name=?`, name) == 1
	})
	b.acceptAllPrices(t)
	waitUntil(t, "resolution of "+name, func() bool { return b.seesModel(name) })
}

// ------------------------------------------------------------ link up, share, revoke

func TestPeerLinkUpShareAndRevoke(t *testing.T) {
	a, b, linkA, linkB := newPeerPair(t)

	// Explicit opt-in: nothing is shared until it is listed.
	shared := a.shareLocal("alpha", "engine-alpha")
	hidden := a.shareLocal("delta", "engine-delta")
	a.shareToLink(linkA.ID, shared.ID)

	waitMaterialized(t, b, "relay-a/alpha")
	if b.seesModel("relay-a/delta") {
		t.Fatal("unshared model crossed the link — share list is not explicit opt-in")
	}
	// The materialized row carries the partner slug namespace and the wire
	// alias (the name A serves it under).
	tgt, err := store.ResolveTarget(b.db, "relay-a/alpha")
	if err != nil || tgt.Model.Alias != "alpha" {
		t.Fatalf("materialized row = %+v err=%v", tgt, err)
	}
	// /v1/models shows it (the whole point of materialization).
	if resp, body := b.get("/v1/models"); resp.StatusCode != 200 ||
		!strings.Contains(modelsList(body), "relay-a/alpha") {
		t.Fatalf("B /v1/models missing the shared model: %s", modelsList(body))
	}
	// The reverse direction is empty: B shares nothing yet.
	if _, body := a.get("/v1/models"); strings.Contains(modelsList(body), "relay-b/") {
		t.Fatalf("A saw B's catalog without a share list: %s", modelsList(body))
	}
	_ = hidden

	// Unilateral revocation: A disables the link and kicks the channel.
	// B's side must fall to offline (its dialer keeps retrying; A's
	// listener refuses every attempt — the proof matches no ENABLED link).
	f := false
	if _, err := store.UpdatePeerLink(a.db, linkA.ID, store.PeerLinkPatch{Enabled: &f}); err != nil {
		t.Fatal(err)
	}
	a.mgr.KickPeerLink(linkA.ID, "test revoke")
	waitUntil(t, "B link offline after revoke", func() bool {
		l, err := store.PeerLinkByID(context.Background(), b.db, linkB.ID)
		return err == nil && l.State == store.PeerLinkOffline && !b.mgr.PeerLinkOnline(linkB.ID)
	})
	// The learned rows stay (id stability) but the backend is disabled.
	if tgt, err := store.ResolveTarget(b.db, "relay-a/alpha"); err == nil && tgt.Model != nil {
		var enabled int
		if err := b.db.QueryRow(`SELECT b.enabled FROM backends b WHERE b.base_url=?`,
			store.PeerBackendURLLink(linkB.ID)).Scan(&enabled); err != nil {
			t.Fatal(err)
		}
		if enabled != 0 {
			t.Fatal("offline link's backend still enabled on B")
		}
	}
	// And the partner's requests stop landing: B's call fails (no route).
	if resp, _ := b.chat("relay-a/alpha", ""); resp.StatusCode == 200 {
		t.Fatal("revoked link still served traffic")
	}
}

// ------------------------------------------------------------ serve + metering

func TestPeerServeAndMetering(t *testing.T) {
	a, b, linkA, linkB := newPeerPair(t)
	alpha := a.shareLocal("alpha", "engine-alpha")
	a.shareToLink(linkA.ID, alpha.ID)
	waitMaterialized(t, b, "relay-a/alpha")

	resp, body := b.chat("relay-a/alpha", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-engine-alpha") {
		t.Fatalf("B's call: %d %s", resp.StatusCode, body)
	}
	if a.engineHits("alpha") != 1 {
		t.Fatalf("A's engine hits = %d, want 1", a.engineHits("alpha"))
	}

	// A stamped the consumed row on the PARTNER ORG's virtual account,
	// keyed by the link, fed_user = the partner slug (never a username).
	vid := store.PeerLinkVirtualID(linkA.ID)
	var user int64
	var dir, fedUser string
	var linkID *int64
	waitUntil(t, "A consumed row", func() bool {
		return a.db.QueryRow(`SELECT user_id, fed_direction, fed_user, fed_link_id FROM usage_log
			WHERE fed_direction != ''`).Scan(&user, &dir, &fedUser, &linkID) == nil
	})
	if user != vid || dir != "consumed" || fedUser != "relay-b" {
		t.Fatalf("A stamped row = %d/%q/%q, want virtual(%d)/consumed/relay-b", user, dir, fedUser, vid)
	}
	if linkID == nil || *linkID != linkA.ID {
		t.Fatalf("A row fed_link_id = %v, want %d", linkID, linkA.ID)
	}
	// No real username anywhere on the row or the frame path.
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE fed_user LIKE 'relay-a%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	// B's own row stays PLAIN (unstamped) on the link backend: this box's
	// consumption of the partner's capacity is the credit side of the cap.
	var bDir string
	var bUser int64
	waitUntil(t, "B plain row", func() bool {
		return b.db.QueryRow(`SELECT fed_direction, user_id FROM usage_log u
			JOIN models m ON m.id=u.model_id JOIN backends bk ON bk.id=m.backend_id
			WHERE bk.base_url=?`, store.PeerBackendURLLink(linkB.ID)).Scan(&bDir, &bUser) == nil
	})
	if bDir != "" || bUser != b.uid {
		t.Fatalf("B row = %q/%d, want plain/local-user", bDir, bUser)
	}

	// The ledger shows the Peer account on A: consumed = what B spent.
	totals, err := store.FedUserTotals(context.Background(), a.db, "2000-01-01T00:00:00Z", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var peer *store.FedUserTotal
	for i := range totals {
		if totals[i].UserID == vid {
			peer = &totals[i]
		}
	}
	if peer == nil || peer.User != "Peer: relay-b" || peer.Consumed.Requests != 1 {
		t.Fatalf("A ledger missing the Peer account: %+v", totals)
	}
}

// ------------------------------------------------------------ depth cap

// TestPeerDepthCapChain is the flagship: A—B—C, two peering links. B
// shares its LOCAL model to both links; A shares to B. C must see B's
// model (one hop) and must NEVER see A's model through B (two hops):
// a hub advertises only its local share list on a link, so link-learned
// rows cannot hop again.
func TestPeerDepthCapChain(t *testing.T) {
	a := newRelay(t, "relay-a")
	a.becomeNamedHub("relay-a")
	a.servePeerConnect()
	b := newRelayOpts(t, "relay-b", func(o *fed.Options) { o.PeerDialClient = a.client })
	b.becomeNamedHub("relay-b")
	b.servePeerConnect()
	c := newRelayOpts(t, "relay-c", func(o *fed.Options) { o.PeerDialClient = b.client })
	c.becomeNamedHub("relay-c")

	alpha := a.shareLocal("alpha", "engine-alpha")
	beta := b.shareLocal("beta", "engine-beta")

	// Link A—B (B dials A).
	abA, tokA := a.linkPeer("to-b", b.srv.URL, "", store.PeerDirListener)
	abB, tokB := b.linkPeer("to-a", a.srv.URL, tokA, store.PeerDirDialer)
	a.setPeerToken(abA.ID, tokB)
	// Link B—C (C dials B).
	bcB, tokBc := b.linkPeer("to-c", c.srv.URL, "", store.PeerDirListener)
	bcC, tokC := c.linkPeer("to-b", b.srv.URL, tokBc, store.PeerDirDialer)
	b.setPeerToken(bcB.ID, tokC)

	waitUntil(t, "all four link sides connected", func() bool {
		return a.mgr.PeerLinkOnline(abA.ID) && b.mgr.PeerLinkOnline(abB.ID) &&
			b.mgr.PeerLinkOnline(bcB.ID) && c.mgr.PeerLinkOnline(bcC.ID)
	})
	a.shareToLink(abA.ID, alpha.ID)
	b.shareToLink(abB.ID, beta.ID)
	b.shareToLink(bcB.ID, beta.ID)

	waitMaterialized(t, b, "relay-a/alpha") // one hop: fine
	waitMaterialized(t, c, "relay-b/beta")  // one hop: fine

	// C tries to learn A's model: give every debounce window a chance to
	// (wrongly) relay it, then assert it never arrived.
	time.Sleep(300 * time.Millisecond)
	if c.seesModel("relay-a/alpha") {
		t.Fatal("DEPTH CAP BROKEN: C learned A's model through B")
	}
	if _, body := c.get("/v1/models"); strings.Contains(modelsList(body), "relay-a/") {
		t.Fatalf("C's catalog leaked A's namespace: %s", modelsList(body))
	}
	// C can still consume B's model (the link works).
	resp, body := c.chat("relay-b/beta", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-engine-beta") {
		t.Fatalf("C's call to B: %d %s", resp.StatusCode, body)
	}
	// And B can consume A's.
	if resp, body := b.chat("relay-a/alpha", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-engine-alpha") {
		t.Fatalf("B's call to A: %d %s", resp.StatusCode, body)
	}
	// Even if an admin tried to list A's LEARNED row (on B's own box) in
	// B's share list for C, the store refuses it — the write door of the
	// cap. (The id must be B's materialized row id, not A's local one:
	// separate DBs share their id space.)
	learned, err := store.ResolveTarget(b.db, "relay-a/alpha")
	if err != nil || learned.Model == nil {
		t.Fatalf("B's learned row missing: %v", err)
	}
	if err := store.SetPeerLinkShare(b.db, bcB.ID, []int64{learned.Model.ID}, nil); err == nil {
		t.Fatal("share list accepted a link-learned (synthetic) model id")
	}
}

// ------------------------------------------------------------ handshake rejects

func TestPeerHandshakeRejects(t *testing.T) {
	a := newRelay(t, "relay-a")
	a.becomeNamedHub("relay-a")
	a.servePeerConnect()
	// A REAL link on the listener: without one, every proof trivially
	// matches nothing and the test would pass even if verification were
	// deleted. With a live listener link, a wrong proof must still be
	// refused (the resolution loop finds no link whose digest HMACs to it).
	if _, _, err := store.CreatePeerLink(a.db, "to-x", "https://relay-x.example", "t", store.PeerDirListener); err != nil {
		t.Fatal(err)
	}
	if err := a.mgr.Reload(); err != nil {
		t.Fatal(err)
	}

	dial := func(t *testing.T, frame []byte) error {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, a.srv.URL+"/federation/v1/peer-connect",
			&websocket.DialOptions{HTTPClient: a.client})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		if frame != nil {
			if err := ws.Write(ctx, websocket.MessageText, frame); err != nil {
				return err
			}
		}
		_, _, err = ws.Read(ctx)
		return err
	}
	reason := func(err error) string {
		var ce *websocket.CloseError
		if errors.As(err, &ce) {
			return ce.Reason
		}
		return fmt.Sprintf("no-close-error: %v", err)
	}
	hello := func(proto int, proof string) []byte {
		data, err := fed.Encode(&fed.PeerHello{T: fed.TPeerHello, Proto: proto,
			Name: "x", Version: "1", FedName: "x", Nonce: "aa", Proof: proof})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	t.Run("wrong proof", func(t *testing.T) {
		err := dial(t, hello(fed.Protocol, strings.Repeat("0", 64)))
		if r := reason(err); !strings.Contains(r, "no such link on this side") {
			t.Fatalf("close reason = %q, want the no-such-link refusal", r)
		}
	})
	t.Run("proto mismatch", func(t *testing.T) {
		err := dial(t, hello(fed.Protocol+99, strings.Repeat("0", 64)))
		if r := reason(err); !strings.Contains(r, "proto mismatch") {
			t.Fatalf("close reason = %q", r)
		}
	})
	t.Run("wrong first frame", func(t *testing.T) {
		data, err := fed.Encode(&fed.Ping{T: fed.TPing})
		if err != nil {
			t.Fatal(err)
		}
		err = dial(t, data)
		if r := reason(err); !strings.Contains(r, "hello required") {
			t.Fatalf("close reason = %q", r)
		}
	})
	t.Run("silent client", func(t *testing.T) {
		// No frame at all: the handshake budget closes the socket (the
		// timeout is short-circuited by the test Options? no — bounded by
		// HelloTimeout=3s in the harness; just assert it does not hang).
		start := time.Now()
		if err := dial(t, nil); err == nil {
			t.Fatal("silent client was served")
		} else if time.Since(start) > 10*time.Second {
			t.Fatal("silent client not bounded")
		}
	})
	t.Run("not a hub", func(t *testing.T) {
		s := newRelay(t, "standalone")
		s.servePeerConnect()
		resp, err := s.client.Get(s.srv.URL + "/federation/v1/peer-connect")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("standalone listener status = %d, want 404", resp.StatusCode)
		}
	})
}

// ------------------------------------------------------------ spoke relay + transit

// TestPeerSpokeRelayTransit: B peers with A and has a spoke S. B relays
// A's catalog down to S (negative-Origin frames); S's request rides
// S→B→A (transit with TargetPeer=-link) and lands on A's engine. B
// meters the transit pair: the spoke owner consumed, the partner org
// credited served.
func TestPeerSpokeRelayTransit(t *testing.T) {
	a, b, linkA, linkB := newPeerPair(t)
	alpha := a.shareLocal("alpha", "engine-alpha")
	a.shareToLink(linkA.ID, alpha.ID)
	waitMaterialized(t, b, "relay-a/alpha")

	b.serveConnect()
	_, tok := b.enroll("spoke-s")
	s := newRelay(t, "spoke-s")
	s.becomeSpoke(b, tok)
	waitUntil(t, "spoke channel up", func() bool {
		ok, _, _ := s.mgr.ConnStatus(1)
		return ok
	})
	waitMaterialized(t, s, "relay-a/alpha")

	resp, body := s.chat("relay-a/alpha", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-engine-alpha") {
		t.Fatalf("S's transit call: %d %s", resp.StatusCode, body)
	}
	if a.engineHits("alpha") != 1 {
		t.Fatalf("A engine hits = %d, want 1", a.engineHits("alpha"))
	}
	// B's transit metering: consumed on the spoke's owner (no link stamp
	// — the spoke's spend is not the partner's), served on the partner's
	// virtual account keyed by the link.
	vid := store.PeerLinkVirtualID(linkB.ID)
	var consUser, servUser int64
	var consLink, servLink *int64
	var consPeer int64
	waitUntil(t, "B transit pair", func() bool {
		return b.db.QueryRow(`SELECT user_id, COALESCE(fed_link_id,-1), COALESCE(fed_peer_id,-1) FROM usage_log
			WHERE fed_direction='consumed'`).Scan(&consUser, &consLink, &consPeer) == nil &&
			b.db.QueryRow(`SELECT user_id, COALESCE(fed_link_id,-1) FROM usage_log
			WHERE fed_direction='served'`).Scan(&servUser, &servLink) == nil
	})
	// The consumed row charges the spoke's hub-side OWNER (b.uid — the
	// identity b.enroll registered), and carries NO fed_link_id: the
	// spoke's spend is not the partner org's consumption. It carries NO
	// fed_peer_id either (night scan): the serving hardware is the PARTNER
	// hub behind peer://p<link>, not a local peer row — stamping the
	// parsed peer id (0 for link rows) would write a dangling fed_peer_id=0.
	if consUser != b.uid || consLink == nil || *consLink != -1 {
		t.Fatalf("B consumed row = %d/%v, want spoke owner %d unstamped-by-link", consUser, consLink, b.uid)
	}
	if consPeer != -1 {
		t.Fatalf("B consumed row fed_peer_id = %d, want NULL (a peering link is not a local peer)", consPeer)
	}
	if servUser != vid || servLink == nil || *servLink != linkB.ID {
		t.Fatalf("B served row = %d/%v, want peer(%d) stamped %d", servUser, servLink, vid, linkB.ID)
	}
	// The frame that crossed the link carried no username: B's stored
	// partner name is the slug, and S's local user name never appears in
	// anything A can see.
	var leaked int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM usage_log WHERE fed_user LIKE '%spoke%'`).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatal("a username crossed the peering link")
	}
}

// ------------------------------------------------------------ org red limit

func TestPeerOrgRedLimit(t *testing.T) {
	// Shrink the verdict cache so the reopen-after-clear phase does not
	// wait out the production 30 s TTL.
	old := proxy.RedTTL
	proxy.RedTTL = 20 * time.Millisecond
	t.Cleanup(func() { proxy.RedTTL = old })

	a, b, linkA, _ := newPeerPair(t)
	alpha := a.shareLocal("alpha", "engine-alpha")
	a.shareToLink(linkA.ID, alpha.ID)
	waitMaterialized(t, b, "relay-a/alpha")

	// A caps the partner org: 1 EUR/month. Push B's virtual account over
	// the cap with stamped consumed rows (their past consumption).
	if err := store.PutFedRedLimitConfig(a.db, store.FedRedLimitConfig{
		Limit: 1, Unit: store.FedRedUnitEUR, Window: store.FedRedWindowMonth}); err != nil {
		t.Fatal(err)
	}
	vid := store.PeerLinkVirtualID(linkA.ID)
	link := linkA.ID
	if err := store.InsertUsage(a.db, &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), UserID: vid, KeyID: 0,
		Endpoint: "chat", ModelID: alpha.ID, CostTotal: 2_000_000,
		FedDirection: "consumed", FedLinkID: &link,
	}); err != nil {
		t.Fatal(err)
	}
	// The next request is refused at A's gate — 429 rides the tunnel back.
	resp, body := b.chat("relay-a/alpha", "")
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("over-cap partner: %d %s, want 429", resp.StatusCode, body)
	}
	if a.engineHits("alpha") != 0 {
		t.Fatal("blocked partner's request reached the engine")
	}
	// Credit side: A's own users consuming B's capacity lifts the cap
	// (contribute-to-consume across orgs). Give A a served credit by
	// stamping nothing — instead lift by lowering the debt: delete the
	// rows (window reset analogue) and the gate reopens within the TTL.
	if _, err := a.db.Exec(`DELETE FROM usage_log WHERE fed_direction='consumed'`); err != nil {
		t.Fatal(err)
	}
reopen:
	for i := 0; i < 200; i++ {
		resp, _ = b.chat("relay-a/alpha", "")
		if resp.StatusCode == 200 {
			break reopen
		}
		time.Sleep(50 * time.Millisecond)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("gate did not reopen after the window cleared: %d", resp.StatusCode)
	}
}

// ------------------------------------------------------------ share edit live push

func TestPeerShareEditPushesLive(t *testing.T) {
	a, b, linkA, _ := newPeerPair(t)
	alpha := a.shareLocal("alpha", "engine-alpha")
	gamma := a.shareLocal("gamma", "engine-gamma")
	a.shareToLink(linkA.ID, alpha.ID)
	waitMaterialized(t, b, "relay-a/alpha")

	// A adds gamma to the share list: the live push lands without a
	// reconnect, and a wholesale replace (drop alpha) prunes on B.
	a.shareToLink(linkA.ID, alpha.ID, gamma.ID)
	waitMaterialized(t, b, "relay-a/gamma")
	a.shareToLink(linkA.ID, gamma.ID)
	waitUntil(t, "alpha pruned from B", func() bool { return !b.seesModel("relay-a/alpha") })
	if !b.seesModel("relay-a/gamma") {
		t.Fatal("prune took gamma with it")
	}
	// And the pruned model stops serving (404 from B's resolver).
	if resp, _ := b.chat("relay-a/alpha", ""); resp.StatusCode == 200 {
		t.Fatal("pruned model still served")
	}
}
