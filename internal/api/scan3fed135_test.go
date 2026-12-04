// Scan-3 federation fixes (#135): the self-service peer name gained the
// same bound every other federation name carries — store.CreatePeer inserts
// verbatim, so uncapped a caller parks a ~1 MiB name in the row, the audit
// detail and every list response.
package api_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestCreatePeerNameBound(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	// The bound is in RUNES (store.FedNameMaxLen = 64): 65 two-byte runes
	// are well under any byte cap but must still 400.
	resp := e.do(t, "POST", "/api/peers", `{"name":"`+strings.Repeat("é", 65)+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("65-rune peer name = %d, want 400", resp.StatusCode)
	}
	resp = e.do(t, "POST", "/api/peers", `{"name":"`+strings.Repeat("y", 64)+`"}`, tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("64-rune peer name = %d, want 201", resp.StatusCode)
	}
}
