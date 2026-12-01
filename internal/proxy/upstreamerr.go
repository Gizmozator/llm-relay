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

// attemptFailure is one failed candidate of the walk: the backend it tried
// to dial and the failure class derived from the dial error.
type attemptFailure struct {
	backend string
	class   string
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
	// class-only.
	named := tgt.Kind != store.TargetGroup || (tgt.Group != nil && tgt.Group.ExposeMembers)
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
