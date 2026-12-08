// Two-relay end-to-end (plan 2026-11-22-relay-federation, task 3): a hub
// and one or two spokes run IN THIS PROCESS — each with its own SQLite DB,
// proxy pipeline and fed.Manager — sharing nothing but the WebSocket
// channel, and each proxying to its own mock engine. This is the only test
// layer that proves catalog sync, materialization, the tunnel, the transit
// path and the serving gates actually fit together.
package fed_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/fed"
	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
	"llm-relay/internal/tlscert"
	"llm-relay/internal/usage"
)

// ------------------------------------------------------------ mock engine

// engine is a stand-in llama.cpp: it answers chat completions with a body
// carrying its marker (so a test can prove WHICH engine served a request),
// optionally delays (to hold requests open), and records context
// cancellations (to prove CancelFrame reaches the serving side's upstream).
type engine struct {
	srv      *httptest.Server
	marker   string
	delay    time.Duration
	hits     atomic.Int32
	canceled atomic.Int32
}

func newEngine(t *testing.T, marker string, delay time.Duration) *engine {
	t.Helper()
	e := &engine{marker: marker, delay: delay}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"mock"}`)
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		var in struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &in)
		if e.delay > 0 {
			select {
			case <-time.After(e.delay):
			case <-r.Context().Done():
				e.canceled.Add(1)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c1","object":"chat.completion","model":%q,`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"from-%s"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":10,"completion_tokens":5}}`, in.Model, e.marker)
	})
	mux.HandleFunc("POST /v1/images/generations", func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"created":1,"data":[{"b64_json":"aGk="}]}`)
	})
	// #125: the Responses dialect is plain JSON too — the transit fairness
	// pin speaks it through this same stub (usage in the Responses shape:
	// input_tokens/output_tokens).
	mux.HandleFunc("POST /v1/responses", func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		var in struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &in)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"r1","object":"response","status":"completed","model":%q,`+
			`"output":[{"type":"message","role":"assistant","content":`+
			`[{"type":"output_text","text":"from-%s"}]}],"output_text":"from-%s",`+
			`"usage":{"input_tokens":10,"output_tokens":5}}`, in.Model, e.marker, e.marker)
	})
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	return e
}

// ------------------------------------------------------------ relay harness

// safeBuf collects a Manager's log lines for assertions (log.Logger is
// concurrent-safe; the buffer behind it must be too).
type safeBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *safeBuf) has(sub string) bool { return strings.Contains(b.String(), sub) }

// relay is one full llm-relay instance minus the listening sockets: DB,
// proxy pipeline, fed.Manager, and an httptest server exposing its /v1
// surface (plus the hub's connect endpoint).
type relay struct {
	t    *testing.T
	name string
	db   *sql.DB
	mgr  *fed.Manager
	ph   *proxy.Handler // proxy pipeline — tests wire tier hooks on it
	logs *safeBuf
	srv  *httptest.Server
	// pin is srv's TLS certificate fingerprint (plan 2026-11-24-remote-tls-v1:
	// the federation channel is TLS-only, so spokes dial the hub over TLS
	// and pin this). client trusts srv's self-signed test cert.
	pin    string
	client *http.Client
	key    string // a client API key for /v1 calls
	uid    int64

	mu      sync.Mutex
	engines map[string]*engine // engines by model name, for hit counting
}

func newRelay(t *testing.T, name string) *relay {
	return newRelayOpts(t, name, nil)
}

