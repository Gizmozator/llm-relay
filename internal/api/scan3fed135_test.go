// Scan-3 federation fixes (#135): the self-service peer name gained the
// same bound every other federation name carries — store.CreatePeer inserts
// verbatim, so uncapped a caller parks a ~1 MiB name in the row, the audit
// detail and every list response. And the perf page's max_inflight must be
// the EFFECTIVE cap (RELAY_PEER_MAX_INFLIGHT override), not the constant.
package api_test

import (
	"io"
	"log"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/fed"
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

// [fedperf.go:138] max_inflight was the compile-time fed.MaxInflight (16)
// even when RELAY_PEER_MAX_INFLIGHT raised the effective per-channel cap —
// the page whose whole purpose is "how much routing capacity is free" drew
// the ceiling at half its real headroom. It now reports the resolved cap.
func TestFedPerfReportsEffectiveInflightCap(t *testing.T) {
	e := newTestEnv(t, nil)
	tok := login(t, e)
	if resp := e.do(t, "PUT", "/api/admin/federation", `{"role":"hub","fed_name":"Test Federation"}`, tok); resp.StatusCode != 200 {
		t.Fatalf("hub PUT: %s", bodyString(t, resp))
	} else {
		resp.Body.Close()
	}
	mgr := fed.NewManager(e.db, &fed.Options{Log: log.New(io.Discard, "", 0), PeerInflight: 32})
	t.Cleanup(mgr.Close)
	if err := mgr.Reload(); err != nil { // pick up the stored hub role
		t.Fatal(err)
	}
	e.api.Fed = mgr
	var out struct {
		Role        string `json:"role"`
		MaxInflight int    `json:"max_inflight"`
	}
	if code := getJSON(t, e, "/api/admin/federation/perf?days=1", tok, &out); code != 200 {
		t.Fatalf("hub perf = %d", code)
	}
	if out.Role != "hub" || out.MaxInflight != 32 {
		t.Fatalf("perf head = %+v, want hub/32", out)
	}
}
