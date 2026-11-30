// Regression test for #70: the edge cancel registry is keyed per backend
// channel, not by request id alone. Request ids are minted per connection,
// so two boxes can mint the same one; under an id-only key the second box's
// request is refused as a "duplicate" (a spurious 502 for an innocent
// client) and a Cancel on one channel aborts the other's work.
package remote

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"llm-relay/internal/fed"
)

// edgeCall is one handler invocation: the channel it arrived on (read back
// off the origin stamp, so the test sees what the pipeline saw) and its
// context, whose cancellation is the observable.
type edgeCall struct {
	backend int64
	ctx     context.Context
}

func waitForCall(t *testing.T, started chan edgeCall, what string) edgeCall {
	t.Helper()
	select {
	case c := <-started:
		return c
	case <-time.After(5 * time.Second):
		t.Fatalf("handler never ran for %s", what)
		return edgeCall{}
	}
}

// drainFrames reads frames until one carries an error (a refusal) or a
// res_end lands, and reports both: the refusal's frame if anything was
// refused, and whether the served request ended normally.
func drainFrames(t *testing.T, client chan string, deadline time.Duration) (refusal string, ended bool) {
	t.Helper()
	timer := time.After(deadline)
	for {
		select {
		case f, ok := <-client:
			if !ok {
				return "", ended
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(f), &m); err != nil {
				t.Fatalf("frame %q is not JSON", f)
			}
			if err, _ := m["error"].(string); err != "" {
				return f, ended
			}
			if m["t"] == "res_end" {
				return "", true
			}
		case <-timer:
			return "", ended
		}
	}
}

func TestEdgeServedKeyIsNamespacedByBackend(t *testing.T) {
	server, client := wsPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := fed.NewConn(server, fed.Options{})
	go c.Serve(ctx)

	started := make(chan edgeCall, 4)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- edgeCall{backend: edgeOriginFrom(r.Context()), ctx: r.Context()}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	r := &Registry{serve: handler, edgeServed: map[edgeServedKey]context.CancelFunc{}}

	// Frames arrive on a reader goroutine so a refusal can never block the
	// pump under test.
	frames := make(chan string, 16)
	go func() {
		for {
			_, data, err := client.Read(ctx)
			if err != nil {
				close(frames)
				return
			}
			frames <- string(data)
		}
	}()

	// One id, two channels: both requests must be served. Under an id-only
	// key the second is refused ("duplicate request id") and its handler
	// never starts.
	r.onEdgeReq(c, 1, "box-a", "192.0.2.1:5",
		&fed.Req{T: fed.TReq, ID: "same", Method: "GET", Path: "/v1/chat/completions"})
	first := waitForCall(t, started, "backend 1")
	r.onEdgeReq(c, 2, "box-b", "192.0.2.1:6",
		&fed.Req{T: fed.TReq, ID: "same", Method: "GET", Path: "/v1/chat/completions"})
	second := waitForCall(t, started, "backend 2 (same id, other channel)")
	if first.backend != 1 || second.backend != 2 {
		t.Fatalf("origin stamps = %d/%d, want 1/2", first.backend, second.backend)
	}
	r.edgeMu.Lock()
	n := len(r.edgeServed)
	r.edgeMu.Unlock()
	if n != 2 {
		t.Fatalf("edgeServed holds %d entries, want both channels' ids to coexist", n)
	}

	// A Cancel on box A's channel aborts A's request and nothing else.
	r.onEdgeCancel(1, &fed.Cancel{T: fed.TCancel, ID: "same"})
	if first.ctx.Err() == nil {
		t.Error("backend 1's request survived its own channel's Cancel")
	}
	if second.ctx.Err() != nil {
		t.Errorf("backend 2's request was cancelled by backend 1's Cancel: %v", second.ctx.Err())
	}
	// A Cancel naming an id another channel owns is inert: the lookup
	// misses instead of reaching into someone else's entry.
	r.onEdgeCancel(3, &fed.Cancel{T: fed.TCancel, ID: "same"})
	if second.ctx.Err() != nil {
		t.Errorf("a Cancel on an unrelated channel cancelled backend 2: %v", second.ctx.Err())
	}

	// Nothing was refused on the way, and backend 1's cancelled request
	// ended normally (res head + res_end, no error).
	f, ended := drainFrames(t, frames, 5*time.Second)
	if f != "" {
		t.Fatalf("a same-id request on another channel was refused: %s", f)
	}
	if !ended {
		t.Error("backend 1's cancelled request never produced a res_end")
	}
}
