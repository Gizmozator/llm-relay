// Edge-proxy tests (ticket #17): the connector's local /v1 listener, the
// relay's inbound-Req serving through its own proxy mux, and the guards
// around both — Authorization verbatim (the server's own key auth runs and
// metering lands on the real key/user), the loop guard (a request over
// backend X's channel never routes back to X), fail-fast channel
// admission (503, no queue), mid-stream cancel propagation, and the
// per-channel tier-5 bucket keyed on the remote-backend id.
package remote_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/fed"
	"llm-relay/internal/proxy"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/remote"
	"llm-relay/internal/store"
	"llm-relay/internal/tlscert"
	"llm-relay/internal/usage"
)

// taggedUpstream is a minimal OpenAI-compatible engine whose answers name
// it, so tests can tell which engine served a response. The "slow-up"
// upstream model streams one chunk and then holds until its request
// context dies (recording the cancellation) — the channel-full and
// mid-stream-cancel proofs ride that endpoint. "stall-up" never writes a
// byte (the #62 head-timeout proof) and "slow2-up" sends its second chunk
// after the shortened head timeouts (the #62 live-stream-survival proof).
// The #79 trio: "slowbody-up" flushes headers then holds the FIRST body
// byte past the shortened idle timeouts (pre-first-byte silence is
// legitimate), "freeze-up" flushes headers then freezes forever before
// any body byte (the total-cap discriminator), and "drip-up" streams a
// chunk every 100 ms for ~2 s — under the shortened idle bounds, over
// the shortened total cap.
type taggedUpstream struct {
	*httptest.Server
	tag       string
	total     atomic.Int64
	inflight  atomic.Int64
	cancelled atomic.Bool
}