// newRelayOpts builds a relay with a hook to tune the fed.Options before
// the manager is constructed (ticket #46: a peering dialer needs its
// partner's TLS-trusting client baked into Options).
func newRelayOpts(t *testing.T, name string, tune func(*fed.Options)) *relay {
	t.Helper()
	d := migratedDB(t)
	hash, _ := auth.HashPassword("x")
	u, err := store.CreateUser(d, name, "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	plain, kh, prefix, _ := auth.GenerateAPIKey()
	if _, err := store.CreateKey(d, u.ID, "t", kh, prefix); err != nil {
		t.Fatal(err)
	}
	rec := usage.NewRecorder(d)
	rec.Start()
	logs := &safeBuf{}
	ph := proxy.New(d, rec, false)
	o := fed.Options{
		Log:             log.New(logs, "", 0),
		PingInterval:    500 * time.Millisecond,
		PongTimeout:     400 * time.Millisecond,
		HelloTimeout:    3 * time.Second,
		CatalogDebounce: 30 * time.Millisecond,
		BackoffMin:      40 * time.Millisecond,
		BackoffMax:      200 * time.Millisecond,
		StableAfter:     time.Hour,
		InstanceName:    name,
		Version:         "test",
	}
	if tune != nil {
		tune(&o)
	}
	mgr := fed.NewManager(d, &o)
	ph.Fed = mgr
	ph.Health.Synthetic = mgr.SyntheticOnline
	// Hub transit frames consult the proxy's cached red verdict (ticket
	// #26) — the same wiring main.go does. Default limit off = inert.
	mgr.SetRedGate(ph.RedCheckUser)
	// Transit metering goes through the recorder (#194) — the same wiring
	// main.go does, so the integration tests exercise the async path.
	mgr.SetMeter(rec)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", ph.Chat)
	// #125: the relay's own mux carries the responses route (as production
	// does) so the transit fairness pin exercises the real serve path.
	mux.HandleFunc("POST /v1/responses", ph.Responses)
	// #118: the relay's own mux carries the image route (as production
	// does) so the fed refusal test proves the tunnel gate fires even when
	// the local mux would serve the path.
	mux.HandleFunc("POST /v1/images/generations", ph.Images)
	mux.HandleFunc("GET /v1/models", ph.Models)
	mgr.AttachServe(mux)
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(func() { srv.Close() })
	t.Cleanup(func() { mgr.Close() })
	t.Cleanup(func() { rec.Close(2 * time.Second) })
	return &relay{t: t, name: name, db: d, mgr: mgr, ph: ph, logs: logs, srv: srv,
		pin: pinOf(srv), client: srv.Client(),
		key: plain, uid: u.ID, engines: map[string]*engine{}}
}

// pinOf is the fingerprint an httptest TLS server's cert presents — the
// value a spoke's hub_pin must carry to trust it.
func pinOf(srv *httptest.Server) string {
	return tlscert.Fingerprint(srv.Certificate().Raw)
}

// becomeHub flips role=hub and re-reads settings.
func (r *relay) becomeHub() {
	r.t.Helper()
	// The role key is written directly, not through PutFederationSettings:
	// #90 made fed_name required on a hub SAVE, but these runtime tests
	// exercise the role itself, and a nameless hub stays a reachable state
	// (validation is on save only — an upgraded box keeps its stored
	// settings). Tests that need a named hub set FedName explicitly.
	if err := store.SetSetting(r.db, store.SettingFedRole, store.FedRoleHub); err != nil {
		r.t.Fatal(err)
	}
	r.mgr.Reload()
}

// Ticket #90: a STANDBY spoke — role=spoke with ZERO hub connections — must
// reconcile to a clean idle: Reload succeeds, the role reads spoke, no
// channel is live, and repeated Reloads stay quiet (no dialer error loop,
// nothing to dial and nothing logged about it).
func TestStandbySpokeDialerIdle(t *testing.T) {
	r := newRelay(t, "standby")
	if err := store.PutFederationSettings(r.db, store.FederationSettings{Role: store.FedRoleSpoke}); err != nil {
		t.Fatal(err)
	}
	before := r.logs.String()
	for i := 0; i < 3; i++ {
		if err := r.mgr.Reload(); err != nil {
			t.Fatalf("reload %d = %v, want a clean no-op", i, err)
		}
	}
	if r.mgr.Role() != store.FedRoleSpoke {
		t.Errorf("role = %q, want spoke", r.mgr.Role())
	}
	if ok, name, ver := r.mgr.SpokeStatus(); ok || name != "" || ver != "" {
		t.Errorf("spoke status = %v %q %q, want idle with no channel", ok, name, ver)
	}
	if added := r.logs.String()[len(before):]; strings.Contains(added, "dial") {
		t.Errorf("a spoke with nothing to dial logged dialer activity:\n%s", added)
	}
}

// enroll creates a peer (server token) on the hub, owned by the relay's
// own user.
func (r *relay) enroll(name string) (*store.Peer, string) {
	r.t.Helper()
	return r.enrollAs(name, r.uid)
}

// enrollAs creates a peer owned by a specific user (tests credit distinct
// owners to different spokes).
func (r *relay) enrollAs(name string, owner int64) (*store.Peer, string) {
	r.t.Helper()
	p, tok, err := store.CreatePeer(r.db, name, owner)
	if err != nil {
		r.t.Fatal(err)
	}
	return p, tok
}

// serveConnect mounts the hub's WS connect endpoint on its public mux.
func (r *relay) serveConnect() {
	r.t.Helper()
	r.srv.Config.Handler.(*http.ServeMux).HandleFunc("GET /federation/v1/connect",
		func(w http.ResponseWriter, req *http.Request) {
			tok := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			p, err := store.GetPeerByKeyHash(r.db, auth.HashKey(tok))
			if err != nil || !p.Enabled {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			r.mgr.ServeHub(w, req, p)
		})
}

// becomeSpoke flips role=spoke pointed at hub (TLS + fingerprint pin,
// plan 2026-11-24-remote-tls-v1) and re-reads settings.
func (r *relay) becomeSpoke(hub *relay, token string) {
	r.t.Helper()
	if err := store.PutFederationSettings(r.db, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: hub.srv.URL, HubToken: token, HubPin: hub.pin,
	}); err != nil {
		r.t.Fatal(err)
	}
	r.mgr.Reload()
}

// shareLocal creates a local backend+model on this relay and shares it
// with the federation (fed_visibility=all). Returns the model row.
func (r *relay) shareLocal(name, marker string) *store.Model {
	r.t.Helper()
	e := newEngine(r.t, marker, 0)
	return r.shareLocalEngine(name, e)
}

func (r *relay) shareLocalEngine(name string, e *engine) *store.Model {
	r.t.Helper()
	r.mu.Lock()
	r.engines[name] = e
	r.mu.Unlock()
	b, err := store.CreateBackend(r.db, "engine-"+name, e.srv.URL, "")
	if err != nil {
		r.t.Fatal(err)
	}
	m, err := store.CreateModel(r.db, b.ID, name+"-up", name)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(r.db, m.ID, store.FedVisAll, nil); err != nil {
		r.t.Fatal(err)
	}
	// Mirror the API layer's hook: a sharing change re-triggers the
	// (debounced) catalog push.
	r.mgr.CatalogChanged()
	return m
}

// relayedBase is the synthetic backend a SPOKE carries for a peer that its
// PRIMARY hub connection relays (ticket #24: peer://c<conn>.<peer>, so two
// hubs numbering the same peer differently never share a backend).
func relayedBase(t *testing.T, spoke *relay, peerID int64) string {
	t.Helper()
	id, ok := store.PrimaryHubConnectionID(spoke.db)
	if !ok {
		t.Fatal("spoke has no hub connection")
	}
	return store.PeerBackendURLVia(id, peerID)
}

// forgeSyntheticModel plants a model row on a synthetic backend without any
// catalog frame behind it — the stale/forged-catalog shape the serving
// gates must catch. kind is "hub" or a peer id string ("5").
func (r *relay) forgeSyntheticModel(kind, name string) {
	r.t.Helper()
	base := "hub://federation"
	if kind != "hub" {
		base = "peer://" + kind
	}
	var bid int64
	err := r.db.QueryRow(`SELECT id FROM backends WHERE base_url=?`, base).Scan(&bid)
	if err == sql.ErrNoRows {
		b, cerr := store.CreateBackend(r.db, "forged "+base, base, "")
		if cerr != nil {
			r.t.Fatal(cerr)
		}
		bid = b.ID
	} else if err != nil {
		r.t.Fatal(err)
	}
	if _, err := store.CreateModel(r.db, bid, name+"-up", name); err != nil {
		r.t.Fatal(err)
	}
}

// acceptAllPrices (#124): the admin's YES — accepts the birth gate on every
// materialized row of this relay. Every provider price (first materialization
// included) needs acceptance before the row serves or is listed, so tests
// that merely want to SERVE a borrowed model run this after the materialization
// poll. It only ever accepts gated rows, so it is a no-op on accepted or local
// rows and safe to call repeatedly. The gate's own tests do not call it.
func (r *relay) acceptAllPrices(t *testing.T) {
	r.t.Helper()
	rows, err := r.db.Query(`SELECT id FROM models WHERE price_pending=1`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if _, err := store.AcceptFedModelPrice(r.db, id); err != nil {
			// Any error is fatal (#124 review): a gated row read here must
			// still be gated when the accept lands — nothing may clear a
			// gate behind the admin's back (if ErrInvalid ever returns
			// here, something is auto-clearing again — do not tolerate it).
			t.Fatalf("accept price on model %d: %v", id, err)
		}
	}
	if len(ids) > 0 && r.mgr != nil {
		// Mirror the production accept door (#124): an accept un-withholds
		// rows from downstream pushes, so the catalog must be re-pushed.
		r.mgr.CatalogChanged()
	}
}

// ------------------------------------------------------------ client helpers

func (r *relay) get(path string) (*http.Response, []byte) {
	r.t.Helper()
	req, _ := http.NewRequest("GET", r.srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+r.key)
	resp, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func (r *relay) chat(model, session string) (*http.Response, []byte) {
	return r.chatCtx(context.Background(), model, session)
}

// responses POSTs one Responses-dialect request ({"model","input"}) — the
// shape a Codex-style client sends (#125).
func (r *relay) responses(model string) (*http.Response, []byte) {
	r.t.Helper()
	body := fmt.Sprintf(`{"model":%q,"input":"hello there friend"}`, model)
	req, _ := http.NewRequest("POST", r.srv.URL+"/v1/responses", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+r.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

func (r *relay) chatCtx(ctx context.Context, model, session string) (*http.Response, []byte) {
	r.t.Helper()
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello there friend"}]}`, model)
	req, _ := http.NewRequestWithContext(ctx, "POST", r.srv.URL+"/v1/chat/completions",
		strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+r.key)
	req.Header.Set("Content-Type", "application/json")
	if session != "" {
		req.Header.Set("X-Session-Id", session)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

func modelsList(body []byte) string {
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &out)
	names := make([]string, 0, len(out.Data))
	for _, d := range out.Data {
		names = append(names, d.ID)
	}
	return strings.Join(names, ",")
}

func poll(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(fedWaitTimeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func countRows(db *sql.DB, q string, args ...any) int {
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		return -1
	}
	return n
}

// countRowsEventually polls countRows until it reaches want or the deadline
// passes. Usage rows land via the async recorder goroutine, so counting
// right after a response races the insert — a latent flake that #40
// surfaced when store changes invalidated the package's test cache and it
// ran under full CI load.
func countRowsEventually(t *testing.T, db *sql.DB, want int, q string, args ...any) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		n := countRows(db, q, args...)
		if n >= want || time.Now().After(deadline) {
			return n
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// tunnelReq injects one raw Req frame from the hub straight to peer peerID
// and returns the served status + body. This is the shape of a malicious or
// compromised hub naming whatever it likes at a spoke — no hub-side catalog
// or proxy path involved.
func (r *relay) tunnelReq(t *testing.T, peerID int64, model string) (int, string) {
	t.Helper()
	id := fmt.Sprintf("probe-%d", time.Now().UnixNano())
	ch, release, err := r.mgr.Hub().OpenRequest(peerID, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello there friend"}]}`, model)
	if err := r.mgr.Send(peerID, &fed.Req{T: fed.TReq, ID: id, Method: "POST",
		Path: "/v1/chat/completions", Body: []byte(body)}); err != nil {
		t.Fatal(err)
	}
	var status int
	var text strings.Builder
	deadline := time.After(fedWaitTimeout)
	for {
		select {
		case f := <-ch:
			switch fr := f.(type) {
			case *fed.Res:
				status = fr.Status
			case *fed.ResBody:
				text.Write(fr.Data)
			case *fed.ResEnd:
				if fr.Error != "" {
					return status, fr.Error
				}
				return status, text.String()
			}
		case <-deadline:
			t.Fatalf("timeout waiting for tunnel response to %q", model)
		}
	}
}

// federationUp is the shared setup: hub + one spoke sharing model "alpha",
// returning the peer row and the spoke's local model.
func federationUp(t *testing.T) (hub, spoke *relay, peer *store.Peer) {
	t.Helper()
	hub = newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke = newRelay(t, "spoke-a")
	spoke.shareLocal("alpha", "spoke-a")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online at hub", func() bool { return hub.mgr.Online(peer.ID) })
	pollLog(t, spoke, hub)("alpha materialized at hub", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='alpha' AND b.base_url=?`, store.PeerBackendURL(peer.ID)) == 1
	})
	// #124: the materialized row is BORN gated — the hub admin accepts it so
	// the shared baseline serves, exactly the pre-#124 starting state these
	// tests were written against. Gate tests re-gate via price changes.
	hub.acceptAllPrices(t)
	return
}

// pollLog is poll plus a relay log dump on timeout (materialization
// failures are otherwise invisible: every step logs instead of erroring).
func pollLog(t *testing.T, relays ...*relay) func(string, func() bool) {
	return func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(fedWaitTimeout)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		for _, r := range relays {
			t.Logf("---- %s logs ----\n%s", r.name, r.logs.String())
		}
		t.Fatalf("timeout waiting for %s", what)
	}
}

// ------------------------------------------------------------ tests

// Advertise → materialize → visible in /v1/models → served through the
// tunnel end-to-end, metered double-entry: the hub meters its own client
// (consumed, counterparty = the hosting peer) and the spoke records what
// it served (served, fed_user = the hub-stamped consumer name).
func TestAdvertiseMaterializeServe(t *testing.T) {
	hub, spoke, peer := federationUp(t)

	resp, body := hub.get("/v1/models")
	if resp.StatusCode != 200 || !strings.Contains(modelsList(body), "alpha") {
		t.Fatalf("hub /v1/models = %d %s", resp.StatusCode, body)
	}

	resp, body = hub.chat("alpha", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-a") {
		t.Fatalf("tunneled chat = %d %s", resp.StatusCode, body)
	}

	poll(t, "hub usage pair", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='alpha'`) == 2
	})
	// The hub meters its OWN client normally (the client's key) and stamps
	// the row consumed: the hub's account spent the peer's capacity. The
	// synthetic federation key appears when a SPOKE asks the hub (see
	// TestNotSharedAbsentAndForbidden) — and on the hub's own mirrored
	// served rows.
	if n := countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE api_key_id=1
		AND fed_direction='consumed' AND fed_peer_id=?`, peer.ID); n != 1 {
		t.Errorf("hub metered %d consumed rows on the client key, want 1", n)
	}
	// The hub's double-entry mirror: the hosting peer's owner is credited
	// with serving the same counts (uniform convention: the served row's
	// fed_peer_id names the HOST it credits — the same peer the consumed
	// row names; fed_user names the consuming hub user).
	poll(t, "hub mirrored served row", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='alpha'
			AND fed_direction='served' AND fed_user='hub' AND fed_peer_id=?
			AND api_key_id=0 AND user_id=? AND prompt_tokens=10 AND completion_tokens=5`,
			peer.ID, hub.uid) == 1
	})
	// The spoke serves with metering (task 4): a served row for the
	// federation identity, the hub-stamped consumer name, real token
	// counts from the engine's usage payload, and no local peer row
	// (the hub has no peers entry on a spoke → fed_peer_id NULL).
	poll(t, "spoke served row", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM usage_log WHERE fed_direction='served'
			AND fed_user='hub' AND fed_peer_id IS NULL AND prompt_tokens=10
			AND completion_tokens=5 AND model_requested='alpha'`) == 1
	})
	if n := countRows(spoke.db, `SELECT COUNT(*) FROM usage_log WHERE fed_direction=''`); n != 0 {
		t.Errorf("spoke recorded %d unstamped rows, want 0", n)
	}

	// #152: the key-name snapshot belongs to a REAL key row. Both federation
	// identities here authenticate as the synthetic key (api_key_id 0, Name
	// "federation"), and a name on such a row would beat the federation marker in
	// every reader — the admin bucket would lose its " · <peer>" suffix, the
	// History badge would degrade to plain text and the CSV would gain a key that
	// never existed. So: every synthetic row lands with key_name NULL, while the
	// hub's own client row keeps its key's real name.
	if n := countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE api_key_id=1
		AND fed_direction='consumed' AND key_name='t'`); n != 1 {
		t.Errorf("hub consumed row on the client key with key_name='t' = %d, want 1", n)
	}
	if n := countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE api_key_id=0
		AND key_name IS NOT NULL`); n != 0 {
		t.Errorf("hub wrote %d synthetic rows carrying a key_name, want 0 — a name on api_key_id 0 "+
			"beats the federation marker in every reader (#152)", n)
	}
	if n := countRows(spoke.db, `SELECT COUNT(*) FROM usage_log WHERE api_key_id=0
		AND key_name IS NOT NULL`); n != 0 {
		t.Errorf("spoke wrote %d synthetic rows carrying a key_name, want 0 (its serve identity is the "+
			"synthetic key, whose Name must never reach the row)", n)
	}
	// The admin by-key view keeps the peer suffix on the synthetic half of the
	// pair: the mirror credits the hosting peer, so it reads "federation ·
	// spoke-a" — not a bare marker, and not a key name.
	_, groups, _, err := store.SummarizeUsage(context.Background(), hub.db,
		&store.UsageFilter{AllUsers: true}, "key")
	if err != nil {
		t.Fatal(err)
	}
	buckets := map[string]int64{}
	for _, g := range groups {
		buckets[g.Key] = g.Requests
	}
	if buckets["federation · "+peer.Name] != 1 {
		t.Errorf("hub by-key buckets = %v, want a 'federation · %s' bucket for the mirrored served row",
			buckets, peer.Name)
	}
	if buckets["t"] != 1 {
		t.Errorf("hub by-key buckets = %v, want the client key 't' beside it", buckets)
	}
}

// A model the hub does not share never materializes on the spoke (404 for a
// typo'd name), and a forged materialized row for it is refused with 403
// at the hub's sharing gate — the stale/forged-catalog defense.
func TestNotSharedAbsentAndForbidden(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	// A hub-local model that stays unshared.
	hub.shareLocalEngine("secret", newEngine(t, "hub", 0))
	if err := store.SetModelFedVisibility(hub.db,
		mustModelID(t, hub.db, "secret"), store.FedVisOff, nil); err != nil {
		t.Fatal(err)
	}
	spoke := newRelay(t, "spoke-a")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })

	if _, body := spoke.get("/v1/models"); strings.Contains(modelsList(body), "secret") {
		t.Fatalf("unshared model leaked to spoke catalog: %s", body)
	}
	resp, _ := spoke.chat("secret", "")
	if resp.StatusCode != 404 {
		t.Fatalf("unknown model status = %d, want 404", resp.StatusCode)
	}

	spoke.forgeSyntheticModel("hub", "secret")
	resp, body := spoke.chat("secret", "")
	if resp.StatusCode != 403 || !strings.Contains(string(body), "not shared") {
		t.Fatalf("forged share = %d %s, want 403 not-shared", resp.StatusCode, body)
	}

	// The positive twin: a genuinely shared hub model materializes on the
	// spoke over hub://, is served by the hub, and the hub meters it on
	// the synthetic federation key against the peer's owner user. The
	// model lives on an unowned (server-owned) hub backend, so #47's free
	// rule applies: the row lands plain, unstamped (see below).
	hub.shareLocal("open", "hub")
	// Ticket #24: the row is namespaced (<slug>/<owner>/open) on the
	// connection-scoped hub://c<conn> backend, and keeps the hub's plain
	// name as its alias — which is what the spoke puts on the wire.
	pollLog(t, spoke, hub)("open materialized on spoke", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='open' AND m.name LIKE '%/open' AND b.base_url LIKE 'hub://c%'`) == 1
	})
	spoke.acceptAllPrices(t) // #124: born gated — accept so it serves
	resp, body = spoke.chat("open", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-hub") {
		t.Fatalf("spoke→hub chat = %d %s", resp.StatusCode, body)
	}
	// Ticket #47 changed what the hub stamps here: "open" lives on an
	// UNOWNED hub backend = server-owned, and a server-owned model is free
	// for the whole federation family — so the hub meters the peer's
	// request as a PLAIN row (nominal cost kept as info, federation key,
	// no consumed stamp, no credit: nobody pays). The consumed stamp stays
	// reserved for user-owned hub hardware (the hub-owner pass credits it).
	poll(t, "hub metered the federation key (plain: server-owned free)", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log
			WHERE api_key_id=0 AND model_requested='open'
			AND fed_direction='' AND fed_peer_id IS NULL`) == 1
	})
	if n := countRows(hub.db, `SELECT COUNT(*) FROM usage_log
		WHERE model_requested='open' AND fed_direction='consumed'`); n != 0 {
		t.Errorf("hub stamped %d consumed rows for its own server-owned model, want 0 (#47 free rule)", n)
	}
	// The spoke meters its own local user on the hub:// model as plain
	// local traffic (the consumed-slice is identified by the backend
	// scheme, not by fed columns — no double-stamping).
	poll(t, "spoke metered its local user", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='open'
			AND fed_direction=''`) == 1
	})
}

