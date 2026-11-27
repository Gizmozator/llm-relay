// Whole-repo scan fix round (connector side): duplicate in-flight request
// ids are refused, and the query string rides the Req frame to the engine.
package remote

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/fed"
)

// relayConnPair stands up an engineServer bound to a live fed.Conn pair and
// returns the relay side plus the connector server.
func relayConnPair(t *testing.T, engineURL string) (*fed.Conn, *engineServer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	connCh := make(chan *fed.Conn, 1)
	opts := fed.Options{}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c := fed.NewConn(ws, opts.WithDefaults())
		connCh <- c
		go c.Serve(ctx)
	}))
	t.Cleanup(hs.Close)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(hs.URL, "http")+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	relay := fed.NewConn(ws, opts.WithDefaults())
	go relay.Serve(ctx)
	conn := <-connCh
	srv := &engineServer{
		cfg:    ClientConfig{EngineURL: engineURL},
		conn:   conn,
		logf:   func(string, ...any) {},
		client: http.DefaultClient,
		served: map[string]context.CancelFunc{},
	}
	conn.On(fed.TReq, srv.onReq)
	return relay, srv
}

// A relay reusing an in-flight id must be DROPPED, not answered: inbound
// frames route by id, so a ResEnd under the duplicate id would be
// delivered to the FIRST request's consumer and abort a healthy stream.
// The duplicate has no consumer of its own — the connector drops the frame
// and the in-flight entry survives untouched.
func TestConnectorDropsDuplicateRequestID(t *testing.T) {
	relay, srv := relayConnPair(t, "http://127.0.0.1:1")
	srv.mu.Lock()
	srv.served["dup-1"] = func() {} // an honest request is already in flight
	srv.mu.Unlock()

	ends := make(chan *fed.ResEnd, 4)
	relay.On(fed.TResEnd, func(_ *fed.Conn, f fed.Frame) {
		if re, ok := f.(*fed.ResEnd); ok {
			select {
			case ends <- re:
			default:
			}
		}
	})
	if err := relay.Send(&fed.Req{T: fed.TReq, ID: "dup-1", Method: "GET", Path: "/v1/models"}); err != nil {
		t.Fatal(err)
	}
	select {
	case re := <-ends:
		t.Fatalf("duplicate id answered %+v: the refusal would abort the healthy first request", re)
	case <-time.After(1500 * time.Millisecond):
		// silence is the correct answer
	}
	// The original entry survived the dropped duplicate: still registered.
	srv.mu.Lock()
	_, ok := srv.served["dup-1"]
	srv.mu.Unlock()
	if !ok {
		t.Error("the dropped duplicate clobbered the in-flight entry")
	}
}

// wsPair is a live (server, client) websocket pair on a throwaway listener.
func wsPair(t *testing.T) (*websocket.Conn, *websocket.Conn) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	client, _, err := websocket.Dial(ctx, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseNow() })
	return <-accepted, client
}

// The relay-side edge server must re-attach the frame's Query when it
// rebuilds the pipeline request — otherwise the LAN client's query string
// (already carried across the wire by edge.go) dies one hop later here.
func TestEdgeServeReattachesQuery(t *testing.T) {
	server, _ := wsPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := fed.NewConn(server, fed.Options{})
	go c.Serve(ctx)

	var gotPath, gotQuery string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = w.Write([]byte("ok"))
	})
	r := &Registry{}
	serve := func(q string) {
		gotPath, gotQuery = "", ""
		r.serveEdgeReq(ctx, func() {}, c, handler, 1, "box", "192.0.2.1:5",
			&fed.Req{T: fed.TReq, ID: "eq-" + q, Method: "GET", Path: "/v1/files", Query: q})
	}
	serve("purpose=search")
	if gotPath != "/v1/files" || gotQuery != "purpose=search" {
		t.Errorf("pipeline request = %q?%q, want /v1/files?purpose=search", gotPath, gotQuery)
	}
	serve("")
	if gotPath != "/v1/files" || gotQuery != "" {
		t.Errorf("queryless frame rebuilt as %q?%q, want bare /v1/files", gotPath, gotQuery)
	}
}

// The LAN client's query string must survive the hop: the connector
// re-attaches the frame's Query to the engine URL.
func TestConnectorForwardsQueryString(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("path=" + r.URL.Path + " q=" + r.URL.RawQuery))
	}))
	defer engine.Close()
	relay, _ := relayConnPair(t, engine.URL)

	type acc struct {
		body strings.Builder
		done chan string
	}
	a := &acc{done: make(chan string, 1)}
	relay.On(fed.TResBody, func(_ *fed.Conn, f fed.Frame) {
		if rb, ok := f.(*fed.ResBody); ok {
			a.body.Write(rb.Data)
		}
	})
	relay.On(fed.TResEnd, func(_ *fed.Conn, f fed.Frame) {
		if _, ok := f.(*fed.ResEnd); ok {
			select {
			case a.done <- a.body.String():
			default:
			}
		}
	})
	if err := relay.Send(&fed.Req{T: fed.TReq, ID: "q1", Method: "GET",
		Path: "/v1/files", Query: "purpose=search"}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-a.done:
		if got != "path=/v1/files q=purpose=search" {
			t.Fatalf("engine saw %q, want the query string re-attached", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no response from the connector")
	}
}
