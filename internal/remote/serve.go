// Relay-side edge proxy serving (ticket #17): a connected remote-backend
// box may run a local listener (see edge.go) that forwards whatever its
// LAN clients send to /v1/* over the existing backend channel as Req
// frames. This file runs those frames through the relay's OWN proxy mux —
// full pipeline: key auth, catalog, groups, metering, routing to any
// backend — and pumps the answer back as Res/ResBody/ResEnd frames.
//
// This is the mirror image of fed/serve.go, and deliberately NOT a reuse
// of it. The fed path strips Authorization and meters against a synthetic
// federation identity (attribution rides FedUser); the edge path must
// carry the client's sk- key VERBATIM so the relay's own key auth runs
// and usage rows land on the real key and user. The rb- connect token
// authenticates the channel, never a /v1 request. The two paths share
// only the frame codec.
//
// Abuse posture: every forwarded request passes the tier-5 per-channel
// bucket (internal/ratelimit, keyed on the remote-backend id — per-socket
// IP is the wrong key here, one box shares one source for all its users),
// the path gate (/v1/* only), and the loop guard (a request that arrived
// over backend X's channel is never routed back to X — enforced in
// RoundTrip off the context stamp set here).
package remote

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"llm-relay/internal/fed"
	"llm-relay/internal/ratelimit"
)

// AttachServe wires the relay's own proxy mux (edge-forwarded client
// requests run through it) and the tier-5 per-channel limiter
// (ratelimit.NewStore(lim.RemoteChannel, ratelimit.StoreMax)). Mirrors
// fed.Manager.AttachServe: nil-safe until called — a channel that
// connects before the wiring gets an explicit error frame, never a
// panic. Called once at startup, before any connector can reach the
// connect route.
func (r *Registry) AttachServe(h http.Handler, channelLimit *ratelimit.Store) {
	r.serveMu.Lock()
	r.serve, r.channelLim = h, channelLimit
	r.serveMu.Unlock()
}

func (r *Registry) edgeWiring() (http.Handler, *ratelimit.Store) {
	r.serveMu.Lock()
	defer r.serveMu.Unlock()
	return r.serve, r.channelLim
}

// channelLimitKey namespaces the tier-5 store: keys live in one namespace
// per Store, and the "rb:" prefix marks them as remote-backend-channel
// identities (the same convention the other tiers use for their classes).
func channelLimitKey(backendID int64) string {
	return "rb:" + strconv.FormatInt(backendID, 10)
}

// edgeServedKey namespaces the cancel registry by channel (#70). Request ids
// are minted per connection (registry.go's newRequestID), so two boxes may in
// principle mint the same one. Keyed on the id alone, box B's request would be
// refused as a "duplicate" of box A's (a spurious 502 for an innocent client)
// and a Cancel on A's channel would abort B's work — the dedupe and the cancel
// lookup must agree on one id space PER CHANNEL.
type edgeServedKey struct {
	backendID int64
	id        string
}