// Group-awareness pin (orchestrator steer on #24): the spoke-side serve gate
// (isolation point 2) must not break model GROUPS. A spoke-local group whose
// members are local rows is locally-owned: a request arriving on the hub's
// channel that resolves to the group is served from the spoke's own engines
// (members ride the same sharing rule as plain models — shareLocal sets
// 'all'). What stays refused is a resolution landing on a materialized
// (hub-origin) row — the group path must not become a side door either way.
func TestServedGroupLocalMembersServedMaterializedForbidden(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	hub.shareLocal("alpha", "from-hub")

	spoke := newRelay(t, "spoke-a")
	spoke.shareLocal("m1", "spoke-eng-1")
	spoke.shareLocal("m2", "spoke-eng-2")
	g, err := store.CreateGroup(spoke.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(spoke.db, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{
			{ModelID: mustModelID(t, spoke.db, "m1"), Weight: 1},
			{ModelID: mustModelID(t, spoke.db, "m2"), Weight: 1},
		}); err != nil {
		t.Fatal(err)
	}
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "alpha materialized on spoke", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='alpha' AND m.name LIKE '%/alpha' AND b.base_url LIKE 'hub://c%'`) == 1
	})
	spoke.acceptAllPrices(t) // #124: born gated — accept so the 403-origin path is what answers

	// The group resolves (group rows never carry a backend of their own —
	// the gate filters MEMBERS, and both members are local + shared) and
	// one of the spoke's two engines serves it.
	status, body := hub.tunnelReq(t, peer.ID, "pool")
	if status != 200 || !(strings.Contains(body, "from-spoke-eng-1") || strings.Contains(body, "from-spoke-eng-2")) {
		t.Fatalf("group over the hub channel = %d %s, want 200 from a spoke engine", status, body)
	}
	// The materialized row — asked by its alias (the hub's plain name) —
	// is still hub-origin: refused 403 exactly like a plain borrowed model.
	if status, body := hub.tunnelReq(t, peer.ID, "alpha"); status != 403 {
		t.Fatalf("materialized row over the hub channel = %d %s, want 403", status, body)
	}
}

func mustModelID(t *testing.T, db *sql.DB, name string) int64 {
	t.Helper()
	var id int64
	// Canonical name first, then the compat alias (a materialized row on a
	// hub or spoke answers to its plain frame name through the alias).
	if err := db.QueryRow(`SELECT id FROM models WHERE name=? OR alias=?
		ORDER BY CASE WHEN name=? THEN 0 ELSE 1 END LIMIT 1`, name, name, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Reviewer round-1 (security): the sharing gate must also run on the SPOKE
// for hub-originated frames. The hub's own traffic arrives with
// OriginPeer=0 (a spoke has no peer rows), so the gate keys on LocalOnly
// and SharedWithPeer(model, 0): 'off' → 403, 'all' → served, and a
// federated group cannot smuggle a member that is 'off' on this spoke.
func TestSpokeServingSharingGate(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	// Hub side: a model shared 'all' inside a group — the spoke resolves
	// that member name to its OWN local copy (local-first), which is
	// fed_visibility='off' there.
	hub.shareLocal("pool-member", "hub")
	hm := mustModelID(t, hub.db, "pool-member")
	g, err := store.CreateGroup(hub.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(hub.db, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{{ModelID: hm, Weight: 1}}); err != nil {
		t.Fatal(err)
	}

	spoke := newRelay(t, "spoke-a")
	spoke.shareLocal("shared-all", "spoke-eng")
	// Two local models that stay fed_visibility='off' (the CreateModel
	// default): one the hub will name directly, one smuggled through the
	// federated group.
	privateEng := newEngine(t, "off-eng", 0)
	for name, eng := range map[string]*engine{"private": privateEng, "pool-member": newEngine(t, "off-eng2", 0)} {
		b, err := store.CreateBackend(spoke.db, "off-"+name, eng.srv.URL, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateModel(spoke.db, b.ID, name+"-up", name); err != nil {
			t.Fatal(err)
		}
	}
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	pollLog(t, spoke, hub)("group pool materialized with the LOCAL pool-member", func() bool {
		var n int
		err := spoke.db.QueryRow(`SELECT COUNT(*) FROM model_group_members gm
			JOIN model_groups g ON g.id=gm.group_id
			JOIN models m ON m.id=gm.model_id
			JOIN backends b ON b.id=m.backend_id
			WHERE g.name LIKE '%/pool' AND g.federated=1 AND m.name='pool-member'
			  AND b.base_url NOT LIKE 'hub://%' AND b.base_url NOT LIKE 'peer://%'`).Scan(&n)
		return err == nil && n == 1
	})

	// 1. 'off' model named directly → 403, and its engine is never touched.
	if status, body := hub.tunnelReq(t, peer.ID, "private"); status != 403 ||
		!strings.Contains(body, "not shared") {
		t.Fatalf("off-model tunnel = %d %s, want 403 not-shared", status, body)
	}
	if n := privateEng.hits.Load(); n != 0 {
		t.Errorf("off-model engine took %d hits, want 0", n)
	}
	// 2. The same model smuggled through the federated group: the 'off'
	// member is filtered, the pool empties → 403 at the gate. (#24: the
	// spoke's copy of the hub's group is namespaced — ask it by its
	// spoke-side name, the plain "pool" no longer names a group here.)
	var gname string
	if err := spoke.db.QueryRow(
		`SELECT name FROM model_groups WHERE name LIKE '%/pool' AND federated=1`).Scan(&gname); err != nil {
		t.Fatal(err)
	}
	if status, body := hub.tunnelReq(t, peer.ID, gname); status != 403 ||
		!strings.Contains(body, "not shared") {
		t.Fatalf("off-member group tunnel = %d %s, want 403 not-shared", status, body)
	}
	// 3. Positive control: an 'all' model still serves through the tunnel.
	if status, body := hub.tunnelReq(t, peer.ID, "shared-all"); status != 200 ||
		!strings.Contains(body, "from-spoke-eng") {
		t.Fatalf("shared-model tunnel = %d %s, want 200 from spoke engine", status, body)
	}
}

// Spoke A reaches spoke B's model through the hub's transit path; the
// engine marker proves B served it, and the hub's fairness ledger carries
// the double-entry pair (consumed on A's owner, served on B's owner with
// A's owner as fed_user). B also meters its own served row with the
// hub-stamped identity — spoke-local names never left A.
func TestSpokeToSpokeTransit(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	pa, tokA := hub.enroll("spoke-a")
	pb, tokB := hub.enroll("spoke-b")
	hub.serveConnect()

	spokeB := newRelay(t, "spoke-b")
	spokeB.shareLocal("gamma", "spoke-b")
	spokeB.becomeSpoke(hub, tokB)
	poll(t, "B online", func() bool { return hub.mgr.Online(pb.ID) })

	spokeA := newRelay(t, "spoke-a")
	spokeA.becomeSpoke(hub, tokA)
	poll(t, "A online", func() bool { return hub.mgr.Online(pa.ID) })
	// #124: the hub's copy of gamma is BORN GATED, and a gated row is
	// withheld from every downstream push — the hub must accept BEFORE A
	// can materialize the row at all (the old auto-clear-on-reconnect made
	// this ordering invisible; it is gone).
	poll(t, "gamma materialized on the hub", func() bool {
		var n int
		if err := hub.db.QueryRow(`SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE b.base_url LIKE 'peer://%' AND m.name LIKE '%gamma'`).Scan(&n); err != nil {
			return false
		}
		return n > 0
	})
	hub.acceptAllPrices(t)
	// The relayed row carries the hub's global name VERBATIM and no alias:
	// the global name is the one federation-wide address, on the hub and on
	// every spoke (the plain frame name is not a name on A at all).
	var global string
	poll(t, "gamma relayed to A under the hub's global name", func() bool {
		return spokeA.db.QueryRow(`SELECT m.name FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE b.base_url=? AND m.alias IS NULL`, relayedBase(t, spokeA, pb.ID)).Scan(&global) == nil
	})
	// #124: the borrowed row is born gated on A too — accept there as well.
	spokeA.acceptAllPrices(t)

	resp, body := spokeA.chat(global, "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-b") {
		t.Fatalf("transit chat = %d %s", resp.StatusCode, body)
	}
	if n := spokeB.engineHits("gamma"); n != 1 {
		t.Errorf("B engine hits = %d, want 1", n)
	}
	// Hub ledger: consumed (A's owner spent B's capacity)…
	poll(t, "hub consumed row", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested=?
			AND fed_direction='consumed' AND fed_peer_id=? AND prompt_tokens=10
			AND completion_tokens=5`, global, pb.ID) == 1
	})
	// …and served (B's owner gave it — the served row credits the HOST B,
	// attributed to A's owner by name).
	poll(t, "hub served row", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested=?
			AND fed_direction='served' AND fed_peer_id=? AND fed_user='hub'`, global, pb.ID) == 1
	})
	// B's own box: served row with the hub-stamped identity (A's owner
	// name — never A's local username), no local peer row for the hub. The
	// hub rewrote the wire name back to B's local "gamma" on the last hop.
	poll(t, "B served row", func() bool {
		return countRows(spokeB.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='gamma'
			AND fed_direction='served' AND fed_user='hub' AND fed_peer_id IS NULL
			AND prompt_tokens=10 AND completion_tokens=5`) == 1
	})
	// A's own box: its local user's row stays plain (consumed-slice is
	// identified by the peer:// backend scheme, not by fed columns).
	poll(t, "A local row unstamped", func() bool {
		return countRows(spokeA.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested=?
			AND fed_direction=''`, global) == 1
	})
}

// The hub's red limit must gate spoke→spoke TRANSIT too (ticket #26
// review): transit is consumption for the origin peer's hub-side owner —
// exactly the account meterTransit charges. Over the limit the hub refuses
// with an error frame and writes NO ledger rows (the 429-writes-no-row
// rule); clearing the limit lets the same request flow and meter.
func TestTransitRedLimit(t *testing.T) {
	restore := proxy.RedTTL
	proxy.RedTTL = time.Millisecond // the gate must see the mid-test changes at once
	defer func() { proxy.RedTTL = restore }()

	hub := newRelay(t, "hub")
	hub.becomeHub()
	pa, tokA := hub.enroll("spoke-a")
	pb, tokB := hub.enroll("spoke-b")
	hub.serveConnect()

	spokeB := newRelay(t, "spoke-b")
	spokeB.shareLocal("gamma", "spoke-b")
	spokeB.becomeSpoke(hub, tokB)
	poll(t, "B online", func() bool { return hub.mgr.Online(pb.ID) })

	spokeA := newRelay(t, "spoke-a")
	spokeA.becomeSpoke(hub, tokA)
	poll(t, "A online", func() bool { return hub.mgr.Online(pa.ID) })
	// #124: accept on the hub FIRST — a birth-gated row is withheld from
	// every downstream push, so A cannot materialize gamma until the hub
	// has accepted it.
	poll(t, "gamma materialized on the hub", func() bool {
		var n int
		if err := hub.db.QueryRow(`SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE b.base_url LIKE 'peer://%' AND m.name LIKE '%gamma'`).Scan(&n); err != nil {
			return false
		}
		return n > 0
	})
	hub.acceptAllPrices(t)
	var global string
	poll(t, "gamma relayed to A under the hub's global name", func() bool {
		return spokeA.db.QueryRow(`SELECT m.name FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE b.base_url=? AND m.alias IS NULL`, relayedBase(t, spokeA, pb.ID)).Scan(&global) == nil
	})
	spokeA.acceptAllPrices(t) // #124: born gated on A too — accept so the post-clear flow serves

	// A's hub-side owner (the hub's own user) runs red: consumed 5 EUR
	// against a zero limit.
	if err := store.PutFedRedLimitConfig(hub.db, store.FedRedLimitConfig{
		Limit: 0, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(hub.db, &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), UserID: hub.uid, ModelID: 1,
		Endpoint: "chat", FedDirection: "consumed", CostTotal: 5_000_000,
	}); err != nil {
		t.Fatal(err)
	}

	resp, body := spokeA.chat(global, "")
	if resp.StatusCode == 200 {
		t.Fatalf("transit over the red limit passed: %d %s", resp.StatusCode, body)
	}
	// The refusal happens BEFORE forwarding: B never sees the request and
	// the hub writes no ledger rows for a blocked transit.
	time.Sleep(250 * time.Millisecond)
	if n := countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested=?`, global); n != 0 {
		t.Errorf("hub ledger rows = %d, want 0 (blocked transit must not meter)", n)
	}
	if hits := spokeB.engineHits("gamma"); hits != 0 {
		t.Errorf("B engine hits = %d, want 0 (refused before forwarding)", hits)
	}

	// Clearing the limit lets the same request through and meters it.
	if err := store.PutFedRedLimitConfig(hub.db, store.FedRedLimitConfig{
		Limit: store.FedRedOff, Unit: store.FedRedUnitEUR, Window: store.FedRedWindow30D}); err != nil {
		t.Fatal(err)
	}
	resp, body = spokeA.chat(global, "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-b") {
		t.Fatalf("transit after clearing the limit = %d %s", resp.StatusCode, body)
	}
	poll(t, "hub consumed row after clear", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested=?
			AND fed_direction='consumed' AND user_id=?`, global, hub.uid) == 1
	})
}

func (r *relay) engineHits(model string) int {
	r.mu.Lock()
	e := r.engines[model]
	r.mu.Unlock()
	if e == nil {
		return -1
	}
	return int(e.hits.Load())
}

// Spoke A asks the hub to SERVE-HERE a real hub ADMIN GROUP whose members
// are a hub-local model and a synthetic peer://B row (the store guard that
// used to reject synthetic members is gone by design): the hub's pipeline
// resolves the group to the synthetic member and tunnels to B, so the
// ledger carries the full pair — consumed on A's owner with the HOSTING
// peer B as counterparty, and a mirrored served row crediting B's owner
// (counterparty = A, fed_user = A's owner name). Distinct owners (hub vs
// bob) prove the credit lands on the right account.
func TestHubGroupServeDoubleEntry(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	hash, _ := auth.HashPassword("x")
	bob, err := store.CreateUser(hub.db, "bob", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	pa, tokA := hub.enroll("spoke-a") // owner: the hub's own user
	pb, tokB := hub.enrollAs("spoke-b", bob.ID)
	hub.serveConnect()

	spokeB := newRelay(t, "spoke-b")
	spokeB.shareLocal("gamma", "spoke-b")
	spokeB.becomeSpoke(hub, tokB)
	poll(t, "B online", func() bool { return hub.mgr.Online(pb.ID) })
	// "Online" only means the channel is up — the catalog round trip that
	// materializes B's "gamma" at the hub lands later. mustModelID below
	// reads that row; without this wait it raced the advertisement and
	// failed fast-but-real under parallel load (ticket #32).
	pollLog(t, spokeB, hub)("gamma materialized at hub", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='gamma' AND b.base_url=?`, store.PeerBackendURL(pb.ID)) == 1
	})
	hub.acceptAllPrices(t) // #124: born gated — accept so the group member is eligible

	// A real admin group: hub-local member + the synthetic peer://B member.
	// The local member is then disabled so the walk deterministically
	// lands on the synthetic one (the point of this test).
	local := hub.shareLocal("hubone", "hub-eng")
	gammaID := mustModelID(t, hub.db, "gamma")
	g, err := store.CreateGroup(hub.db, "mix")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(hub.db, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{{ModelID: local.ID, Weight: 1}, {ModelID: gammaID, Weight: 1}}); err != nil {
		t.Fatalf("admin group with synthetic member: %v", err)
	}
	if _, err := store.UpdateModel(hub.db, local.ID, nil, ptrBool(false), [4]*int64{}); err != nil {
		t.Fatal(err)
	}

	// A (raw spoke client) asks the hub to serve-here the group name; the
	// only eligible member is the synthetic peer://B row.
	ws := rawSpoke(t, hub.srv.URL, tokA, hub.client)
	status, text := rawReq(t, ws, &fed.Req{T: fed.TReq, ID: "syn-1", Method: "POST",
		Path: "/v1/chat/completions", Body: chatBody("mix")})
	if status != 200 || !strings.Contains(text, "from-spoke-b") {
		t.Fatalf("serve-here group = %d %s", status, text)
	}
	// consumed: A's owner spent, counterparty = the HOSTING peer B.
	poll(t, "hub consumed row (host peer)", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='mix'
			AND fed_direction='consumed' AND fed_peer_id=? AND user_id=?`, pb.ID, hub.uid) == 1
	})
	// mirrored served: B's owner credited, HOST B as counterparty (the
	// uniform host stamp) and A's owner name as fed_user, same counts, the
	// synthetic member row.
	poll(t, "hub mirrored served row", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='mix'
			AND fed_direction='served' AND fed_peer_id=? AND fed_user='hub' AND user_id=?
			AND model_id=? AND prompt_tokens=10 AND completion_tokens=5`,
			pb.ID, bob.ID, gammaID) == 1
	})
	// Exactly the pair — one request, one double-entry.
	if n := countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='mix'`); n != 2 {
		t.Errorf("hub ledger = %d rows, want exactly 2 (consumed + served)", n)
	}
	// B's own box meters its served row too (hub-stamped consumer identity).
	poll(t, "B served row", func() bool {
		return countRows(spokeB.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='gamma'
			AND fed_direction='served' AND fed_user='hub'`) == 1
	})
	// The rollups reflect the pair.
	since := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	totals, err := store.FedUserTotals(context.Background(), hub.db, since, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	byUser := map[string]store.FedUserTotal{}
	for _, e := range totals {
		byUser[e.User] = e
	}
	if byUser["hub"].Consumed.Prompt != 10 || byUser["bob"].Served.Prompt != 10 {
		t.Errorf("user totals = %+v", totals)
	}
	peers, err := store.FedPeerTotals(context.Background(), hub.db, since, "")
	if err != nil {
		t.Fatal(err)
	}
	byPeer := map[int64]store.FedPeerTotal{}
	for _, e := range peers {
		byPeer[e.PeerID] = e
	}
	// Uniform buckets: B's served = the mirror crediting its hardware;
	// A's consumed = owner-level (A's owner — the hub user — spent 10).
	// The other two corners stay empty: A served nothing, and bob's
	// account spent nothing.
	if byPeer[pb.ID].Served.Prompt != 10 || byPeer[pa.ID].Consumed.Prompt != 10 ||
		byPeer[pa.ID].Served.Prompt != 0 || byPeer[pb.ID].Consumed.Prompt != 0 {
		t.Errorf("peer totals = %+v", peers)
	}
}

