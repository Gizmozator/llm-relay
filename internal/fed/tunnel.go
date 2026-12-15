// The outbound tunnel (plan 2026-11-22-relay-federation, task 3): one
// tunneled HTTP request per proxy attempt, multiplexed over the peer's
// channel by request id. The proxy's shared Client carries a
// scheme-dispatching transport, so a peer:// or hub:// backend reaches here
// exactly like a dial error reaches the group retry loop: any failure
// before the response head (channel gone, in-flight cap, oversized body) is
// returned as a RoundTrip error, which the pre-first-byte failover already
// knows how to handle.
//
// Routing: a spoke sends hub:// requests to the hub with TargetPeer=0
// ("serve there") and peer:// requests with TargetPeer=<id> ("transit to that
// spoke"). Since ticket #24 the spoke's synthetic URLs name the CONNECTION
// they ride (hub://c<conn>, peer://c<conn>.<id>), so the route picks that one
// of the spoke's N channels. The hub sends peer://<id> straight to that peer
// with TargetPeer=0. OriginPeer is left 0 on the wire: each receiver labels a
// frame with the peer id of the channel it arrived on (a spoke does not know
// its own id; the hub does the relabeling on transit).
package fed

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// newRequestID mints a 128-bit hex id for one tunneled request. Random,
// not sequential: ids from different spokes share the hub's transit space
// and must never collide.
func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on Linux; a failing reader must not
		// take the tunnel down, so fall back to a fixed id. The fallback
		// DEGRADES safety rather than preserving it (#236): a constant id
		// lets two spokes' transits collide in the hub's SHARED transit
		// space — and since #228 the hub REFUSES the re-registration of a
		// live id instead of overwriting it (registerTransit), so the
		// colliding frame answers with a clean duplicate-id refusal
		// instead of the two streams crossing. Unreachable in practice
		// (the entropy source does not fail on the supported platforms):
		// the trade is liveness over uniqueness on a path that cannot fire.
		return "deadbeefdeadbeefdeadbeefdeadbee0"
	}
	return hex.EncodeToString(b[:])
}

