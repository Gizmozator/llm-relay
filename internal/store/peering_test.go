// Peering link store tests (ticket #46): CRUD, the explicit state machine,
// hashed-at-rest token storage, the local-only share list (the depth-cap
// write door), the synthetic link URL forms, and the virtual peer account's
// ledger fold + org red limit.
package store_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

func TestPeerLinkCreateHashesOwnToken(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, plain, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "hp-partnertoken", store.PeerDirDialer)
	if err != nil {
		t.Fatal(err)
	}
	// hp- prefix + 160 bits of hex (40 chars), shown once.
	if !strings.HasPrefix(plain, "hp-") || !regexp.MustCompile(`^hp-[0-9a-f]{40}$`).MatchString(plain) {
		t.Fatalf("minted token %q is not hp-+40hex", plain)
	}
	if link.State != store.PeerLinkPending {
		t.Fatalf("new link state = %q, want pending", link.State)
	}
	if link.PeerTokenSet != true {
		t.Fatal("peer token should read as set")
	}
	// At rest: own_hash is the SHA-256 hex of the minted token, NEVER the
	// plaintext; the partner token is stored verbatim (it must be
	// presentable). Mutation-prove target: reverting to plaintext storage
	// dies here.
	var ownHash, peerTok string
	if err := d.QueryRow(`SELECT own_hash, peer_token FROM peering_links WHERE id=?`, link.ID).Scan(&ownHash, &peerTok); err != nil {
		t.Fatal(err)
	}
	if ownHash == plain {
		t.Fatal("own token stored in plaintext — must be hashed at rest")
	}
	if ownHash != auth.HashKey(plain) {
		t.Fatalf("own_hash = %q, want sha256hex of the minted token", ownHash)
	}
	if peerTok != "hp-partnertoken" {
		t.Fatalf("peer_token = %q, want verbatim storage (needed to present)", peerTok)
	}
	// The public view never carries either secret.
	got, err := store.PeerLinkByID(context.Background(), d, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%+v", got), plain) || strings.Contains(fmt.Sprintf("%+v", got), "hp-partnertoken") {
		t.Fatal("link view leaked a token")
	}
}

func TestPeerLinkValidation(t *testing.T) {
	d := migratedDB(t)
	// No role / no fed_name: refused with a clear error (the unnamed slug
	// falls back to literal "hub" → cross-org collision).
	if _, _, err := store.CreatePeerLink(d, "x", "https://relay-b.example", "tok", store.PeerDirDialer); !errors.Is(err, store.ErrPeerLinkConfig) {
		t.Fatalf("create on unnamed/roleless box err = %v, want ErrPeerLinkConfig", err)
	}
	// A hub with NO fed_name (a pre-#90 stored state — the settings PUT
	// cannot produce one anymore, so the key is written directly): peering
	// still refuses, the unnamed-slug guard is independent of the new
	// save-time requirement.
	if err := store.SetSetting(d, store.SettingFedRole, store.FedRoleHub); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreatePeerLink(d, "x", "https://relay-b.example", "tok", store.PeerDirDialer); err == nil || !strings.Contains(err.Error(), "fed_name") {
		t.Fatalf("create without fed_name err = %v, want fed_name refusal", err)
	}
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct{ url, dir string }{
		{"http://relay-b.example", store.PeerDirDialer},       // TLS hard rule
		{"https://relay-b.example@evil", store.PeerDirDialer}, // userinfo (#71 shape)
		{"https://relay-b.example", "both"},                   // direction enum
	} {
		if _, _, err := store.CreatePeerLink(d, "x", bad.url, "tok", bad.dir); !errors.Is(err, store.ErrPeerLinkConfig) {
			t.Errorf("create url=%q dir=%q err = %v, want ErrPeerLinkConfig", bad.url, bad.dir, err)
		}
	}
	// An empty partner token is the bootstrap state (the first side to
	// configure cannot have the partner's token yet): stored, reported
	// token_set=false, and not dialable until a PATCH swaps it in.
	if l, _, err := store.CreatePeerLink(d, "x", "https://relay-b.example", "", store.PeerDirListener); err != nil {
		t.Errorf("empty peer token create err = %v, want success (pre-swap bootstrap state)", err)
	} else if l.PeerTokenSet {
		t.Error("empty partner token reported peer_token_set=true")
	}
}