// The synthetic-member lifecycle inside an admin group (the C6
// correction): a peer disconnect only DISABLES the backend — the group
// keeps serving from its local member — and a catalog prune of the
// synthetic row clears the membership and leaves the group intact and
// consistent in /v1/models.
func TestAdminGroupSyntheticLifecycle(t *testing.T) {
	hub, spoke, peer := federationUp(t) // spoke shares "alpha"
	local := hub.shareLocal("localone", "hub-eng")
	alphaID := mustModelID(t, hub.db, "alpha")
	g, err := store.CreateGroup(hub.db, "mix")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(hub.db, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{{ModelID: local.ID, Weight: 1}, {ModelID: alphaID, Weight: 1}}); err != nil {
		t.Fatalf("admin group with synthetic member: %v", err)
	}
	// Sanity: the group serves while both members are eligible.
	if resp, body := hub.chat("mix", ""); resp.StatusCode != 200 {
		t.Fatalf("group chat = %d %s", resp.StatusCode, body)
	}
	// (a) Peer disconnect: the synthetic backend goes disabled, the member
	// is excluded — the group keeps serving from the local member.
	before := spoke.engineHits("alpha")
	if err := store.SetPeerEnabled(hub.db, peer.ID, false); err != nil {
		t.Fatal(err)
	}
	hub.mgr.KickPeer(peer.ID, "test disconnect")
	poll(t, "alpha backend offline", func() bool {
		var en int
		err := hub.db.QueryRow(`SELECT enabled FROM backends WHERE base_url=?`,
			store.PeerBackendURL(peer.ID)).Scan(&en)
		return err == nil && en == 0
	})
	resp, body := hub.chat("mix", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-hub-eng") {
		t.Fatalf("group chat while peer offline = %d %s, want local serve", resp.StatusCode, body)
	}
	if n := spoke.engineHits("alpha"); n != before {
		t.Errorf("offline peer's engine took %d extra hits, want 0", n-before)
	}
	// (b) Back online, then the spoke un-shares alpha: the hub's next
	// frame prunes the row. #168: the prune DISABLES the row instead of
	// deleting it, so the membership survives (the row still holds its
	// name), the group keeps both members — the pruned one inert until the
	// spoke re-shares — and the catalog drops alpha (disabled = not
	// advertised).
	if err := store.SetPeerEnabled(hub.db, peer.ID, true); err != nil {
		t.Fatal(err)
	}
	poll(t, "peer back online", func() bool { return hub.mgr.Online(peer.ID) })
	if err := store.SetModelFedVisibility(spoke.db, mustModelID(t, spoke.db, "alpha"),
		store.FedVisOff, nil); err != nil {
		t.Fatal(err)
	}
	spoke.mgr.CatalogChanged()
	poll(t, "alpha pruned on hub", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE alias='alpha' AND enabled=0 AND fed_pruned=1`) == 1
	})
	if n := countRows(hub.db, `SELECT COUNT(*) FROM model_group_members WHERE model_id=?`, alphaID); n != 1 {
		t.Errorf("pruned synthetic member has %d membership rows, want 1 (membership survives the disable, #168)", n)
	}
	if n := countRows(hub.db, `SELECT COUNT(*) FROM model_group_members WHERE group_id=?`, g.ID); n != 2 {
		t.Errorf("group members after prune = %d, want 2 (local member + disabled synthetic member, #168)", n)
	}
	_, body = hub.get("/v1/models")
	if !strings.Contains(modelsList(body), "mix") || strings.Contains(modelsList(body), "alpha") {
		t.Errorf("/v1/models after prune = %s, want mix without alpha", body)
	}
	if resp, body := hub.chat("mix", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-hub-eng") {
		t.Fatalf("group chat after prune = %d %s", resp.StatusCode, body)
	}
}

// The hub never routes a request back to its origin: a spoke whose catalog
// (mis)names its own peer backend gets a dial failure, not a loop.
func TestLoopGuard(t *testing.T) {
	_, spoke, peer := federationUp(t)
	spoke.forgeSyntheticModel(fmt.Sprint(peer.ID), "selfloop")
	resp, _ := spoke.chat("selfloop", "")
	if resp.StatusCode != 502 {
		t.Fatalf("self-routed request status = %d, want 502", resp.StatusCode)
	}
	// The rejection is a dial-class failure (the ResEnd error surfaces as
	// the proxy's "upstream unavailable"); the request never reached any
	// engine as a second hop.
}

// A dead channel disables the materialized backend (the model vanishes
// from /v1/models) and the reconnect brings the SAME model ids back —
// usage_log references survive a federation flap.
func TestDisconnectVanishReconnectReturn(t *testing.T) {
	hub, spoke, peer := federationUp(t)
	var idBefore int64
	if err := hub.db.QueryRow(`SELECT id FROM models WHERE alias='alpha'`).Scan(&idBefore); err != nil {
		t.Fatal(err)
	}

	hub.mgr.KickPeer(peer.ID, "test-flap")
	poll(t, "peer offline at hub", func() bool { return !hub.mgr.Online(peer.ID) })
	poll(t, "alpha vanishes from hub catalog", func() bool {
		_, body := hub.get("/v1/models")
		return !strings.Contains(modelsList(body), "alpha")
	})

	poll(t, "peer reconnects", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "alpha returns", func() bool {
		_, body := hub.get("/v1/models")
		return strings.Contains(modelsList(body), "alpha")
	})
	var idAfter int64
	if err := hub.db.QueryRow(`SELECT id FROM models WHERE alias='alpha'`).Scan(&idAfter); err != nil {
		t.Fatal(err)
	}
	if idAfter != idBefore {
		t.Errorf("model id changed across reconnect: %d -> %d", idBefore, idAfter)
	}
	resp, body := hub.chat("alpha", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-a") {
		t.Fatalf("post-reconnect chat = %d %s", resp.StatusCode, body)
	}
	_ = spoke
}

// A client hanging up mid-generation reaches the serving side's engine as
// a context cancellation (CancelFrame), not a completed generation.
func TestCancelAbortsUpstream(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")
	e := newEngine(t, "spoke-a", 2*time.Second)
	b, err := store.CreateBackend(spoke.db, "slow", e.srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(spoke.db, b.ID, "slow-up", "slow")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(spoke.db, m.ID, store.FedVisAll, nil); err != nil {
		t.Fatal(err)
	}
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "slow materialized", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE alias='slow'`) == 1
	})
	hub.acceptAllPrices(t) // #124: born gated — accept so the request reaches the engine

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	req, _ := http.NewRequestWithContext(ctx, "POST", hub.srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"slow","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+hub.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hub.client.Do(req)
	if err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	poll(t, "engine observed cancellation", func() bool { return e.canceled.Load() == 1 })
	if e.hits.Load() != 1 {
		t.Errorf("engine hits = %d, want 1", e.hits.Load())
	}
}

