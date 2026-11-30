// #84 e2e: a handler panic while serving an edge-forwarded request must
// answer the connector box with a generic "internal error" — the raw panic
// value (which can embed paths, URLs, struct dumps) stays in the server
// log only. The rogue socket reads the ResEnd frame straight off the wire.
package remote_test

import (
	"context"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"llm-relay/internal/fed"
)

func TestRemoteEdgePanicLeaksNothing(t *testing.T) {
	reg, srv, _, token, _ := rogueRegistry(t)
	const marker = "PANIC-MARKER /srv/llm-relay/secrets: postgres://user:pw@db/prod"
	reg.AttachServe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(marker)
	}), nil)

	prev := log.Writer()
	sink := &syncBuf{}
	log.SetOutput(sink)
	defer log.SetOutput(prev)

	ws := dialRogue(t, srv, token)
	defer ws.CloseNow()
	sendHello(t, ws, "v1")

	dctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reqFrame, err := fed.Encode(&fed.Req{T: fed.TReq, ID: "r1", Method: "POST",
		Path: "/v1/chat/completions", Body: []byte(`{"model":"x"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Write(dctx, websocket.MessageText, reqFrame); err != nil {
		t.Fatalf("send req: %v", err)
	}

	// Read frames until the ResEnd arrives: that Error field IS the wire.
	var end *fed.ResEnd
	for end == nil {
		_, data, err := ws.Read(dctx)
		if err != nil {
			t.Fatalf("no ResEnd on the wire: %v", err)
		}
		f, err := fed.Decode(data)
		if err != nil {
			t.Fatalf("decode frame: %v", err)
		}
		if e, ok := f.(*fed.ResEnd); ok {
			end = e
		}
	}
	if end.ID != "r1" {
		t.Fatalf("ResEnd for %q, want r1", end.ID)
	}
	if strings.Contains(end.Error, marker) || strings.Contains(end.Error, "PANIC-MARKER") {
		t.Errorf("panic value reached the wire: %q", end.Error)
	}
	if end.Error != "internal error" {
		t.Errorf("wire error = %q, want the generic %q", end.Error, "internal error")
	}
	// The detail is not lost — it is in the server log (the line the wire
	// copy used to duplicate).
	if !strings.Contains(sink.String(), marker) {
		t.Errorf("panic detail missing from the server log: %q", sink.String())
	}
}
