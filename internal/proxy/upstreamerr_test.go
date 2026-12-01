// Chat upstream-error clarity (#101): when every candidate of the failover
// walk fails to dial, the dashboard chat answer carries the per-attempt
// failure class — and the backend names only where the requester could
// already see them (plain model / expose_members pool). Ordinary /v1 traffic
// keeps the exact generic phrase (#31 disclosure discipline).
package proxy_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// deadBackend registers a backend whose port is closed: every dial to it
// fails with connection refused.
func deadBackend(t *testing.T, gh *groupHarness, name string) *store.Backend {
	t.Helper()
	dead := httptest.NewServer(memberEngine(name))
	url := dead.URL
	dead.Close()
	b, err := store.CreateBackend(gh.db, name, url, "")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// chatIdentity creates a fresh (user, key) pair for ServeDashboardChat.
func chatIdentity(t *testing.T, gh *groupHarness, name string) (*store.APIKey, *store.User) {
	t.Helper()
	hash, _ := auth.HashPassword("x")
	user, err := store.CreateUser(gh.db, name, "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	_, kh, prefix, _ := auth.GenerateAPIKey()
	key, err := store.CreateKey(gh.db, user.ID, "k", kh, prefix)
	if err != nil {
		t.Fatal(err)
	}
	return key, user
}

// chatDispatch runs one dashboard chat request through the pipeline and
// returns the recorder.
func chatDispatch(t *testing.T, gh *groupHarness, model string) *httptest.ResponseRecorder {
	t.Helper()
	key, user := chatIdentity(t, gh, "chatter-"+model)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	gh.ph.ServeDashboardChat(rec, req, key, user, 0,
		[]byte(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
	return rec
}

// errMessage decodes the {"error":{"message":...}} envelope (the shape is
// pinned unchanged by #101).
func errMessage(t *testing.T, body string) string {
	t.Helper()
	var j struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &j); err != nil {
		t.Fatalf("error body is not the error envelope: %q", body)
	}
	if j.Error.Type != "api_error" {
		t.Errorf("error type = %q, want api_error (shape unchanged)", j.Error.Type)
	}
	return j.Error.Message
}

// A chat request against a plain model on a dead backend gets the enriched
// message: the backend the requester already sees (X-Relay-Backend echoes it
// on every success) plus the failure class and the engine hint.
func TestChatUpstreamErrorNamesBackendAndClass(t *testing.T) {
	gh := newGroupHarness(t)
	b := deadBackend(t, gh, "halogen")
	if _, err := store.CreateModel(gh.db, b.ID, "up-m", "plain-m"); err != nil {
		t.Fatal(err)
	}
	rec := chatDispatch(t, gh, "plain-m")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}
	want := "upstream unavailable — halogen: connection refused (is the engine running?)"
	if msg := errMessage(t, rec.Body.String()); msg != want {
		t.Errorf("chat 502 message = %q, want %q", msg, want)
	}
	// The usage-row status text stays the stable phrase (the row records
	// the event; the response carries the channel-appropriate detail).
	if _, requested := gh.usageRow(t, 1); requested != "plain-m" {
		t.Fatalf("usage row requested = %q, want plain-m", requested)
	}
	var errText string
	if err := gh.db.QueryRow(`SELECT error FROM usage_log ORDER BY id DESC LIMIT 1`).Scan(&errText); err != nil {
		t.Fatal(err)
	}
	if errText != "upstream request failed" {
		t.Errorf("usage-row error text = %q, want the stable phrase", errText)
	}
}

// The same failure on ordinary /v1 traffic must answer the exact old
// generic phrase — no backend name, no class (#31).
func TestOrdinaryUpstreamErrorKeepsGenericPhrase(t *testing.T) {
	gh := newGroupHarness(t)
	b := deadBackend(t, gh, "halogen")
	if _, err := store.CreateModel(gh.db, b.ID, "up-m", "plain-m"); err != nil {
		t.Fatal(err)
	}
	st, body := gh.chat(t, "plain-m", "s-1")
	if st != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (%s)", st, body)
	}
	if msg := errMessage(t, body); msg != "upstream unavailable" {
		t.Errorf("ordinary 502 message = %q, want the exact generic phrase", msg)
	}
	if strings.Contains(body, "halogen") || strings.Contains(body, "refused") {
		t.Errorf("ordinary 502 leaked internals: %s", body)
	}
}

// A hidden-membership pool that fails on every member names the classes but
// never the members: the requester learns why the pool is down, not who is
// inside it.
func TestChatUpstreamErrorHiddenPoolStaysClassOnly(t *testing.T) {
	gh := newGroupHarness(t)
	mA, upA := gh.addMember(t, "node-a", "m-a")
	mB, upB := gh.addMember(t, "node-b", "m-b")
	gh.makeGroup(t, "pool", []store.GroupMemberInput{{ModelID: mA.ID}, {ModelID: mB.ID}})
	// Warm the health cache while both answer, so the outage below stays
	// invisible to selection and the walk really dials both members.
	if st, body := gh.chat(t, "pool", "warm"); st != 200 {
		t.Fatalf("warm-up = %d (%s), want 200", st, body)
	}
	upA.Close()
	upB.Close()

	rec := chatDispatch(t, gh, "pool")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}
	msg := errMessage(t, rec.Body.String())
	if !strings.Contains(msg, "tried 2 candidates") || !strings.Contains(msg, "connection refused") {
		t.Errorf("hidden-pool 502 = %q, want the class-only two-backend shape", msg)
	}
	for _, leak := range []string{"node-a", "node-b", "m-a", "m-b"} {
		if strings.Contains(msg, leak) {
			t.Errorf("hidden-pool 502 leaked %q: %q", leak, msg)
		}
	}
}

// An expose_members pool has no hidden membership to protect: the answer
// names each member's backend with its class.
func TestChatUpstreamErrorExposedPoolNamesMembers(t *testing.T) {
	gh := newGroupHarness(t)
	mA, upA := gh.addMember(t, "node-a", "m-a")
	mB, upB := gh.addMember(t, "node-b", "m-b")
	g, err := store.CreateGroup(gh.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateGroup(gh.db, g.ID, nil, ptrTrue(),
		[]store.GroupMemberInput{{ModelID: mA.ID}, {ModelID: mB.ID}},
		store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}
	if st, body := gh.chat(t, "pool", "warm"); st != 200 {
		t.Fatalf("warm-up = %d (%s), want 200", st, body)
	}
	upA.Close()
	upB.Close()

	rec := chatDispatch(t, gh, "pool")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}
	msg := errMessage(t, rec.Body.String())
	for _, want := range []string{"node-a: connection refused", "node-b: connection refused"} {
		if !strings.Contains(msg, want) {
			t.Errorf("exposed-pool 502 = %q, want it to contain %q", msg, want)
		}
	}
}