// The per-peer in-flight cap (16) surfaces as a dial failure: the 17th
// concurrent request to a saturated spoke fails instead of queueing.
func TestInflightCapFailsOver(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")
	e := newEngine(t, "spoke-a", 700*time.Millisecond)
	b, err := store.CreateBackend(spoke.db, "slow", e.srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(spoke.db, b.ID, "slow-up", "slow")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(spoke.db, m.ID, store.FedVisAll, nil); err != nil {
		t.Fatal(err)
	}
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "slow materialized", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE alias='slow'`) == 1
	})

	const n = fed.MaxInflight + 1
	var wg sync.WaitGroup
	var ok, bad atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _ := hub.chat("slow", "")
			if resp.StatusCode == 200 {
				ok.Add(1)
			} else {
				bad.Add(1)
			}
		}()
	}
	wg.Wait()
	if bad.Load() == 0 {
		t.Errorf("all %d requests passed a saturated channel (ok=%d): the cap never bit", n, ok.Load())
	}
	if int(ok.Load()) > fed.MaxInflight {
		t.Errorf("%d concurrent streams exceeded the cap of %d", ok.Load(), fed.MaxInflight)
	}
}

// Hub-side global naming, local-row arm: a spoke's "dup" never disturbs the
// hub's own "dup". The hub builds <own-slug>/<peer-owner>/<model> for the
// spoke row; that name is already claimed on the spoke side by the hub's
// OWN shared "dup" (same owner), so the uniquifier walks it to -2 — the
// local row is never renamed, keeps its id, and keeps winning the plain
// name (exact canonical match beats the spoke row's alias). The spoke's
// copy lands beside it, reachable by its suffixed global name and served
// through the tunnel (the hub rewrites the wire name back to "dup" for the
// origin spoke).
func TestHubLocalNeverRenamedByMaterialization(t *testing.T) {
	hub := newRelay(t, "hub")
	if err := store.PutFederationSettings(hub.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "hub"}); err != nil {
		t.Fatal(err)
	}
	hub.mgr.Reload()
	peer, tok := hub.enroll("spoke-a") // owner = the hub's own user "hub"
	hub.serveConnect()

	local := newEngine(t, "hub-local", 0)
	sb, err := store.CreateBackendWithOwner(hub.db, "local", local.srv.URL, "", &hub.uid)
	if err != nil {
		t.Fatal(err)
	}
	lm, err := store.CreateModel(hub.db, sb.ID, "dup-up", "dup")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(hub.db, lm.ID, store.FedVisAll, nil); err != nil {
		t.Fatal(err)
	}

	spoke := newRelay(t, "spoke-a")
	spoke.shareLocal("dup", "spoke-dup")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "spoke dup materialized under the suffixed global name", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models
			WHERE name='hub/hub/dup-2' AND alias='dup'`) == 1
	})
	hub.acceptAllPrices(t) // #124: born gated — accept so the global name serves

	// The local row is untouched: same name, same backend, same id.
	var backendID, idNow int64
	if err := hub.db.QueryRow(`SELECT backend_id, id FROM models WHERE name='dup'`).Scan(&backendID, &idNow); err != nil {
		t.Fatal(err)
	}
	if backendID != sb.ID || idNow != lm.ID {
		t.Errorf("local dup moved to backend %d id %d, want %d/%d", backendID, idNow, sb.ID, lm.ID)
	}
	// Plain "dup" resolves local-first; the global name reaches the spoke.
	if resp, body := hub.chat("dup", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-hub-local") {
		t.Fatalf("plain dup chat = %d %s, want 200 from the hub engine", resp.StatusCode, body)
	}
	if resp, body := hub.chat("hub/hub/dup-2", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-dup") {
		t.Fatalf("global-name dup chat = %d %s, want 200 from the spoke engine", resp.StatusCode, body)
	}
	// /v1/models advertises both canonical names (aliases stay hidden).
	_, body := hub.get("/v1/models")
	list := "," + modelsList(body) + ","
	if !strings.Contains(list, ",dup,") || !strings.Contains(list, ",hub/hub/dup-2,") {
		t.Errorf("hub /v1/models = %s, want both dup and hub/hub/dup-2", list)
	}
	if strings.Contains(list, ",hub/hub/dup,") {
		t.Errorf("hub /v1/models = %s, want only the suffixed canonical name (alias not advertised)", list)
	}
}