func newTaggedUpstream(t *testing.T, tag string) *taggedUpstream {
	t.Helper()
	u := &taggedUpstream{tag: tag}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		u.total.Add(1)
		var in struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		if in.Model == "slow-up" {
			u.inflight.Add(1)
			defer u.inflight.Add(-1)
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			fmt.Fprintf(w, "data: %s-first\n\n", tag)
			fl.Flush()
			<-r.Context().Done()
			u.cancelled.Store(true)
			return
		}
		if in.Model == "stall-up" {
			// #62: a stalled-but-alive engine — accepts the request and
			// never writes a byte (no head, no body) until the caller
			// gives up. The head-timeout proof rides this endpoint.
			<-r.Context().Done()
			u.cancelled.Store(true)
			return
		}
		if in.Model == "slow2-up" {
			// #62: head + first chunk now, second chunk well AFTER the
			// tests' shortened head timeout — proves a live stream
			// outlives the head timer (the bound covers the head wait
			// only, never the pump).
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			fmt.Fprintf(w, "data: %s-0\n\n", tag)
			fl.Flush()
			time.Sleep(600 * time.Millisecond)
			fmt.Fprintf(w, "data: %s-1\n\n", tag)
			fl.Flush()
			fmt.Fprint(w, "data: [DONE]\n\n")
			fl.Flush()
			return
		}
		if in.Model == "slowbody-up" {
			// #79 option-(b) discriminator: headers NOW, first body
			// byte well AFTER the tests' shortened idle timeout. A
			// pump that armed its idle timer at the head would cut this
			// legitimate slow generation; the correct pump arms only
			// at the first byte and lets every chunk through.
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			fl.Flush() // commit the head with no body yet
			time.Sleep(600 * time.Millisecond)
			fmt.Fprintf(w, "data: %s-0\n\n", tag)
			fl.Flush()
			fmt.Fprint(w, "data: [DONE]\n\n")
			fl.Flush()
			return
		}
		if in.Model == "freeze-up" {
			// #79: headers then a permanent freeze BEFORE the first
			// body byte — the case the idle timeout must never touch
			// (no byte was ever forwarded) and the total cap must
			// bound. Records the cancellation the cap's Cancel sends.
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			u.cancelled.Store(true)
			return
		}
		if in.Model == "drip-up" {
			// #79: a slow-drip stream — a chunk every 100 ms for ~2 s,
			// well under the tests' shortened idle timeout but over
			// the shortened total cap: only the cap can cut it.
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			for i := 0; i < 20; i++ {
				fmt.Fprintf(w, "data: %s-%d\n\n", tag, i)
				fl.Flush()
				time.Sleep(100 * time.Millisecond)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			fl.Flush()
			return
		}
		if !in.Stream {
			fmt.Fprintf(w, `{"choices":[{"message":{"content":"from-%s"}}],`+
				`"usage":{"prompt_tokens":5,"completion_tokens":3}}`, tag)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for i := 0; i < 3; i++ {
			fmt.Fprintf(w, "data: %s-%d\n\n", tag, i)
			fl.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		fl.Flush()
	})
	u.Server = httptest.NewServer(mux)
	t.Cleanup(u.Close)
	return u
}

// edgeEnv is a full relay (proxy mux + registry + tier-5 limiter) plus one
// connector box ("box-x") whose engine is upX and whose edge listener the
// test clients dial. upY is a plain http backend, so loop-guard and
// channel scenarios can tell "routed elsewhere" from "routed back" by the
// content marker alone.
type edgeEnv struct {
	db      *sql.DB
	reg     *remote.Registry
	key     string // valid relay API key (user "bob", key "test")
	tokenX  string // box-x's rb- connect token
	bX      *store.Backend
	upX     *taggedUpstream
	upY     *taggedUpstream
	edge    *remote.Edge
	edgeURL string
	muxSrv  *httptest.Server // the relay mux directly (non-edge traffic)
	tokens  map[string]*store.Backend
	srvURL  string
	pin     string
}

func newEdgeEnv(t *testing.T) *edgeEnv {
	return newEdgeEnvWithLimit(t, ratelimit.Rate{Rate: 100, Burst: 200})
}

func newEdgeEnvWithLimit(t *testing.T, channelRate ratelimit.Rate) *edgeEnv {
	return newEdgeEnvWithHead(t, channelRate, remote.DefaultEdgeHeadTimeout)
}

// newEdgeEnvWithHead builds the same rig with a custom edge head-wait
// bound (#62): the timeout proofs shrink it to sub-second instead of
// sleeping out the shipped 15-minute default.
func newEdgeEnvWithHead(t *testing.T, channelRate ratelimit.Rate, headTimeout time.Duration) *edgeEnv {
	return newEdgeEnvWithTimeouts(t, channelRate, headTimeout,
		remote.DefaultEdgeBodyIdleTimeout, remote.DefaultEdgeMaxResponse)
}

// newEdgeEnvWithTimeouts builds the same rig with all three edge response
// bounds under test (#62 head wait, #79 body idle and total cap): the
// timeout proofs shrink them to sub-second instead of sleeping out the
// shipped defaults.
func newEdgeEnvWithTimeouts(t *testing.T, channelRate ratelimit.Rate,
	headTimeout, bodyIdleTimeout, maxResponse time.Duration) *edgeEnv {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/edge.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	hash, _ := auth.HashPassword("x")
	user, err := store.CreateUser(d, "bob", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	plain, kh, prefix, _ := auth.GenerateAPIKey()
	if _, err := store.CreateKey(d, user.ID, "test", kh, prefix); err != nil {
		t.Fatal(err)
	}

	env := &edgeEnv{db: d, key: plain, tokens: map[string]*store.Backend{}}

	env.bX, env.tokenX, err = store.CreateRemoteBackend(d, "box-x")
	if err != nil {
		t.Fatal(err)
	}
	env.upX = newTaggedUpstream(t, "X")
	env.upY = newTaggedUpstream(t, "Y")
	bY, err := store.CreateBackend(d, "plain-y", env.upY.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, env.bX.ID, "up-id", "x-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, bY.ID, "up-id", "pub-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, bY.ID, "slow-up", "slow-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, bY.ID, "stall-up", "stall-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, bY.ID, "slow2-up", "slow2-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, bY.ID, "slowbody-up", "slowbody-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, bY.ID, "freeze-up", "freeze-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateModel(d, bY.ID, "drip-up", "drip-model"); err != nil {
		t.Fatal(err)
	}

	rec := usage.NewRecorder(d)
	rec.Start()
	// #80: the recorder's writer goroutine inserts into THIS test's TempDir
	// SQLite file, and t.TempDir's RemoveAll runs after every cleanup — an
	// unjoined flush landing after the test returns is the flake ("directory
	// not empty", under load). Close drains the queue and joins the writer.
	// Registered after d.Close above and before CloseAll below, so LIFO
	// teardown order is CloseAll → recorder drain → db.Close → RemoveAll.
	t.Cleanup(func() { rec.Close(2 * time.Second) })
	ph := proxy.New(d, rec, false)
	env.reg = remote.NewRegistry(d, fastOpts(), "test-relay", "test")
	// Same class of late writer (#80): CloseAll closes the channels on their
	// own goroutines, and the channel death appends its audit row to this
	// TempDir database. Wait for that row before the DB closes.
	t.Cleanup(func() {
		live := env.reg.Online(env.bX.ID)
		env.reg.CloseAll("teardown")
		if live {
			settle(5*time.Second, func() bool {
				_, total, err := store.QueryAudit(context.Background(), d,
					store.AuditFilter{Q: "remote.backend.disconnect", Limit: 1})
				return err == nil && total > 0
			})
		}
	})
	ph.Remote = env.reg
	ph.Health.Remote = env.reg.BackendOnline
	mux := ph.Mux()
	env.reg.AttachServe(mux, ratelimit.NewStore(channelRate, ratelimit.StoreMax))

	// Connect route behind a token check (stands in for RemoteAuth):
	// every box's token maps to its backend row.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		b, ok := env.tokens[tok]
		if !ok {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		env.reg.ServeConn(w, r, b, auth.HashKey(tok))
	}))
	t.Cleanup(srv.Close)
	env.srvURL = srv.URL
	env.pin = tlscert.Fingerprint(srv.Certificate().Raw)
	env.tokens[env.tokenX] = env.bX

	// The box-x connector: engine upX, edge listener wrapped in a plain
	// httptest server (the bind itself is normalizeEdgeAddr's business,
	// covered by the internal unit test).
	env.edge, err = remote.NewEdge("127.0.0.1:0", headTimeout, bodyIdleTimeout, maxResponse, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go remote.RunClient(ctx, remote.ClientConfig{
		ServerURL: env.srvURL, Token: env.tokenX, Pin: env.pin,
		EngineURL: env.upX.URL, Edge: env.edge, Options: fastOpts().Options,
	}, nil)
	edgeSrv := httptest.NewServer(env.edge.Handler())
	t.Cleanup(edgeSrv.Close)
	env.edgeURL = edgeSrv.URL
	env.muxSrv = httptest.NewServer(mux)
	t.Cleanup(env.muxSrv.Close)
	waitFor(t, remoteWaitTimeout, "box-x channel online", func() bool { return env.reg.Online(env.bX.ID) })
	return env
}

// settle waits (bounded, and NON-fatal: it runs in teardown, where a timeout
// must not bury the test's real failure) for a late async writer to land.
// #80 uses it to let the writers that outlive the test body — the usage
// recorder's flush, the disconnect audit row — finish inside the TempDir
// before RemoveAll walks it.
func settle(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// addBox starts a second connector box (own backend row, engine, edge
// listener) on the same relay — the per-channel keying proof needs two
// live channels.
func (env *edgeEnv) addBox(t *testing.T, name string) (*store.Backend, *taggedUpstream, string) {
	t.Helper()
	b, token, err := store.CreateRemoteBackend(env.db, name)
	if err != nil {
		t.Fatal(err)
	}
	env.tokens[token] = b
	up := newTaggedUpstream(t, name)
	edge, err := remote.NewEdge("127.0.0.1:0", remote.DefaultEdgeHeadTimeout,
		remote.DefaultEdgeBodyIdleTimeout, remote.DefaultEdgeMaxResponse, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go remote.RunClient(ctx, remote.ClientConfig{
		ServerURL: env.srvURL, Token: token, Pin: env.pin,
		EngineURL: up.URL, Edge: edge, Options: fastOpts().Options,
	}, nil)
	srv := httptest.NewServer(edge.Handler())
	t.Cleanup(srv.Close)
	waitFor(t, remoteWaitTimeout, "channel online for "+name, func() bool { return env.reg.Online(b.ID) })
	return b, up, srv.URL
}

// edgeDo sends one request through an edge listener URL.
func edgeDo(t *testing.T, url, method, body, key string) *http.Response {
	t.Helper()
	return edgeDoTimeout(t, 0, url, method, body, key)
}

// edgeDoTimeout bounds the whole exchange: a client timeout is how the
// fail-fast proof distinguishes "immediate 503" from "queued forever".
func edgeDoTimeout(t *testing.T, timeout time.Duration, url, method, body, key string) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("edge request %s %s: %v", method, url, err)
	}
	return resp
}

func TestEdgeChatThroughRelay(t *testing.T) {
	env := newEdgeEnv(t)

	// Non-streaming chat: client → edge listener → channel → relay mux →
	// plain http backend Y (NOT back to X — see the loop-guard test).
	resp := edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model","messages":[{"role":"user","content":"hi"}]}`, env.key)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-Y") {
		t.Fatalf("chat: %d %s", resp.StatusCode, body)
	}

	// Streaming chat: SSE chunks must flow live through both tunnels.
	resp = edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`, env.key)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("stream status %d: %s", resp.StatusCode, body)
	}
	var chunks []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if s := strings.TrimPrefix(sc.Text(), "data: "); s != "" {
			chunks = append(chunks, s)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("stream read: %v", err)
	}
	resp.Body.Close()
	if len(chunks) != 4 || chunks[3] != "[DONE]" || chunks[0] != "Y-0" {
		t.Fatalf("stream chunks = %v", chunks)
	}

	// GET /v1/models rides the same path (auth included).
	resp = edgeDo(t, env.edgeURL+"/v1/models", "GET", "", env.key)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "pub-model") {
		t.Fatalf("models: %d %s", resp.StatusCode, body)
	}
}

// Metering honesty: the server's own key auth runs on the carried sk-
// (bad key → 401 from the relay, not the connector), and the usage row
// records the REAL client key and user — not the connector's identity.
func TestEdgeAuthAndMetering(t *testing.T) {
	env := newEdgeEnv(t)

	// Invalid sk- → 401 from the relay's authKey (Authorization survived
	// the tunnel; the rb- channel token granted nothing by itself).
	resp := edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model","messages":[]}`, "sk-not-a-real-key")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 || !strings.Contains(string(body), "invalid API key") {
		t.Fatalf("bad key: %d %s", resp.StatusCode, body)
	}
	// No key at all → 401 too.
	resp = edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model","messages":[]}`, "")
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("missing key: want 401, got %d", resp.StatusCode)
	}

	// Valid key → 200, and exactly one usage row — metered against the
	// real key/user carried in the Authorization header.
	resp = edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model","messages":[{"role":"user","content":"hi"}]}`, env.key)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("valid key: %d", resp.StatusCode)
	}
	deadline := time.Now().Add(remoteWaitTimeout)
	for {
		_, rows, err := store.UsageDetail(context.Background(), env.db, &store.UsageFilter{AllUsers: true}, 1, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 1 {
			row := rows[0]
			if row.Username != "bob" || row.KeyName != "test" || !row.KeyLocal {
				t.Fatalf("metering not honest: user=%q key=%q local=%v", row.Username, row.KeyName, row.KeyLocal)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected exactly 1 usage row (the two 401s must not meter), got %d", len(rows))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Loop guard: a request that arrived over backend X's channel must never
// be routed back to X — a group falls over to the other member, a
// single-model request on X is refused, and X's engine never sees it.
// Ordinary (non-edge) traffic still routes to X normally.
func TestEdgeLoopGuard(t *testing.T) {
	env := newEdgeEnv(t)
	en := true
	g, err := store.CreateGroup(env.db, "g")
	if err != nil {
		t.Fatal(err)
	}
	xm, err := store.ListModels(env.db)
	if err != nil {
		t.Fatal(err)
	}
	var xID, yID int64
	for _, m := range xm {
		switch m.Name {
		case "x-model":
			xID = m.ID
		case "pub-model":
			yID = m.ID
		}
	}
	if xID == 0 || yID == 0 {
		t.Fatal("models not found for group members")
	}
	if _, err := store.UpdateGroup(env.db, g.ID, nil, &en,
		[]store.GroupMemberInput{{ModelID: xID, Weight: 1}, {ModelID: yID, Weight: 1}}); err != nil {
		t.Fatal(err)
	}

	// Group over X's edge: must land on Y, and X's engine must stay clean.
	resp := edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"g","messages":[{"role":"user","content":"hi"}]}`, env.key)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-Y") {
		t.Fatalf("group via X: %d %s", resp.StatusCode, body)
	}
	if got := env.upX.total.Load(); got != 0 {
		t.Fatalf("loop guard failed: X engine saw %d request(s)", got)
	}

	// Single model hosted on X, requested over X's own channel: refused
	// (dial-class → 502), X's engine still untouched.
	resp = edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"x-model","messages":[{"role":"user","content":"hi"}]}`, env.key)
	resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Fatalf("single model on origin: want 502, got %d", resp.StatusCode)
	}
	if got := env.upX.total.Load(); got != 0 {
		t.Fatalf("loop guard failed: X engine saw %d request(s)", got)
	}

	// Sanity: the guard is edge-scoped only — ordinary relay traffic still
	// routes to X over the same channel.
	req, _ := http.NewRequest("POST", env.muxSrv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"x-model","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.key)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "from-X") {
		t.Fatalf("direct x-model: %d %s", resp.StatusCode, body)
	}
	if got := env.upX.total.Load(); got != 1 {
		t.Fatalf("direct request should have hit X once, saw %d", got)
	}
}

// Channel admission is fail-fast: with all fed.MaxInflight tunnel slots
// held by slow streams, the next request gets an immediate 503 — it must
// never queue behind the backlog (a bounded-timeout client proves it).
func TestEdgeChannelFullFailFast(t *testing.T) {
	env := newEdgeEnv(t)
	const n = fed.MaxInflight

	type held struct {
		resp *http.Response
	}
	heldCh := make(chan held, n)
	ready := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.DefaultClient.Do(mustReq(env.edgeURL+"/v1/chat/completions",
				`{"model":"slow-model","stream":true}`, env.key))
			if err != nil {
				ready <- err
				return
			}
			sc := bufio.NewScanner(resp.Body)
			if !sc.Scan() || !strings.Contains(sc.Text(), "first") {
				resp.Body.Close()
				ready <- fmt.Errorf("no first chunk (status %d)", resp.StatusCode)
				return
			}
			ready <- nil
			heldCh <- held{resp} // keep the tunnel slot: body stays open
		}()
	}
	for i := 0; i < n; i++ {
		if err := <-ready; err != nil {
			t.Fatalf("slow stream %d: %v", i, err)
		}
	}
	waitFor(t, remoteWaitTimeout, "all slow streams in flight",
		func() bool { return env.upY.inflight.Load() == n })

	// The (n+1)-th: immediate 503. A client timeout bounds the wait — a
	// queueing implementation would hang here instead of answering.
	start := time.Now()
	// Client guard only: the fail-fast gate is the elapsed<=3s assertion
	// below (the behavior under test). The timeout just bounds the hang if
	// the edge never answers, so it takes the generous bound.
	resp := edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"slow-model","stream":true}`, env.key)
	elapsed := time.Since(start)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatalf("channel-full: want 503, got %d: %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("channel-full 503 must carry Retry-After")
	}
	if elapsed > 3*time.Second {
		t.Errorf("channel-full took %v — must fail fast, not queue", elapsed)
	}

	// Release the held slots: service recovers immediately. Each held
	// response is drained exactly once (no close: a sender may still be
	// on its way to the buffered channel).
	for i := 0; i < n; i++ {
		h := <-heldCh
		h.resp.Body.Close()
	}
	wg.Wait()
	waitFor(t, remoteWaitTimeout, "slots released", func() bool { return env.upY.inflight.Load() < n })
	resp = edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model"}`, env.key)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("after release: want 200, got %d: %s", resp.StatusCode, body)
	}
}

