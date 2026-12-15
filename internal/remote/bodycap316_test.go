// The remote-backend tunnel carries the same body cap as federation
// (fed.MaxBody), so its sender-side refusal must carry the same sentinel:
// an over-cap request routed to a remote backend is the #316 defect class
// on this route too — without proxy.ErrBodyOverCap the walk reports the
// deterministic size refusal as the misleading upstream-down 502.
package remote_test

import (
	"errors"
	"strings"
	"testing"

	"net/http/httptest"

	"llm-relay/internal/fed"
	"llm-relay/internal/proxy"
)

func TestRemoteOverCapRefusalCarriesSentinel(t *testing.T) {
	env, b, _ := newRemoteEnv(t, fastOpts().Options)
	waitFor(t, remoteWaitTimeout, "channel online", func() bool { return env.reg.Online(b.ID) })

	// MaxBody+1 is refused at the sender, classifiably: errors.Is finds the
	// sentinel the proxy walk answers 413 on, and the message names the cap.
	req := httptest.NewRequest("POST", remoteURL(b, "/v1/chat/completions"),
		strings.NewReader(strings.Repeat("x", fed.MaxBody+1)))
	_, err := env.reg.RoundTrip(req)
	if err == nil {
		t.Fatal("over-cap body was accepted")
	}
	if !errors.Is(err, proxy.ErrBodyOverCap) {
		t.Fatalf("over-cap refusal is not ErrBodyOverCap: %v", err)
	}
	if !strings.Contains(err.Error(), "over the") {
		t.Fatalf("refusal does not name the cap: %v", err)
	}
}