// Hub-side global naming, the owner rule: a federated model has ONE name
// everywhere. Spoke alice shares "llama"; the hub materializes it as
// <own-slug>/<owner>/<model> = ranta/alice/llama and advertises THAT to
// its own users — the same string a spoke user uses through their spoke.
// The pre-namespacing compat path stays alive through the alias: a hub
// client that still asks for the plain "llama" resolves (canonical-first,
// then alias) and is served through the tunnel, exactly as before.
func TestHubGlobalNamingServedBothNames(t *testing.T) {
	hub := newRelay(t, "hub")
	if err := store.PutFederationSettings(hub.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "ranta"}); err != nil {
		t.Fatal(err)
	}
	hub.mgr.Reload()
	hash, _ := auth.HashPassword("x")
	alice, err := store.CreateUser(hub.db, "alice", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	peer, tok := hub.enrollAs("spoke-a", alice.ID)
	hub.serveConnect()

	spoke := newRelay(t, "spoke-a")
	spoke.shareLocal("llama", "spoke-llama")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "materialized under the global name with the wire alias", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models
			WHERE name='ranta/alice/llama' AND alias='llama'`) == 1
	})
	hub.acceptAllPrices(t) // #124: born gated — accept so it lists and serves

	// /v1/models advertises the canonical global name only.
	_, body := hub.get("/v1/models")
	list := "," + modelsList(body) + ","
	if !strings.Contains(list, ",ranta/alice/llama,") {
		t.Errorf("hub /v1/models = %s, want ranta/alice/llama", list)
	}
	if strings.Contains(list, ",llama,") {
		t.Errorf("hub /v1/models = %s, want the alias NOT advertised", list)
	}
	// Both names serve through the tunnel: the global name (the one name,
	// same string as on any spoke) and the legacy plain name via alias.
	if resp, body := hub.chat("ranta/alice/llama", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-llama") {
		t.Fatalf("global-name chat = %d %s, want 200 from the spoke engine", resp.StatusCode, body)
	}
	if resp, body := hub.chat("llama", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-llama") {
		t.Fatalf("legacy plain-name chat = %d %s, want 200 via the alias", resp.StatusCode, body)
	}
}

// Two spokes owned by the SAME user sharing the same model name: the owner
// segment cannot disambiguate them, so the hub's uniquifier walks the
// second row to ranta/alice/llama-2 — and every other spoke materializes
// that exact string VERBATIM from the frame's global_name field (a local
// rebuild could never produce the -2 suffix). The suffixed name routes
// end-to-end: spoke C asks for ranta/alice/llama-2, the hub resolves its
// materialized row and rewrites the last hop back to B's own "llama".
func TestHubUniquifySameOwnerSpokes(t *testing.T) {
	hub := newRelay(t, "hub")
	if err := store.PutFederationSettings(hub.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "ranta"}); err != nil {
		t.Fatal(err)
	}
	hub.mgr.Reload()
	hash, _ := auth.HashPassword("x")
	alice, err := store.CreateUser(hub.db, "alice", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	pa, tokA := hub.enrollAs("spoke-a", alice.ID)
	pb, tokB := hub.enrollAs("spoke-b", alice.ID)
	pc, tokC := hub.enroll("spoke-c")
	hub.serveConnect()

	// Deterministic order: A lands first and takes the unsuffixed name.
	spokeA := newRelay(t, "spoke-a")
	spokeA.shareLocal("llama", "spoke-a-llama")
	spokeA.becomeSpoke(hub, tokA)
	poll(t, "A online", func() bool { return hub.mgr.Online(pa.ID) })
	poll(t, "A under the plain global name", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE name='ranta/alice/llama'`) == 1
	})

	spokeB := newRelay(t, "spoke-b")
	spokeB.shareLocal("llama", "spoke-b-llama")
	spokeB.becomeSpoke(hub, tokB)
	poll(t, "B online", func() bool { return hub.mgr.Online(pb.ID) })
	poll(t, "B uniquified to -2", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models
			WHERE name='ranta/alice/llama-2' AND alias='llama'`) == 1
	})
	hub.acceptAllPrices(t) // #124: both hub rows born gated — accept so they route

	spokeC := newRelay(t, "spoke-c")
	spokeC.becomeSpoke(hub, tokC)
	poll(t, "C online", func() bool { return hub.mgr.Online(pc.ID) })
	// C carries BOTH relayed rows under the hub's exact strings — the -2
	// could only have come from the frame, not from local construction.
	poll(t, "C materializes both global names verbatim", func() bool {
		return countRows(spokeC.db, `SELECT COUNT(*) FROM models WHERE name='ranta/alice/llama'`) == 1 &&
			countRows(spokeC.db, `SELECT COUNT(*) FROM models WHERE name='ranta/alice/llama-2'`) == 1
	})
	spokeC.acceptAllPrices(t) // #124: born gated on C too
	// And the suffixed name routes: C → hub → B, with the hub rewriting
	// the last hop to B's own catalog name.
	if resp, body := spokeC.chat("ranta/alice/llama-2", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-b-llama") {
		t.Fatalf("C chat on the suffixed name = %d %s, want 200 from spoke B", resp.StatusCode, body)
	}
	if resp, body := spokeC.chat("ranta/alice/llama", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-a-llama") {
		t.Fatalf("C chat on the plain global name = %d %s, want 200 from spoke A", resp.StatusCode, body)
	}
}

// The surviving skip arm: on a SPOKE, names are built locally (no hub
// uniquifier runs for hub-local rows), so a spoke-local public model that
// already owns the built name <slug>/<owner>/<model> keeps it — the hub's
// row is skipped with a logged warning, exactly as the plain-name guard did
// before global naming existed.
func TestSpokeCollisionSkipsBuiltName(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	hub.shareLocal("llama", "from-hub")

	spoke := newRelay(t, "spoke-a")
	own := newEngine(t, "spoke-own", 0)
	sb, err := store.CreateBackend(spoke.db, "own", own.srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	// The name the spoke will build for the hub's ownerless "llama":
	// <conn-slug>/llama (two-segment — shareLocal leaves the backend owner
	// NULL). The spoke's own public row must own exactly that name.
	var slug string
	if err := spoke.db.QueryRow(`SELECT slug FROM hub_connections ORDER BY id LIMIT 1`).Scan(&slug); err != nil {
		t.Fatal(err)
	}
	built := slug + "/llama"
	if _, err := store.CreateModel(spoke.db, sb.ID, "own-up", built); err != nil {
		t.Fatal(err)
	}
	poll(t, "collision logged on the spoke", func() bool {
		return spoke.logs.has(`skipping shared model "` + built + `"`)
	})
	if n := countRows(spoke.db, `SELECT COUNT(*) FROM models WHERE name=?`, built); n != 1 {
		t.Errorf("spoke has %d rows named %s, want 1 (the hub's must be skipped)", n, built)
	}
	var backendID int64
	if err := spoke.db.QueryRow(`SELECT backend_id FROM models WHERE name=?`, built).Scan(&backendID); err != nil {
		t.Fatal(err)
	}
	if backendID != sb.ID {
		t.Errorf("%s owned by backend %d, want the spoke's own %d", built, backendID, sb.ID)
	}
}

// The spoke side of the same clash (#24): the spoke's own public "dup" keeps
// the plain name, and the hub's "dup" still arrives — under its namespaced
// canonical name. The materialized row records "dup" as its alias too (that
// is the name its hub serves it under), but resolution puts the EXACT
// canonical match first, so asking for "dup" keeps hitting the spoke's own
// engine, and the hub's copy stays reachable by its namespaced name.
func TestSpokeAliasTakenByLocalStaysLocal(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	hub.shareLocal("dup", "from-hub")

	spoke := newRelay(t, "spoke-a")
	local := newEngine(t, "spoke-local", 0)
	sb, err := store.CreateBackend(spoke.db, "local", local.srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(spoke.db, sb.ID, "dup-up", "dup"); err != nil {
		t.Fatal(err)
	}
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "hub dup materialized under its namespace", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m
			JOIN backends b ON b.id=m.backend_id
			WHERE m.name LIKE '%/dup' AND m.alias='dup' AND b.base_url LIKE 'hub://c%'`) == 1
	})
	spoke.acceptAllPrices(t) // #124: born gated — accept so the namespaced name serves
	// The plain name still resolves to the LOCAL row: exact canonical
	// matches beat aliases, so nothing about the spoke's own clients
	// changed.
	resp, body := spoke.chat("dup", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-local") {
		t.Fatalf("local dup chat = %d %s, want 200 from the spoke engine", resp.StatusCode, body)
	}
	var backendID int64
	if err := spoke.db.QueryRow(`SELECT backend_id FROM models WHERE name='dup'`).Scan(&backendID); err != nil {
		t.Fatal(err)
	}
	if backendID != sb.ID {
		t.Errorf("local dup moved to backend %d, want %d", backendID, sb.ID)
	}
	// The hub's copy is fully reachable by its namespaced name: the row
	// carries "dup" as its wire-name alias, so the spoke rewrites the
	// forwarded body to the name the hub actually serves.
	var ns string
	if err := spoke.db.QueryRow(`SELECT m.name FROM models m
		JOIN backends b ON b.id=m.backend_id
		WHERE m.alias='dup' AND m.name != 'dup' AND b.base_url LIKE 'hub://c%'`).Scan(&ns); err != nil {
		t.Fatal(err)
	}
	if resp, body := spoke.chat(ns, ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-hub") {
		t.Fatalf("namespaced dup chat = %d %s, want 200 from the hub engine", resp.StatusCode, body)
	}
}