// A body over fed.MaxBody (or an aborted upload) is refused locally with an
// honest 413/400 — but OpenRequest already claimed a tunnel slot, so those
// error paths MUST release it. Before the fix each oversized body leaked one
// of fed.MaxInflight slots: MaxInflight of them wedged the tunnel (every
// later request 503'd "channel at capacity") and left a dead channel
// registered so the relay's Res frames stalled the read pump. Any LAN client
// could trigger this deliberately. Proof: MaxInflight oversized bodies, then
// a normal request must still succeed.
func TestEdgeBodyErrorReleasesSlot(t *testing.T) {
	env := newEdgeEnv(t)
	big := strings.Repeat("a", fed.MaxBody+1)
	for i := 0; i < fed.MaxInflight; i++ {
		resp := edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST", big, env.key)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized body %d: want 413, got %d", i, resp.StatusCode)
		}
	}
	// Every slot was released by the 413 path, so the tunnel is still usable.
	resp := edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model"}`, env.key)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("after %d oversized bodies: want 200, got %d: %s",
			fed.MaxInflight, resp.StatusCode, body)
	}
}

// #62: the head wait has its own deadline. A stalled-but-alive upstream
// (accepts the request, never sends headers) used to pin the request
// goroutine AND one of the fed.MaxInflight tunnel slots forever — the
// relay's proxy client has no response-header timeout on purpose — and
// MaxInflight stalls wedge the backend's channel for ALL relay-side
// routing. With the head timeout each stalled request answers 504 and
// releases its slot: after MaxInflight stalls the tunnel is still usable.
// Mutation proof: remove the timer arm and the stalled requests hang to
// the client timeout (and the final request 503s on a full channel).
func TestEdgeHeadTimeoutReleasesSlots(t *testing.T) {
	env := newEdgeEnvWithHead(t, ratelimit.Rate{Rate: 100, Burst: 200}, 250*time.Millisecond)
	const n = fed.MaxInflight

	type result struct {
		code int
		err  error
	}
	results := make(chan result, n)
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client := &http.Client{Timeout: remoteWaitTimeout}
			resp, err := client.Do(mustReq(env.edgeURL+"/v1/chat/completions",
				`{"model":"stall-model"}`, env.key))
			if err != nil {
				results <- result{err: err}
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			results <- result{code: resp.StatusCode}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	close(results)
	for r := range results {
		if r.err != nil {
			t.Fatalf("stalled request never answered: %v", r.err)
		}
		if r.code != http.StatusGatewayTimeout {
			t.Fatalf("stalled request: want 504, got %d", r.code)
		}
	}
	if elapsed > 10*time.Second {
		t.Errorf("head timeout did not bite: %d stalled requests took %v", n, elapsed)
	}

	// Every slot was released by the timeout path (exactly once), so the
	// tunnel is still usable — a leaked slot surfaces here as 503
	// "channel at capacity" (the TestEdgeBodyErrorReleasesSlot idiom).
	resp := edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model"}`, env.key)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("after %d head timeouts: want 200, got %d: %s", n, resp.StatusCode, body)
	}
	// The Cancel rode back too: the relay unwound its stalled upstream
	// call instead of burning the engine forever.
	waitFor(t, remoteWaitTimeout, "stalled engine calls cancelled via the Cancel chain",
		func() bool { return env.upY.cancelled.Load() })
}

