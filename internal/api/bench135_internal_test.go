// Benchmark network policy (#135): the benchmark carries the backend's API
// key, so it must obey the forwarding path's network rules — no env-proxy,
// no redirect following (same policy as proxy.healthClient / probeTransport,
// #40 and scan2 #48).
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"llm-relay/internal/store"
)

func TestBenchClientNetworkPolicy(t *testing.T) {
	// Structural: an explicit Transport with no Proxy field (a nil
	// Transport means DefaultTransport's ProxyFromEnvironment, which would
	// carry the backend's Authorization through HTTP(S)_PROXY), and a
	// CheckRedirect that refuses.
	tr, ok := benchClient.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatalf("benchClient must run on an explicit Proxy-free Transport, got %#v", benchClient.Transport)
	}
	if benchClient.CheckRedirect == nil {
		t.Fatal("benchClient must set CheckRedirect")
	}
	if err := benchClient.CheckRedirect(nil, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}

	// Behavioral: a 302 upstream surfaces as an upstream error and the
	// redirect target is NEVER dialed — following it would hand the
	// backend's key to a host the operator never configured.
	streamed := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streamed = true
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redir.Close()

	s := &Server{}
	b := &store.Backend{BaseURL: redir.URL}
	if _, err := s.benchStreamRun(context.Background(), b, map[string]any{"stream": true}); err == nil {
		t.Fatal("benchmark followed a redirect (want refusal)")
	}
	if streamed {
		t.Fatal("benchmark reached the redirect target")
	}
}
