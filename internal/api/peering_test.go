// Admin peering API (ticket #46): link CRUD with the mint-once token, the
// no-pin rule, the save-time CA probe (hard cert failures refuse, transient
// probe failures warn), the share editor, and the admin gate.
package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// becomeNamedHub makes this test box a named hub — the precondition the
// store enforces for any link create.
func becomeNamedHub(t *testing.T, e *testEnv) {
	t.Helper()
	if err := store.PutFederationSettings(e.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
}

func createLink(t *testing.T, e *testEnv, body string) *http.Response {
	t.Helper()
	return e.do(t, "POST", "/api/admin/peering/links", body, login(t, e))
}

func TestPeerLinkAdminCRUD(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())

	// Precondition gate: no links without role=hub + fed_name.
	resp := createLink(t, e, `{"name":"to-b","partner_url":"https://127.0.0.1:1","direction":"listener"}`)
	if body := bodyString(t, resp); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "role=hub") {
		t.Fatalf("create before hub role = %d %s, want 400 role=hub", resp.StatusCode, body)
	}
	becomeNamedHub(t, e)

	// Create: 201, mint-once hp- token, and a soft warning — the probe
	// could not reach the endpoint (refused), which is NOT a save refusal.
	resp = createLink(t, e, `{"name":"to-b","partner_url":"https://127.0.0.1:1","direction":"listener"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d, want 201 (%s)", resp.StatusCode, bodyString(t, resp))
	}
	var created struct {
		Link      store.PeerLink `json:"link"`
		PeerToken string         `json:"peer_token"`
		Warning   string         `json:"warning"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(created.PeerToken, "hp-") || len(created.PeerToken) != 43 {
		t.Fatalf("minted token %q, want hp- + 40 hex", created.PeerToken)
	}
	if created.Link.State != store.PeerLinkPending || created.Link.Direction != store.PeerDirListener {
		t.Fatalf("created row = %+v, want pending/listener", created.Link)
	}
	if created.Link.PeerTokenSet {
		t.Error("fresh link reports peer_token_set before the swap")
	}

	// List: the minted token never rides a read path.
	resp = e.do(t, "GET", "/api/admin/peering/links", "", login(t, e))
	body := bodyString(t, resp)
	if strings.Contains(body, created.PeerToken) {
		t.Fatal("link list echoed the minted token")
	}
	if !strings.Contains(body, `"to-b"`) {
		t.Fatalf("link list = %s", body)
	}

	// PATCH: swap the partner token in (the out-of-band handover lands).
	patch := `{"peer_token":"hp-partnersecrettoken0000000000000000000000000"}`
	resp = e.do(t, "PATCH", "/api/admin/peering/links/1", patch, login(t, e))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch = %d %s", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()
	resp = e.do(t, "GET", "/api/admin/peering/links", "", login(t, e))
	body = bodyString(t, resp)
	if !strings.Contains(body, `"peer_token_set":true`) {
		t.Fatalf("after swap list = %s", body)
	}
	if strings.Contains(body, "hp-partnersecrettoken") {
		t.Fatal("list echoed the stored partner token")
	}

	// Rotate: fresh mint-once token, old one revoked at the verifier.
	resp = e.do(t, "POST", "/api/admin/peering/links/1/rotate", "", login(t, e))
	var rotated struct {
		PeerToken string `json:"peer_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rotated); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(rotated.PeerToken, "hp-") || rotated.PeerToken == created.PeerToken {
		t.Fatalf("rotate token = %q, want a fresh hp- token", rotated.PeerToken)
	}

	// Status + kick answer for the right id; unknown id is 404.
	resp = e.do(t, "GET", "/api/admin/peering/links/1/status", "", login(t, e))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d %s", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()
	if resp = e.do(t, "POST", "/api/admin/peering/links/999/kick", "", login(t, e)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("kick unknown = %d, want 404", resp.StatusCode)
		resp.Body.Close()
	}

	// Delete: row gone, share rows cascade.
	resp = e.do(t, "DELETE", "/api/admin/peering/links/1", "", login(t, e))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d %s", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()
	resp = e.do(t, "GET", "/api/admin/peering/links", "", login(t, e))
	if body = bodyString(t, resp); !strings.Contains(body, "[") || strings.Contains(body, "to-b") {
		t.Fatalf("after delete list = %s", body)
	}
}

func TestPeerLinkPinRefused(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	becomeNamedHub(t, e)
	// Peering is CA-cert-only: there is no pin to configure, and offering
	// one must be a loud refusal, not a silently dropped field.
	resp := createLink(t, e, `{"name":"to-b","partner_url":"https://127.0.0.1:1","direction":"listener","pin":"aa:bb"}`)
	if body := bodyString(t, resp); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "pinning") {
		t.Fatalf("create with pin = %d %s, want 400 pinning", resp.StatusCode, body)
	}
	if _, _, err := store.CreatePeerLink(e.db, "x", "https://127.0.0.1:1", "t", store.PeerDirListener); err != nil {
		t.Fatal(err)
	}
	resp = e.do(t, "PATCH", "/api/admin/peering/links/1", `{"hub_pin":"aa:bb"}`, login(t, e))
	if body := bodyString(t, resp); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "pinning") {
		t.Fatalf("patch with pin = %d %s, want 400 pinning", resp.StatusCode, body)
	}
}

func TestPeerLinkCACertProbe(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	becomeNamedHub(t, e)
	// A live endpoint with a self-signed (not CA-valid) certificate is a
	// HARD refusal: the dialer would never trust it, forever.
	bad := httptest.NewTLSServer(http.NotFoundHandler())
	defer bad.Close()
	resp := createLink(t, e, `{"name":"to-b","partner_url":"`+bad.URL+`","direction":"dialer"}`)
	body := bodyString(t, resp)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "CA-valid") {
		t.Fatalf("self-signed endpoint = %d %s, want 400 CA-valid", resp.StatusCode, body)
	}
	// And nothing was stored.
	resp = e.do(t, "GET", "/api/admin/peering/links", "", login(t, e))
	if body = bodyString(t, resp); strings.Contains(body, "to-b") {
		t.Fatalf("probe refusal still stored the link: %s", body)
	}
}

func TestPeerLinkShareEditor(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	becomeNamedHub(t, e)
	if _, _, err := store.CreatePeerLink(e.db, "to-b", "https://127.0.0.1:1", "t", store.PeerDirListener); err != nil {
		t.Fatal(err)
	}
	// Candidates + empty current list.
	resp := e.do(t, "GET", "/api/admin/peering/links/1/share", "", login(t, e))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("share get = %d %s", resp.StatusCode, bodyString(t, resp))
	}
	var share struct {
		ModelIDs      []int64 `json:"model_ids"`
		GroupIDs      []int64 `json:"group_ids"`
		CandidateMods []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"candidate_models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(share.ModelIDs) != 0 || len(share.GroupIDs) != 0 {
		t.Fatalf("fresh share list = %+v, want empty", share)
	}
	// PUT a list naming a model that does not exist: the store refuses
	// (400), the list is untouched.
	resp = e.do(t, "PUT", "/api/admin/peering/links/1/share", `{"model_ids":[999]}`, login(t, e))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("share put bogus id = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	// An empty replace is legal (shares nothing).
	resp = e.do(t, "PUT", "/api/admin/peering/links/1/share", `{"model_ids":[],"group_ids":[]}`, login(t, e))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("share put empty = %d %s", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()
	// Unknown link: 404 on both halves of the editor.
	if resp = e.do(t, "GET", "/api/admin/peering/links/99/share", "", login(t, e)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("share get unknown = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestPeerLinkAdminGate(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	alice := userToken(t, e, "alice")
	// The whole peering surface is admin-only.
	for _, step := range []struct{ method, path string }{
		{"GET", "/api/admin/peering/links"},
		{"POST", "/api/admin/peering/links"},
	} {
		resp := e.do(t, step.method, step.path, `{}`, alice)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s %s as user = %d, want 403", step.method, step.path, resp.StatusCode)
		}
		resp.Body.Close()
		resp = e.do(t, step.method, step.path, `{}`, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s anonymous = %d, want 401", step.method, step.path, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

// ocr M5: the peering listener's WS upgrade is unauthenticated until the
// first frame proves the link secret, so the upgrade itself must not be free.
// PeerConnectLimit is a per-source-IP gate on the connect tier: a flood from
// one IP drains its bucket and gets 429 (pre-upgrade, before the shed-burning
// silent-upgrade could pile up). Remove the gate and no request is ever refused.
func TestPeerConnectLimitThrottles(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	upgraded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusSwitchingProtocols) // stand-in for a successful upgrade
	})
	h := e.api.PeerConnectLimit(upgraded)
	// The connect tier is burst 10; a same-IP flood past it must hit 429.
	var saw429, sawUpgrade int
	for i := 0; i < 40; i++ {
		req := httptest.NewRequest("GET", "/federation/v1/peer-connect", nil)
		req.RemoteAddr = "203.0.113.9:5555" // one source IP
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		switch rec.Code {
		case http.StatusTooManyRequests:
			saw429++
		case http.StatusSwitchingProtocols:
			sawUpgrade++
		}
	}
	if saw429 == 0 {
		t.Fatalf("peer-connect flood from one IP was never throttled (upgrades=%d, want some 429)", sawUpgrade)
	}
	if sawUpgrade == 0 {
		t.Fatal("no request was allowed through — the gate is not a limiter")
	}
}

// Ticket #90: an empty partner_url is a legitimate LISTENER link state — the
// partner dials THIS box, so the listener-side operator often has no partner
// address yet. A dialer link without one has nothing to dial, so it stays
// required there.
func TestPeerLinkListenerEmptyPartnerURL(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	becomeNamedHub(t, e)
	admin := login(t, e)

	// Create a listener link with NO partner_url: 201, and the row honestly
	// carries the empty URL (the list shows the empty state, not a lie).
	resp := createLink(t, e, `{"name":"waiting","partner_url":"","direction":"listener"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("listener create without partner_url = %d %s, want 201", resp.StatusCode, bodyString(t, resp))
	}
	var created struct {
		Link store.PeerLink `json:"link"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if created.Link.PartnerURL != "" {
		t.Errorf("listener link partner_url = %q, want empty", created.Link.PartnerURL)
	}
	resp = e.do(t, "GET", "/api/admin/peering/links", "", admin)
	body := bodyString(t, resp)
	if !strings.Contains(body, `"partner_url":""`) {
		t.Errorf("link list = %s, want the empty partner_url shown honestly", body)
	}

	// A dialer link without a URL is still refused — with its own honest
	// reason, not the generic https-shape phrase.
	resp = createLink(t, e, `{"name":"nowhere","partner_url":"","direction":"dialer"}`)
	if body := bodyString(t, resp); resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "dialer") {
		t.Fatalf("dialer create without partner_url = %d %s, want 400 naming the dialer", resp.StatusCode, body)
	}

	// PATCH: the listener's URL can be filled in later (the partner shared
	// theirs) and cleared again — both legal for a listener.
	resp = e.do(t, "PATCH", "/api/admin/peering/links/1", `{"partner_url":"https://127.0.0.1:1"}`, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch listener url = %d %s", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()
	resp = e.do(t, "PATCH", "/api/admin/peering/links/1", `{"partner_url":""}`, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear listener url = %d %s, want 200", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()

	// #90 review: a DIRECTION-ONLY PATCH must not smuggle a URL-less listener
	// into the dialer role — neither half is illegal alone (listener-without-
	// URL is the bootstrap state, a dialer-with-URL is normal), the effective
	// combination is undialable and would redial forever. Refused, row intact.
	resp = e.do(t, "PATCH", "/api/admin/peering/links/1", `{"direction":"dialer"}`, admin)
	if body := bodyString(t, resp); resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "dialer") {
		t.Fatalf("direction-only flip to dialer = %d %s, want 400 naming the dialer", resp.StatusCode, body)
	}
	resp = e.do(t, "GET", "/api/admin/peering/links", "", admin)
	body = bodyString(t, resp)
	if !strings.Contains(body, `"direction":"listener"`) {
		t.Errorf("link after the refused flip = %s, want the row still a listener", body)
	}
	// The same flip WITH a valid URL is the legal path: direction and URL
	// arrive together, the effective state is dialable.
	resp = e.do(t, "PATCH", "/api/admin/peering/links/1",
		`{"direction":"dialer","partner_url":"https://127.0.0.1:1"}`, admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("direction+url flip to dialer = %d %s, want 200", resp.StatusCode, bodyString(t, resp))
	}
	var flipped struct {
		Direction  string `json:"direction"`
		PartnerURL string `json:"partner_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&flipped); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if flipped.Direction != "dialer" || flipped.PartnerURL != "https://127.0.0.1:1" {
		t.Errorf("flipped link = %+v, want dialer + the new URL", flipped)
	}

	// A dialer link cannot have its URL cleared — same rule as create. The
	// "nowhere" create above was refused, so this dialer is link 2.
	resp = createLink(t, e, `{"name":"dial","partner_url":"https://127.0.0.1:1","direction":"dialer"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("dialer create = %d %s", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()
	resp = e.do(t, "PATCH", "/api/admin/peering/links/2", `{"partner_url":""}`, admin)
	if body := bodyString(t, resp); resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "dialer") {
		t.Fatalf("clear dialer url = %d %s, want 400 naming the dialer", resp.StatusCode, body)
	}
}

// #96 e2e, conn direction: a hub connection whose derived slug lands in a
// peering partner's <slug>/ namespace is refused at create AND at the
// slug-moving PATCH — the honest 400 names the slug and the link holding
// it (either teardown prune would otherwise sweep the other's groups).
func TestHubConnSlugConflictWithPeerLink(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	becomeNamedHub(t, e)
	resp := createLink(t, e, `{"name":"to-b","partner_url":"https://127.0.0.1:1","direction":"listener"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("link create = %d, want 201 (%s)", resp.StatusCode, bodyString(t, resp))
	}
	var created struct {
		Link store.PeerLink `json:"link"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// The handshake lands the partner federation name (TouchPeerLink is its
	// only writer) — the link now namespaces everything under alpha-corp.
	if err := store.TouchPeerLink(e.db, created.Link.ID,
		time.Now().UTC().Format(time.RFC3339), "v1", "Alpha Corp"); err != nil {
		t.Fatal(err)
	}
	admin := login(t, e)

	resp = e.do(t, "POST", "/api/admin/federation/connections",
		`{"label":"Alpha Corp","hub_url":"https://a.example.fi","fed_token":"fed-x"}`, admin)
	if body := bodyString(t, resp); resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "alpha-corp") || !strings.Contains(body, "peering link") {
		t.Fatalf("colliding conn create = %d %s, want 400 naming alpha-corp + the link", resp.StatusCode, body)
	}

	// A clean connection creates fine, then renaming it INTO the namespace
	// is the same honest 400 (the slug re-derives).
	resp = e.do(t, "POST", "/api/admin/federation/connections",
		`{"label":"Beta","hub_url":"https://b.example.fi","fed_token":"fed-y"}`, admin)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("clean conn create = %d, want 201 (%s)", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()
	resp = e.do(t, "PATCH", "/api/admin/federation/connections/1", `{"label":"Alpha Corp"}`, admin)
	if body := bodyString(t, resp); resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "alpha-corp") {
		t.Fatalf("colliding rename = %d %s, want 400 naming alpha-corp", resp.StatusCode, body)
	}
}

// #96 e2e, link direction (symmetric): a fresh link claims the fallback
// namespace "partner" until the handshake names the partner — creating it
// while a hub connection materializes under that slug is a 400 naming the
// slug and the connection holding it.
func TestPeerLinkSlugConflictWithHubConn(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	becomeNamedHub(t, e)
	resp := e.do(t, "POST", "/api/admin/federation/connections",
		`{"label":"Partner","hub_url":"https://p.example.fi","fed_token":"fed-x"}`, login(t, e))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("conn create = %d, want 201 (%s)", resp.StatusCode, bodyString(t, resp))
	}
	resp.Body.Close()

	resp = createLink(t, e, `{"name":"to-b","partner_url":"https://127.0.0.1:1","direction":"listener"}`)
	if body := bodyString(t, resp); resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "partner") || !strings.Contains(body, "hub connection") {
		t.Fatalf("colliding link create = %d %s, want 400 naming partner + the connection", resp.StatusCode, body)
	}
}