// onEdgeReq handles a client request forwarded over a backend's channel.
// Runs on the read pump: everything expensive goes to a goroutine.
func (r *Registry) onEdgeReq(c *fed.Conn, backendID int64, backendName, remoteAddr string, f fed.Frame) {
	req, ok := f.(*fed.Req)
	if !ok {
		return
	}
	if len(req.Body) > fed.MaxBody {
		_ = c.Send(&fed.ResEnd{T: fed.TResEnd, ID: req.ID,
			Error: fmt.Sprintf("request body %d bytes over the %d cap", len(req.Body), fed.MaxBody)})
		return
	}
	handler, limiter := r.edgeWiring()
	if handler == nil {
		_ = c.Send(&fed.ResEnd{T: fed.TResEnd, ID: req.ID, Error: "edge serving not wired"})
		return
	}
	// Tier 5 (ticket #18's system, applied here): one bucket per channel,
	// keyed on the authenticated backend id — never the socket IP, which
	// every client behind this box shares. A denial is an honest 429 with
	// Retry-After, delivered as a real response (the client sees a rate
	// limit, not a transport failure).
	if limiter != nil {
		if allow, wait := limiter.Allow(channelLimitKey(backendID), time.Now()); !allow {
			w := &frameWriter{conn: c, id: req.ID}
			w.head(http.StatusTooManyRequests, http.Header{
				"Retry-After":  {strconv.Itoa(max(1, int(math.Ceil(wait.Seconds()))))},
				"Content-Type": {"application/json"},
			})
			_ = w.body([]byte(`{"error":{"message":"rate limit exceeded for this remote channel, slow down","type":"rate_limit_error"}}`))
			w.end()
			log.Printf("remote: edge 429 backend %q (#%d) from %s", backendName, backendID, remoteAddr)
			return
		}
	}
	// Path gate: only the OpenAI surface is forwarded-client territory. The
	// connect endpoint, healthz and MCP live on the same mux but are not for
	// traffic arriving over a backend channel (mirrors the fed frame server's
	// identical gate). It runs here, before the cancel registration below, so
	// a rejected path never leaves a registered-but-never-cleaned entry.
	if !strings.HasPrefix(req.Path, "/v1/") {
		_ = c.Send(&fed.ResEnd{T: fed.TResEnd, ID: req.ID, Error: "path not served over the edge proxy"})
		return
	}
	// Register the cancel func HERE, on the read pump, BEFORE spawning the
	// serving goroutine. Cancel frames are dispatched synchronously on this
	// same pump, so a Cancel that arrives right after this Req (the common
	// case: the LAN client hangs up immediately and edge.go sends Cancel on
	// r.Context().Done()) is handled here — before the spawn. If registration
	// lived inside serveEdgeReq (a different goroutine) the Cancel lookup
	// could run first, find nothing, and drop the cancel, letting the request
	// run to completion and bill a client that is already gone.
	key := edgeServedKey{backendID: backendID, id: req.ID}
	r.edgeMu.Lock()
	if _, dup := r.edgeServed[key]; dup {
		r.edgeMu.Unlock()
		// Two in-flight requests on THIS channel sharing one id: this
		// registration would overwrite the first's cancel, and the first's
		// deferred delete would then remove the SECOND's entry — a later
		// Cancel finds nothing and the request runs to completion billing a
		// client that is already gone (the exact failure the comment above
		// prevents). Refuse the duplicate instead (fed OpenRequest's rule).
		// Another box minting the same id is not a duplicate at all (#70).
		_ = c.Send(&fed.ResEnd{T: fed.TResEnd, ID: req.ID, Error: "duplicate request id"})
		return
	}
	// Made under the lock, after the duplicate check: the loser of the
	// race above must not leak a context it never hands to anyone.
	ctx, cancel := context.WithCancel(context.Background())
	r.edgeServed[key] = cancel
	r.edgeMu.Unlock()
	go r.serveEdgeReq(ctx, cancel, c, handler, backendID, backendName, remoteAddr, req)
}