// The hub's groups ride the catalog: on a spoke whose local model shares a
// member name, the federated group resolves to the LOCAL row (local-first
// falls out of HRW: the group contains the local row, sessions hash
// locally) and is served from the spoke's own engine.
func TestFederatedGroupLocalFirst(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	hub.shareLocal("m1", "hub-eng")
	hm := mustModelID(t, hub.db, "m1")
	g, err := store.CreateGroup(hub.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(hub.db, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{{ModelID: hm, Weight: 1}}); err != nil {
		t.Fatal(err)
	}

	spoke := newRelay(t, "spoke-a")
	local := newEngine(t, "spoke-eng", 0)
	sb, err := store.CreateBackend(spoke.db, "local", local.srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	lm, err := store.CreateModel(spoke.db, sb.ID, "m1-up", "m1")
	if err != nil {
		t.Fatal(err)
	}
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	// #24 group naming: the hub's group arrives namespaced (<slug>/pool) —
	// every hub-origin row on a spoke carries the slug prefix, groups
	// included (two-segment: hub groups have no owner).
	var gname string
	poll(t, "federated group materialized", func() bool {
		err := spoke.db.QueryRow(`SELECT name FROM model_groups WHERE name LIKE '%/pool' AND federated=1`).Scan(&gname)
		return err == nil
	})

	var memberModel int64
	err = spoke.db.QueryRow(`SELECT gm.model_id FROM model_group_members gm
		JOIN model_groups g ON g.id=gm.group_id WHERE g.name=?`, gname).Scan(&memberModel)
	if err != nil {
		t.Fatal(err)
	}
	if memberModel != lm.ID {
		t.Errorf("group member = %d, want local row %d (local-first)", memberModel, lm.ID)
	}

	resp, body := spoke.chat(gname, "sess-1")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-eng") {
		t.Fatalf("group chat = %d %s", resp.StatusCode, body)
	}
}

func ptrBool(b bool) *bool { return &b }

// The transit pump must watch the TARGET's channel too, not just the
// requester's: the response channel lives on the target's Conn, and a
// request channel receives no sentinel when its Conn dies (OpenRequest
// contract). Before the fix a target channel death mid-stream left the
// pump blocked on <-ch forever — leaked goroutine, leaked in-flight slot,
// leaked transit registration, and the requester hanging with it. Now the
// pump notices, closes the requester's stream with an error, and releases
// its slot/registration on the way out.
func TestTransitTargetDeathUnblocksRequester(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	pa, tokA := hub.enroll("spoke-a")
	pb, tokB := hub.enroll("spoke-b")
	hub.serveConnect()

	spokeB := newRelay(t, "spoke-b")
	e := newEngine(t, "spoke-b", 3*time.Second) // slow: holds the transit open
	spokeB.shareLocalEngine("slowgamma", e)
	spokeB.becomeSpoke(hub, tokB)
	poll(t, "B online", func() bool { return hub.mgr.Online(pb.ID) })

	spokeA := newRelay(t, "spoke-a")
	spokeA.becomeSpoke(hub, tokA)
	poll(t, "A online", func() bool { return hub.mgr.Online(pa.ID) })
	// #124: accept on the hub FIRST — a birth-gated row is withheld from
	// every downstream push, so A cannot materialize slowgamma until the
	// hub has accepted it.
	poll(t, "slowgamma materialized on the hub", func() bool {
		var n int
		if err := hub.db.QueryRow(`SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE b.base_url LIKE 'peer://%' AND m.name LIKE '%slowgamma'`).Scan(&n); err != nil {
			return false
		}
		return n > 0
	})
	hub.acceptAllPrices(t)
	var global string
	poll(t, "slowgamma relayed to A under the hub's global name", func() bool {
		return spokeA.db.QueryRow(`SELECT m.name FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE b.base_url=? AND m.alias IS NULL`, relayedBase(t, spokeA, pb.ID)).Scan(&global) == nil
	})
	spokeA.acceptAllPrices(t) // #124: born gated on A too — accept so the transit flows

	// Fire A→hub→B off the test goroutine: before the fix this request
	// never returns, so the test bounds it with a select instead of
	// letting the suite hang.
	type res struct {
		status int
		body   string
		err    error
	}
	done := make(chan res, 1)
	go func() {
		req, _ := http.NewRequest("POST", spokeA.srv.URL+"/v1/chat/completions",
			strings.NewReader(`{"model":"`+global+`","messages":[{"role":"user","content":"hello"}]}`))
		req.Header.Set("Authorization", "Bearer "+spokeA.key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := spokeA.client.Do(req)
		if err != nil {
			done <- res{err: err}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		done <- res{resp.StatusCode, string(b), nil}
	}()

	// The request is mid-generation on B when the hub drops B's channel.
	poll(t, "B engine hit", func() bool { return spokeB.engineHits("slowgamma") == 1 })
	hub.mgr.KickPeer(pb.ID, "test-target-death")

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("requester request errored: %v", r.err)
		}
		if r.status == 200 {
			t.Fatalf("transit returned 200 after target death, want an error: %s", r.body)
		}
	case <-time.After(fedWaitTimeout):
		t.Fatal("requester still hanging: the transit pump did not notice the target channel death")
	}
	// The aborted transit must not be metered on the hub (no double-entry
	// pair for a request that never completed).
	if n := countRows(hub.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested=?`, global); n != 0 {
		t.Errorf("hub metered %d rows for the aborted transit, want 0", n)
	}
}

// Echo ban (ticket #24, isolation point 1): a spoke never re-advertises
// borrowed rows. The spoke materializes the hub's "m1" and shares its own
// "mine"; the hub's peer backend must carry exactly the spoke's own row —
// before and after a forced re-push. If the echo ever returned, the hub
// would re-materialize its own model as a spoke row: duplicate names,
// double metering, and a catalog that grows every round trip.
func TestSpokeNeverEchoesBorrowedRows(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	hub.shareLocal("m1", "hub-m1")

	spoke := newRelay(t, "spoke-a")
	spoke.shareLocal("mine", "spoke-mine")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	poll(t, "hub row materialized on the spoke", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models m
			JOIN backends b ON b.id=m.backend_id WHERE b.base_url LIKE 'hub://c%' AND m.alias='m1'`) == 1
	})
	poll(t, "spoke's own row on the hub", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models WHERE alias='mine'`) == 1
	})

	// The push that carried "mine" carried the whole spoke catalog: had
	// the borrowed row been in it, the hub would already have a second
	// row on the peer backend.
	if n := countRows(hub.db, `SELECT COUNT(*) FROM models m
		JOIN backends b ON b.id=m.backend_id WHERE b.base_url=?`,
		store.PeerBackendURL(peer.ID)); n != 1 {
		t.Errorf("hub peer backend has %d rows, want 1 (the spoke's own only)", n)
	}

	// Force a re-push and re-check: the ban is not a connect-time
	// accident — every push filters synthetic rows.
	spoke.mgr.CatalogChanged()
	time.Sleep(900 * time.Millisecond) // debounce ~500ms + margin
	if n := countRows(hub.db, `SELECT COUNT(*) FROM models WHERE alias='m1'`); n != 0 {
		t.Errorf("hub has %d rows aliased m1, want 0 (the spoke must never echo the hub's own model back)", n)
	}
	if n := countRows(hub.db, `SELECT COUNT(*) FROM models m
		JOIN backends b ON b.id=m.backend_id WHERE b.base_url=?`,
		store.PeerBackendURL(peer.ID)); n != 1 {
		t.Errorf("after the re-push the peer backend has %d rows, want 1", n)
	}
}

// The multi-hub spoke (ticket #24 core): one spoke dials TWO hubs. Each
// hub's rows materialize under that connection's slug (two hubs sharing a
// plain name cannot collide), the spoke shares its own models to BOTH,
// nothing borrowed crosses between hubs, each tunnel serves independently,
// and the spoke's served rows carry the connection that carried the
// request (fed_conn_id — the per-federation fairness split).
func TestSpokeConnectedToTwoHubs(t *testing.T) {
	hub1 := newRelay(t, "hub1")
	if err := store.PutFederationSettings(hub1.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "alpha"}); err != nil {
		t.Fatal(err)
	}
	hub1.mgr.Reload()
	p1, tok1 := hub1.enroll("spoke-a")
	hub1.serveConnect()
	hub1.shareLocal("one", "hub1-one")

	hub2 := newRelay(t, "hub2")
	if err := store.PutFederationSettings(hub2.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "beta"}); err != nil {
		t.Fatal(err)
	}
	hub2.mgr.Reload()
	p2, tok2 := hub2.enroll("spoke-a")
	hub2.serveConnect()
	hub2.shareLocal("two", "hub2-two")

	spoke := newRelay(t, "spoke-a")
	spoke.shareLocal("mine", "spoke-mine")
	spoke.becomeSpoke(hub1, tok1) // legacy triple → primary connection
	second, err := store.CreateHubConnection(spoke.db, "second", hub2.srv.URL, tok2, hub2.pin, true)
	if err != nil {
		t.Fatal(err)
	}
	spoke.mgr.Reload()

	poll(t, "hub1 sees the spoke", func() bool { return hub1.mgr.Online(p1.ID) })
	poll(t, "hub2 sees the spoke", func() bool { return hub2.mgr.Online(p2.ID) })

	// Each hub's catalog lands under ITS slug (the hub's federation name
	// arrives in hello_ack and renames the connection slug); the alias
	// keeps each hub's wire name for its own hop.
	poll(t, "hub1 row under alpha/", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models WHERE name='alpha/one' AND alias='one'`) == 1
	})
	poll(t, "hub2 row under beta/", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM models WHERE name='beta/two' AND alias='two'`) == 1
	})
	// The spoke shares its own model to BOTH hubs; each materializes it
	// under its own global name (own slug + peer owner + model).
	poll(t, "hub1 materializes the spoke row", func() bool {
		return countRows(hub1.db, `SELECT COUNT(*) FROM models
			WHERE name='alpha/hub1/mine' AND alias='mine'`) == 1
	})
	poll(t, "hub2 materializes the spoke row", func() bool {
		return countRows(hub2.db, `SELECT COUNT(*) FROM models
			WHERE name='beta/hub2/mine' AND alias='mine'`) == 1
	})
	// #124: every borrowed row on all three boxes is born gated — accept.
	spoke.acceptAllPrices(t)
	hub1.acceptAllPrices(t)
	hub2.acceptAllPrices(t)
	// Isolation across hubs: hub1 never hears about hub2's model and vice
	// versa — the spoke's push carries only its own rows (the frame that
	// delivered "mine" would have carried any echo).
	if n := countRows(hub1.db, `SELECT COUNT(*) FROM models WHERE alias='two'`); n != 0 {
		t.Errorf("hub1 has %d rows aliased two, want 0 (no cross-hub echo)", n)
	}
	if n := countRows(hub2.db, `SELECT COUNT(*) FROM models WHERE alias='one'`); n != 0 {
		t.Errorf("hub2 has %d rows aliased one, want 0 (no cross-hub echo)", n)
	}

	// Serving through each tunnel, by the namespaced name.
	if resp, body := spoke.chat("alpha/one", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-hub1-one") {
		t.Fatalf("alpha/one chat = %d %s, want 200 from hub1", resp.StatusCode, body)
	}
	if resp, body := spoke.chat("beta/two", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-hub2-two") {
		t.Fatalf("beta/two chat = %d %s, want 200 from hub2", resp.StatusCode, body)
	}
	// Each hub serves the spoke's model through its own tunnel; the spoke
	// meters a served row per request, attributed to the CONNECTION that
	// carried it (the hub rewrote the wire name back to "mine").
	if resp, body := hub1.chat("alpha/hub1/mine", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-mine") {
		t.Fatalf("hub1 chat on the spoke model = %d %s", resp.StatusCode, body)
	}
	if resp, body := hub2.chat("beta/hub2/mine", ""); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-spoke-mine") {
		t.Fatalf("hub2 chat on the spoke model = %d %s", resp.StatusCode, body)
	}
	var conn1 int64
	if err := spoke.db.QueryRow(`SELECT id FROM hub_connections ORDER BY id LIMIT 1`).Scan(&conn1); err != nil {
		t.Fatal(err)
	}
	poll(t, "served rows split per connection", func() bool {
		return countRows(spoke.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='mine'
			AND fed_direction='served' AND fed_conn_id=?`, conn1) == 1 &&
			countRows(spoke.db, `SELECT COUNT(*) FROM usage_log WHERE model_requested='mine'
			AND fed_direction='served' AND fed_conn_id=?`, second.ID) == 1
	})
}