// #62, the opposite failure: the head timer bounds the HEAD WAIT only. A
// stream whose head arrives promptly must survive chunks landing long
// after the (shortened) timeout — an implementation that kept the deadline
// in play during the pump would cut this stream at the deadline instead of
// delivering the post-timeout chunks.
func TestEdgeHeadTimeoutSurvivesLiveStream(t *testing.T) {
	env := newEdgeEnvWithHead(t, ratelimit.Rate{Rate: 100, Burst: 200}, 200*time.Millisecond)
	resp := edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"slow2-model","stream":true}`, env.key)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var chunks []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if s := strings.TrimPrefix(sc.Text(), "data: "); s != "" {
			chunks = append(chunks, s)
		}
	}
	scErr := sc.Err()
	resp.Body.Close()
	if scErr != nil {
		t.Fatalf("stream read: %v", scErr)
	}
	// The second chunk lands ~600 ms in, 3× the head timeout: only a
	// timer correctly retired at head arrival lets it through.
	if len(chunks) != 3 || chunks[0] != "Y-0" || chunks[1] != "Y-1" || chunks[2] != "[DONE]" {
		t.Fatalf("stream cut at the head timeout: chunks = %v", chunks)
	}
}

// streamChunks drains a stream response body into its `data:` payloads,
// returning the scanner error (nil = the stream ended on its own — the
// honest truncation an edge timeout leaves behind).
func streamChunks(resp *http.Response) ([]string, error) {
	var chunks []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if s := strings.TrimPrefix(sc.Text(), "data: "); s != "" {
			chunks = append(chunks, s)
		}
	}
	return chunks, sc.Err()
}

// #79 option (b): the pump's inter-chunk idle bound arms only AFTER the
// first body byte. A stream that sent its head and first chunk then went
// silent forever used to pin its tunnel slot indefinitely — MaxInflight
// of them wedge the channel. With the bound each stalled stream dies on
// its own (the client's parser sees the stream close, no [DONE]) and
// releases its slot: after MaxInflight stalls the tunnel is still
// usable. Mutation proof: remove the idle arm and every stream here
// hangs to the client timeout (and the final request 503s on a full
// channel).
func TestEdgeBodyIdleTimeoutReleasesSlots(t *testing.T) {
	env := newEdgeEnvWithTimeouts(t, ratelimit.Rate{Rate: 100, Burst: 200},
		remote.DefaultEdgeHeadTimeout, 250*time.Millisecond, remote.DefaultEdgeMaxResponse)
	const n = fed.MaxInflight

	type result struct {
		chunks []string
		err    error
	}
	results := make(chan result, n)
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The client timeout only bounds the hang if the bound never
			// fires; the behavior under test is that the stream ENDS
			// well before it (the elapsed assertion below).
			client := &http.Client{Timeout: remoteWaitTimeout}
			resp, err := client.Do(mustReq(env.edgeURL+"/v1/chat/completions",
				`{"model":"slow-model","stream":true}`, env.key))
			if err != nil {
				results <- result{err: err}
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				results <- result{err: fmt.Errorf("status %d", resp.StatusCode)}
				return
			}
			chunks, err := streamChunks(resp)
			results <- result{chunks: chunks, err: err}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	close(results)
	for r := range results {
		if r.err != nil {
			t.Fatalf("stalled stream never terminated on its own: %v", r.err)
		}
		if len(r.chunks) != 1 || r.chunks[0] != "Y-first" {
			t.Fatalf("stream content = %v, want the first chunk then a silent end", r.chunks)
		}
	}
	if elapsed > 10*time.Second {
		t.Errorf("idle timeout did not bite: %d stalled streams took %v", n, elapsed)
	}

	// Every slot was released by the idle path (exactly once), so the
	// tunnel is still usable — a leaked slot surfaces here as 503.
	resp := edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model"}`, env.key)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("after %d idle timeouts: want 200, got %d: %s", n, resp.StatusCode, body)
	}
	// The Cancel rode back too: the relay unwound its stalled engine
	// calls instead of burning the engine forever.
	waitFor(t, remoteWaitTimeout, "stalled engine calls cancelled via the Cancel chain",
		func() bool { return env.upY.cancelled.Load() })
}

