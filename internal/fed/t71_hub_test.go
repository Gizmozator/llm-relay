// Ticket #71 (hub twin of the remote fix): the first frame after Accept
// must be bounded by the tunnel's own ReadLimit, not by whatever the
// library defaults to. The hub used to read the spoke's hello raw —
// NewConn's SetReadLimit only lands after the handshake — leaving the
// pre-handshake socket on coder/websocket's 32 KiB default. The limit now
// applies right after Accept: a hello inside ReadLimit completes the
// handshake, anything bigger is refused with 1009 instead of buffered.
package fed_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/fed"
	"llm-relay/internal/store"
)

// A first frame past ReadLimit must die with the read limit's 1009 close
// and never register the peer.
func TestHubOversizedFirstFrameRefused(t *testing.T) {
	env := newHubEnv(t, nil)
	env.setRole(t, store.FedRoleHub)
	c, err := wsDial(t, wsURL(env.srv), env.token, env.srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()

	// The hub closes the moment the limit trips, so the write may fail
	// partway through — that is the refusal working, not a test error.
	oversized := make([]byte, fed.ReadLimit+1<<20)
	dctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = c.Write(dctx, websocket.MessageText, oversized)

	err = waitForClose(t, c)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Code != websocket.StatusMessageTooBig {
		t.Fatalf("oversized first frame closed with %v, want 1009 message-too-big from the read limit", err)
	}
	if env.mgr.Online(env.peer.ID) {
		t.Fatal("peer registered despite the refused handshake frame")
	}
}

// The early SetReadLimit(ReadLimit) is actually in force: a valid hello
// bigger than the library default (32 KiB) but inside ReadLimit completes
// the handshake. Drop the early call and the 32 KiB default refuses this
// frame with 1009 — the mutation this test guards.
func TestHubFirstFrameLimitIsReadLimit(t *testing.T) {
	env := newHubEnv(t, nil)
	env.setRole(t, store.FedRoleHub)
	c, err := wsDial(t, wsURL(env.srv), env.token, env.srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()

	padded, _ := fed.Encode(&fed.Hello{T: fed.THello, Proto: fed.Protocol,
		Name: strings.Repeat("x", 1<<20), Version: "testver"})
	dctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Write(dctx, websocket.MessageText, padded); err != nil {
		t.Fatalf("send padded hello: %v", err)
	}
	_, data, err := c.Read(dctx)
	if err != nil {
		t.Fatalf("hello inside ReadLimit refused: %v", err)
	}
	f, err := fed.Decode(data)
	if err != nil {
		t.Fatalf("decode hello_ack: %v", err)
	}
	if _, ok := f.(*fed.HelloAck); !ok {
		t.Fatalf("first reply is %T, want hello_ack", f)
	}
}
