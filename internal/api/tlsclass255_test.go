// #255 message-hygiene cluster, C.261: AdminGenerateTLS mapped EVERY
// tlscert.Generate error to 400 with the raw text echoed. Adjudicated
// against live code: every REACHABLE error today is caller-input shaped
// (splitHosts: malformed host, zero hosts, over MaxHosts) and 400 is honest
// for those — the internal faults (crypto/rand, x509 build/marshal) cannot
// fire on Linux (#236's documented law), so the leak/conflation class is
// LATENT, not active. The fix makes the classification structural instead
// of coincidental: a sentinel marks input-shaped rejections, everything
// else logs and answers a sanitized 500.
//
// The wire legs below are green pre-fix BY DESIGN (the reachable behaviour
// must not move — same status, same validation detail); the shape legs are
// the RED, and the sentinel-identity unit rides with the fix commit (the
// symbol does not exist pre-fix — the #229 forced-inversion pattern,
// disclosed in report-255.md).
package api_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestTLSGenerateInputRejectionStays400(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	tok := login(t, e)
	for _, body := range []string{
		`{"hosts":["not a valid name!"]}`,
		`{"hosts":[]}`,
	} {
		resp := e.do(t, "POST", "/api/admin/tls", body, tok)
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("input-shaped fault %s: status %d, want 400", body, resp.StatusCode)
			continue
		}
		if msg := errMsgOf(out); !strings.Contains(msg, "tlscert:") {
			t.Errorf("input-shaped fault %s: message %q should carry the validation detail", body, msg)
		}
	}
}

func TestTLSClassifiesGenerationFaults(t *testing.T) {
	apiSrc, err := os.ReadFile("tls.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(apiSrc)
	if !strings.Contains(s, "tlscert.ErrBadInput") {
		t.Error("AdminGenerateTLS must classify input-shaped rejections via the tlscert sentinel (#255)")
	}
	if !strings.Contains(s, "log.Printf") {
		t.Error("the non-input generation-fault arm must log before answering (#255)")
	}
	certSrc, err := os.ReadFile("../tlscert/tlscert.go")
	if err != nil {
		t.Fatal(err)
	}
	// Sentinel definition + the three splitHosts rejections wrapped with it.
	if n := strings.Count(string(certSrc), "ErrBadInput"); n < 4 {
		t.Errorf("tlscert.go references ErrBadInput %d times — sentinel + three wrapped rejections expected (#255)", n)
	}
}