// #79, the option-(b) discriminator: silence BEFORE the first body byte
// is a legitimate long non-streaming generation (headers arrive, the
// engine computes, then the body) and must NEVER arm the idle timer.
// This stream goes quiet for 600 ms — 2.4× the shortened idle bound —
// between its head and its first chunk, and must arrive whole. A pump
// that armed the idle timer at the head would cut it at 250 ms.
func TestEdgeIdleTimeoutSurvivesPreFirstByteSilence(t *testing.T) {
	env := newEdgeEnvWithTimeouts(t, ratelimit.Rate{Rate: 100, Burst: 200},
		remote.DefaultEdgeHeadTimeout, 250*time.Millisecond, 0)
	resp := edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"slowbody-model","stream":true}`, env.key)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	chunks, err := streamChunks(resp)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("stream read: %v", err)
	}
	if len(chunks) != 2 || chunks[0] != "Y-0" || chunks[1] != "[DONE]" {
		t.Fatalf("pre-first-byte silence cut the stream: chunks = %v", chunks)
	}
}

// #79, the other side of the idle bound: chunks arriving faster than the
// timeout keep flowing (the timer restarts on every byte, it is not a
// deadline). The drip lands a chunk every 100 ms — under the 250 ms
// bound — for ~2 s, and arrives whole. The total cap is 0 (off) here,
// so this also proves 0 leaves the pump unbounded: a cap that misread 0
// as "fire now" would cut the stream at once.
func TestEdgeIdleTimeoutKeepsFlowingStream(t *testing.T) {
	env := newEdgeEnvWithTimeouts(t, ratelimit.Rate{Rate: 100, Burst: 200},
		remote.DefaultEdgeHeadTimeout, 250*time.Millisecond, 0)
	resp := edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"drip-model","stream":true}`, env.key)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	chunks, err := streamChunks(resp)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("stream read: %v", err)
	}
	if len(chunks) != 21 || chunks[20] != "[DONE]" || chunks[0] != "Y-0" {
		t.Fatalf("live drip cut short: chunks = %v", chunks)
	}
}

