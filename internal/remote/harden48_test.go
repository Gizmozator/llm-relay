// Scan-2 hardening (#48): the remote RoundTrip must refuse a body chunk
// that arrives before the response head — the fed tunnel hardened exactly
// this in #39; the remote path mirrors it now (Cancel + dial-class error
// so the group walk fails over, instead of a silent drop that let a later
// Res start the pump with the first chunk already lost).
package remote_test

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/fed"
	"llm-relay/internal/remote"
	"llm-relay/internal/store"
)

func TestRemoteRoundTripRejectsBodyBeforeHead(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/remote.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	b, token, err := store.CreateRemoteBackend(d, "rogue-box")
	if err != nil {
		t.Fatal(err)
	}
	reg := remote.NewRegistry(d, &remote.Options{Options: fed.Options{
		Log:          log.New(io.Discard, "", 0),
		PingInterval: time.Hour,
		PongTimeout:  time.Hour,
		HelloTimeout: 5 * time.Second,
	}}, "test-relay", "test")
	t.Cleanup(func() { reg.CloseAll("test teardown") })

	cancelSeen := make(chan string, 4) // ids the connector was told to abort
	mux := http.NewServeMux()
	mux.Handle("GET /remote/v1/connect", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		// ServeConn runs the handshake and hands the socket to the
		// registry; the test keeps the peer end and answers req frames
		// like a protocol-violating connector would.
		reg.ServeConn(w, r, b, auth.HashKey(token))
	}))
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)

	dctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(dctx, srv.URL+"/remote/v1/connect",
		&websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
			// Test-only: trust the httptest cert (the real connector pins).
			HTTPClient: &http.Client{Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			}},
		})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	hello, _ := fed.Encode(&fed.Hello{T: fed.THello, Proto: fed.Protocol, Name: "c", Version: "v"})
	if err := ws.Write(dctx, websocket.MessageText, hello); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.Read(dctx); err != nil { // hello_ack
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "channel online", func() bool { return reg.Online(b.ID) })

	// The rogue answer loop: every req gets a res_body BEFORE any res,
	// then the channel is held so the OLD silent-drop path would hang.
	go func() {
		ctx := context.Background()
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			f, err := fed.Decode(data)
			if err != nil {
				continue
			}
			rq, ok := f.(*fed.Req)
			if !ok {
				if ca, isCancel := f.(*fed.Cancel); isCancel {
					select {
					case cancelSeen <- ca.ID:
					default:
					}
				}
				continue
			}
			bad, _ := fed.Encode(&fed.ResBody{T: fed.TResBody, ID: rq.ID,
				Data: []byte("chunk-before-head")})
			_ = ws.Write(ctx, websocket.MessageText, bad)
		}
	}()

	req := httptest.NewRequest("GET", remoteURL(b, "/v1/models"), nil)
	res := make(chan error, 1)
	go func() {
		_, err := reg.RoundTrip(req)
		res <- err
	}()
	select {
	case err := <-res:
		if err == nil {
			t.Fatal("RoundTrip accepted a body chunk before the head")
		}
		if !strings.Contains(err.Error(), "body chunk before response head") {
			t.Fatalf("unexpected error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RoundTrip hung on the pre-head chunk (old silent-drop path)")
	}
	select {
	case id := <-cancelSeen:
		if id == "" {
			t.Fatal("Cancel arrived with an empty id")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no Cancel sent for the aborted request id")
	}
}
