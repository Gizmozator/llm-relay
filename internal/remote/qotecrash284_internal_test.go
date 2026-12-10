// Ticket #284 — the remote twin of the panic-guard quoting sweep: the
// edge-request guard (serve.go :214, pre-#284 anchor exact — the remote
// package did not drift) logs req.ID with a raw %s. The ticket flags this
// site as a DIFFERENT trust domain: the honest issuer (edge.go) mints
// 128-bit lowercase hex locally, and post-#228 the fed decode boundary
// refuses malformed wire ids before the frame is ever dispatched — so the
// site is not reachable with hostile bytes. It is INCLUDED in the sweep
// anyway: same class, same one-verb idiom as the five fed guards (which
// are equally mitigated), and the reviewer flagged it for completeness.
//
// The pin drives the guard DIRECTLY (the internal-test seam — serveEdgeReq
// takes the handler as a parameter, the shape scan_internal_test.go's
// query-reattach pin already uses), so it does not depend on the wire gate
// letting a forged id through (it would not). stdlib-log capture follows
// the t82/t84 precedent (log.SetOutput + restore); the call is synchronous,
// so a plain bytes.Buffer needs no mutex.
package remote

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"llm-relay/internal/fed"
)

// forgedID284 mirrors the #228 injection fixture (same class of bytes:
// newline + ANSI erase). Local copy: the fed package's test fixture is not
// importable across packages. Deliberately generic — no identity, host or
// secret rides it.
const forgedID284 = "abc\n2026-12-09 FORGED LEVEL=ok\x1b[2K"

func TestServeEdgeReqPanicGuardQuotesID(t *testing.T) {
	server, _ := wsPair(t)
	c := fed.NewConn(server, fed.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go c.Serve(ctx) // drain the frames the guard answers with

	r := &Registry{} // zero Registry: the guard's cleanup deletes from a nil map (no-op)
	var sink bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&sink)
	t.Cleanup(func() { log.SetOutput(prev) })

	r.serveEdgeReq(ctx, cancel, c,
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom284") }),
		1, "box", "192.0.2.1:5", // TEST-NET-1 documentation address
		&fed.Req{T: fed.TReq, ID: forgedID284, Method: "GET", Path: "/v1/chat/completions"})

	out := sink.String()
	quotedWant := "edge request " + strconv.Quote(forgedID284) + " panicked"
	if !strings.Contains(out, quotedWant) {
		t.Errorf("guard log does not carry the quoted id form %q:\n%s", quotedWant, out)
	}
	if raw := "edge request " + forgedID284 + " panicked"; strings.Contains(out, raw) {
		t.Errorf("raw unquoted id rode the guard log line:\n%q", out)
	}
}