// #79: the hard TOTAL cap bounds what the idle timeout cannot — an
// engine that sends headers then freezes BEFORE the first body byte
// forever. The idle bound must not touch this case (no byte was ever
// forwarded): with the idle at 150 ms and the cap at 1 s, a stream cut
// before 500 ms would prove the idle timer wrongly armed at the head.
// Each frozen stream ends on its own at the cap and releases its slot:
// after MaxInflight freezes the tunnel is still usable. Mutation proof:
// remove the pump's total-timer arm and every stream hangs to the
// client timeout.
func TestEdgeMaxResponseCapCutsPreFirstByteFreeze(t *testing.T) {
	env := newEdgeEnvWithTimeouts(t, ratelimit.Rate{Rate: 100, Burst: 200},
		remote.DefaultEdgeHeadTimeout, 150*time.Millisecond, time.Second)
	const n = fed.MaxInflight

	type result struct {
		chunks []string
		err    error
	}
	results := make(chan result, n)
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client := &http.Client{Timeout: remoteWaitTimeout}
			resp, err := client.Do(mustReq(env.edgeURL+"/v1/chat/completions",
				`{"model":"freeze-model","stream":true}`, env.key))
			if err != nil {
				results <- result{err: err}
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				results <- result{err: fmt.Errorf("status %d", resp.StatusCode)}
				return
			}
			chunks, err := streamChunks(resp)
			results <- result{chunks: chunks, err: err}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	close(results)
	for r := range results {
		if r.err != nil {
			t.Fatalf("frozen stream never terminated on its own: %v", r.err)
		}
		if len(r.chunks) != 0 {
			t.Fatalf("freeze stream carried body bytes: %v", r.chunks)
		}
	}
	if elapsed < 500*time.Millisecond {
		t.Errorf("streams died after %v — the idle timeout armed before the first body byte", elapsed)
	}
	if elapsed > 10*time.Second {
		t.Errorf("total cap did not bite: %d frozen streams took %v", n, elapsed)
	}

	resp := edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model"}`, env.key)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("after %d total-cap cuts: want 200, got %d: %s", n, resp.StatusCode, body)
	}
	waitFor(t, remoteWaitTimeout, "frozen engine calls cancelled via the Cancel chain",
		func() bool { return env.upY.cancelled.Load() })
}

