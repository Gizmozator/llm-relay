// #84 (ocr round): the federation serve and transit panic paths must not
// leak the panic value across the tunnel to the peer — a generic
// "internal error" on the wire, the full value (with stack) in the local
// log. The served-request path is pinned end-to-end; the two transit sites
// get a source pin (a two-peer transit rig is heavy for a one-line change).
package fed_test

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"llm-relay/internal/fed"
)

func TestFedServedPanicLeaksNothing(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	_, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	const marker = "PANIC-MARKER /srv/llm-relay/secrets: postgres://user:pw@db/prod"
	hub.srv.Config.Handler.(*http.ServeMux).HandleFunc("POST /v1/boom",
		func(w http.ResponseWriter, r *http.Request) { panic(marker) })

	ws := rawSpoke(t, hub.srv.URL, tok, hub.client)
	status, text := rawReq(t, ws, &fed.Req{T: fed.TReq, ID: "boom-1", Method: "POST",
		Path: "/v1/boom", Body: []byte(`{}`)})
	if strings.Contains(text, marker) || strings.Contains(text, "PANIC-MARKER") {
		t.Errorf("panic value reached the wire: %q", text)
	}
	if status != 0 || text != "internal error" {
		t.Errorf("wire answer = %d %q, want a bare ResEnd carrying %q", status, text, "internal error")
	}
	// The detail is not lost — it is in the hub's local log (with stack).
	poll(t, "panic detail in the hub log", func() bool { return hub.logs.has(marker) })
}

// Source pin for the two transit sites (transitFrame, pumpTransit): no
// panic value may be formatted onto the wire anywhere in serve.go, and the
// three generic sites must all still be there.
func TestFedTransitPanicWireIsGeneric(t *testing.T) {
	src, err := os.ReadFile("serve.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if strings.Contains(s, `internal error: %v`) {
		t.Errorf("serve.go still formats a panic value onto the wire (%s)", `internal error: %v`)
	}
	if n := strings.Count(s, `Error: "internal error"`); n < 3 {
		t.Errorf(`serve.go carries %d generic Error: "internal error" sites, want >= 3 (served + 2 transit)`, n)
	}
}
