// #122: moderations is EXPLICITLY refused over the federation — on the
// serve gate (runServed) and on hub transit (transitFrame) — not
// accidentally unmetered. fedEndpointFor does not name /v1/moderations, so
// a tunneled moderation frame that reached the local mux would be SERVED
// UNMETERED (no fairness row — the #118 invariant). The refusal must win
// even though the local mux now routes the path (the both-sides-new case),
// and a query- or fragment-suffixed path must not slip past it.
//
// The third test pins the general invariant the fold exists to hold: every
// generation route in the proxy's own table is either NAMED by the transit
// meter or in the refusal list — a new generation route can never silently
// become an unmetered tunnel hole.
package fed

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/proxy"
)

// The serve gate refuses every moderations path shape with the standard
// path-refusal error BEFORE the attached handler runs — the attached
// handler here is the proof: production wires the real mux (which routes
// /v1/moderations locally), so "handler never reached" is exactly the
// both-sides-new case.
func TestRunServedRefusesModerations(t *testing.T) {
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
		"/v1/moderations",
		"/v1/moderations?x=1", // mux routes on path, query parked — must still refuse
		"/v1/moderations#frag",
	} {
		id := fmt.Sprintf("mod-%d", i)
		m.runServed(c, &proxy.FedServe{}, &Req{T: TReq, ID: id, Method: "POST",
			Path: path, Body: []byte(`{"model":"m","input":"hello"}`)})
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
		t.Errorf("moderation requests reached the local handler %d times — the fed gate must refuse first", served)
	}
	// Control: a metered path still reaches the handler (the refusal is
	// moderations-specific, not a blanket /v1 block).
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

// Hub transit refuses moderations frames too: the hub must not move an
// unmetered body toward the target only for the target's serve gate to
// refuse it. The requester gets the standard refusal; the target sees
// nothing; no route is left behind.
func TestTransitFrameRefusesModerations(t *testing.T) {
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
		Path: "/v1/moderations?x=1", Body: []byte(`{"model":"m","input":"hi"}`)})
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
		t.Fatalf("moderation frame was forwarded to the target: %T", f)
	}
}

// The #118 invariant, generalized over the route table: every generation
// route the mux registers is either NAMED by the transit meter (fed gets a
// fairness row) or in the refusal list (fed gets a refusal). A new
// generation route that is neither would be served tunneled with NO
// fairness row — the unmetered hole this whole mechanism exists to close.
//
// Two documented PRE-EXISTING exceptions (both predate #122; #122's scope
// is the moderations refusal, and Decision 3's own logic says metering a
// new endpoint over fed is its own design — neither is silently fixed
// here, both are flagged to the owner):
//   - /v1/messages/count_tokens: pure pass-through (record=false — no
//     generation happens, nothing is billed locally either), so it has no
//     fairness row to miss.
//   - /v1/responses: a real generation endpoint the transit meter never
//     named (fedEndpointFor answers "" — spoke→spoke transit through a hub
//     writes no fairness pair on the hub). A genuine gap, NOT a refusal
//     candidate (Responses-over-fed is a feature); closing it means adding
//     EpResponses to the transit meter — its own ticket.
func TestEveryGenerationRouteMeteredOrRefused(t *testing.T) {
	ph := proxy.New(nil, nil, false)
	for _, rt := range ph.GenerationRoutes() {
		switch rt.Pattern {
		case "POST /v1/messages/count_tokens", "POST /v1/responses":
			continue // documented pre-existing exceptions (see above)
		}
		path := strings.TrimPrefix(rt.Pattern, "POST ")
		if ep := fedEndpointFor(path); ep != "" {
			continue // metered over fed
		}
		if !proxy.IsFedRefusedPath(path) {
			t.Errorf("generation route %s is neither metered by fedEndpointFor nor in FedRefusedPaths — tunneled traffic would be served unmetered", rt.Pattern)
		}
	}
}