// #79, the cap's second case: a slow-drip stream whose chunks land
// faster than the idle bound keeps resetting the idle timer forever —
// only the total cap can cut it. The drip runs ~2 s (100 ms gaps under
// the 250 ms idle bound) against a 600 ms cap: it must deliver some
// chunks, then die mid-stream (no [DONE]). Mutation proof: remove the
// pump's total-timer arm and the drip arrives whole.
func TestEdgeMaxResponseCapCutsSlowDrip(t *testing.T) {
	env := newEdgeEnvWithTimeouts(t, ratelimit.Rate{Rate: 100, Burst: 200},
		remote.DefaultEdgeHeadTimeout, 250*time.Millisecond, 600*time.Millisecond)
	resp := edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"drip-model","stream":true}`, env.key)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	chunks, err := streamChunks(resp)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("stream read: %v", err)
	}
	if len(chunks) == 0 {
		t.Fatal("drip cut before any chunk reached the client")
	}
	if chunks[len(chunks)-1] == "[DONE]" {
		t.Fatalf("slow-drip outlived the total cap: chunks = %v", chunks)
	}
}

// #79: the cap spans the head wait too — with the head bound disabled
// (0) it is the only thing bounding a request whose relay never sends
// headers. stall-model gets an honest 504 and its slot back. Mutation
// proof: remove the head-wait total-timer arm and the request hangs to
// the client timeout.
func TestEdgeMaxResponseCapBoundsHeadWait(t *testing.T) {
	env := newEdgeEnvWithTimeouts(t, ratelimit.Rate{Rate: 100, Burst: 200},
		0, 250*time.Millisecond, 250*time.Millisecond)
	start := time.Now()
	resp := edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"stall-model"}`, env.key)
	elapsed := time.Since(start)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("stalled head with the head bound off: want 504, got %d: %s", resp.StatusCode, body)
	}
	if elapsed > 10*time.Second {
		t.Errorf("total cap did not bound the head wait: %v", elapsed)
	}
	resp = edgeDoTimeout(t, remoteWaitTimeout, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model"}`, env.key)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("after the cap cut a head stall: want 200, got %d: %s", resp.StatusCode, body)
	}
}

