// Scan-3 hardening round, edge listener (ticket #138): the Req frame must
// carry the ESCAPED path, or a LAN client can smuggle URL structure into
// the relay's request rebuild.
package remote_test

import (
	"io"
	"strings"
	"testing"
)

// A client asking for /v1/models%23x literally targets the single path
// segment "models#x" — but r.URL.Path is percent-DECODED, so the old frame
// carried "/v1/models#x" and the relay's rebuild ("http://edge" + Path +
// "?" + Query) let url.Parse swallow the injected "#" as a FRAGMENT: the
// request arrived as GET /v1/models — the real model list (200) — a path
// the client never sent. With the escaped path on the wire (scan-3 #138)
// the relay's mux sees the literal target and answers 404.
func TestEdgeFrameCarriesEscapedPath(t *testing.T) {
	env := newEdgeEnv(t)
	resp := edgeDo(t, env.edgeURL+"/v1/models%23x", "GET", "", env.key)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 || strings.Contains(string(body), "pub-model") {
		t.Fatalf("decoded-path smuggling: /v1/models%%23x answered %d (%s), want 404 — the frame must carry the escaped path, not let an injected '#' become a fragment on /v1/models",
			resp.StatusCode, body)
	}
	// The honest path still works (the fix must not break normal traffic).
	resp = edgeDo(t, env.edgeURL+"/v1/models", "GET", "", env.key)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "pub-model") {
		t.Fatalf("plain /v1/models: %d %s", resp.StatusCode, body)
	}
}
