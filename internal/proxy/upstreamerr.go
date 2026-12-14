// Upstream dial-failure reporting for the dashboard chat page (#101).
//
// When every candidate of the failover walk fails to dial, the answer is a
// 502. Ordinary /v1 traffic keeps the exact generic phrase — #31 disclosure
// discipline: a normal caller must learn nothing about the relay's internal
// wiring from an error body. Dashboard chat is a debug tool (#87): it should
// surface what the server log knows, so the chat answer carries the
// per-attempt failure CLASS (connection refused / i/o timeout / DNS / TLS /
// other) and names backends only where the requester could already see them:
//
//   - a plain model's backend — every successful chat reply already echoes
//     it in X-Relay-Backend (see the header discipline in handle);
//   - an expose_members pool's members — exposure is exactly the promise
//     that the member names are not secret.
//
// A hidden-membership group keeps its members internal wiring: the answer
// lists the classes only ("tried 2 candidates: connection refused, i/o
// timeout") — the requester learns WHY the pool is down without learning WHO
// is inside it. The full dial errors (addresses, internals) stay in the log.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"

	"llm-relay/internal/store"
)

// ErrBodyOverCap marks a candidate that refused the request because its
// body is larger than the federation tunnel's per-frame cap. The fed
// tunnel wraps this sentinel when it refuses an over-cap body at the
// sender (internal/fed/tunnel.go); the sentinel lives HERE because the
// proxy must not import internal/fed (fed imports proxy — keep that
// direction). A cap refusal is a request-size problem, not an upstream
// outage: the walk answers 413 when every candidate refused this way (#316).
var ErrBodyOverCap = errors.New("request body exceeds the federation body limit")

// classBodyOverCap is the failure class a cap refusal gets: the route is
// healthy, the request is simply too large for it — never "connection
// failed".
const classBodyOverCap = "request too large for this route"

// bodyOverCapMessage is the client-facing 413 body for an all-cap-refused
// walk. Naming the cap keeps #31 disclosure discipline (no addresses, no
// peer names — the limit is a client-facing contract) and the advice tells
// the caller how to shrink. "32 MiB" mirrors fed.MaxBody (32 MiB − 4 KiB,
// rounded to the MiB the client can act on): the proxy cannot import
// internal/fed, so the spelling lives here — change both together.
const bodyOverCapMessage = "request exceeds the federation body limit (32 MiB) — compact the session or drop attachments"

// attemptFailure is one failed candidate of the walk: the backend it tried
// to dial and the failure class derived from the dial error. overCap marks
// the body-cap refusal apart from dial failures so the walk can answer 413
// when every candidate refused on size alone.
type attemptFailure struct {
	backend string
	class   string
	overCap bool
}

// allBodyOverCap reports whether every failed candidate of the walk
// refused the request body at the federation cap. With no dial failure in
// the set, "upstream unavailable" would be a lie — the honest answer is
// 413 (#316).
func allBodyOverCap(attempts []attemptFailure) bool {
	if len(attempts) == 0 {
		return false
	}
	for _, a := range attempts {
		if !a.overCap {
			return false
		}
	}
	return true
}

// classConnRefused is the failure class a refused dial gets. Single-sourced
// so the engine hint in upstreamUnavailableMessage cannot drift from what
// dialFailureClass actually emits (a reword moves both together).
const classConnRefused = "connection refused"

// dialFailureClass maps a dial/round-trip failure to a short, caller-safe
// class name. Matching is deliberately coarse: the class is a diagnosis hint
// for the chat page, never a leak of the wrapped internals (those go to the
// server log). Typed checks come first; the string fallbacks catch what the
// stdlib only spells out in messages (DNS wording, TLS alerts).
func dialFailureClass(err error) string {
	if errors.Is(err, ErrBodyOverCap) {
		return classBodyOverCap
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "DNS lookup failed"
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return classConnRefused
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "i/o timeout"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "i/o timeout"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "connection refused"):
		return classConnRefused
	case strings.Contains(msg, "no such host"):
		return "DNS lookup failed"
	case strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:"):
		return "TLS handshake failed"
	}
	return "connection failed"
}

// upstreamUnavailableMessage builds the 502 body for a walk where every
// candidate failed to dial. chat=false keeps the historical generic phrase
// byte-for-byte; chat=true enriches per the disclosure rules documented at
// the top of this file.
func upstreamUnavailableMessage(tgt *store.Target, attempts []attemptFailure, chat bool) string {
	const generic = "upstream unavailable"
	if !chat || len(attempts) == 0 {
		return generic
	}
	// Same visibility test as the X-Relay-Backend echo in handle: names the
	// requester already sees may be repeated here; hidden membership stays
	// class-only. All three consumers share memberNamesVisible.
	named := memberNamesVisible(tgt)
	parts := make([]string, 0, len(attempts))
	for _, a := range attempts {
		if named {
			parts = append(parts, a.backend+": "+a.class)
		} else {
			parts = append(parts, a.class)
		}
	}
	if !named && len(parts) > 1 {
		// "candidates", not "backends": the count is walk attempts (model
		// rows), and several members can share one box — the number must
		// not overstate how many machines were dialed.
		return fmt.Sprintf("%s — tried %d candidates: %s", generic, len(parts), strings.Join(parts, ", "))
	}
	msg := generic + " — " + strings.Join(parts, ", ")
	if len(attempts) == 1 && attempts[0].class == classConnRefused {
		msg += " (is the engine running?)"
	}
	return msg
}