func TestPeerLinkStateMachine(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirDialer)
	if err != nil {
		t.Fatal(err)
	}
	// pending → connected (first handshake) → offline (channel died) →
	// connected (rehandshake).
	if err := store.SetPeerLinkState(d, link.ID, store.PeerLinkConnected); err != nil {
		t.Fatalf("pending→connected: %v", err)
	}
	if err := store.SetPeerLinkState(d, link.ID, store.PeerLinkOffline); err != nil {
		t.Fatalf("connected→offline: %v", err)
	}
	if err := store.SetPeerLinkState(d, link.ID, store.PeerLinkConnected); err != nil {
		t.Fatalf("offline→connected: %v", err)
	}
	// Idempotent same-state write succeeds (racing connect/disconnect).
	if err := store.SetPeerLinkState(d, link.ID, store.PeerLinkConnected); err != nil {
		t.Fatalf("connected→connected: %v", err)
	}
	// Never back to pending: a link that once handshaked does not claim
	// "never came up" again.
	if err := store.SetPeerLinkState(d, link.ID, store.PeerLinkPending); !errors.Is(err, store.ErrPeerLinkConfig) {
		t.Fatalf("→pending err = %v, want refusal", err)
	}
	var state string
	if err := d.QueryRow(`SELECT state FROM peering_links WHERE id=?`, link.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != store.PeerLinkConnected {
		t.Fatalf("state after refused transition = %q, want connected", state)
	}
	// A pending link never went connected: connected→offline→… only after
	// a handshake. A fresh pending row refuses offline (never came up).
	l2, _, err := store.CreatePeerLink(d, "to-c", "https://relay-c.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPeerLinkState(d, l2.ID, store.PeerLinkOffline); errors.Is(err, nil) {
		t.Fatal("pending→offline must be refused (never handshaked)")
	}
}

