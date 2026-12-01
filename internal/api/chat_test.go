// Dashboard chat page e2e (ticket #87): the admin listener's chat endpoints
// against a REAL proxy pipeline and mock engines — asserting the stream
// reaches the caller, usage lands on the SELECTED key with endpoint=chat,
// the ownership/revoked/visibility refusals answer honestly, the backend pin
// routes to the pinned box, and CHAT_PAGE off erases the surface.
package api_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/api"
	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
	"llm-relay/internal/usage"
)

const chatSecret = "chat-test-secret-0123456789abcdef"

type chatEnv struct {
	db                                                   *sql.DB
	srv                                                  *httptest.Server
	s                                                    *api.Server
	alice, mallory, root                                 *store.User
	keyA1, keyA2, keyM, keyRoot                          *store.APIKey
	backendA, backendB, backendC, backendSrv, backendFed *store.Backend
	modelA, modelC, modelInt, modelFed                   *store.Model
	groupAB                                              *store.Group
}

// mockEngine answers chat completions with an SSE stream whose content names
// the engine, then a usage chunk (the proxy forces include_usage), then
// [DONE] — the shape a real OpenAI-compatible engine answers with.
func mockEngine(name string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fl, _ := w.(http.Flusher)
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello from %s\"}}]}\n\n", name)
		if fl != nil {
			fl.Flush()
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3,\"total_tokens\":10}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func newChatEnv(t *testing.T) *chatEnv {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/chat.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	upA, upB, upC, upFed := mockEngine("engine-a"), mockEngine("engine-b"), mockEngine("engine-c"), mockEngine("engine-fed")
	t.Cleanup(func() { upA.Close(); upB.Close(); upC.Close(); upFed.Close() })

	hash, _ := auth.HashPassword("passw0rd-1")
	mk := func(name, role string) *store.User {
		u, err := store.CreateUser(d, name, "", hash, role)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	env := &chatEnv{db: d, alice: mk("alice", "user"), mallory: mk("mallory", "user"), root: mk("root", "admin")}

	mkKey := func(u *store.User, name string) *store.APIKey {
		_, kh, prefix, err := auth.GenerateAPIKey()
		if err != nil {
			t.Fatal(err)
		}
		k, err := store.CreateKey(d, u.ID, name, kh, prefix)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	env.keyA1, env.keyA2, env.keyM = mkKey(env.alice, "primary"), mkKey(env.alice, "test"), mkKey(env.mallory, "mk")
	env.keyRoot = mkKey(env.root, "root-key")

	mkBackend := func(name, url string, owner *int64) *store.Backend {
		b, err := store.CreateBackendWithOwner(d, name, url, "", owner)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	env.backendA = mkBackend("engine-a", upA.URL, &env.alice.ID)
	env.backendB = mkBackend("engine-b", upB.URL, &env.alice.ID)
	env.backendC = mkBackend("engine-c", upC.URL, &env.mallory.ID)
	env.backendSrv = mkBackend("engine-srv", upA.URL, nil)
	// A synthetic (federation-materialized) backend: the marker test only,
	// never dispatched (no fed transport is wired — a dispatch would fail
	// unroutable, which is the honest standalone behavior).
	env.backendFed = mkBackend("engine-fed", "hub://c1", nil)

	mkModel := func(b *store.Backend, name string) *store.Model {
		m, err := store.CreateModel(d, b.ID, "up-"+name, name)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	// m-alice: alice's own plain public model on engine-a (the stream test).
	// m-c: mallory's public model — public to EVERY user (user-wide rule),
	// but its backend is visible (pinnable) only to mallory and admins.
	// m-internal: explicitly internal → invisible to the chat page.
	// gm-a/gm-b: group members — membership forces them internal (the
	// group is the public name), so they are reachable only via g-ab.
	env.modelA = mkModel(env.backendA, "m-alice")
	env.modelC = mkModel(env.backendC, "m-c")
	env.modelInt = mkModel(env.backendA, "m-internal")
	env.modelFed = mkModel(env.backendFed, "m-fed")
	gmA, gmB := mkModel(env.backendA, "gm-a"), mkModel(env.backendB, "gm-b")
	if _, err := store.UpdateModelVisibility(d, env.modelInt.ID, "internal"); err != nil {
		t.Fatal(err)
	}

	g, err := store.CreateGroup(d, "g-ab")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, nil, []store.GroupMemberInput{
		{ModelID: gmA.ID, Position: 0}, {ModelID: gmB.ID, Position: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(d, g.ID, nil, ptr64(true), nil); err != nil {
		t.Fatal(err)
	}
	env.groupAB = g

	rec := usage.NewRecorder(d)
	rec.Start()
	t.Cleanup(func() { rec.Close(time.Second) })
	ph := proxy.New(d, rec, false)

	s := &api.Server{DB: d, JWTSecret: chatSecret, JWTTTL: time.Hour, Chat: ph, ChatPage: true}
	mux := http.NewServeMux()
	mux.Handle("POST /api/chat/completions", s.ChatGate(s.ChatCompletions))
	mux.Handle("GET /api/chat/backends", s.ChatGate(s.ChatBackends))
	mux.Handle("GET /api/info", s.Auth(s.Info))
	mux.Handle("GET /api/models", s.Auth(s.PublicModels))
	env.srv = httptest.NewServer(mux)
	t.Cleanup(env.srv.Close)
	env.s = s
	return env
}

func ptr64(v bool) *bool { return &v }

func (e *chatEnv) token(t *testing.T, u *store.User) string {
	t.Helper()
	tok, err := auth.SignToken(chatSecret, u.ID, u.Role, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (e *chatEnv) do(t *testing.T, tok, method, path string, body any) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func (e *chatEnv) chat(t *testing.T, tok string, body map[string]any) *http.Response {
	t.Helper()
	return e.do(t, tok, http.MethodPost, "/api/chat/completions", body)
}

// waitForRows polls the usage ledger until n rows landed (the recorder
// batches asynchronously).
func (e *chatEnv) waitForRows(t *testing.T, n int) []store.UsageRow {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, rows, err := store.UsageDetail(context.Background(), e.db, &store.UsageFilter{AllUsers: true}, 1, 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == n {
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %d usage rows, got %d", n, len(rows))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func errBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	var v struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return v.Error.Message
}

// readSSE collects the raw SSE body (the stream must arrive complete).
func readSSE(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	var sb strings.Builder
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		sb.WriteString(sc.Text())
		sb.WriteString("\n")
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read stream: %v", err)
	}
	return sb.String()
}

// ---- happy path: stream through, attribution on the SELECTED key --------

func TestChatStreamAndAttributionOnSelectedKey(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	// keyA2 is alice's SECOND key: attribution must follow the selection,
	// not the first/default key.
	resp := e.chat(t, tok, map[string]any{
		"key_id":   e.keyA2.ID,
		"model":    "m-alice",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200 (%s)", resp.StatusCode, errBody(t, resp))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}
	// Diagnostics headers (#87): the page shows which box served.
	if got := resp.Header.Get("X-Relay-Backend"); got != "engine-a" {
		t.Errorf("X-Relay-Backend = %q, want engine-a", got)
	}
	if got := resp.Header.Get("X-Relay-Model"); got != "m-alice" {
		t.Errorf("X-Relay-Model = %q, want m-alice", got)
	}
	body := readSSE(t, resp)
	for _, want := range []string{"hello from engine-a", `"prompt_tokens":7`, "[DONE]"} {
		if !strings.Contains(body, want) {
			t.Errorf("stream missing %q; got: %s", want, body)
		}
	}

	rows := e.waitForRows(t, 1)
	row := rows[0]
	// keyA2 is named "test": the row naming it (not "primary", alice's
	// first key) proves attribution followed the SELECTION.
	if row.KeyName != "test" {
		t.Errorf("usage row on key %q, want the selected key %q", row.KeyName, "test")
	}
	if row.Username != "alice" {
		t.Errorf("usage row user %q, want alice", row.Username)
	}
	if row.Endpoint != "chat" {
		t.Errorf("endpoint = %q, want chat", row.Endpoint)
	}
	if row.ModelRequ == nil || *row.ModelRequ != "m-alice" || row.Prompt != 7 || row.Completion != 3 {
		t.Errorf("row = %+v, want m-alice 7/3 tokens", row)
	}
	if !row.Streamed || row.Status != 200 {
		t.Errorf("row streamed=%v status=%d, want true/200", row.Streamed, row.Status)
	}
}

// ---- refusals: foreign/unknown key, revoked key, invisible model ---------

func TestChatForeignAndUnknownKeyRejected(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	for name, keyID := range map[string]int64{"foreign": e.keyM.ID, "unknown": 424242} {
		resp := e.chat(t, tok, map[string]any{
			"key_id":   keyID,
			"model":    "m-alice",
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
		})
		if resp.StatusCode != 400 {
			t.Fatalf("%s key: status = %d, want 400", name, resp.StatusCode)
		}
		if msg := errBody(t, resp); msg != "unknown or foreign key_id" {
			t.Errorf("%s key: message = %q, want the #44 filter text", name, msg)
		}
	}
	// Refusals meter nothing.
	if _, rows, _ := store.UsageDetail(context.Background(), e.db, &store.UsageFilter{AllUsers: true}, 1, 10); len(rows) != 0 {
		t.Errorf("refused requests wrote %d usage rows, want 0", len(rows))
	}
}

func TestChatRevokedKeyRejected(t *testing.T) {
	e := newChatEnv(t)
	if err := store.RevokeKey(e.db, e.keyA1.ID, e.alice.ID); err != nil {
		t.Fatal(err)
	}
	resp := e.chat(t, e.token(t, e.alice), map[string]any{
		"key_id":   e.keyA1.ID,
		"model":    "m-alice",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode < 400 || resp.StatusCode >= 500 {
		t.Fatalf("revoked key: status = %d, want 4xx", resp.StatusCode)
	}
}

func TestChatModelNotVisibleRejected(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	// Unknown name and an internal (non-public) name answer the SAME 404:
	// the endpoint never confirms that an internal model exists.
	for _, model := range []string{"no-such-model", "m-internal"} {
		resp := e.chat(t, tok, map[string]any{
			"key_id":   e.keyA1.ID,
			"model":    model,
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
		})
		if resp.StatusCode != 404 {
			t.Fatalf("model %q: status = %d, want 404", model, resp.StatusCode)
		}
		if msg := errBody(t, resp); !strings.Contains(msg, "not found") {
			t.Errorf("model %q: message = %q, want honest not-found", model, msg)
		}
	}
}

func TestChatRequestValidation(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	cases := []struct {
		name string
		body map[string]any
	}{
		{"no messages", map[string]any{"key_id": e.keyA1.ID, "model": "m-alice"}},
		{"empty messages", map[string]any{"key_id": e.keyA1.ID, "model": "m-alice", "messages": []string{}}},
		{"no key", map[string]any{"model": "m-alice", "messages": []map[string]string{{"role": "user", "content": "x"}}}},
		{"no model", map[string]any{"key_id": e.keyA1.ID, "messages": []map[string]string{{"role": "user", "content": "x"}}}},
	}
	for _, tc := range cases {
		resp := e.chat(t, tok, tc.body)
		if resp.StatusCode != 400 {
			t.Errorf("%s: status = %d, want 400", tc.name, resp.StatusCode)
			resp.Body.Close()
		} else {
			resp.Body.Close()
		}
	}
	// No session token at all: the Auth wrapper answers 401.
	resp := e.chat(t, "", map[string]any{"key_id": e.keyA1.ID, "model": "m-alice",
		"messages": []map[string]string{{"role": "user", "content": "x"}}})
	if resp.StatusCode != 401 {
		t.Errorf("anonymous: status = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
}

// ---- backend pin: routes to the pinned box, rejects bad pins -------------

func TestChatBackendPinRoutes(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	// The group g-ab pools engine-a and engine-b: without a pin either may
	// serve; with a pin the named box MUST serve (content marker proves it).
	for pin, backend := range map[int64]string{e.backendA.ID: "engine-a", e.backendB.ID: "engine-b"} {
		resp := e.chat(t, tok, map[string]any{
			"key_id":     e.keyA1.ID,
			"model":      "g-ab",
			"backend_id": pin,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		})
		if resp.StatusCode != 200 {
			t.Fatalf("pin %s: status = %d (%s)", backend, resp.StatusCode, errBody(t, resp))
		}
		// g-ab hides its membership, so the diagnostics headers carry the
		// GROUP name only (member boxes are internal wiring — see
		// TestChatDiagnosticsHeaderDisclosure). The content marker below is
		// what proves the pin actually routed.
		if got := resp.Header.Get("X-Relay-Backend"); got != "g-ab" {
			t.Errorf("pin %s: X-Relay-Backend = %q, want g-ab", backend, got)
		}
		body := readSSE(t, resp)
		if !strings.Contains(body, "hello from "+backend) {
			t.Errorf("pin %s: stream not served by the pinned box: %s", backend, body)
		}
	}
}

func TestChatBackendPinRejects(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	// engine-c serves m-c, not the group. As ADMIN the backend is visible
	// (admins see all), so the refusal is the honest "does not serve".
	resp := e.chat(t, e.token(t, e.root), map[string]any{
		"key_id": e.keyRoot.ID, "model": "g-ab", "backend_id": e.backendC.ID,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 400 || !strings.Contains(errBody(t, resp), "does not serve") {
		t.Fatalf("non-serving pin: status/body wrong")
	}
	// A foreign user's backend answers the anti-oracle shape (unknown and
	// foreign share one message).
	resp = e.chat(t, tok, map[string]any{
		"key_id": e.keyA1.ID, "model": "m-c", "backend_id": e.backendC.ID,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 400 || !strings.Contains(errBody(t, resp), "does not name one of your backends") {
		t.Fatalf("foreign pin: status/body wrong")
	}
	// A plain model pinned to a backend that is not its own → refused.
	resp = e.chat(t, tok, map[string]any{
		"key_id": e.keyA1.ID, "model": "m-alice", "backend_id": e.backendB.ID,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("wrong-backend plain model: status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
}

// ---- diagnostics header disclosure (#87 review round) ---------------------

// The X-Relay-* diagnostics headers must not reveal more than the user
// already sees: a hidden-membership pool keeps its member model and backend
// names internal wiring — the same discipline as the #31 attribution echo —
// while an expose_members pool (members are public catalog rows) may name
// the box and member that actually served.
func TestChatDiagnosticsHeaderDisclosure(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)

	// Hidden-membership group: both headers carry the GROUP name only.
	resp := e.chat(t, tok, map[string]any{
		"key_id": e.keyA1.ID, "model": "g-ab",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("hidden group: status = %d (%s)", resp.StatusCode, errBody(t, resp))
	}
	for _, h := range []string{"X-Relay-Backend", "X-Relay-Model"} {
		if got := resp.Header.Get(h); got != "g-ab" {
			t.Errorf("%s = %q, want g-ab (member names must not leak)", h, got)
		}
	}
	readSSE(t, resp)

	// expose_members pool: its members are public names, so the real
	// serving backend and member model ride the headers.
	gmP, err := store.CreateModel(e.db, e.backendB.ID, "up-gm-p", "gm-p")
	if err != nil {
		t.Fatal(err)
	}
	gp, err := store.CreateGroup(e.db, "g-pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.db, gp.ID, nil, ptr64(true),
		[]store.GroupMemberInput{{ModelID: gmP.ID, Position: 0}},
		store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	resp = e.chat(t, tok, map[string]any{
		"key_id": e.keyA1.ID, "model": "g-pool",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("expose pool: status = %d (%s)", resp.StatusCode, errBody(t, resp))
	}
	if got := resp.Header.Get("X-Relay-Backend"); got != "engine-b" {
		t.Errorf("expose pool: X-Relay-Backend = %q, want engine-b", got)
	}
	if got := resp.Header.Get("X-Relay-Model"); got != "gm-p" {
		t.Errorf("expose pool: X-Relay-Model = %q, want gm-p", got)
	}
	readSSE(t, resp)
	// Plain models keep the real names — pinned by
	// TestChatStreamAndAttributionOnSelectedKey (engine-a / m-alice).
}

// ---- price-pending members are not pin options ----------------------------

// A price-pending member cannot serve (the store's eligibility rule and the
// pipeline's candidate filter both exclude it), so it must not be offered as
// a pin option — and a forced pin to it must fail validation with the honest
// "does not serve" instead of a later confusing 503.
func TestChatPinListSkipsPricePendingMember(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	m1, err := store.CreateModel(e.db, e.backendA.ID, "up-pp1", "m-pp1")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(e.db, e.backendB.ID, "up-pp2", "m-pp2")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(e.db, "g-pp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.db, g.ID, nil, ptr64(true), []store.GroupMemberInput{
		{ModelID: m1.ID, Position: 0}, {ModelID: m2.ID, Position: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// Gate the second member's row the way the fed price gate does (#59):
	// price_pending=1 disables serving until the price is accepted.
	if _, err := e.db.Exec(`UPDATE models SET price_pending=1 WHERE id=?`, m2.ID); err != nil {
		t.Fatal(err)
	}

	// Pin options: only the serving member's box.
	resp := e.do(t, tok, http.MethodGet, "/api/chat/backends?model=g-pp", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("pin list: status = %d (%s)", resp.StatusCode, errBody(t, resp))
	}
	var v struct {
		Backends []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"backends"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(v.Backends) != 1 || v.Backends[0].Name != "engine-a" {
		got := make([]string, 0, len(v.Backends))
		for _, b := range v.Backends {
			got = append(got, b.Name)
		}
		t.Errorf("g-pp pins = %v, want [engine-a]", got)
	}

	// A forced pin to the gated box is refused at validation.
	resp = e.chat(t, tok, map[string]any{
		"key_id": e.keyA1.ID, "model": "g-pp", "backend_id": e.backendB.ID,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 400 || !strings.Contains(errBody(t, resp), "does not serve") {
		t.Fatalf("price-pending pin: status = %d, want 400 does-not-serve", resp.StatusCode)
	}
}

func TestChatBackendsPinList(t *testing.T) {
	e := newChatEnv(t)
	alice, root := e.token(t, e.alice), e.token(t, e.root)

	names := func(tok, model string) []string {
		resp := e.do(t, tok, http.MethodGet, "/api/chat/backends?model="+model, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("status = %d (%s)", resp.StatusCode, errBody(t, resp))
		}
		defer resp.Body.Close()
		var v struct {
			Backends []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"backends"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, b := range v.Backends {
			out = append(out, b.Name)
		}
		return out
	}
	// Alice's group: both member backends are hers → both listed.
	got := strings.Join(names(alice, "g-ab"), ",")
	if got != "engine-a,engine-b" {
		t.Errorf("alice g-ab pins = %q, want engine-a,engine-b", got)
	}
	// Mallory's model: its only backend is not visible to alice → empty.
	if got := names(alice, "m-c"); len(got) != 0 {
		t.Errorf("alice m-c pins = %q, want empty", got)
	}
	// The admin sees every serving backend.
	if got := strings.Join(names(root, "m-c"), ","); got != "engine-c" {
		t.Errorf("admin m-c pins = %q, want engine-c", got)
	}
	// Unknown model → honest 404.
	resp := e.do(t, alice, http.MethodGet, "/api/chat/backends?model=nope", nil)
	if resp.StatusCode != 404 {
		t.Errorf("unknown model: status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
}

// ---- CHAT_PAGE kill switch ------------------------------------------------

func TestChatPageOffErasesSurface(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	// On: the flag rides /api/info and the endpoints work.
	resp := e.do(t, tok, http.MethodGet, "/api/info", nil)
	var info map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if info["chat_page"] != true {
		t.Fatalf("chat_page flag = %v, want true when on", info["chat_page"])
	}
	// Off: both endpoints answer the plain 404 of a route that never
	// existed, and the flag drops out of /api/info.
	e.s.ChatPage = false
	for _, r := range []struct{ method, path string }{
		{http.MethodPost, "/api/chat/completions"},
		{http.MethodGet, "/api/chat/backends?model=m-a"},
	} {
		resp := e.do(t, tok, r.method, r.path, map[string]any{})
		if resp.StatusCode != 404 {
			t.Errorf("%s %s: status = %d, want 404 when off", r.method, r.path, resp.StatusCode)
		}
		resp.Body.Close()
	}
	resp = e.do(t, tok, http.MethodGet, "/api/info", nil)
	info = map[string]any{}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, present := info["chat_page"]; present {
		t.Errorf("chat_page present in /api/info while CHAT_PAGE off")
	}
}

// ---- fed marker on the user-facing catalog --------------------------------

func TestChatCatalogMarksFedModels(t *testing.T) {
	e := newChatEnv(t)
	resp := e.do(t, e.token(t, e.alice), http.MethodGet, "/api/models", nil)
	defer resp.Body.Close()
	var v struct {
		Models []struct {
			Name string `json:"name"`
			Fed  bool   `json:"fed"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"m-alice": false, "m-c": false, "m-fed": true, "g-ab": false}
	got := map[string]bool{}
	for _, m := range v.Models {
		if _, tracked := want[m.Name]; tracked {
			got[m.Name] = m.Fed
		}
	}
	for name, expectFed := range want {
		if got[name] != expectFed {
			t.Errorf("model %s fed = %v, want %v", name, got[name], expectFed)
		}
	}
}

// The fed marker must not disclose hidden membership: a group's federated
// member is an internal-visibility row (membership forces members internal),
// so marking the GROUP fed:true would tell every dashboard user that the pool
// contains a federation member — internal wiring. Only public members may
// carry the marker; an expose_members pool (members stay public) still does.
func TestChatFedMarkerIgnoresInternalMembers(t *testing.T) {
	e := newChatEnv(t)
	// g-hm: hidden-membership pool — a local member plus a federated member
	// (both forced internal by membership). Must NOT be marked fed.
	loc, err := store.CreateModel(e.db, e.backendA.ID, "up-hm1", "m-hm1")
	if err != nil {
		t.Fatal(err)
	}
	fed, err := store.CreateModel(e.db, e.backendFed.ID, "up-hm2", "m-hm2")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(e.db, "g-hm")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.db, g.ID, nil, ptr64(true), []store.GroupMemberInput{
		{ModelID: loc.ID, Position: 0}, {ModelID: fed.ID, Position: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// g-hm-pool: expose_members pool with a public federated member → fed
	// true (the member row itself is public and listed beside the pool).
	loc2, err := store.CreateModel(e.db, e.backendA.ID, "up-hp1", "m-hp1")
	if err != nil {
		t.Fatal(err)
	}
	fed2, err := store.CreateModel(e.db, e.backendFed.ID, "up-hp2", "m-hp2")
	if err != nil {
		t.Fatal(err)
	}
	gp, err := store.CreateGroup(e.db, "g-hm-pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(e.db, gp.ID, nil, ptr64(true),
		[]store.GroupMemberInput{
			{ModelID: loc2.ID, Position: 0}, {ModelID: fed2.ID, Position: 1},
		}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}

	resp := e.do(t, e.token(t, e.alice), http.MethodGet, "/api/models", nil)
	defer resp.Body.Close()
	var v struct {
		Models []struct {
			Name string `json:"name"`
			Fed  bool   `json:"fed"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range v.Models {
		got[m.Name] = m.Fed
	}
	// Hidden pool: present in the catalog (it serves) but never marked fed,
	// and its internal members are not listed as rows at all.
	if _, present := got["g-hm"]; !present {
		t.Fatal("g-hm missing from the catalog")
	}
	if got["g-hm"] {
		t.Error("g-hm fed = true: hidden membership's federated member leaked")
	}
	if _, listed := got["m-hm2"]; listed {
		t.Error("internal member m-hm2 listed in the public catalog")
	}
	// Expose pool: marked fed, and its public federated member row too.
	if !got["g-hm-pool"] {
		t.Error("g-hm-pool fed = false, want true (public federated member)")
	}
	if !got["m-hp2"] {
		t.Error("m-hp2 fed = false, want true (public materialized row)")
	}
}

// ---- stable chat session (night scan): group affinity + KV reuse ---------

// chatSessions reads the chat usage rows' session ids in insertion order.
func chatSessions(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT COALESCE(session_id,'') FROM usage_log
		WHERE endpoint='chat' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The chat page resends the whole conversation every turn, so every turn must
// carry ONE stable session id per (key, model): a flipping id breaks group
// member affinity turn to turn and kills upstream KV-cache reuse. The id is
// stable per (key, model) — even across conversations and seed changes — and
// differs when either half changes.
func TestChatSessionStablePerKeyModel(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	send := func(keyID int64, model string, msgs ...string) {
		t.Helper()
		var wire []map[string]string
		for i, m := range msgs {
			role := "user"
			if i%2 == 1 {
				role = "assistant"
			}
			wire = append(wire, map[string]string{"role": role, "content": m})
		}
		resp := e.chat(t, tok, map[string]any{
			"key_id": keyID, "model": model, "messages": wire,
		})
		if resp.StatusCode != 200 {
			t.Fatalf("chat %s: status = %d, want 200 (%s)", model, resp.StatusCode, errBody(t, resp))
		}
		readSSE(t, resp)
	}
	// Two turns of ONE conversation (full context resent), then a NEW
	// conversation with a different seed on the same key+model: all three
	// carry the same session id.
	send(e.keyA1.ID, "m-alice", "hi")
	send(e.keyA1.ID, "m-alice", "hi", "hello from engine-a", "again")
	send(e.keyA1.ID, "m-alice", "totally different seed")
	// Different model (same key) and different key (same model): each gets
	// its own session.
	send(e.keyA1.ID, "m-c", "hi")
	tokM := e.token(t, e.mallory)
	resp := e.do(t, tokM, http.MethodPost, "/api/chat/completions", map[string]any{
		"key_id":   e.keyM.ID,
		"model":    "m-alice",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("mallory chat: status = %d, want 200 (%s)", resp.StatusCode, errBody(t, resp))
	}
	readSSE(t, resp)

	e.waitForRows(t, 5)
	s := chatSessions(t, e.db)
	if len(s) != 5 {
		t.Fatalf("chat usage rows = %d, want 5", len(s))
	}
	for i, v := range s {
		if v == "" {
			t.Fatalf("row %d has no session id; chat traffic must always carry one", i)
		}
	}
	if s[0] != s[1] || s[1] != s[2] {
		t.Errorf("session churns within one (key, model): %q / %q / %q, want all equal", s[0], s[1], s[2])
	}
	if s[3] == s[0] {
		t.Errorf("different model shares the session %q, want a distinct one", s[3])
	}
	if s[4] == s[0] {
		t.Errorf("different key shares the session %q, want a distinct one", s[4])
	}
}

// ---- pin eligibility on the plain-model path (night scan) ----------------

// A disabled backend must never be a pin option for a plain model, and a
// forced pin to it answers the honest 400 at validation — never a dispatch
// that dies downstream. Two backends share the model name so the name stays
// visible (the live row wins resolution) while the dead one is rejected.
func TestChatPlainPinDisabledBackendRejected(t *testing.T) {
	e := newChatEnv(t)
	tok := e.token(t, e.alice)
	live, err := store.CreateBackendWithOwner(e.db, "engine-live", "http://live.invalid", "", &e.alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	dead, err := store.CreateBackendWithOwner(e.db, "engine-dead", "http://dead.invalid", "", &e.alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []*store.Backend{live, dead} {
		if _, err := store.CreateModel(e.db, b.ID, "up-dup", "m-dup"); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetBackendEnabled(e.db, dead.ID, false); err != nil {
		t.Fatal(err)
	}

	// Pin options: the live backend only — the disabled one is not serving.
	resp := e.do(t, tok, http.MethodGet, "/api/chat/backends?model=m-dup", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("pin list status = %d, want 200 (%s)", resp.StatusCode, errBody(t, resp))
	}
	var pinList struct {
		Backends []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"backends"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pinList); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(pinList.Backends) != 1 || pinList.Backends[0].ID != live.ID {
		t.Errorf("pin options = %+v, want only engine-live", pinList.Backends)
	}

	// Forced pin to the disabled backend: honest 400 at validation.
	resp = e.chat(t, tok, map[string]any{
		"key_id":     e.keyA1.ID,
		"model":      "m-dup",
		"backend_id": dead.ID,
		"messages":   []map[string]string{{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("forced dead pin: status = %d, want 400 (%s)", resp.StatusCode, errBody(t, resp))
	}
	if msg := errBody(t, resp); !strings.Contains(msg, "does not serve") {
		t.Errorf("dead pin message = %q, want the honest does-not-serve refusal", msg)
	}

	// And when the ONLY backend for the name is disabled, the model is not
	// visible at all: the pin list answers 404 like the catalog does.
	if err := store.SetBackendEnabled(e.db, live.ID, false); err != nil {
		t.Fatal(err)
	}
	resp = e.do(t, tok, http.MethodGet, "/api/chat/backends?model=m-dup", nil)
	if resp.StatusCode != 404 {
		t.Errorf("all-dead pin list status = %d, want 404", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}
