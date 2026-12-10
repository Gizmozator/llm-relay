// Lightweight backend reachability check for the live dashboard. The full
// admin probe (discover.go) lists models and is too heavy to run on every
// dashboard poll; this only answers "is the server up".
package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// healthTimeout bounds one reachability check; the dashboard polls often, so
// a dead backend must fail fast.
var healthTimeout = 2 * time.Second

// healthClient mirrors the FORWARDING transport's network policy (#40):
// no env-proxy (the forwarding http.Transport sets no Proxy field, so a
// probe routed through HTTP(S)_PROXY could call a backend "up" that
// forwarding cannot reach — or vice versa), and redirects are refused, not
// followed (forwarding refuses them to keep backend keys off unconfigured
// hosts; a probe that followed a 3xx to a live host would call a
// misconfigured backend up while every forwarded request dies on the 3xx).
// A 3xx from the backend itself still counts as "server alive" via the
// non-5xx rule below — same as forwarding treats it as an answer, not an
// outage.
var healthClient = &http.Client{
	Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConnsPerHost: 2,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Reachable GETs {base}/health and reports whether the backend is up. Any
// non-5xx HTTP answer counts as online — a 401 means the server is alive
// but keyed (same rule as the admin probe). A transport failure or any 5xx
// counts as offline: 503 is the llama.cpp-style "model not loaded", while
// 502/504 typically mean a fronting reverse proxy cannot reach the engine
// at all, which is exactly the outage this probe must surface.
func Reachable(ctx context.Context, baseURL string) error {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(baseURL, "/")+"/health", nil)
	if err != nil {
		return err
	}
	resp, err := healthClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		// Drain a bounded amount so the keep-alive connection returns to
		// the pool instead of being dialed fresh on the next probe.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
	}()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("backend reports error (%d)", resp.StatusCode)
	}
	return nil
}

// probeTimedOut classifies a Reachable failure for the #312 verdict: it is
// true ONLY when the probe's OWN budget (healthTimeout) fired — the engine
// was reachable but too busy to answer /health in time, the "slow, not
// dead" shape. Everything else (dial refused, DNS, a 5xx, a reset) is a
// HARD failure and stays instant-exclusion territory. errors.Is sees through
// the *url.Error that Do wraps the context error in, and through the
// client's own deadline layering, so a genuinely-down engine (whose dial is
// refused in microseconds, never reaching the deadline) classifies HARD.
//
// This is the seam the ticket's symmetry problem lives at: a connection-
// refused and a context-deadline are NOT the same fact about the engine,
// and the health cache must not treat them identically.
func probeTimedOut(err error) bool {
	return err != nil && errors.Is(err, context.DeadlineExceeded)
}