// Hub-origin groups (steer 2): a hub group whose members are all hub-local
// materializes on the spoke as <slug>/<group> — namespaced, so it can
// never shadow a spoke-local group of the same name — with the MATERIALIZED
// rows as members. Chat on the namespaced group name resolves through the
// tunnel, and a re-push of the hub catalog keeps the membership pinned to
// the same rows (re-resolution onto a different row would silently reroute
// traffic).
func TestFederatedGroupServedThroughTunnel(t *testing.T) {
	hub := newRelay(t, "hub")
	if err := store.PutFederationSettings(hub.db, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "ranta"}); err != nil {
		t.Fatal(err)
	}
	hub.mgr.Reload()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	hub.shareLocal("m1", "hub-m1")
	g, err := store.CreateGroup(hub.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(hub.db, g.ID, nil, ptrBool(true),
		[]store.GroupMemberInput{{ModelID: mustModelID(t, hub.db, "m1"), Weight: 1}}); err != nil {
		t.Fatal(err)
	}

	spoke := newRelay(t, "spoke-a")
	spoke.becomeSpoke(hub, tok)
	poll(t, "peer online", func() bool { return hub.mgr.Online(peer.ID) })
	var gname string
	poll(t, "group materialized under the hub slug", func() bool {
		return spoke.db.QueryRow(`SELECT name FROM model_groups WHERE federated=1`).Scan(&gname) == nil &&
			gname == "ranta/pool"
	})

	// The single member is the MATERIALIZED row (hub:// backend), not any
	// local row: the member alt resolved to <slug>/<owner>/<model>.
	var member int64
	var memberURL string
	if err := spoke.db.QueryRow(`SELECT m.id, b.base_url FROM model_group_members gm
		JOIN models m ON m.id=gm.model_id JOIN backends b ON b.id=m.backend_id
		JOIN model_groups g ON g.id=gm.group_id WHERE g.name=?`, gname).
		Scan(&member, &memberURL); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(memberURL, "hub://c") {
		t.Errorf("group member backend = %s, want the hub:// synthetic backend", memberURL)
	}
	spoke.acceptAllPrices(t) // #124: the member row is born gated — accept so the group resolves

	// Serve: the namespaced group name resolves to the materialized member
	// and the request rides the tunnel to the hub engine.
	if resp, body := spoke.chat(gname, "sess-1"); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-hub-m1") {
		t.Fatalf("group chat = %d %s, want 200 from the hub engine", resp.StatusCode, body)
	}
	if n := hub.engineHits("m1"); n != 1 {
		t.Errorf("hub engine hits = %d, want 1", n)
	}

	// Re-push stability: a second hub frame must keep the membership on the
	// same materialized row (id included — a re-upsert that moved the row
	// would break the group).
	hub.mgr.CatalogChanged()
	time.Sleep(900 * time.Millisecond) // debounce ~500ms + margin
	var member2 int64
	if err := spoke.db.QueryRow(`SELECT gm.model_id FROM model_group_members gm
		JOIN model_groups g ON g.id=gm.group_id WHERE g.name=?`, gname).Scan(&member2); err != nil {
		t.Fatal(err)
	}
	if member2 != member {
		t.Errorf("after re-push group member = %d, want %d (membership must stay pinned)", member2, member)
	}
	if resp, body := spoke.chat(gname, "sess-2"); resp.StatusCode != 200 ||
		!strings.Contains(string(body), "from-hub-m1") {
		t.Fatalf("group chat after re-push = %d %s", resp.StatusCode, body)
	}
}

// TestHubRestartAcceptedModelResumes (#128): a hub restart purges every
// materialized row (the Manager's startup sweep), and the reconnecting
// spoke re-pushes its catalog — the re-materialization is a fresh INSERT,
// so without the durable acceptance record the row is born gated again and
// the admin's decision is silently destroyed on every restart. With the
// record (fed_price_accepted), a re-push at the SAME accepted prices lands
// UNGATED: the row serves again with no re-acceptance round-trip.
func TestHubRestartAcceptedModelResumes(t *testing.T) {
	hub, spoke, peer := federationUp(t) // materializes alpha, hub accepts

	// Simulate the hub restart: the startup sweep deletes the synthetic
	// backend and its accepted row.
	if err := store.PurgeSynthetic(hub.db); err != nil {
		t.Fatal(err)
	}
	if n := countRows(hub.db, `SELECT COUNT(*) FROM models`); n != 0 {
		t.Fatalf("hub still has %d model rows after the purge sweep", n)
	}
	// The spoke reconnects and re-pushes its unchanged catalog.
	spoke.mgr.CatalogChanged()
	pollLog(t, hub, spoke)("alpha re-materialized ungated", func() bool {
		return countRows(hub.db, `SELECT COUNT(*) FROM models m
			JOIN backends b ON b.id=m.backend_id
			WHERE m.alias='alpha' AND b.base_url=? AND m.price_pending=0`,
			store.PeerBackendURL(peer.ID)) == 1
	})
	// No birth audit for the re-push; the auto-accept is the audited fact.
	if n := countRows(hub.db, `SELECT COUNT(*) FROM audit_log
		WHERE action='model.price_autoaccepted'`); n != 1 {
		t.Errorf("auto-accept audit rows = %d, want 1", n)
	}
	// Serving works with NO re-acceptance.
	resp, body := hub.chat("alpha", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-spoke-a") {
		t.Fatalf("chat after hub restart = %d %s (row should serve without re-accept)", resp.StatusCode, body)
	}
}
