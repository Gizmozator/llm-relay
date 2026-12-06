// Modalities over the federation wire (#147): a spoke's declared capability
// pair reaches the hub's borrowed row, so the hub's input gate stops refusing
// traffic the provider would serve; a spoke group publishes the union its own
// catalog shows; a hub's own rows carry the pair down to its spokes; a peering
// partner learns it the same way. Absent (a pre-#147 sender) keeps the text
// default — additive wire, no version pairing.
package fed_test

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

// declareRow sets a LOCAL row's declared pair (what the operator's drawer
// writes) and asks for a re-push: the frame builder reads the pair when it
// builds the catalog, so a declaration change is a catalog change.
func declareRow(t *testing.T, r *relay, name string, in, out []string) {
	t.Helper()
	var id int64
	if err := r.db.QueryRow(`SELECT id FROM models WHERE name=?`, name).Scan(&id); err != nil {
		t.Fatalf("row %q: %v", name, err)
	}
	if _, err := store.SetModelDetection(r.db, id, in, out, nil); err != nil {
		t.Fatal(err)
	}
	r.mgr.CatalogChanged()
}

// storedPair reads the stored CSV pair of one row on this box ("" / "" when
// there is no row yet — every caller polls before asserting).
func storedPair(t *testing.T, d *sql.DB, where string, args ...any) (string, string) {
	t.Helper()
	var in, out string
	err := d.QueryRow(`SELECT m.input_modalities, m.output_modalities FROM models m
		JOIN backends b ON b.id=m.backend_id WHERE `+where, args...).Scan(&in, &out)
	if err == sql.ErrNoRows {
		return "", ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return in, out
}

// chatWithImage posts a chat request carrying an image part — the traffic the
// proxy's input gate judges against the row's declared INPUT (#119).
func chatWithImage(t *testing.T, r *relay, model string) (*http.Response, []byte) {
	t.Helper()
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":[`+
		`{"type":"text","text":"what is in this picture?"},`+
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,aGk="}}]}]}`, model)
	req, _ := http.NewRequest("POST", r.srv.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+r.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

// The regression this ticket exists for: a spoke model that accepts images
// materializes on the hub WITH image input (the first frame lands through the
// INSERT arm, a later change through the UPDATE arm), and the hub stops
// answering `400 unsupported_modality` for image traffic the provider would
// serve. A text-only borrowed row keeps being refused — the gate still gates.
func TestSpokeModalitiesCrossToHub(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")

	// The spoke's engine really does take images; the operator says so on the
	// spoke (re-detect / manual PATCH) BEFORE the channel opens, so the very
	// first frame — and so the birth INSERT — carries the declaration.
	spoke.shareLocal("alpha", "spoke-a")
	declareRow(t, spoke, "alpha", []string{"image", "text"}, []string{"text"})
	// Control row: same channel, still text-only.
	spoke.shareLocal("plain", "spoke-a")
	spoke.becomeSpoke(hub, tok)

	peerCond := fmt.Sprintf("= '%s'", store.PeerBackendURL(peer.ID))
	poll(t, "hub borrowed row carries image input from its first frame", func() bool {
		in, _ := storedPair(t, hub.db, `m.alias='alpha' AND b.base_url `+peerCond)
		return strings.Contains(in, "image")
	})
	poll(t, "control row materialized", func() bool {
		in, _ := storedPair(t, hub.db, `m.alias='plain' AND b.base_url `+peerCond)
		return in != ""
	})
	if in, _ := storedPair(t, hub.db, `m.alias='plain' AND b.base_url `+peerCond); strings.Contains(in, "image") {
		t.Fatalf("control row carries image input (%q) — the gate would not be provable", in)
	}
	hub.acceptAllPrices(t) // #124: both rows are born gated; accept so they serve

	if resp, body := chatWithImage(t, hub, "alpha"); resp.StatusCode != 200 {
		t.Fatalf("image request for a borrowed image-capable row = %d %s, want 200", resp.StatusCode, body)
	}
	if resp, body := chatWithImage(t, hub, "plain"); resp.StatusCode != 400 ||
		!strings.Contains(string(body), "unsupported_modality") {
		t.Fatalf("image request for a text-only borrowed row = %d %s, want 400 unsupported_modality",
			resp.StatusCode, body)
	}

	// The provider corrects its own declaration later: the UPDATE arms refresh
	// it (the provider owns it), and the hub's gate follows without a restart.
	declareRow(t, spoke, "plain", []string{"image", "text"}, []string{"text"})
	poll(t, "re-pushed declaration refreshes the hub's row", func() bool {
		in, _ := storedPair(t, hub.db, `m.alias='plain' AND b.base_url `+peerCond)
		return strings.Contains(in, "image")
	})
	if resp, body := chatWithImage(t, hub, "plain"); resp.StatusCode != 200 {
		t.Fatalf("after the refresh, image request = %d %s, want 200", resp.StatusCode, body)
	}
}

// A spoke GROUP publishes the union over its shareable members — the same
// union the spoke's own catalog and gate show for the pooled name — so the
// hub's gate agrees with the spoke's even though the hub only ever sees one
// merged row (ticket #30: no group ever crosses the wire).
func TestSpokeGroupUnionPublishesImage(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")

	m1 := spoke.shareLocal("coder-a", "member-1")
	m2 := spoke.shareLocal("coder-b", "member-2")
	declareRow(t, spoke, "coder-b", []string{"image", "text"}, []string{"text"})
	makeGroup(t, spoke, "coder", m1.ID, m2.ID)
	spoke.becomeSpoke(hub, tok)
	peerCond := fmt.Sprintf("= '%s'", store.PeerBackendURL(peer.ID))
	poll(t, "group published as one row", func() bool {
		return hubHasAlias(hub, peer.ID, "coder") == 1
	})
	poll(t, "group row carries the member union", func() bool {
		in, _ := storedPair(t, hub.db, `m.alias='coder' AND b.base_url `+peerCond)
		return strings.Contains(in, "image")
	})
}

// hub→spoke: the hub's own models carry the pair down, so a spoke's borrowed
// hub:// row is judged by the hub's declaration.
func TestHubOwnModelModalitiesToSpoke(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	_, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")

	hub.shareLocal("own", "own")
	declareRow(t, hub, "own", []string{"image", "text"}, []string{"text"})
	spoke.becomeSpoke(hub, tok)
	poll(t, "spoke's hub:// row carries image input", func() bool {
		in, _ := storedPair(t, spoke.db, `m.alias='own' AND b.base_url LIKE 'hub://c%'`)
		return strings.Contains(in, "image")
	})
}

// hub↔hub peering: the link's share push reuses the same frame builder, so a
// partner materializes the declared pair under its <partner-slug>/ name.
func TestPeerLinkModalitiesCrossLink(t *testing.T) {
	a, b, linkA, _ := newPeerPair(t)
	m := a.shareLocal("alpha", "engine-alpha")
	declareRow(t, a, "alpha", []string{"image", "text"}, []string{"text"})
	a.shareToLink(linkA.ID, m.ID)
	waitMaterialized(t, b, "relay-a/alpha")
	in, _ := storedPair(t, b.db, `m.name='relay-a/alpha'`)
	if !strings.Contains(in, "image") {
		t.Fatalf("partner row input = %q, want it to carry image", in)
	}
}

// The fourth wire path: a hub RELAYS another spoke's frame onward (the
// spoke→hub→spoke hop). The relay copies the received entry wholesale —
// pushHubCatalog only re-stamps Owner/GlobalName and then appends the struct it
// was given — so the declared pair rides along untouched, and the hub's own
// materialization copy rides stampGlobal's struct copy the same way (the
// hub-side half is pinned by TestSpokeModalitiesCrossToHub). Pinned here
// because a relay that rebuilt entries field-by-field would silently send
// ["text"] to every spoke behind the hub while the source spoke's own hub
// still looked right.
func TestRelayedSpokeFrameKeepsModalities(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	pa, tokA := hub.enroll("spoke-a")
	pb, tokB := hub.enroll("spoke-b")
	hub.serveConnect()

	// B is already a spoke when A's catalog lands: the inbound frame re-arms
	// the hub's debounced push, and that push is what relays A's entries to B.
	spokeB := newRelay(t, "spoke-b")
	spokeB.becomeSpoke(hub, tokB)
	poll(t, "B online", func() bool { return hub.mgr.Online(pb.ID) })

	spokeA := newRelay(t, "spoke-a")
	spokeA.shareLocal("alpha", "spoke-a")
	declareRow(t, spokeA, "alpha", []string{"image", "text"}, []string{"text"})
	spokeA.becomeSpoke(hub, tokA)
	poll(t, "A online", func() bool { return hub.mgr.Online(pa.ID) })

	// The hub's own copy first: a price-gated row is withheld from every
	// downstream push (#124), so the relay needs the hub admin's acceptance.
	poll(t, "alpha materialized on the hub", func() bool {
		in, _ := storedPair(t, hub.db, `m.alias='alpha' AND b.base_url=?`,
			store.PeerBackendURL(pa.ID))
		return in != ""
	})
	hub.acceptAllPrices(t)

	// B materializes the relayed frame on peer://c<conn>.<A> (the hub's global
	// name verbatim, so no alias): the pair must survive the extra hop.
	poll(t, "relayed row on B carries image input", func() bool {
		in, _ := storedPair(t, spokeB.db, `b.base_url=? AND m.alias IS NULL`,
			relayedBase(t, spokeB, pa.ID))
		return strings.Contains(in, "image")
	})
}

// Wire shape (#147): the fields are optional and omitempty, so a frame from an
// old sender is byte-for-byte today's frame and an old receiver keeps the
// 'text' column default; a declaring entry survives the round trip.
func TestCatalogFrameModalitiesWire(t *testing.T) {
	cat := &fed.Catalog{T: fed.TCatalog, Models: []fed.CatalogModel{
		{Name: "vision", UpstreamModel: "v",
			InputModalities: []string{"image", "text"}, OutputModalities: []string{"text"}},
		{Name: "quiet", UpstreamModel: "q"},
	}}
	raw, err := fed.Encode(cat)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"input_modalities":["image","text"]`) {
		t.Fatalf("frame does not carry the declared pair: %s", raw)
	}
	if strings.Count(string(raw), `"input_modalities"`) != 1 {
		t.Fatalf("the undeclaring entry leaked a modality field (omitempty lost): %s", raw)
	}
	back, err := fed.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	decoded := back.(*fed.Catalog)
	if strings.Join(decoded.Models[0].InputModalities, ",") != "image,text" {
		t.Errorf("round trip lost the pair: %v", decoded.Models[0].InputModalities)
	}
	if decoded.Models[1].InputModalities != nil {
		t.Errorf("quiet entry decoded a claim: %v, want nil (no claim = text default)",
			decoded.Models[1].InputModalities)
	}
	// Old sender (pre-#147): no fields at all → no claim → the receiver's
	// default, which is what the store test pins lands as 'text'.
	old, err := fed.Decode([]byte(`{"t":"catalog","models":[{"name":"x","upstream_model":"x"}],"groups":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if old.(*fed.Catalog).Models[0].InputModalities != nil ||
		old.(*fed.Catalog).Models[0].OutputModalities != nil {
		t.Error("a frame without the fields must decode as NO claim")
	}
}
