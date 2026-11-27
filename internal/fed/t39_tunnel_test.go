// Ticket #39: a ResBody arriving before the response head is a protocol
// violation — the old silent drop lost the first chunk of a buggy peer's
// stream without a trace; RoundTripFed must surface it as a dial-class
// error so the group walk fails over.
package fed_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

func TestRoundTripRejectsBodyBeforeHead(t *testing.T) {
	cancelSeen := make(chan string, 4) // ids the far side was told to abort
	stub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := context.Background()
		if _, _, err := c.Read(ctx); err != nil { // hello
			return
		}
		ack, _ := fed.Encode(&fed.HelloAck{T: fed.THelloAck, Proto: fed.Protocol,
			Name: "stub", Version: "v"})
		if err := c.Write(ctx, websocket.MessageText, ack); err != nil {
			return
		}
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			f, err := fed.Decode(data)
			if err != nil {
				continue
			}
			if rq, ok := f.(*fed.Req); ok {
				bad, _ := fed.Encode(&fed.ResBody{T: fed.TResBody, ID: rq.ID,
					Data: []byte("chunk-before-head")})
				_ = c.Write(ctx, websocket.MessageText, bad)
				// Hold the channel: the OLD code would sit in the head-wait
				// loop forever, silently discarding the chunk. Record any
				// Cancel the requester sends for the dead id (review).
				for {
					_, data, err := c.Read(ctx)
					if err != nil {
						return
					}
					if cf, err := fed.Decode(data); err == nil {
						if ca, ok := cf.(*fed.Cancel); ok {
							select {
							case cancelSeen <- ca.ID:
							default:
							}
						}
					}
				}
			}
		}
	}))
	t.Cleanup(stub.Close)

	d := migratedDB(t)
	mgr := fed.NewManager(d, &fed.Options{
		Log: log.New(io.Discard, "", 0), BackoffMin: 50 * time.Millisecond,
		BackoffMax: 200 * time.Millisecond, PingInterval: time.Hour, PongTimeout: time.Hour,
	})
	defer mgr.Close()
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleSpoke, HubURL: stub.URL, HubToken: "fed-tok", HubPin: pinOf(stub),
	}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatal(err)
	}
	conns, err := store.ListDialableHubConnections(d)
	if err != nil || len(conns) != 1 {
		t.Fatalf("dialable connections: %v (%v)", conns, err)
	}
	deadline := time.Now().Add(fedWaitTimeout)
	for connected, _, _ := mgr.SpokeStatus(); !connected; {
		if time.Now().After(deadline) {
			t.Fatal("spoke channel never came up")
		}
		time.Sleep(20 * time.Millisecond)
		connected, _, _ = mgr.SpokeStatus()
	}

	req, err := http.NewRequest("POST", fmt.Sprintf("hub://c%d/v1/chat/completions", conns[0].ID),
		strings.NewReader(`{"model":"m","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	res := make(chan error, 1)
	go func() {
		_, err := mgr.RoundTripFed(req)
		res <- err
	}()
	select {
	case err := <-res:
		if err == nil {
			t.Fatal("RoundTripFed accepted a body chunk before the head")
		}
		if !strings.Contains(err.Error(), "body chunk before response head") {
			t.Fatalf("unexpected error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RoundTripFed hung on the pre-head chunk (old silent-drop path)")
	}
	// The abort must tell the far side (review): without the Cancel the
	// peer streams the whole response into a routing id nobody reads.
	select {
	case id := <-cancelSeen:
		if id == "" {
			t.Fatal("Cancel arrived with an empty id")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no Cancel sent for the aborted request id")
	}
}
