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
// The phrase names no route type — the same sentinel wraps fed-tunnel and
// remote-backend refusals, and neither transport's name belongs in a
// caller-visible string (round-4 O8, #31 discipline).
var ErrBodyOverCap = errors.New("request body exceeds the tunnel body limit")

// classBodyOverCap is the failure class a cap refusal gets: the route is
// healthy, the request is simply too large for it — never "connection
// failed".
const classBodyOverCap = "request too large for this route"

// BodyOverCapError carries the per-frame cap that refused the request, so
// the client-facing 413 can NAME the real limit DERIVED from the refusing
// route's own constant (fed.MaxBody at both wrap sites) instead of a
// second hardcoded spelling in proxy — the message cannot drift from the
// cap that produced it (#316 review F1). It Unwraps to ErrBodyOverCap, so
// classification stays on the sentinel.
type BodyOverCapError struct{ Cap int64 }

func (e *BodyOverCapError) Error() string {
	return fmt.Sprintf("request body exceeds the tunnel body limit (%d bytes)", e.Cap)
}

func (e *BodyOverCapError) Unwrap() error { return ErrBodyOverCap }

// bodyOverCapMessage is the client-facing 413 body for an all-cap-refused
// walk. Two honesty rules bind the number (round-4 O1): it is FLOORED,
// never rounded — the enforced cap is 32 MiB − 4 KiB, and "32 MiB" would
// sit 4 KiB ABOVE the cap, so a client trimming to the advertised limit
// would be refused again, the exact deterministic-retry trap this ticket
// kills; and a cap that floors below 1 MiB names no number at all rather
// than inventing a "(0 MiB)" (or, as nearest-rounding did, a "1 MiB"
// above a 512 KiB cap). The phrasing is route-neutral (round-4 O8): the
// same 413 answers fed-tunnel and remote-backend refusals, and a caller
// has no business learning which transport its request took (#31
// discipline — no addresses, no peer names, no route types). Naming the
// cap itself stays: docs/api-contract.md promises it as a client-facing
// contract, and the advice tells the caller how to shrink.
func bodyOverCapMessage(capBytes int64) string {
	const advice = " — compact the session or drop attachments"
	mib := capBytes >> 20
	if mib <= 0 {
		return "request exceeds the body limit" + advice
	}
	return fmt.Sprintf("request exceeds the %d MiB body limit%s", mib, advice)
}

// attemptFailure is one failed candidate of the walk: the backend it tried
// to dial and the failure class derived from the dial error. overCap marks
// the body-cap refusal apart from dial failures so the walk can answer 413
// when every candidate refused on size alone; capBytes is the cap the
// refusal carried (0 when the error carried none) and feeds the 413 text.
//
// Usage-row asymmetry, stated so nobody "fixes" it (#316 review F5): this
// walk's 413 writes a usage row because the walk attempted an upstream
// call with a resolved model/backend — every terminal walk outcome is
// metered, and the row is what makes the incident countable. The LOCAL
// 64 MiB pre-routing 413 (handle's readBodyBounded check) writes none: it
// fires before model resolution, so there is no model/backend to
// attribute a row to — the same rule as every other pre-routing refusal
// (400/403/404/429), none of which write rows either.
type attemptFailure struct {
	backend  string
	class    string
	overCap  bool
	capBytes int64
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