func mustReq(url, body, key string) *http.Request {
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return req
}

// Cancel mid-stream propagates the whole chain: the local client hangs up
// → the edge sends a Cancel frame → the relay cancels the served request
// → the upstream engine call is aborted.
func TestEdgeCancelMidStream(t *testing.T) {
	env := newEdgeEnv(t)
	resp := edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"slow-model","stream":true}`, env.key)
	sc := bufio.NewScanner(resp.Body)
	if !sc.Scan() || !strings.Contains(sc.Text(), "first") {
		resp.Body.Close()
		t.Fatalf("first chunk: %v", sc.Err())
	}
	// Hang up mid-stream: closing an undrained body tears the connection,
	// the edge sees r.Context().Done and must Cancel.
	resp.Body.Close()
	waitFor(t, remoteWaitTimeout, "engine cancellation via the Cancel chain",
		func() bool { return env.upY.cancelled.Load() })
}

// Tier 5 keys on the remote-backend id, not the socket IP: a drained
// channel 429s its own traffic while a second channel — dialing in from
// the very same source address — keeps its fresh bucket.
func TestEdgePerChannelRateLimit(t *testing.T) {
	env := newEdgeEnvWithLimit(t, ratelimit.Rate{Rate: 0.5, Burst: 2})

	var codes []int
	for i := 0; i < 8; i++ {
		resp := edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
			`{"model":"pub-model"}`, env.key)
		resp.Body.Close()
		codes = append(codes, resp.StatusCode)
	}
	var ok, limited int
	for _, c := range codes {
		switch c {
		case 200:
			ok++
		case 429:
			limited++
		default:
			t.Fatalf("unexpected status %d in %v", c, codes)
		}
	}
	if ok < 2 || limited < 4 {
		t.Fatalf("tier-5 bucket did not bite: %v", codes)
	}
	// The 429 must carry Retry-After (one honest shape for every limiter).
	resp := edgeDo(t, env.edgeURL+"/v1/chat/completions", "POST",
		`{"model":"pub-model"}`, env.key)
	resp.Body.Close()
	if resp.StatusCode == 429 && resp.Header.Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}

	// Second box, same source IP, fresh per-channel bucket → served.
	if _, _, edgeZ := env.addBox(t, "box-z"); true {
		resp := edgeDo(t, edgeZ+"/v1/chat/completions", "POST",
			`{"model":"pub-model"}`, env.key)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("second channel shares the drained bucket (per-IP keying!): %d %s", resp.StatusCode, body)
		}
	}
}
