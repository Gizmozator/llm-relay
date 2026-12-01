// chatidentity hardening (night scan): the pin helper honors the documented
// 0 = no-pin sentinel (unrestricted, not an empty candidate list), and the
// exported ServeDashboardChat entry nil-guards its identity arguments
// instead of panicking deep in the pipeline.
package proxy

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func TestPinMembersNoPinSentinel(t *testing.T) {
	b1 := &store.Backend{ID: 1, Enabled: true}
	b2 := &store.Backend{ID: 2, Enabled: true}
	m := &store.Model{Enabled: true}
	members := []store.GroupMember{
		{Model: m, Backend: b1}, {Model: m, Backend: b2},
	}
	// pin 0 = no pin: unrestricted, the members come back unchanged — NOT
	// an empty list (which would silently mean "nothing may serve").
	if got := pinMembersToBackend(members, 0); len(got) != len(members) {
		t.Errorf("no-pin sentinel kept %d members, want %d (unrestricted)", len(got), len(members))
	}
	// A real pin still filters.
	if got := pinMembersToBackend(members, 1); len(got) != 1 || got[0].Backend.ID != 1 {
		t.Errorf("pin 1 kept %+v, want the one backend-1 member", got)
	}
	// An unknown pin filters everything out (the backstop turns that into 400).
	if got := pinMembersToBackend(members, 99); len(got) != 0 {
		t.Errorf("unknown pin kept %d members, want 0", len(got))
	}
}

func TestServeDashboardChatNilIdentity(t *testing.T) {
	h := &Handler{}
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	for name, args := range map[string][2]any{
		"nil key":  {nil, &store.User{ID: 1}},
		"nil user": {&store.APIKey{ID: 1}, nil},
	} {
		buf.Reset()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		a := args
		key, _ := a[0].(*store.APIKey)
		user, _ := a[1].(*store.User)
		h.ServeDashboardChat(rec, req, key, user, 0, body)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500 (nil identity answered honestly, no panic)", name, rec.Code)
		}
		// The 500 alone would be invisible in the log — a wiring bug must
		// name itself there (which half was nil is enough to find the site).
		if !strings.Contains(buf.String(), "ServeDashboardChat called with nil identity half") {
			t.Errorf("%s: nil-identity call logged nothing: %q", name, buf.String())
		}
	}
}
