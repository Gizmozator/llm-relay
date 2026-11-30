// Ticket #39 remote hardening: a wire-carried response status is validated
// before it reaches net/http (status 0 used to trip checkWriteHeaderCode
// and abort the connection with a recovered panic), and a handler that
// returns without a head gets an explicit 204 instead of a bare ResEnd.
package remote

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/fed"
)

// strictWriter mimics net/http's server-side WriteHeader contract: codes
// outside 100..999 panic exactly like checkWriteHeaderCode.
type strictWriter struct {
	header http.Header
	code   int
	body   []byte
}

func (w *strictWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *strictWriter) WriteHeader(code int) {
	if code < 100 || code > 999 {
		panic("http: invalid WriteHeader code")
	}
	w.code = code
}

func (w *strictWriter) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.WriteHeader(200)
	}
	w.body = append(w.body, p...)
	return len(p), nil
}
func (w *strictWriter) Flush() {}

func t39WSPair(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		accepted <- c
		<-release
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	dctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(dctx, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseNow() })
	return <-accepted, client
}

func t39Edge() *Edge {
	e, err := NewEdge("127.0.0.1:0", DefaultEdgeHeadTimeout,
		DefaultEdgeBodyIdleTimeout, DefaultEdgeMaxResponse, func(string, ...any) {})
	if err != nil {
		panic(err)
	}
	return e
}

// A relay (or a hostile one) that puts status 0 / 999 on the wire must not
// be able to panic the edge listener's WriteHeader: the client gets 502.
func TestEdgeHeadValidatesWireStatus(t *testing.T) {
	for _, tc := range []struct{ in, want int }{
		{0, http.StatusBadGateway},
		{-1, http.StatusBadGateway},
		{999, http.StatusBadGateway},
		{600, http.StatusBadGateway},
		{200, 200},
		{404, 404},
	} {
		ws, _ := t39WSPair(t)
		conn := fed.NewConn(ws, fed.Options{Log: log.New(io.Discard, "", 0),
			PingInterval: time.Hour, PongTimeout: time.Hour})
		go conn.Serve(context.Background())
		conn.Close(websocket.StatusNormalClosure, "dead") // pump exits; pump loop ends at once
		w := &strictWriter{}
		ch := make(chan fed.Frame)
		pumpEdgeResponse(w, t39Edge(), conn, "r1", ch, func() {},
			&fed.Res{T: fed.TRes, ID: "r1", Status: tc.in}, context.Background(), nil)
		if w.code != tc.want {
			t.Errorf("status %d: wrote %d, want %d", tc.in, w.code, tc.want)
		}
	}
}

// A handler that returns without ever writing a head must produce an
// explicit 204 Res before the ResEnd (net/http's own rule), not a bare
// ResEnd the edge can only answer as a 502.
func TestEdgeHeadlessHandlerGets204(t *testing.T) {
	ws, client := t39WSPair(t)
	client.SetReadLimit(fed.ReadLimit)
	conn := fed.NewConn(ws, fed.Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	go conn.Serve(context.Background())
	defer conn.Close(websocket.StatusNormalClosure, "done")

	r := NewRegistry(nil, nil, "test", "test")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := &fed.Req{T: fed.TReq, ID: "h1", Method: "GET", Path: "/v1/models"}
	go r.serveEdgeReq(ctx, cancel, conn, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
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
	if !ok || res.Status != http.StatusNoContent || res.ID != "h1" {
		t.Fatalf("first frame = %v, want Res(204) for id h1", f)
	}
	_, data, err = client.Read(rctx)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := fed.Decode(data); err != nil || f.FrameType() != fed.TResEnd {
		t.Fatalf("second frame = %v (%v), want res_end", data, err)
	}
}
