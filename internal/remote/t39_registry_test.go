// Ticket #39: the revocation sweep must distinguish a query failure from a
// real revocation — a transient DB blip may not close live channels under
// a false "revoked" label.
package remote_test

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/fed"
	"llm-relay/internal/remote"
	"llm-relay/internal/store"
)

func TestRevocationSweepKeepsChannelOnDBError(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/remote.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	b, token, err := store.CreateRemoteBackend(d, "blip-box")
	if err != nil {
		t.Fatal(err)
	}
	reg := remote.NewRegistry(d, &remote.Options{Options: fed.Options{
		Log:           log.New(io.Discard, "", 0),
		TouchThrottle: 50 * time.Millisecond,
		PingInterval:  time.Hour, // keepalive rides the client's pings instead
		PongTimeout:   time.Hour,
		HelloTimeout:  5 * time.Second,
	}}, "test-relay", "test")

	mux := http.NewServeMux()
	mux.Handle("GET /remote/v1/connect", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	// Keep inbound frames flowing so the throttled sweep keeps firing.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(30 * time.Millisecond):
			}
			p, _ := fed.Encode(&fed.Ping{T: fed.TPing})
			if err := ws.Write(context.Background(), websocket.MessageText, p); err != nil {
				return
			}
		}
	}()

	// The blip: every revalidation query now fails. The channel must stay
	// up (retry next sweep) — the old code folded the error into "revoked".
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // many sweeps at the 50 ms throttle
	if !reg.Online(b.ID) {
		t.Fatal("live channel was closed after a DB query error — blip mislabeled as revoked")
	}
}