// serveEdgeReq rebuilds an HTTP request from the frame, runs it through the
// relay's proxy mux, and pumps the answer back as frames. ctx/cancel are made
// by onEdgeReq on the read pump (so a Cancel can always find them) and passed
// in; this goroutine owns their cleanup.
func (r *Registry) serveEdgeReq(ctx context.Context, cancel context.CancelFunc, c *fed.Conn, handler http.Handler, backendID int64, backendName, remoteAddr string, req *fed.Req) {
	// The channel dying aborts everything it was serving: a generation
	// must not keep burning an upstream into a socket that can no longer
	// deliver it.
	watchStop := make(chan struct{})
	go func() {
		select {
		case <-c.Done():
			cancel()
		case <-watchStop:
		}
	}()
	defer func() {
		close(watchStop)
		r.edgeMu.Lock()
		delete(r.edgeServed, edgeServedKey{backendID: backendID, id: req.ID})
		r.edgeMu.Unlock()
		cancel()
	}()

	// The origin stamp feeds the loop guard in RoundTrip: routing may
	// reach every backend EXCEPT the one this request came in on.
	// The LAN client's query string rides the frame (edge.go stamps it);
	// re-attach it or every ?... dies one hop later here — the same
	// guarantee the fed frame server makes for tunneled requests.
	target := "http://edge" + req.Path
	if req.Query != "" {
		target += "?" + req.Query
	}
	httpReq, err := http.NewRequestWithContext(withEdgeOrigin(ctx, backendID),
		req.Method, target, bytes.NewReader(req.Body))
	if err != nil {
		_ = c.Send(&fed.ResEnd{T: fed.TResEnd, ID: req.ID, Error: "bad request: " + err.Error()})
		return
	}
	// Authorization and x-api-key survive verbatim — that is the whole
	// point of this path (the relay's own authKey runs on the client's
	// sk-). Framing headers are still stripped (edgeDropHeader): an
	// authenticated connector is trusted with credentials but not with
	// the relay's request framing.
	httpReq.Header = edgeWireRequestHeader(req.Headers)
	if httpReq.Header.Get("Content-Type") == "" && len(req.Body) > 0 {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	// Metering's client address: the connector box's socket (the honest
	// direct peer). The edge listener emits exactly one X-Forwarded-For —
	// the LAN client it accepted, with any client-supplied XFF dropped — so
	// with TRUST_PROXY_HEADERS on the proxy rule records that real client;
	// with it off the box's address is recorded — exactly what the trust
	// model promises either way.
	if remoteAddr != "" {
		httpReq.RemoteAddr = remoteAddr
	} else {
		httpReq.RemoteAddr = "remote:0"
	}

	w := &edgeWriter{id: req.ID, send: c.Send, status: http.StatusOK}
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("remote: edge request %q panicked: %v", req.ID, rec)
			// The panic value can embed local paths, URLs or struct dumps,
			// and this frame crosses the tunnel to the connector box — the
			// box gets a generic string; the full value stays in the log
			// line above, server-side only (#84).
			//
			// Write a head first (scan-3 #138, the #39 rule for this
			// branch): a panic BEFORE the handler's first WriteHeader
			// would otherwise leave a bare ResEnd — the edge can only
			// answer that as a 502 transport failure, while a genuine
			// server-side panic deserves an honest 500. WriteHeader is
			// once-guarded, so this is a no-op whenever the handler
			// already wrote one.
			w.WriteHeader(http.StatusInternalServerError)
			_ = c.Send(&fed.ResEnd{T: fed.TResEnd, ID: req.ID, Error: "internal error"})
			return
		}
		// A handler that returns without ever writing a head gets net/http's
		// own rule — an explicit 204 (WriteHeader is once-guarded, so this
		// is a no-op whenever the handler wrote anything). Without it the
		// edge saw a bare ResEnd and answered 502 (ticket #39; latent today
		// because every wired handler writes).
		w.WriteHeader(http.StatusNoContent)
		_ = c.Send(&fed.ResEnd{T: fed.TResEnd, ID: req.ID})
		// Channel-attributed access line: which box forwarded what, for
		// whom, and how it ended.
		log.Printf("remote: edge %s %s via backend %q (#%d) from %s: %d",
			req.Method, req.Path, backendName, backendID, remoteAddr, w.status)
	}()
	handler.ServeHTTP(w, httpReq)
}

// onEdgeCancel aborts a forwarded request the connector's client hung up
// on: the edge listener sends Cancel when its local HTTP request dies,
// and cancelling the internal request's context unwinds the whole chain
// (proxy → upstream call → its own tunnel). backendID is the channel the
// frame arrived on — the same namespace the registration used, so a Cancel
// can only ever reach a request that box forwarded (#70).
func (r *Registry) onEdgeCancel(backendID int64, f fed.Frame) {
	cancel, ok := f.(*fed.Cancel)
	if !ok {
		return
	}
	r.edgeMu.Lock()
	fn := r.edgeServed[edgeServedKey{backendID: backendID, id: cancel.ID}]
	r.edgeMu.Unlock()
	if fn != nil {
		fn()
	}
}

// edgeWriter turns one proxy-mux response into Res/ResBody/ResEnd frames
// on the backend channel: WriteHeader becomes the Res head, every Write
// one or more ResBody chunks (each send already ships, so Flush is a
// no-op), and the handler returning is the ResEnd. Same shape as the fed
// frame server's servedWriter, kept separate so the two paths can drift
// without entangling.
type edgeWriter struct {
	id     string
	send   func(fed.Frame) error
	header http.Header
	once   sync.Once
	status int
	bad    bool
}

func (w *edgeWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *edgeWriter) WriteHeader(code int) {
	w.once.Do(func() {
		w.status = code
		if err := w.send(&fed.Res{T: fed.TRes, ID: w.id, Status: code,
			Headers: fed.ResponseHeaders(w.header)}); err != nil {
			w.bad = true
		}
	})
}

