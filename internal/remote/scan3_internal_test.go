// Scan-3 hardening round, connector/relay side (ticket #138): the panic
// branch answers with a head, the wire-header rebuild drops the IP
// attribution headers outside the attested-XFF contract, and engine
// transport errors stay on this box instead of crossing the tunnel.
package remote

import (
	"context"
	"io"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/fed"
)

// A handler that PANICS before its first WriteHeader must still produce a
// head: a bare ResEnd can only be answered as a 502 transport failure,
// while a genuine server-side panic deserves an honest 500 (scan-3 #138 —
// the #39 rule extended to the recover branch; WriteHeader is once-guarded
// so a handler that already wrote a head is untouched).
func TestEdgePanicBeforeHeadGets500(t *testing.T) {
	ws, client := t39WSPair(t)
	client.SetReadLimit(fed.ReadLimit)
	conn := fed.NewConn(ws, fed.Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	go conn.Serve(context.Background())
	defer conn.Close(websocket.StatusNormalClosure, "done")

	r := NewRegistry(nil, nil, "test", "test")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := &fed.Req{T: fed.TReq, ID: "p1", Method: "GET", Path: "/v1/models"}
	go r.serveEdgeReq(ctx, cancel, conn, http.HandlerFunc(
		func(http.ResponseWriter, *http.Request) { panic("boom before the head") }),
		1, "box", "1.2.3.4:5", req)

	rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer rcancel()
	_, data, err := client.Read(rctx)
	if err != nil {
		t.Fatal(err)
	}
	f, err := fed.Decode(data)
	if err != nil {
		t.Fatalf("first frame %s: %v", data, err)
	}
	res, ok := f.(*fed.Res)
	if !ok || res.Status != http.StatusInternalServerError || res.ID != "p1" {
		t.Fatalf("first frame = %v, want Res(500) for id p1 (bare ResEnd = the 502 this fix removes)", f)
	}
	_, data, err = client.Read(rctx)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := fed.Decode(data); err != nil || f.FrameType() != fed.TResEnd {
		t.Fatalf("second frame = %v (%v), want res_end", data, err)
	}
}

// The relay-side rebuild must mirror the connector-side filter: X-Real-IP
// and Forwarded are outside the single-attested-XFF contract, so a
// compromised connector must not be able to inject them (scan-3 #138).
// The attested XFF line and credentials pass — that is the contract.
func TestEdgeWireRequestHeaderDropsUnattestedIPHeaders(t *testing.T) {
	h := edgeWireRequestHeader(fed.Headers{
		{"X-Real-IP", "9.9.9.9"},
		{"Forwarded", `for=9.9.9.9;by=evil`},
		{"x-forwarded-for", "10.0.0.1"},
		{"Authorization", "Bearer sk-test"},
	})
	if got := h.Get("X-Real-IP"); got != "" {
		t.Errorf("X-Real-IP = %q, want dropped", got)
	}
	if got := h.Get("Forwarded"); got != "" {
		t.Errorf("Forwarded = %q, want dropped", got)
	}
	if got := h.Get("X-Forwarded-For"); got != "10.0.0.1" {
		t.Errorf("X-Forwarded-For = %q, want the attested line to pass", got)
	}
	if got := h.Get("Authorization"); got != "Bearer sk-test" {
		t.Errorf("Authorization = %q, want it to pass", got)
	}
}

// The connector treats a hostile relay as in scope: the raw transport
// error from the engine call embeds this box's dial target (host, port,
// DNS/proxy detail), and that must stay local — the frame carries a
// stable reason only (scan-3 #138).
func TestConnectorEngineErrorDoesNotLeakTopology(t *testing.T) {
	// .invalid never resolves (RFC 2606): the dial error names the host.
	relay, _ := relayConnPair(t, "http://engine.secret-host.invalid:9")
	ends := make(chan *fed.ResEnd, 4)
	relay.On(fed.TResEnd, func(_ *fed.Conn, f fed.Frame) {
		if re, ok := f.(*fed.ResEnd); ok {
			select {
			case ends <- re:
			default:
			}
		}
	})
	if err := relay.Send(&fed.Req{T: fed.TReq, ID: "leak-1", Method: "GET", Path: "/v1/models"}); err != nil {
		t.Fatal(err)
	}
	select {
	case re := <-ends:
		if re.Error == "" {
			t.Fatal("empty ResEnd error")
		}
		if strings.Contains(re.Error, "secret-host") || strings.Contains(re.Error, ":9") {
			t.Fatalf("engine error leaked the local dial target over the tunnel: %q", re.Error)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no ResEnd for the failed engine call")
	}
}

// Same rule for the request-rebuild arm: a malformed EngineURL makes
// http.NewRequest fail with the full internal URL embedded in the parse
// error — the frame must not carry it (scan-3 #138).
func TestConnectorBadEngineURLDoesNotLeakURL(t *testing.T) {
	relay, _ := relayConnPair(t, "http://[::1")
	ends := make(chan *fed.ResEnd, 4)
	relay.On(fed.TResEnd, func(_ *fed.Conn, f fed.Frame) {
		if re, ok := f.(*fed.ResEnd); ok {
			select {
			case ends <- re:
			default:
			}
		}
	})
	if err := relay.Send(&fed.Req{T: fed.TReq, ID: "leak-2", Method: "GET", Path: "/v1/models"}); err != nil {
		t.Fatal(err)
	}
	select {
	case re := <-ends:
		if strings.Contains(re.Error, "::1") {
			t.Fatalf("bad-request error leaked the engine URL over the tunnel: %q", re.Error)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no ResEnd for the unparseable engine URL")
	}
}
