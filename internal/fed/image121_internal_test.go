// #121: the image edits/variations endpoints are EXPLICITLY refused over
// the federation — on the serve gate (runServed) and on hub transit
// (transitFrame) — via the same FedRefusedPaths single source of truth as
// images and audio. The refusals must win even when the local mux would
// serve the path (the both-sides-new case), and a query- or fragment-
// suffixed path must not slip past them (the mux routes on the path alone).
package fed

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"testing"
	"time"

	"llm-relay/internal/proxy"
)

var image121RefusePaths = []string{
	"/v1/images/edits",
	"/v1/images/variations",
}

func TestRunServedRefusesImage121Paths(t *testing.T) {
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

	i := 0
	for _, base := range image121RefusePaths {
		for _, suffix := range []string{"", "?x=1", "#frag"} {
			path := base + suffix
			id := fmt.Sprintf("img121-%d", i)
			i++
			m.runServed(c, &proxy.FedServe{}, &Req{T: TReq, ID: id, Method: "POST",
				Path: path, Body: []byte("multipart-ish")})
			f, ok := nextFrame(client, 5*time.Second)
			if !ok {
				t.Fatalf("%s: no frame came back", path)
			}
			re, ok := f.(*ResEnd)
			if !ok || re.ID != id || re.Error != "path not served over the federation" {
				t.Fatalf("%s: got %T %+v, want ResEnd{%s, path refusal}", path, f, f, id)
			}
		}
	}
	if served != 0 {
		t.Errorf("image edits/variations requests reached the local handler %d times — the fed gate must refuse first", served)
	}
	// Control: a metered path still reaches the handler (the refusal is
	// media-specific, not a blanket /v1 block).
	m.runServed(c, &proxy.FedServe{}, &Req{T: TReq, ID: "chat-1", Method: "POST",
		Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})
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

// Hub transit refuses the frames too: the hub must not relay multi-MB
// unbudgeted uploads toward the target only for the target's serve gate to
// refuse them. The requester gets the standard refusal; the target sees
// nothing; no route is left behind. The ?x=1 strip is pinned on every path.
func TestTransitFrameRefusesImage121Paths(t *testing.T) {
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

	for i, path := range image121RefusePaths {
		id := fmt.Sprintf("img121-t-%d", i)
		m.transitFrame(9, 1, &Req{T: TReq, ID: id, TargetPeer: 7,
			Path: path + "?x=1", Body: []byte("multipart-ish")})
		f, ok := nextFrame(rclient, 5*time.Second)
		if !ok {
			t.Fatalf("%s: requester never got a frame", path)
		}
		re, ok := f.(*ResEnd)
		if !ok || re.ID != id || re.Error != "path not served over the federation" {
			t.Fatalf("%s: requester got %T %+v, want ResEnd{%s, path refusal}", path, f, f, id)
		}
		if m.takeTransit(id) != nil {
			t.Fatalf("%s: refused transit left a route behind", path)
		}
	}
	if f, ok := nextFrame(tclient, 500*time.Millisecond); ok {
		t.Fatalf("image frame was forwarded to the target: %T", f)
	}
}
