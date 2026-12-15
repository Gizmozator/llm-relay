// The federation tunnel's body cap (#316): the sender-side check must
// accept a body of exactly MaxBody and refuse MaxBody+1 with an error the
// proxy can classify (proxy.ErrBodyOverCap, so the walk answers an honest
// 413 instead of the upstream-down 502) — and ReadLimit must stay DERIVED
// from MaxBody, so a compliant peer can never produce a frame the read pump
// refuses (a refused frame kills the whole channel, not just the request).
package fed_test

import (
	"context"
	"errors"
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
	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// Compile-time guard: ReadLimit must always cover the base64 form of a
// MaxBody-compliant body — 4*ceil(MaxBody/3) — plus 2 MiB of envelope and
// forwarded-header headroom. If ReadLimit is ever re-hardcoded below that
// floor the array length goes negative and this package stops compiling.
type _ [fed.ReadLimit - (((fed.MaxBody+2)/3)*4 + (2 << 20))]struct{}

func TestReadLimitDerivedFromMaxBody(t *testing.T) {
	const need = ((fed.MaxBody+2)/3)*4 + (2 << 20)
	if fed.ReadLimit < need {
		t.Fatalf("ReadLimit = %d, want >= %d: a MaxBody-compliant peer could "+
			"produce a frame the read pump refuses, killing the whole channel",
			fed.ReadLimit, need)
	}
}

// Absolute pin (#316 review F1): the boundary test sizes its cases off
// fed.MaxBody, so it stays green for ANY cap value — including the old
// 3 MiB one the incident tripped over (reviewer mutant M1 survived the
// whole suite). This pin makes the raised cap itself a tested contract:
// reverting MaxBody dies HERE, and a deliberate future change must move
// this line together with the docs and the client-facing 413 text (whose
// number is derived from the cap at refusal time — see BodyOverCapError).
func TestMaxBodyAbsoluteValue(t *testing.T) {
	const want = 32<<20 - 4<<10 // 33,550,336 raw bytes
	if fed.MaxBody != want {
		t.Fatalf("fed.MaxBody = %d, want %d (32 MiB − 4 KiB): the derived ReadLimit, "+
			"the client-facing 413 text and the docs are all anchored on this "+
			"value — change them together (#316)", fed.MaxBody, want)
	}
}

func TestTunnelBodyCapBoundary(t *testing.T) {
	seen := make(chan int, 4) // body sizes of Req frames that reached the peer
	stub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := context.Background()
		c.SetReadLimit(fed.ReadLimit)             // the full-size Req frame must fit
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
				select {
				case seen <- len(rq.Body):
				default:
				}
				// End the stream with a marker error: RoundTripFed surfaces
				// it as a dial-class error, which is all this test needs to
				// know the frame crossed whole.
				end, _ := fed.Encode(&fed.ResEnd{T: fed.TResEnd, ID: rq.ID, Error: "stub-end"})
				_ = c.Write(ctx, websocket.MessageText, end)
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
	url := fmt.Sprintf("hub://c%d/v1/chat/completions", conns[0].ID)

	// Exactly MaxBody passes the sender-side check: the frame crosses whole
	// and the marker error — never the cap sentinel — comes back.
	req, err := http.NewRequest("POST", url, strings.NewReader(strings.Repeat("x", fed.MaxBody)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.RoundTripFed(req)
	if err == nil || !strings.Contains(err.Error(), "stub-end") {
		t.Fatalf("exactly-MaxBody body did not reach the peer: %v", err)
	}
	if errors.Is(err, proxy.ErrBodyOverCap) {
		t.Fatalf("exactly-MaxBody body was cap-refused: %v", err)
	}
	select {
	case n := <-seen:
		if n != fed.MaxBody {
			t.Fatalf("peer saw %d body bytes, want %d", n, fed.MaxBody)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no Req frame reached the peer")
	}

	// MaxBody+1 is refused at the sender, classifiably (errors.Is finds the
	// sentinel the proxy walk answers 413 on) and nothing crosses the channel.
	req2, err := http.NewRequest("POST", url, strings.NewReader(strings.Repeat("x", fed.MaxBody+1)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.RoundTripFed(req2)
	if err == nil {
		t.Fatal("over-cap body was accepted")
	}
	if !errors.Is(err, proxy.ErrBodyOverCap) {
		t.Fatalf("over-cap refusal is not ErrBodyOverCap: %v", err)
	}
	if !strings.Contains(err.Error(), "over the") {
		t.Fatalf("refusal does not name the cap: %v", err)
	}
	select {
	case n := <-seen:
		t.Fatalf("over-cap body crossed the channel anyway (%d bytes)", n)
	case <-time.After(500 * time.Millisecond):
	}
}
