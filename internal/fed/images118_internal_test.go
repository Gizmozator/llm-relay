// #118 (amended): image generation is EXPLICITLY refused over the
// federation — on the serve gate (runServed, shared by hub-side and
// spoke-side serving) and on hub transit (transitFrame) — not accidentally
// unmetered. The refusals must win even when the local mux would serve the
// path (the both-sides-new case), and a query- or fragment-suffixed path
// must not slip past them (the mux routes on the path alone).
package fed

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/proxy"
)

// nextFrame reads one decoded frame from c within d. ok=false means the
// read failed or timed out (no frame arrived).
func nextFrame(c *websocket.Conn, d time.Duration) (Frame, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_, data, err := c.Read(ctx)
	if err != nil {
		return nil, false
	}
	f, err := Decode(data)
	if err != nil {
		return nil, false
	}
	return f, true
}

// The serve gate refuses every image-path shape with the standard
// path-refusal error BEFORE the attached handler runs — the attached
// handler here is the proof: production wires the real mux (which routes
// /v1/images/generations locally), so "handler never reached" is exactly
// the both-sides-new case.
func TestRunServedRefusesImagePaths(t *testing.T) {
	buf := &syncBuf{}
	ws, client := wsPair(t)
	c := NewConn(ws, hardenOpts())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Serve(ctx)

	var served int
	m := &Manager{opts: Options{Log: log.New(buf, "", 0)},
		served: map[string]context.CancelFunc{}, transit: map[string]*transitRoute{}}
	m.AttachServe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { served++ }))

	for i, path := range []string{
		"/v1/images/generations",
		"/v1/images/generations?x=1", // mux routes on path, query parked — must still refuse
		"/v1/images/generations#frag",
	} {
		id := fmt.Sprintf("img-%d", i)
		m.runServed(c, &proxy.FedServe{}, &Req{T: TReq, ID: id, Method: "POST",
			Path: path, Body: []byte(`{"model":"m","prompt":"x"}`)})
		f, ok := nextFrame(client, 5*time.Second)
		if !ok {
			t.Fatalf("%s: no frame came back", path)
		}
		re, ok := f.(*ResEnd)
		if !ok || re.ID != id || re.Error != "path not served over the federation" {
			t.Fatalf("%s: got %T %+v, want ResEnd{%s, path refusal}", path, f, f, id)
		}
	}
	if served != 0 {
		t.Errorf("image requests reached the local handler %d times — the fed gate must refuse first", served)
	}
	// Control: a metered path still reaches the handler (the refusal is
	// image-specific, not a blanket /v1 block).
	m.runServed(c, &proxy.FedServe{}, &Req{T: TReq, ID: "chat-1", Method: "POST",
		Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})
	// The served path pumps Res/ResBody frames before the closing ResEnd —
	// read until the end frame arrives.
	for {
		f, ok := nextFrame(client, 5*time.Second)
		if !ok {
			t.Fatal("chat control never finished")
		}
		if re, isEnd := f.(*ResEnd); isEnd {
			if re.ID != "chat-1" || re.Error != "" {
				t.Fatalf("chat control: got %+v, want a served ResEnd", re)
			}
			break
		}
	}
	if served != 1 {
		t.Errorf("handler hits = %d, want 1 (only the chat control)", served)
	}
}

// Hub transit refuses image frames too: the hub must not relay multi-MB
// unbudgeted bodies toward the target only for the target's serve gate to
// refuse them. The requester gets the standard refusal; the target sees
// nothing; no route is left behind.
func TestTransitFrameRefusesImagePaths(t *testing.T) {
	buf := &syncBuf{}
	hub := NewHub(nil, Options{Log: log.New(buf, "", 0)}, "hub", "v")
	tws, tclient := wsPair(t)
	target := NewConn(tws, hardenOpts())
	hub.register(&entry{conn: target, info: PeerInfo{PeerID: 7}})
	rws, rclient := wsPair(t)
	from := NewConn(rws, hardenOpts())
	hub.register(&entry{conn: from, info: PeerInfo{PeerID: 9}})
	m := &Manager{hub: hub, opts: Options{Log: log.New(buf, "", 0)},
		served: map[string]context.CancelFunc{}, transit: map[string]*transitRoute{}}

	m.transitFrame(9, 1, &Req{T: TReq, ID: "r1", TargetPeer: 7,
		Path: "/v1/images/generations?x=1", Body: []byte(`{"model":"m"}`)})
	f, ok := nextFrame(rclient, 5*time.Second)
	if !ok {
		t.Fatal("requester never got a frame")
	}
	re, ok := f.(*ResEnd)
	if !ok || re.ID != "r1" || re.Error != "path not served over the federation" {
		t.Fatalf("requester got %T %+v, want ResEnd{r1, path refusal}", f, f)
	}
	if m.takeTransit("r1") != nil {
		t.Fatal("refused transit left a route behind")
	}
	if f, ok := nextFrame(tclient, 500*time.Millisecond); ok {
		t.Fatalf("image frame was forwarded to the target: %T", f)
	}
}
