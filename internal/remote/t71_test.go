// Ticket #71: the first frame after Accept must be bounded by the tunnel's
// own ReadLimit, not by whatever the library defaults to. The registry used
// to read the hello raw — fed.NewConn's SetReadLimit only lands after the
// handshake — leaving the pre-handshake socket on coder/websocket's 32 KiB
// default. The limit now applies right after Accept: a hello inside
// ReadLimit completes the handshake, anything bigger is refused with 1009
// instead of buffered.
package remote_test

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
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

// dialRogue connects a raw socket to the registry's connect route (token
// already checked by the RemoteAuth-shaped wrapper, like the real route).
func dialRogue(t *testing.T, srv *httptest.Server, token string) *websocket.Conn {
	t.Helper()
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
	return ws
}

func rogueRegistry(t *testing.T) (*remote.Registry, *httptest.Server, *store.Backend, string, *sql.DB) {
	t.Helper()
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
	mux := http.NewServeMux()
	mux.Handle("GET /remote/v1/connect", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		reg.ServeConn(w, r, b, auth.HashKey(token))
	}))
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return reg, srv, b, token, d
}

// A first frame past fed.ReadLimit must die with the read limit's 1009
// close and never register the backend.
func TestRemoteOversizedFirstFrameRefused(t *testing.T) {
	reg, srv, b, token, _ := rogueRegistry(t)
	ws := dialRogue(t, srv, token)
	defer ws.CloseNow()

	dctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The relay closes the moment the limit trips, so the write may fail
	// partway through — that is the refusal working, not a test error.
	oversized := make([]byte, fed.ReadLimit+1<<20)
	_ = ws.Write(dctx, websocket.MessageText, oversized)

	var ce websocket.CloseError
	deadline := time.Now().Add(10 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("oversized first frame never closed the socket")
		}
		rctx, rcancel := context.WithTimeout(context.Background(), time.Second)
		_, _, err := ws.Read(rctx)
		rcancel()
		if err != nil {
			if !errors.As(err, &ce) || ce.Code != websocket.StatusMessageTooBig {
				t.Fatalf("oversized first frame closed with %v, want 1009 message-too-big from the read limit", err)
			}
			break
		}
	}
	if reg.Online(b.ID) {
		t.Fatal("backend registered despite the refused handshake frame")
	}
}

// The early SetReadLimit(fed.ReadLimit) is actually in force: a valid hello
// bigger than the library default (32 KiB) but inside ReadLimit completes
// the handshake. Drop the early call and the 32 KiB default refuses this
// frame with 1009 — the mutation this test guards.
func TestRemoteFirstFrameLimitIsReadLimit(t *testing.T) {
	reg, srv, b, token, _ := rogueRegistry(t)
	ws := dialRogue(t, srv, token)
	defer ws.CloseNow()

	dctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	padded, _ := fed.Encode(&fed.Hello{T: fed.THello, Proto: fed.Protocol,
		Name: strings.Repeat("x", 1<<20), Version: "v"})
	if err := ws.Write(dctx, websocket.MessageText, padded); err != nil {
		t.Fatalf("send padded hello: %v", err)
	}
	if _, _, err := ws.Read(dctx); err != nil { // hello_ack
		t.Fatalf("hello inside ReadLimit refused: %v", err)
	}
	waitFor(t, 5*time.Second, "channel online", func() bool { return reg.Online(b.ID) })
}
