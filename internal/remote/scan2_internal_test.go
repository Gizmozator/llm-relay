// Regression tests for the scan-2 Go fix batch (remote edge): a duplicate
// in-flight request id on the edge proxy is refused, not silently
// registered over the live entry (#62).
package remote

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"llm-relay/internal/fed"
)

// [62] edgeServed is keyed by the frame-supplied id, per channel (#70). Two
// in-flight requests on one channel sharing an id: the second registration
// overwrites the first's
// cancel, and the first's deferred delete then removes the SECOND's entry
// — a later Cancel finds nothing and the request runs to completion,
// billing a client that is already gone (the exact failure the
// registration comment prevents). The duplicate must be refused and the
// live entry left untouched.
func TestEdgeRefusesDuplicateRequestID(t *testing.T) {
	server, client := wsPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := fed.NewConn(server, fed.Options{})
	go c.Serve(ctx)

	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block // hold any request that actually starts
	})
	r := &Registry{
		serve:      handler,
		edgeServed: map[edgeServedKey]context.CancelFunc{},
	}

	// Seed the live entry (the first request's cancel) and hand the
	// duplicate frame to the pump handler directly.
	sentinel := func() {}
	r.edgeMu.Lock()
	r.edgeServed[edgeServedKey{backendID: 1, id: "dup"}] = sentinel
	r.edgeMu.Unlock()

	r.onEdgeReq(c, 1, "box", "192.0.2.1:5",
		&fed.Req{T: fed.TReq, ID: "dup", Method: "GET", Path: "/v1/chat/completions"})

	// The refusal rides the wire as a ResEnd with an error.
	readDone := make(chan string, 1)
	go func() {
		_, data, err := client.Read(ctx)
		if err != nil {
			readDone <- ""
			return
		}
		readDone <- string(data)
	}()
	var frame string
	select {
	case frame = <-readDone:
	case <-time.After(3 * time.Second):
		t.Fatal("duplicate id produced no refusal frame")
	}
	var f map[string]any
	if err := json.Unmarshal([]byte(frame), &f); err != nil {
		t.Fatalf("refusal frame %q: %v", frame, err)
	}
	if f["t"] != "res_end" || f["id"] != "dup" || f["error"] == nil || f["error"] == "" {
		t.Fatalf("refusal frame = %q, want res_end id=dup with an error", frame)
	}

	// The live entry survived untouched (not overwritten by the duplicate).
	r.edgeMu.Lock()
	cur := r.edgeServed[edgeServedKey{backendID: 1, id: "dup"}]
	r.edgeMu.Unlock()
	if reflect.ValueOf(cur).Pointer() != reflect.ValueOf(sentinel).Pointer() {
		t.Fatal("the duplicate overwrote the in-flight cancel entry")
	}
}
