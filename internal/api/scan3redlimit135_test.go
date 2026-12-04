// Scan-3 misc fix (#135): the red-limit audit precision.
package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// [fedredlimit.go:69] Regression pin: the audit detail must record the
// limit at full stored precision (123456.78, not a rounded echo). The
// explicit FormatFloat matches Go's %g output today — this test pins the
// representation so a future format change cannot silently round the
// append-only trail.
func TestRedLimitAuditFullPrecision(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	resp := e.do(t, "PUT", "/api/admin/federation/redlimit",
		`{"limit":123456.78,"unit":"eur","window":"30d"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("redlimit put = %d", resp.StatusCode)
	}
	resp = e.do(t, "GET", "/api/admin/audit?category=federation", "", tok)
	body := bodyString(t, resp)
	if !strings.Contains(body, "limit=123456.78") {
		t.Fatalf("audit trail = %s, want limit=123456.78", body)
	}
}