// hopByHopOrSecret names the headers that never cross a federation hop in
// either direction: the caller's credentials (each side authenticates its
// own surface — the serving relay applies its own backend keys), and the
// transport framing a peer-supplied value could corrupt (request
// smuggling, fake routing).
func hopByHopOrSecret(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "x-api-key", "cookie", "proxy-authorization",
		"host", "content-length", "connection", "keep-alive", "proxy-connection",
		"te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

// StripRequestHeaders drops what must never cross a federation hop: the
// caller's relay credentials (the serving side applies its own backend keys
// locally), hop-by-hop framing, and Host. Everything else — Content-Type,
// X-Session-Id (affinity must survive the hop), anthropic-version — rides
// through untouched.
func StripRequestHeaders(h http.Header) Headers {
	var out Headers
	for k, vs := range h {
		if hopByHopOrSecret(k) {
			continue
		}
		for _, v := range vs {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}

// WireRequestHeader rebuilds a peer-supplied request header set for the
// local pipeline, dropping everything hopByHopOrSecret names: an honest
// sender already stripped these (StripRequestHeaders), so anything
// arriving is a peer trying to smuggle framing or inject credentials the
// receiver must never accept from the wire. Honest traffic is unaffected.
func WireRequestHeader(h Headers) http.Header {
	out := http.Header{}
	for _, kv := range h {
		if hopByHopOrSecret(kv[0]) {
			continue
		}
		out.Add(kv[0], kv[1])
	}
	return out
}

// hopByHopResponse names the response headers that never ride the return
// trip: hop-by-hop framing (the pipe-delivered body is authoritative, so
// Content-Length goes too) and the relay's own identity headers.
func hopByHopResponse(name string) bool {
	switch strings.ToLower(name) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailer", "transfer-encoding", "upgrade", "content-length",
		"date", "server":
		return true
	}
	return false
}

// ResponseHeaders filters a served response's headers for the return trip:
// hop-by-hop framing goes, Content-Length goes (the pipe-delivered body is
// authoritative), Content-Type and every API-relevant header stays.
func ResponseHeaders(h http.Header) Headers {
	var out Headers
	for k, vs := range h {
		if hopByHopResponse(k) {
			continue
		}
		for _, v := range vs {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}

// WireResponseHeader rebuilds a peer-supplied response header set for the
// local client, dropping what an honest sender already stripped
// (hopByHopResponse): framing a malicious peer must not smuggle into the
// relay's own downstream response.
func WireResponseHeader(h Headers) http.Header {
	out := http.Header{}
	for _, kv := range h {
		if hopByHopResponse(kv[0]) {
			continue
		}
		out.Add(kv[0], kv[1])
	}
	return out
}

// tunnel is the resolved route for one synthetic URL: how to send frames,
// how to open a request-id stream, and when the path died. The hub-side
// variant has no single Conn (the registry resolves the peer per call), so
// the route is closures, not a Conn.
type tunnel struct {
	send   func(Frame) error
	open   func(id string) (<-chan Frame, func(), error)
	done   <-chan struct{}
	target int64 // Req.TargetPeer: 0 = serve at the far end, -linkID = transit to a peering link
	// peering marks a route that ends on (or transits to) a peering link
	// (#46): the FedUser stamp is the hub's own slug, never a username.
	peering bool
}

// tunnelRoute resolves a synthetic URL to its tunnel, ErrNotOnline when
// the channel it rides is not up.
//
// Ticket #24: a spoke's synthetic rows name the CONNECTION they ride
// (hub://c<conn>, peer://c<conn>.<peer>), so the route picks that channel —
// a request for hub B's model never travels down hub A's socket. The hub side
// has one channel per peer and no connections at all.
func (m *Manager) tunnelRoute(u *url.URL) (*tunnel, error) {
	ref, ok := store.ParseSynthetic(u.String())
	if !ok {
		return nil, fmt.Errorf("not a federation scheme: %q", u.Scheme)
	}
	switch ref.Kind {
	case store.FedSchemeHub:
		conn := m.spokeConnFor(ref.ConnID)
		if conn == nil || conn.Closed() {
			return nil, ErrNotOnline
		}
		return &tunnel{send: conn.Send, open: conn.OpenRequest, done: conn.Done()}, nil
	case store.FedSchemePeer:
		if ref.LinkID != 0 {
			// Peering link rows (ticket #46). Hub side: peer://p<link>
			// rides the link channel itself, serve at the partner. Spoke
			// side: peer://c<conn>.p<link> rides the hub connection and
			// transits onward (TargetPeer = -linkID).
			if m.currentRole() == store.FedRoleHub {
				conn := m.peerLinkConn(ref.LinkID)
				if conn == nil || conn.Closed() {
					return nil, ErrNotOnline
				}
				return &tunnel{send: conn.Send, open: conn.OpenRequest,
					done: conn.Done(), peering: true}, nil
			}
			conn := m.spokeConnFor(ref.ConnID)
			if conn == nil || conn.Closed() {
				return nil, ErrNotOnline
			}
			return &tunnel{send: conn.Send, open: conn.OpenRequest, done: conn.Done(),
				target: -ref.LinkID, peering: true}, nil
		}
		if ref.PeerID <= 0 {
			return nil, fmt.Errorf("bad peer backend %q", u.String())
		}
		if m.currentRole() == store.FedRoleHub {
			// Hub → peer: straight to that peer, serve there.
			return &tunnel{
				send: func(f Frame) error { return m.hub.Send(ref.PeerID, f) },
				open: func(id string) (<-chan Frame, func(), error) {
					return m.hub.OpenRequest(ref.PeerID, id)
				},
				done: m.hub.connDone(ref.PeerID),
			}, nil
		}
		// Spoke → peer: via THIS hub connection, transit to <peer>.
		conn := m.spokeConnFor(ref.ConnID)
		if conn == nil || conn.Closed() {
			return nil, ErrNotOnline
		}
		return &tunnel{send: conn.Send, open: conn.OpenRequest, done: conn.Done(),
			target: ref.PeerID}, nil
	}
	return nil, fmt.Errorf("not a federation scheme: %q", u.Scheme)
}

// ResponseStatus validates a wire-carried HTTP status before it reaches
// net/http (ticket #39): a hostile or buggy far side sending status 0 (or
// > 599) would otherwise trip checkWriteHeaderCode downstream — a panic
// recovered per connection, noisy abort. Invalid values answer 502.
func ResponseStatus(code int) int {
	if code < 100 || code > 599 {
		return http.StatusBadGateway
	}
	return code
}

// RoundTripFed answers one peer:// or hub:// request (proxy.FedTransport).
// Errors here are dial-class: the proxy's group walk retries the next
// member on them (plan: the in-flight cap surfaces as a failover signal).
//
// BODY CONTRACT (#235): req.Body must be a FULLY BUFFERED reader. The
// sender-side slot is opened before the body read below, and that read
// carries no context and no deadline — safe only because every production
// caller guarantees completeness up front: the proxy handler reads and caps
// the wire body pre-routing and the walk forwards bytes.NewReader(fwdBody);
// the fed serve side rebuilds from wire-frame bytes; transit pumps frames
// (no HTTP at all). A caller that handed over a LIVE body would let a slow
// client pin a slot for as long as its body stalls — MaxInflight of those
// exhaust the channel's capacity for everyone. Pinned both ways in
// bodydrip235_test.go: the e2e witness shows today's wiring cannot be
// dripped into, and the unit witness quantifies what a live body would do
// if one ever arrived. Do not remove the callers' pre-buffering without
// re-running those pins.
func (m *Manager) RoundTripFed(req *http.Request) (*http.Response, error) {
	tun, err := m.tunnelRoute(req.URL)
	if err != nil {
		return nil, err
	}
	id := newRequestID()
	ch, release, err := tun.open(id)
	if err != nil {
		// ErrTooManyInflight / ErrClosed: a dial error, so the group walk
		// fails over to the next member (plan: cap surfaces as backpressure).
		return nil, err
	}
	var body []byte
	if req.Body != nil {
		body, err = io.ReadAll(io.LimitReader(req.Body, MaxBody+1))
		if err != nil {
			release()
			return nil, err
		}
	}
	if len(body) > MaxBody {
		release()
		// The sentinel lets the proxy walk answer an honest 413 instead of
		// the upstream-down 502 (#316): a size refusal is the client's to
		// act on, not an outage to fail over from. The typed error carries
		// the cap so the client-facing text is derived from this constant,
		// never a second hardcoded spelling (#316 review F1).
		return nil, fmt.Errorf("federation tunnel: request body %d bytes over the %d cap: %w", len(body), MaxBody, &proxy.BodyOverCapError{Cap: MaxBody})
	}
	fedUser := m.attributionFor(req.Context())
	if tun.peering {
		// Peering frames carry the hub's own federation slug, never a
		// username (#46): real usernames never cross a link. The serve
		// side derives the metered identity from the local link row and
		// ignores this field — it exists for logs only.
		fedUser = m.ownFedName()
	}
	frame := &Req{T: TReq, ID: id, TargetPeer: tun.target, Method: req.Method,
		Path: req.URL.Path, Query: req.URL.RawQuery,
		Headers: StripRequestHeaders(req.Header), Body: body,
		FedUser: fedUser}
	if err := tun.send(frame); err != nil {
		release()
		return nil, err
	}
	// Wait for the response head. A ResEnd before any Res is a serving-side
	// failure (unknown model, loop guard, oversize) — surface it as a dial
	// error so failover still applies.
	for {
		select {
		case f := <-ch:
			switch t := f.(type) {
			case *Res:
				pr, pw := io.Pipe()
				go m.pumpTunnel(tun, id, ch, release, pw, req.Context())
				code := ResponseStatus(t.Status)
				return &http.Response{
					Status:     http.StatusText(code),
					StatusCode: code,
					Proto:      "HTTP/1.1",
					ProtoMajor: 1, ProtoMinor: 1,
					Header:        WireResponseHeader(t.Headers),
					Body:          pr,
					ContentLength: -1,
					Request:       req,
				}, nil
			case *ResEnd:
				release()
				if t.Error != "" {
					return nil, fmt.Errorf("federation: %s", t.Error)
				}
				return nil, errors.New("federation: response ended before headers")
			case *ResBody:
				// A body chunk before the response head is a protocol
				// violation (ticket #39): the old silent drop lost the
				// first chunk of a buggy peer's stream without a trace.
				// Surface it as a dial-class error — the group walk fails
				// over and the operator sees why. Tell the far side first
				// (review): without the Cancel it would stream the whole
				// response into a routing id nobody reads.
				_ = tun.send(&Cancel{T: TCancel, ID: id})
				release()
				return nil, fmt.Errorf("federation: body chunk before response head")
			}
			// Anything else before the head is forward-compat noise from a
			// newer peer: ignore (a ResBody is NOT — see above).
		case <-tun.done:
			release()
			return nil, ErrClosed
		case <-req.Context().Done():
			// The consumer hung up before the head: tell the far end (it
			// may already be dialing its upstream) and release the slot.
			_ = tun.send(&Cancel{T: TCancel, ID: id})
			release()
			return nil, req.Context().Err()
		}
	}
}

// attributionFor resolves the FedUser stamp for one outbound Req frame
// (task 4 attribution): the HUB is the authority. A hub-direct consumer
// travels under its own username; a request the hub forwards on a spoke's
// behalf travels under the ORIGIN peer's owner name (the hub holds that
// identity — spoke-local usernames never leave the spoke). A spoke sends
// nothing.
func (m *Manager) attributionFor(ctx context.Context) string {
	if m.currentRole() != store.FedRoleHub {
		return ""
	}
	if fs := proxy.FedServeFrom(ctx); fs != nil {
		if fs.OriginPeer == 0 {
			return ""
		}
		name, err := m.peerOwnerName(fs.OriginPeer)
		if err != nil {
			m.opts.Log.Printf("fed: attribution for origin peer %d: %v", fs.OriginPeer, err)
		}
		return name
	}
	return proxy.RequestUserFrom(ctx)
}

// peerOwnerName resolves a peer's owner username (the hub-side identity
// stamped onto transit frames and transit usage rows).
func (m *Manager) peerOwnerName(peerID int64) (string, error) {
	p, err := store.PeerByID(m.db, peerID)
	if err != nil {
		return "", err
	}
	if p.OwnerUserID == 0 {
		// An ownerless peer is the ordinary case, not a failure: returning
		// "" here (instead of UserByID(0)'s ErrNotFound) keeps the caller's
		// log line for genuine lookup failures.
		return "", nil
	}
	u, err := store.UserByID(m.db, p.OwnerUserID)
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

// pumpTunnel copies routed frames into the response pipe until the stream
// ends, the channel dies, or the consumer's context goes away (then a
// CancelFrame tells the serving side to abort its upstream call).
func (m *Manager) pumpTunnel(tun *tunnel, id string, ch <-chan Frame, release func(), pw *io.PipeWriter, ctx context.Context) {
	defer release()
	defer pw.Close()
	for {
		select {
		case f := <-ch:
			switch t := f.(type) {
			case *ResBody:
				if len(t.Data) == 0 {
					continue
				}
				if len(t.Data) > MaxBody {
					// A non-conforming peer streaming over-cap chunks: abort
					// the pipe AND tell the far side to stop (scan-2 #45) —
					// without the Cancel it keeps streaming into a route id
					// release() is about to unregister, exactly the hole the
					// pipe-write and ctx.Done aborts below do not have.
					_ = tun.send(&Cancel{T: TCancel, ID: id})
					pw.CloseWithError(fmt.Errorf("federation: body chunk %d over cap", len(t.Data)))
					return
				}
				if _, err := pw.Write(t.Data); err != nil {
					// Pipe closed by the consumer: tell the far end to stop
					// generating into a dead request — the request context
					// may still be alive, so ctx.Done would never fire.
					_ = tun.send(&Cancel{T: TCancel, ID: id})
					return // pipe closed by the consumer
				}
			case *ResEnd:
				if t.Error != "" {
					pw.CloseWithError(errors.New(t.Error))
				}
				return
			}
		case <-tun.done:
			pw.CloseWithError(ErrClosed)
			return
		case <-ctx.Done():
			_ = tun.send(&Cancel{T: TCancel, ID: id})
			pw.CloseWithError(ctx.Err())
			return
		}
	}
}

// headersFrom rebuilds an http.Header from wire pairs (repeated keys fold
// back into the slice).
func headersFrom(h Headers) http.Header {
	out := http.Header{}
	for _, kv := range h {
		out.Add(kv[0], kv[1])
	}
	return out
}
