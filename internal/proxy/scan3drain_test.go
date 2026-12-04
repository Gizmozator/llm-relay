// Scan-3 (#137) pin: the drain gate judges the CONVERSATION for dashboard
// chat, not the stable per-(key, model) affinity id.
package proxy_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// Dashboard chat carries a session STABLE per (key, model) for KV-cache
// affinity — the drain gate must not read that id: the first turn marks it,
// and every later NEW conversation from the same key would look like a
// running session and keep being admitted to a retiring backend.
func TestDrainGateChatConversationScoped(t *testing.T) {
	h := newHarness(t, agentUpstream())
	hash, _ := auth.HashPassword("x")
	user, err := store.CreateUser(h.db, "chatter", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	_, kh, prefix, _ := auth.GenerateAPIKey()
	key, err := store.CreateKey(h.db, user.ID, "ck", kh, prefix)
	if err != nil {
		t.Fatal(err)
	}
	chat := func(firstTurn string) int {
		seed, _ := json.Marshal(firstTurn)
		body := []byte(`{"model":"pub-model","messages":[{"role":"user","content":` +
			string(seed) + `}]}`)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		h.ph.ServeDashboardChat(rec, req, key, user, 0, body)
		return rec.Code
	}

	if got := chat("conversation A seed"); got != 200 {
		t.Fatalf("warm-up chat = %d, want 200", got)
	}
	setDraining(t, h, true)

	// Conversation A's second turn (the page resends the whole context, so
	// the first user message — the seed — is unchanged): known, may finish.
	if got := chat("conversation A seed"); got != 200 {
		t.Errorf("ongoing conversation on draining backend = %d, want 200", got)
	}
	// A BRAND-NEW conversation on the same key+model: must be refused.
	// Pre-fix this returned 200: the stable chatSession id had been marked
	// by A's first turn, so the gate saw a "running session".
	if got := chat("brand new conversation B"); got != http.StatusServiceUnavailable {
		t.Errorf("new conversation on draining backend = %d, want 503", got)
	}
}
