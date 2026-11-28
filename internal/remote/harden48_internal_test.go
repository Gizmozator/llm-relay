// Scan-2 hardening (#45's remote twin): the pump's over-cap abort must
// Cancel the connector's engine call like the pipe-write and ctx.Done
// aborts do, not just close the pipe and leave the route dead.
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

func hardenWSPair(t *testing.T) (*websocket.Conn, *websocket.Conn) {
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

func TestPumpOverCapSendsCancel(t *testing.T) {
	server, client := hardenWSPair(t)
	conn := fed.NewConn(server, fed.Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go conn.Serve(ctx)
	_, release, err := conn.OpenRequest("r1")
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan fed.Frame, 4)
	pr, pw := io.Pipe()
	hung := make(chan struct{})
	go pump(conn, "r1", ch, release, pw, ctx, hung)
	ch <- &fed.ResBody{T: fed.TResBody, ID: "r1", Data: make([]byte, fed.MaxBody+1)}
	if _, err := io.ReadAll(pr); err == nil {
		t.Fatal("over-cap chunk reached the consumer without an error")
	}
	// The connector must be told to stop: release() unregistered the id,
	// so without the Cancel it streams into a dead route.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rctx, rcancel := context.WithTimeout(context.Background(), time.Second)
		_, data, err := client.Read(rctx)
		rcancel()
		if err != nil {
			continue
		}
		f, err := fed.Decode(data)
		if err != nil {
			continue
		}
		if ca, ok := f.(*fed.Cancel); ok && ca.ID == "r1" {
			return
		}
	}
	t.Fatal("over-cap abort closed the pipe without cancelling the connector")
}