func TestPeerLinkRotateAndEdit(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, old, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirDialer)
	if err != nil {
		t.Fatal(err)
	}
	new, err := store.RotatePeerLinkToken(d, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if new == old {
		t.Fatal("rotate returned the same token")
	}
	var h string
	if err := d.QueryRow(`SELECT own_hash FROM peering_links WHERE id=?`, link.ID).Scan(&h); err != nil {
		t.Fatal(err)
	}
	if h != auth.HashKey(new) || h == auth.HashKey(old) {
		t.Fatal("rotate did not replace the stored digest")
	}
	// Edits: URL canonicalized, direction enum enforced, enabled toggles.
	up, err := store.UpdatePeerLink(d, link.ID, store.PeerLinkPatch{
		PartnerURL: ptr("https://relay-b.example/new/"), Enabled: ptr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if up.PartnerURL != "https://relay-b.example/new" || up.Enabled {
		t.Fatalf("edit result %+v", up)
	}
	if _, err := store.UpdatePeerLink(d, link.ID, store.PeerLinkPatch{Direction: ptr("flip")}); !errors.Is(err, store.ErrPeerLinkConfig) {
		t.Fatalf("bad direction edit err = %v", err)
	}
	// #90 review: the effective state after a PATCH must be dialable. A
	// direction-only flip of a URL-less listener to dialer is illegal even
	// though neither half alone is — and the refused write leaves the row
	// exactly as it was.
	urlless, _, err := store.CreatePeerLink(d, "listener-no-url", "", "", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdatePeerLink(d, urlless.ID, store.PeerLinkPatch{Direction: ptr(store.PeerDirDialer)}); !errors.Is(err, store.ErrPeerLinkConfig) {
		t.Fatalf("direction-only flip to dialer err = %v, want ErrPeerLinkConfig", err)
	}
	if cur, err := store.PeerLinkByID(context.Background(), d, urlless.ID); err != nil || cur.Direction != store.PeerDirListener || cur.PartnerURL != "" {
		t.Fatalf("refused flip mutated the row: %+v (err %v)", cur, err)
	}
	// The legal path: direction and a valid URL arrive together.
	if up, err := store.UpdatePeerLink(d, urlless.ID, store.PeerLinkPatch{
		Direction: ptr(store.PeerDirDialer), PartnerURL: ptr("https://relay-b.example")}); err != nil {
		t.Fatalf("direction+url flip err = %v", err)
	} else if up.Direction != store.PeerDirDialer || up.PartnerURL != "https://relay-b.example" {
		t.Fatalf("direction+url flip result %+v", up)
	}
	// And clearing the URL back out of a dialer is refused the same way.
	if _, err := store.UpdatePeerLink(d, urlless.ID, store.PeerLinkPatch{PartnerURL: ptr("")}); !errors.Is(err, store.ErrPeerLinkConfig) {
		t.Fatalf("clear dialer url err = %v, want ErrPeerLinkConfig", err)
	}
	// Dialable list: only enabled dialer rows.
	if _, err := store.UpdatePeerLink(d, link.ID, store.PeerLinkPatch{Enabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	dial, err := store.ListDialablePeerLinks(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(dial) != 1 || dial[0].ID != link.ID {
		t.Fatalf("dialable = %+v, want the one dialer link", dial)
	}
	if err := store.DeletePeerLink(d, link.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeletePeerLink(d, link.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete twice err = %v, want ErrNotFound", err)
	}
}

func TestPeerLinkShareListLocalOnly(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateBackend(d, "local", "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up-a", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	// A synthetic (materialized) model is REFUSED: the depth cap by write
	// door — link-learned rows can never enter a share list.
	sb, err := store.EnsureSyntheticBackend(d, "learned", store.PeerBackendURLLink(99))
	if err != nil {
		t.Fatal(err)
	}
	sm, err := store.CreateModel(d, sb.ID, "up-x", "borrowed")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPeerLinkShare(d, link.ID, []int64{m.ID, sm.ID}, nil); !errors.Is(err, store.ErrPeerLinkConfig) {
		t.Fatalf("sharing a synthetic model err = %v, want refusal", err)
	}
	// Nothing half-written by the refused call.
	mids, gids, err := store.PeerLinkShare(context.Background(), d, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(mids) != 0 || len(gids) != 0 {
		t.Fatalf("refused share write left %v/%v", mids, gids)
	}
	if err := store.SetPeerLinkShare(d, link.ID, []int64{m.ID}, nil); err != nil {
		t.Fatal(err)
	}
	ok, err := store.PeerLinkSharesModel(context.Background(), d, link.ID, m.ID)
	if err != nil || !ok {
		t.Fatalf("share gate = %v/%v, want true", ok, err)
	}
	if ok, err := store.PeerLinkSharesModel(context.Background(), d, link.ID, sm.ID); err != nil || ok {
		t.Fatalf("non-shared gate = %v/%v, want false", ok, err)
	}
	// Push set: local, enabled, owner CLEARED (usernames never cross).
	set, err := store.PeerLinkShareModels(d, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(set) != 1 || set[0].Name != "alpha" || set[0].Owner != "" {
		t.Fatalf("push set = %+v", set)
	}
	// Replace wholesale with empty = shares nothing.
	if err := store.SetPeerLinkShare(d, link.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	if set, err := store.PeerLinkShareModels(d, link.ID); err != nil || len(set) != 0 {
		t.Fatalf("after clear: %v/%v", set, err)
	}
	// Deleting the model cascades its share rows away (no orphans).
	if err := store.SetPeerLinkShare(d, link.ID, []int64{m.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBackendCascade(d, b.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM peering_share_models WHERE link_id=?`, link.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d orphan share rows after model delete", n)
	}
}

func TestParseSyntheticLinkForms(t *testing.T) {
	for _, tc := range []struct {
		url        string
		kind       string
		conn, peer int64
		link       int64
	}{
		{"peer://p7/v1/chat/completions", store.FedSchemePeer, 0, 0, 7},
		{"peer://c3.p12", store.FedSchemePeer, 3, 0, 12},
		{"peer://4", store.FedSchemePeer, 0, 4, 0},
		{"peer://c3.4", store.FedSchemePeer, 3, 4, 0},
		{"hub://c2", store.FedSchemeHub, 2, 0, 0},
	} {
		ref, ok := store.ParseSynthetic(tc.url)
		if !ok {
			t.Fatalf("ParseSynthetic(%q) not synthetic", tc.url)
		}
		if ref.Kind != tc.kind || ref.ConnID != tc.conn || ref.PeerID != tc.peer || ref.LinkID != tc.link {
			t.Errorf("ParseSynthetic(%q) = %+v, want kind=%s conn=%d peer=%d link=%d",
				tc.url, ref, tc.kind, tc.conn, tc.peer, tc.link)
		}
		// The lossy wrapper's contract (night scan): link rows report
		// peerID 0 — kind=peer + peerID=0 means "link row", never
		// "peer zero". Callers that must distinguish read ref.LinkID
		// from ParseSynthetic above.
		kind2, peerID2, ok2 := store.SyntheticBaseURL(tc.url)
		if !ok2 || kind2 != tc.kind || peerID2 != tc.peer {
			t.Errorf("SyntheticBaseURL(%q) = (%s,%d,%v), want (%s,%d,true)",
				tc.url, kind2, peerID2, ok2, tc.kind, tc.peer)
		}
	}
}

func TestFedPeerRedCheckOrgCap(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.FedRedLimitConfig{Limit: 1, Unit: store.FedRedUnitEUR, Window: "month"}
	now := time.Now().UTC()
	// Off by default (negative limit = off sentinel).
	if off, _, err := store.FedPeerRedCheck(context.Background(), d, store.FedRedLimitConfig{Limit: -1, Window: "month"}, link.ID, now); err != nil || off {
		t.Fatalf("off sentinel = %v/%v", off, err)
	}
	// Partner consumes 2 EUR of our capacity (stamped to the virtual
	// account) with no credit → net −2 < −1 → blocked.
	own, err := store.CreateUser(d, "local", "", "x", "user")
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateBackend(d, "local", "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	vid := store.PeerLinkVirtualID(link.ID)
	if !store.InPeerLinkBand(vid) {
		t.Fatal("virtual id must live in the peering band")
	}
	ins := func(user int64, cost int64, dir string, linkID *int64) {
		t.Helper()
		ev := store.UsageEvent{TS: now.Format(time.RFC3339), UserID: user, KeyID: 0,
			Endpoint: "chat", ModelID: m.ID, CostTotal: cost, FedDirection: dir, FedLinkID: linkID}
		if err := store.InsertUsage(d, &ev); err != nil {
			t.Fatal(err)
		}
	}
	linkID := link.ID
	ins(vid, 2_000_000, "consumed", &linkID)
	blocked, retry, err := store.FedPeerRedCheck(context.Background(), d, cfg, link.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if !blocked || retry <= 0 {
		t.Fatalf("over-limit partner not blocked: blocked=%v retry=%v", blocked, retry)
	}
	// Our own users consuming the partner's capacity (plain rows on the
	// link's synthetic backend) is the credit side: contribute-to-consume
	// across orgs. 1.5 EUR back → net −0.5 → unblocked.
	pb, err := store.EnsureSyntheticBackend(d, "peer", store.PeerBackendURLLink(link.ID))
	if err != nil {
		t.Fatal(err)
	}
	pm, err := store.CreateModel(d, pb.ID, "up-p", "beta")
	if err != nil {
		t.Fatal(err)
	}
	_ = pm
	ev := store.UsageEvent{TS: now.Format(time.RFC3339), UserID: own.ID, KeyID: 0,
		Endpoint: "chat", ModelID: pm.ID, CostTotal: 1_500_000}
	if err := store.InsertUsage(d, &ev); err != nil {
		t.Fatal(err)
	}
	if blocked, _, err := store.FedPeerRedCheck(context.Background(), d, cfg, link.ID, now); err != nil || blocked {
		t.Fatalf("credit did not lift the cap: blocked=%v err=%v", blocked, err)
	}
	// FedUserTotals: the Peer account shows BOTH sides — consumed from the
	// stamped rows (pass 1 band), served from the local-consumption fold
	// (pass 4 link identity).
	totals, err := store.FedUserTotals(context.Background(), d, "2000-01-01T00:00:00Z", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var peer *store.FedUserTotal
	for i := range totals {
		if totals[i].UserID == vid {
			peer = &totals[i]
		}
	}
	if peer == nil {
		t.Fatalf("no Peer account entry in ledger: %+v", totals)
	}
	if peer.User != "Peer: relay-a" && peer.User != "Peer: to-b" {
		t.Fatalf("peer label = %q", peer.User)
	}
	if peer.Consumed.CostMicro != 2_000_000 || peer.Served.CostMicro != 1_500_000 {
		t.Fatalf("peer totals = %+v, want consumed 2.0 / served 1.5", peer)
	}
}

// ocr M3: a partner_url must carry a real hostname. u.Host is non-empty for
// "https://:8443" (Host=":8443") yet Hostname()=="" — a host-less URL that
// stores fine but is permanently undialable (and pre-fix made the save-probe
// dial this box's own loopback). validatePeerLinkURL gates on Hostname().
func TestPeerLinkURLHostRequired(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"https://:8443", "https://", "https:///path"} {
		if _, _, err := store.CreatePeerLink(d, "x", bad, "tok", store.PeerDirDialer); !errors.Is(err, store.ErrPeerLinkConfig) {
			t.Errorf("create url=%q err = %v, want ErrPeerLinkConfig (host-less URL)", bad, err)
		}
	}
	// A real host with a port still stores (the good case the fix must not break).
	if _, _, err := store.CreatePeerLink(d, "x", "https://relay-b.example:8443", "tok", store.PeerDirDialer); err != nil {
		t.Errorf("host+port create err = %v, want success", err)
	}
}

// ocr M4: the served-fold identity for a relayed spoke form (peer://c<conn>.
// p<link>) must stay per-connection, NOT fold to PeerLinkVirtualID(link). The
// link number in c<conn>.p<link> is the HUB's id space — two hubs relaying
// different partners under the same link number would collide into one bucket
// (the exact hazard #24 removed for plain peer ids). Dropping the ConnID==0
// guard in fedIdent makes both c1.p5 and c2.p5 fold to PeerLinkVirtualID(5).
func TestFedIdentRelayedLinkNoCollision(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	own, err := store.CreateUser(d, "local", "", "x", "user")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// Two hub connections (1 and 2) each relay a partner catalog under the
	// SAME link number 5. Local consumption on each is the served half.
	ins := func(conn int64) {
		t.Helper()
		b, err := store.EnsureSyntheticBackend(d, "peer", store.PeerBackendURLViaLink(conn, 5))
		if err != nil {
			t.Fatal(err)
		}
		m, err := store.CreateModel(d, b.ID, "up", fmt.Sprintf("m%d", conn))
		if err != nil {
			t.Fatal(err)
		}
		ev := store.UsageEvent{TS: now.Format(time.RFC3339), UserID: own.ID, KeyID: 0,
			Endpoint: "chat", ModelID: m.ID, CostTotal: 1_000_000}
		if err := store.InsertUsage(d, &ev); err != nil {
			t.Fatal(err)
		}
	}
	ins(1)
	ins(2)
	totals, err := store.FedUserTotals(context.Background(), d, "2000-01-01T00:00:00Z", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]int64{}
	for i := range totals {
		seen[totals[i].UserID] = totals[i].Served.CostMicro
	}
	c1, c2 := store.FedConnVirtualID(1), store.FedConnVirtualID(2)
	if seen[c1] != 1_000_000 || seen[c2] != 1_000_000 {
		t.Fatalf("relayed link rows did not land on distinct per-connection accounts: c1=%d c2=%d totals=%+v",
			seen[c1], seen[c2], totals)
	}
	// And neither folded into the hub-side link bucket (that would be the collision).
	if seen[store.PeerLinkVirtualID(5)] != 0 {
		t.Fatalf("relayed c<conn>.p<link> rows wrongly folded into PeerLinkVirtualID(5): %d", seen[store.PeerLinkVirtualID(5)])
	}
}

// ocr L7: a duplicated id in the share body is one share, not a PRIMARY KEY
// collision. Pre-fix the second INSERT hit (link_id, model_id) and surfaced a
// raw SQLite constraint error (which the API maps to a 500).
func TestSetPeerLinkShareDedupes(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateBackend(d, "local", "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPeerLinkShare(d, link.ID, []int64{m.ID, m.ID, m.ID}, nil); err != nil {
		t.Fatalf("duplicate model ids err = %v, want deduped success", err)
	}
	mIDs, _, err := store.PeerLinkShare(context.Background(), d, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(mIDs) != 1 || mIDs[0] != m.ID {
		t.Fatalf("share list = %v, want exactly [%d]", mIDs, m.ID)
	}
}

// #136: URL canonicalization must not touch anything but the path. The old
// whole-string TrimRight ran before parsing, so a trailing slash inside a
// query ("...?via=a/") was silently stripped — changing the value that is
// stored, audited, probed and dialed.
func TestPeerLinkURLKeepsQuerySlash(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	const want = "https://relay-b.example/v1?via=a/"
	up, err := store.UpdatePeerLink(d, link.ID, store.PeerLinkPatch{PartnerURL: ptr(want)})
	if err != nil {
		t.Fatal(err)
	}
	if up.PartnerURL != want {
		t.Fatalf("partner_url = %q, want %q (query slash must survive)", up.PartnerURL, want)
	}
	// The path tail still canonicalizes.
	up, err = store.UpdatePeerLink(d, link.ID, store.PeerLinkPatch{PartnerURL: ptr("https://relay-b.example/v1/")})
	if err != nil {
		t.Fatal(err)
	}
	if up.PartnerURL != "https://relay-b.example/v1" {
		t.Fatalf("partner_url = %q, want the path slash stripped", up.PartnerURL)
	}
}

// #136 mirror of checkConnSlugFree on the link side: a fresh link claims the
// fallback "partner" namespace, so a create is refused when a HANDSHAKED
// link's partner_name already sanitizes to it — deleting either side would
// sweep the survivor's <slug>/ groups. Never-handshaked links do not claim
// the literal (the normal two-pending-link bootstrap stays legal, pinned by
// the control below).
func TestPeerLinkSlugVsHandshakedLink(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	// Control: two pending links coexist (neither claims a namespace yet).
	if _, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "", store.PeerDirListener); err != nil {
		t.Fatalf("second pending link err = %v, want success (bootstrap)", err)
	}
	// Stamp the first link with a partner whose name sanitizes to the
	// fallback literal: it now OWNS "partner/".
	var lid int64
	if err := d.QueryRow(`SELECT id FROM peering_links ORDER BY id LIMIT 1`).Scan(&lid); err != nil {
		t.Fatal(err)
	}
	if err := store.TouchPeerLink(d, lid, time.Now().UTC().Format(time.RFC3339), "v1", "Partner"); err != nil {
		t.Fatal(err)
	}
	_, _, err := store.CreatePeerLink(d, "to-c", "https://relay-c.example", "tok", store.PeerDirListener)
	if !errors.Is(err, store.ErrPeerLinkConfig) {
		t.Fatalf("create on a link-held namespace err = %v, want ErrPeerLinkConfig", err)
	}
	if !strings.Contains(err.Error(), `"partner"`) || !strings.Contains(err.Error(), "peering link") {
		t.Errorf("error %q must name the colliding slug and the holding link", err)
	}
}

// SetPeerLinkSharePatch (#135): a nil half keeps the stored half, resolved
// inside the setter's own transaction. The handler used to read the list,
// overlay the body and write both halves back as two separate transactions,
// so two concurrent partial PUTs each merged a stale half and the last
// commit silently reverted the other.
func TestSetPeerLinkSharePatch(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-b", "https://relay-b.example", "tok", store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateBackend(d, "local", "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up-a", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(d, "pool-a")
	if err != nil {
		t.Fatal(err)
	}
	// Seed both halves.
	if err := store.SetPeerLinkShare(d, link.ID, []int64{m.ID}, []int64{g.ID}); err != nil {
		t.Fatal(err)
	}
	// Patch the model half only: the group half survives, and the resolved
	// halves come back for the caller's audit line.
	empty := []int64{}
	mRes, gRes, err := store.SetPeerLinkSharePatch(d, link.ID, &empty, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(mRes) != 0 || len(gRes) != 1 || gRes[0] != g.ID {
		t.Fatalf("patch returned %v/%v, want []/[%d]", mRes, gRes, g.ID)
	}
	mids, gids, err := store.PeerLinkShare(context.Background(), d, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(mids) != 0 || len(gids) != 1 || gids[0] != g.ID {
		t.Fatalf("stored = %v/%v, want []/[%d]", mids, gids, g.ID)
	}
	// Patch the group half only: the (now empty) model half survives.
	groups := []int64{}
	if _, _, err := store.SetPeerLinkSharePatch(d, link.ID, nil, &groups); err != nil {
		t.Fatal(err)
	}
	if mids, gids, err = store.PeerLinkShare(context.Background(), d, link.ID); err != nil || len(mids) != 0 || len(gids) != 0 {
		t.Fatalf("after empty group patch = %v/%v (%v)", mids, gids, err)
	}
	// Unknown link: ErrNotFound (the handler's 404 door).
	if _, _, err := store.SetPeerLinkSharePatch(d, 999, nil, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown link err = %v, want ErrNotFound", err)
	}
}
