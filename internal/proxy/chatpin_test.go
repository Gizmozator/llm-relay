// Chat pin backstop (night scan): ResolveTarget hands out the FULL group
// membership (disabled / price-gated members included), so the proxy-side
// pin filter must re-apply the store eligibility predicate — a pin naming a
// backend whose only member cannot serve fails the honest 400 at the
// backstop, not a "no available member" 503 after every candidate was
// excluded downstream.
package proxy_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

func TestChatPinBackstopRequiresEligibleMember(t *testing.T) {
	gh := newGroupHarness(t)
	m1, _ := gh.addMember(t, "eng-a", "pin-a")
	m2, _ := gh.addMember(t, "eng-b", "pin-b")
	gh.makeGroup(t, "pin-g", []store.GroupMemberInput{
		{ModelID: m1.ID, Position: 0}, {ModelID: m2.ID, Position: 1},
	})
	// The stale-pin shape: eng-b's member row went disabled after the chat
	// layer validated the pin.
	if _, err := store.UpdateModel(gh.db, m2.ID, nil, ptrFalse(), [4]*int64{}); err != nil {
		t.Fatal(err)
	}

	hash, _ := auth.HashPassword("x")
	user, err := store.CreateUser(gh.db, "pinner", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	_, kh, prefix, _ := auth.GenerateAPIKey()
	key, err := store.CreateKey(gh.db, user.ID, "pk", kh, prefix)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"model":"pin-g","messages":[{"role":"user","content":"hi"}]}`)

	// Pin the dead member's backend: the backstop must answer 400 (the pin
	// names nothing that serves), NOT route on and 503.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	gh.ph.ServeDashboardChat(rec, req, key, user, m2.BackendID, body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("dead-member pin = %d %q, want 400 (honest pin refusal, not a downstream 503)",
			rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "does not serve") {
		t.Errorf("pin refusal body = %q, want the does-not-serve text", rec.Body.String())
	}

	// The live member's backend still pins and serves.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	gh.ph.ServeDashboardChat(rec, req, key, user, m1.BackendID, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("live-member pin = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if stamp(rec.Body.String()) != "eng-a" {
		t.Errorf("served by %q, want eng-a", stamp(rec.Body.String()))
	}
}