func (w *edgeWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if w.bad {
		return 0, fed.ErrClosed
	}
	n := len(p)
	for len(p) > 0 {
		// Shared res_body policy (#316 F7): the relay's non-streaming
		// path buffers the whole reply and writes it in ONE call here,
		// so a MaxBody-granular chunk would ride the connector link as a
		// single ~42.7 MiB frame — the slow-link death O6 targets.
		c := min(len(p), fed.ResBodyChunk)
		if err := w.send(&fed.ResBody{T: fed.TResBody, ID: w.id, Data: p[:c]}); err != nil {
			w.bad = true
			return 0, err
		}
		p = p[c:]
	}
	return n, nil
}

func (w *edgeWriter) Flush() {}

var (
	_ http.ResponseWriter = (*edgeWriter)(nil)
	_ http.Flusher        = (*edgeWriter)(nil)
)

// ------------------------------------------------------------- headers

// edgeDropHeader names the headers that never cross the edge tunnel in
// either direction: transport framing a spoofed value could use for
// request smuggling, and cookies (the relay's /v1 surface is bearer-key
// authenticated; cookies have no business here). Authorization and
// x-api-key are deliberately NOT in the list — the whole point of the
// edge path is that the client's sk- reaches the relay's own key auth
// verbatim (the fed path strips both; this path must not).
func edgeDropHeader(name string) bool {
	switch strings.ToLower(name) {
	case "host", "content-length", "connection", "keep-alive", "proxy-authenticate",
		"proxy-authorization", "proxy-connection", "te", "trailer", "transfer-encoding",
		"upgrade", "cookie":
		return true
	}
	return false
}

// edgeRequestHeaders serializes the listener's request headers onto the
// Req frame verbatim except for edgeDropHeader and the client-IP
// attribution headers (X-Forwarded-For / X-Real-IP). Those two are dropped
// here on purpose: the connector can attest only to its OWN direct peer, so
// a LAN client's self-reported XFF must not cross the tunnel — otherwise the
// relay (with TRUST_PROXY_HEADERS on) would attribute the request from a
// header the connector never attested — the trust contract is exactly one
// attested line, and proxy.clientIP reads the rightmost entry of the last
// line.
// forward() re-adds exactly one XFF: the socket peer the connector saw.
func edgeRequestHeaders(h http.Header) fed.Headers {
	var out fed.Headers
	for k, vs := range h {
		if edgeDropHeader(k) {
			continue
		}
		switch strings.ToLower(k) {
		case "x-forwarded-for", "x-real-ip":
			continue // client-claimed IP: the edge replaces it with its peer
		}
		for _, v := range vs {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}

// edgeWireRequestHeader rebuilds a frame's header set for the local proxy
// mux. The sender is an authenticated connector, but the framing strip is
// kept as defense in depth: a compromised box must not smuggle framing
// into the relay's pipeline. Credentials pass — that is the contract.
//
// The client-IP attribution headers get the same treatment as the
// connector side (scan-3 #138): X-Real-IP and Forwarded are dropped here
// too, so a compromised connector cannot poison them (with
// TRUST_PROXY_HEADERS on, X-Real-IP/Forwarded would ride to the upstream
// as connector-forged attribution). X-Forwarded-For is the ONE header the
// contract attests: the honest edge listener emits exactly one line — the
// socket peer it accepted — and the relay trusts it exactly as it trusts
// any configured front proxy (a compromised connector lying about its own
// direct peer is the same tolerated failure as a trusted proxy lying;
// proxy.clientIP reads the rightmost entry of the last line).
func edgeWireRequestHeader(h fed.Headers) http.Header {
	out := http.Header{}
	for _, kv := range h {
		if edgeDropHeader(kv[0]) {
			continue
		}
		switch strings.ToLower(kv[0]) {
		case "x-real-ip", "forwarded":
			continue // attribution outside the attested-XFF contract
		}
		out.Add(kv[0], kv[1])
	}
	return out
}

// ------------------------------------------------------------- origin

type edgeOriginKey struct{}

// withEdgeOrigin stamps the backend channel a forwarded client request
// arrived on onto the internal request's context. RoundTrip reads it to
// refuse routing the request back to its origin — the loop guard,
// receiver-derived like the fed path's OriginPeer (the frame's own
// origin fields are never trusted).
func withEdgeOrigin(ctx context.Context, backendID int64) context.Context {
	return context.WithValue(ctx, edgeOriginKey{}, backendID)
}

// edgeOriginFrom returns the origin backend id (0 = ordinary traffic).
func edgeOriginFrom(ctx context.Context) int64 {
	id, _ := ctx.Value(edgeOriginKey{}).(int64)
	return id
}
