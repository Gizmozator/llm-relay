// Scan-3 misc fix (#135): the invite expiry margin.
package api_test

import (
	"net/http"
	"testing"
	"time"
)

// [invites.go:76] The expiry margin was smaller than the comment claimed:
// the compare ran on the TRUNCATED clock, so a code one second ahead of the
// truncated second passed even when the wall clock was already ~0.99 s into
// it — and the store stamps its own now() at INSERT, so the row can be born
// expired. Require a real second of margin over the untruncated clock.
func TestInviteExpiryRealMargin(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	exp := time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano)
	resp := e.do(t, "POST", "/api/admin/invites", `{"label":"tight","expires_at":"`+exp+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invite expiring in ~1s = %d, want 400", resp.StatusCode)
	}
	exp = time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	resp = e.do(t, "POST", "/api/admin/invites", `{"label":"fine","expires_at":"`+exp+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("invite with a real expiry = %d, want 201", resp.StatusCode)
	}
}
