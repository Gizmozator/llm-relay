// Scan-3 (#137) pins: MCP input gates (structured ids, protocol-version
// header, empty model filter) and the agent-guide URL shape check.
package proxy_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// JSON-RPC ids are string/number only; a structured id must be refused with
// -32600 and a null id, never echoed back verbatim.
func TestMCPRejectsStructuredID(t *testing.T) {
	h := newHarness(t, agentUpstream())
	for _, id := range []string{`{"obj":1}`, `[1,2]`, `true`} {
		st, out := mcpCall(t, h, `{"jsonrpc":"2.0","id":`+id+`,"method":"ping"}`, "")
		if st != 200 {
			t.Fatalf("status = %d, want 200 JSON-RPC error", st)
		}
		errObj, ok := out["error"].(map[string]any)
		if !ok {
			t.Fatalf("structured id %s must produce an error response, got %v", id, out)
		}
		if code, _ := errObj["code"].(float64); code != -32600 {
			t.Errorf("error code = %v, want -32600", errObj["code"])
		}
		if out["id"] != nil {
			t.Errorf("id = %v, want null (never echo attacker structure)", out["id"])
		}
	}
	// String and number ids still work.
	if _, out := mcpCall(t, h, `{"jsonrpc":"2.0","id":"abc","method":"ping"}`, ""); out["id"] != "abc" {
		t.Errorf("string id roundtrip = %v", out["id"])
	}
}

// A present-but-unsupported MCP-Protocol-Version header must be refused with
// HTTP 400 (spec: do not process); absent stays tolerated (older revisions
// never sent it), and a supported one passes.
func TestMCPProtocolVersionGate(t *testing.T) {
	h := newHarness(t, agentUpstream())
	call := func(version string) (int, []byte) {
		req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Authorization", "Bearer "+h.key)
		if version != "" {
			req.Header.Set("MCP-Protocol-Version", version)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}
	if st, body := call("2099-01-01"); st != http.StatusBadRequest {
		t.Errorf("unknown version status = %d (%s), want 400", st, body)
	}
	if st, _ := call("2025-06-18"); st != http.StatusOK {
		t.Errorf("supported version status = %d, want 200", st)
	}
	if st, _ := call(""); st != http.StatusOK {
		t.Errorf("absent version status = %d, want 200 (legacy tolerance)", st)
	}
}

// An explicit empty model filter is a caller bug (unset variable), not
// "show everything": it must be refused like an unknown argument instead
// of silently returning the full fleet.
func TestMCPEmptyModelFilter(t *testing.T) {
	h := newHarness(t, agentUpstream())
	_, out := mcpCall(t, h, `{"jsonrpc":"2.0","id":3,"method":"tools/call",
		"params":{"name":"check_utilization","arguments":{"model":""}}}`, "")
	errObj, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("empty model filter must be refused, got %v", out)
	}
	if code, _ := errObj["code"].(float64); code != -32602 {
		t.Errorf("error code = %v, want -32602", errObj["code"])
	}
}

// The guide must never instruct an agent to POST a key to a malformed or
// scheme-less (cleartext-by-curl-default) host: anything that is not a
// clean absolute http(s) URL degrades to the placeholder path.
func TestAgentGuideMalformedURLsDegrade(t *testing.T) {
	for _, bad := range []string{"relay.example.fi", "https://ok.example `injected`"} {
		h := newHarness(t, agentUpstream())
		h.ph.RelayURL = bad
		h.ph.DashboardURL = "dash.example"
		resp := agentGet(t, h.server.URL+"/v1/agent-guide", "")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		md := string(body)
		if !strings.Contains(md, "{{RELAY_URL}}") {
			t.Errorf("RelayURL %q must keep the placeholder, got guide:\n%s", bad, md)
		}
		if strings.Contains(md, "dash.example") {
			t.Errorf("malformed DashboardURL must drop the parenthetical")
		}
	}
	// A clean value still substitutes (and trailing slash normalizes).
	h := newHarness(t, agentUpstream())
	h.ph.RelayURL = "https://relay.example/"
	h.ph.DashboardURL = "https://dash.example"
	resp := agentGet(t, h.server.URL+"/v1/agent-guide", "")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "https://relay.example/v1/utilization") {
		t.Error("clean relay URL must substitute")
	}
}
