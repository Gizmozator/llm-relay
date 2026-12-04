// Connector-side edge proxy (ticket #17): an OPT-IN local listener that
// turns the headless box into a LAN-side gateway. Clients on the remote
// network point at this listener instead of the relay; whatever they send
// to /v1/* is forwarded over the existing remote-backend channel as a Req
// frame, and the relay runs it through its full proxy — key auth, catalog,
// groups, metering, routing. The client's sk- key rides verbatim; the rb-
// connect token authenticates the channel, never a /v1 request.
//
// DDoS design rules (the owner's, from ticket #17):
//
//   - Bind 127.0.0.1 by default: a bare port or ":port" gets the loopback
//     host. Only an explicit host (0.0.0.0, a LAN address) binds elsewhere,
//     and that is a loud operator decision — the relay cannot defend a
//     public connector box (README carries the warning).
//   - Fail fast, never queue: the channel's fed.MaxInflight tunnel slots
//     are claimed with OpenRequest's non-blocking semaphore; when they are
//     full the listener answers 503 immediately. A flood finds no local
//     backlog to pile into.
//   - Local pre-auth caps: concurrency (edgeMaxConcurrent), read/header
//     timeouts and a body-size limit — cheap, applied before any server
//     round-trip, and together they blunt slow-loris.
//
// Cancel propagates both ways on the stream: the local client hanging up
// sends a Cancel frame (the relay aborts the served request), and the
// channel dying ends the stream.
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"llm-relay/internal/fed"
)

const (
	// edgeMaxConcurrent is the pre-auth local concurrency cap: beyond it
	// requests are shed with 503, never queued. It sits above the
	// channel's fed.MaxInflight so the channel, not this cap, is the
	// usual bound — its job is bounding local work (body reads, pumps)
	// before the channel check even runs.
	edgeMaxConcurrent = 64
	// edgeReadHeaderTimeout / edgeReadTimeout bound slow-loris: headers
	// must arrive within 15 s and the whole request body within 120 s
	// (the body is also size-capped at fed.MaxBody). No WriteTimeout:
	// SSE streams must survive.
	edgeReadHeaderTimeout = 15 * time.Second
	edgeReadTimeout       = 120 * time.Second
	edgeIdleTimeout       = 120 * time.Second
	// DefaultEdgeHeadTimeout is the shipped default for the head-wait
	// deadline (#62). It sits deliberately ABOVE the longest legitimate
	// non-streaming generation (the relay's proxy client has no
	// response-header timeout on purpose — 10+ min requests are normal),
	// so only a true stall — a wedged-but-connected upstream that never
	// sends headers — ever reaches it. The PROXY_HEAD_TIMEOUT_SECONDS
	// envDefault must match; a config test guards the pairing.
	DefaultEdgeHeadTimeout = 15 * time.Minute
	// DefaultEdgeBodyIdleTimeout is the shipped default for the
	// inter-chunk idle bound (#79). It arms only AFTER the first body
	// byte has been forwarded: silence before that is a legitimate long
	// non-streaming generation (headers arrive, the engine computes for
	// minutes, then the body), silence after it never is — SSE streams
	// send chunks or keepalives (the relay itself keepalives every 20 s)
	// and non-streaming bodies arrive in one burst. The 5 min default
	// stays generous for reasoning engines that gap between chunks. The
	// PROXY_BODY_IDLE_TIMEOUT_SECONDS envDefault must match; a config
	// test guards the pairing.
	DefaultEdgeBodyIdleTimeout = 5 * time.Minute
	// DefaultEdgeMaxResponse is the shipped default for the hard TOTAL
	// cap on one forwarded response (#79): head wait + pump together.
	// It bounds the two cases the idle timeout cannot reach — an engine
	// that sends headers then freezes before the first body byte
	// forever, and a slow-drip stream that keeps resetting the idle
	// timer. One hour sits above any honest generation. The
	// PROXY_MAX_RESPONSE_SECONDS envDefault must match; a config test
	// guards the pairing.
	DefaultEdgeMaxResponse = time.Hour
)

// Edge is the connector's local proxy listener. One Edge survives
// reconnects: runOnce publishes each live channel to it (attach) and
// unpublishes it on death (detach); between channels the listener answers
// 502 — fail fast, no local queue waiting for the redial.
type Edge struct {
	// Addr is the normalized host:port the listener binds.
	Addr string
	logf func(string, ...any)
	// headTimeout bounds how long a forwarded request waits for the
	// relay's response head (#62); <= 0 disables the bound.
	headTimeout time.Duration
	// bodyIdleTimeout bounds silence between body bytes once the first
	// byte has been forwarded (#79); <= 0 disables the bound. It never
	// arms before the first byte — pre-first-byte silence is a
	// legitimate long generation.
	bodyIdleTimeout time.Duration
	// maxResponse caps the whole forwarded response — head wait plus
	// pump together (#79); <= 0 disables the cap.
	maxResponse time.Duration

	slots chan struct{} // pre-auth concurrency cap

	mu   sync.Mutex
	conn *fed.Conn
}

// NewEdge resolves the PROXY_LISTEN value. An empty value is the caller's
// signal to not build an Edge at all (the connector binds nothing unless
// asked); here it is an error so a misconfigured call cannot silently
// create a listener-less Edge. headTimeout bounds how long a forwarded
// request waits for the relay's response head (#62, PROXY_HEAD_TIMEOUT_
// SECONDS); bodyIdleTimeout bounds inter-chunk silence once the first body
// byte has been forwarded (#79, PROXY_BODY_IDLE_TIMEOUT_SECONDS);
// maxResponse caps the whole response, head wait plus pump (#79,
// PROXY_MAX_RESPONSE_SECONDS). Each <= 0 disables its bound and waits
// forever, the pre-#62/#79 behavior.
func NewEdge(listen string, headTimeout, bodyIdleTimeout, maxResponse time.Duration,
	logf func(string, ...any)) (*Edge, error) {
	addr, err := normalizeEdgeAddr(listen)
	if err != nil {
		return nil, err
	}
	if logf == nil {
		logf = log.Printf
	}
	return &Edge{Addr: addr, logf: logf, headTimeout: headTimeout,
		bodyIdleTimeout: bodyIdleTimeout, maxResponse: maxResponse,
		slots: make(chan struct{}, edgeMaxConcurrent)}, nil
}

// normalizeEdgeAddr resolves the PROXY_LISTEN value to a host:port. A
// bare port ("8080") or ":port" binds loopback — the default is NEVER a
// public bind. Only an explicit host binds elsewhere: "0.0.0.0:8080" or a
// concrete address mean "I know what I am doing" (see the README warning:
// the relay cannot defend a public connector box).
func normalizeEdgeAddr(listen string) (string, error) {
	v := strings.TrimSpace(listen)
	if v == "" {
		return "", errors.New("edge: empty listen address")
	}
	if !strings.Contains(v, ":") {
		v = "127.0.0.1:" + v
	} else if strings.HasPrefix(v, ":") {
		v = "127.0.0.1" + v
	}
	host, port, err := net.SplitHostPort(v)
	if err != nil {
		return "", fmt.Errorf("edge: bad PROXY_LISTEN %q: %w", listen, err)
	}
	if host == "" {
		return "", fmt.Errorf("edge: bad PROXY_LISTEN %q", listen)
	}
	// Reject a non-numeric port here rather than at bind time: a typo in
	// the env file should name itself at boot, not surface as an opaque
	// "listen tcp: unknown port" from net.Listen.
	p, err := strconv.Atoi(port)
	if err != nil || p < 0 || p > 65535 {
		return "", fmt.Errorf("edge: bad PROXY_LISTEN %q: invalid port %q", listen, port)
	}
	return net.JoinHostPort(host, port), nil
}

// attach publishes a live channel to the listener (runOnce, after the
// handshake). A reconnect simply replaces the old channel.
func (e *Edge) attach(c *fed.Conn) {
	e.mu.Lock()
	e.conn = c
	e.mu.Unlock()
}

// detach drops the channel only if it still names c — the same CAS rule
// the registry's unregister uses: a replaced channel must not be evicted
// by the old one's exit.
func (e *Edge) detach(c *fed.Conn) {
	e.mu.Lock()
	if e.conn == c {
		e.conn = nil
	}
	e.mu.Unlock()
}

func (e *Edge) current() *fed.Conn {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.conn
}

// Serve binds the listener and serves until ctx is done. A bind failure
// returns to the caller — main treats it as fatal: an operator who asked
// for the edge expects it to actually be up, not silently absent.
func (e *Edge) Serve(ctx context.Context) error {
	srv := &http.Server{
		Addr:              e.Addr,
		Handler:           e.Handler(),
		ReadHeaderTimeout: edgeReadHeaderTimeout,
		ReadTimeout:       edgeReadTimeout,
		IdleTimeout:       edgeIdleTimeout,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	e.logf("headless: edge proxy listening on %s (LAN clients point their /v1 here)", e.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Handler exposes the listener's handler (bound or test-wrapped).
func (e *Edge) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", e.forward)
	return mux
}

// forward serves one client request out over the relay channel.
func (e *Edge) forward(w http.ResponseWriter, r *http.Request) {
	// Path gate: the OpenAI surface only. The listener is a /v1 gateway,
	// not a general proxy onto whatever else the relay might serve.
	if !strings.HasPrefix(r.URL.Path, "/v1/") {
		writeEdgeError(w, http.StatusNotFound, "not found")
		return
	}
	// Pre-auth concurrency cap: shed immediately, never queue.
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	default:
		w.Header().Set("Retry-After", "1")
		writeEdgeError(w, http.StatusServiceUnavailable, "connector at capacity, try again shortly")
		return
	}
	conn := e.current()
	if conn == nil || conn.Closed() {
		w.Header().Set("Retry-After", "1")
		writeEdgeError(w, http.StatusBadGateway, "no relay connection")
		return
	}
	id := newRequestID()
	ch, release, err := conn.OpenRequest(id)
	if err != nil {
		// fed.ErrTooManyInflight: all fed.MaxInflight tunnel slots are
		// busy. Fail fast — 503 now; a flood must find no local backlog
		// to pile into (the whole point of the cap being honest).
		w.Header().Set("Retry-After", "1")
		if errors.Is(err, fed.ErrClosed) {
			writeEdgeError(w, http.StatusBadGateway, "no relay connection")
		} else {
			writeEdgeError(w, http.StatusServiceUnavailable, "relay channel at capacity, try again shortly")
		}
		return
	}
	// Body cap: the tunnel's Req frame limit is fed.MaxBody, so anything
	// larger could never cross — refuse locally with an honest 413
	// instead of paying a round-trip for a transport error.
	//
	// OpenRequest already claimed a fed.MaxInflight slot and registered id
	// in the conn's inflight map; only release() frees both. These error
	// paths return before the frame is ever sent, so they MUST release or
	// every oversized/aborted body burns a slot for the Conn's lifetime —
	// MaxInflight of them wedge the whole tunnel (503 for everyone) and
	// leave the abandoned channel registered so the relay's Res frames
	// route into a dead consumer and stall the read pump. release is
	// sync.Once-guarded, so this is safe even though later paths call it too.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, fed.MaxBody))
	if err != nil {
		release()
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeEdgeError(w, http.StatusRequestEntityTooLarge, "request body over the tunnel cap")
			return
		}
		writeEdgeError(w, http.StatusBadRequest, "could not read request body")
		return
	}
	hdr := edgeRequestHeaders(r.Header)
	// Stamp the direct client's address. edgeRequestHeaders already dropped
	// any client-supplied X-Forwarded-For / X-Real-IP (the connector cannot
	// vouch for what a LAN client claims), so this append is the ONLY
	// X-Forwarded-For on the frame: the relay (with TRUST_PROXY_HEADERS on)
	// sees exactly the socket peer this operator-owned box accepted — the
	// honest meaning of "trust your own proxy."
	if ip, _, perr := net.SplitHostPort(r.RemoteAddr); perr == nil {
		hdr = append(hdr, [2]string{"X-Forwarded-For", ip})
	}
	frame := &fed.Req{T: fed.TReq, ID: id, Method: r.Method,
		// The ESCAPED path rides the frame (scan-3 #138): r.URL.Path is
		// percent-DECODED, so a LAN client could smuggle URL structure
		// into the relay's request rebuild (serve.go builds
		// "http://edge" + req.Path + "?" + req.Query): a request for
		// /v1/models/%3Fx%3D1 decodes to "/v1/models/?x=1" and the
		// injected "?" becomes a query string the client never sent
		// (%23 likewise truncates the path into a fragment). This is
		// exactly the framing the rest of this file refuses to let a
		// client control; EscapedPath is what httputil.ReverseProxy
		// forwards for the same reason.
		Path:    r.URL.EscapedPath(),
		Query:   r.URL.RawQuery,
		Headers: hdr, Body: body}
	// The client may have hung up during the body read: sending the Req
	// then would burn an upstream generation nobody waits for (the head-
	// wait loop below cannot catch this — it never starts).
	if r.Context().Err() != nil {
		release()
		return // the client is gone: nothing to answer
	}
	// Bounded queue wait (scan-3 #138): a bare Send is the one blocking
	// call after the slot is claimed that is bound neither to the request
	// nor to any deadline — a slow-reading relay would park this handler
	// and its fed.MaxInflight slot for the writer's full WriteTimeout.
	// The bound sheds with an honest 502 instead.
	if err := conn.SendTimeout(frame, sendQueueBudget); err != nil {
		release()
		writeEdgeError(w, http.StatusBadGateway, "relay channel unavailable")
		return
	}
	// Wait for the response head. A ResEnd before any Res is a serving-
	// side refusal (path gate, oversized body, edge not wired) — surface
	// it as a 502 with the reason.
	//
	// The wait needs its OWN deadline (#62): the relay's proxy client
	// deliberately has no response-header timeout (generations run for
	// minutes), so a stalled-but-alive upstream ships no head at all — and
	// without a timer this loop would pin the request goroutine plus one
	// of the fed.MaxInflight tunnel slots forever. MaxInflight stalls wedge
	// the channel for ALL relay-side routing, not just this request. The
	// bound is generous by design (default 15 min): a late head is
	// legitimate for long non-streaming generations, only a true stall
	// reaches it. The pump below has its own bounds (#79) — long SSE
	// streams must survive the head timer.
	var headTimer *time.Timer
	if e.headTimeout > 0 {
		headTimer = time.NewTimer(e.headTimeout)
		defer headTimer.Stop()
	}
	var headC <-chan time.Time // nil when the bound is disabled: never fires
	if headTimer != nil {
		headC = headTimer.C
	}
	// The hard TOTAL cap (#79) spans the head wait AND the pump: it
	// starts here and is never stopped at head arrival — the pump keeps
	// selecting on the same timer. It catches what the pump's idle bound
	// cannot: an engine that headers then freezes before the first body
	// byte forever, and a slow-drip stream that keeps resetting the
	// idle timer.
	var totalTimer *time.Timer
	if e.maxResponse > 0 {
		totalTimer = time.NewTimer(e.maxResponse)
		defer totalTimer.Stop()
	}
	var totalC <-chan time.Time // nil when the cap is disabled: never fires
	if totalTimer != nil {
		totalC = totalTimer.C
	}
	for {
		select {
		case f := <-ch:
			switch t := f.(type) {
			case *fed.Res:
				if headTimer != nil {
					headTimer.Stop()
				}
				pumpEdgeResponse(w, e, conn, id, ch, release, t, r.Context(), totalTimer)
				return
			case *fed.ResEnd:
				release()
				if t.Error != "" {
					writeEdgeError(w, http.StatusBadGateway, t.Error)
				} else {
					writeEdgeError(w, http.StatusBadGateway, "relay ended the response before headers")
				}
				return
			}
		case <-headC:
			// No head within the bound: the channel is alive but the relay
			// is stalled behind it. Release the tunnel slot FIRST
			// (sync.Once-guarded, so exactly once): conn.Send can block on
			// a stalled peer's write queue, and freeing the slot is the
			// whole point of this branch — it must never queue behind the
			// Cancel. Then tell the relay to stop serving this request (the
			// Cancel unwinds its proxy call and frees the upstream; a
			// failed send is harmless — the frame is dropped or the channel
			// dies, and this arm already returns), and answer the local
			// client with an honest gateway timeout — same envelope as
			// every other head-wait error path.
			release()
			_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
			e.logf("remote: edge: backend channel %s: request %s got no response head within %s — answering 504",
				e.Addr, id, e.headTimeout)
			writeEdgeError(w, http.StatusGatewayTimeout, "relay did not send response headers within the head timeout")
			return
		case <-totalC:
			// The whole-response cap expired before the head arrived
			// (#79): same release-first-then-Cancel ordering as the
			// head-timeout arm, same honest 504 envelope — the head
			// wait is part of the response, and with the head bound
			// disabled (0) this is the only thing bounding it.
			release()
			_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
			e.logf("remote: edge: backend channel %s: request %s exceeded the %s max response time before the head — answering 504",
				e.Addr, id, e.maxResponse)
			writeEdgeError(w, http.StatusGatewayTimeout, "relay did not complete the response within the max response time")
			return
		case <-conn.Done():
			release()
			writeEdgeError(w, http.StatusBadGateway, "relay channel lost")
			return
		case <-r.Context().Done():
			// The local client hung up before the head. Release the
			// tunnel slot FIRST (scan-3 #138, the head-timeout arm's
			// rule): conn.Send can block on a stalled relay's write
			// queue, and freeing the slot must never queue behind the
			// Cancel. The Cancel tells the relay to stop serving a
			// request nobody waits for; a failed send is harmless.
			release()
			_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
			return
		}
	}
}

// pumpEdgeResponse writes the head and streams the body: every ResBody
// chunk goes to the local client and flushes (SSE must flow live), and
// either side dying sends a Cancel so the relay stops generating into a
// dead stream.
//
// The pump is bounded twice (#79). The inter-chunk idle timer arms only
// after the first body byte has been forwarded — pre-first-byte silence
// is a legitimate long non-streaming generation and stays unbounded —
// and fires when a stream that had started then goes silent past
// bodyIdleTimeout. The totalTimer (nil = no cap) is forward's whole-
// response deadline, still running here. Either expiry ends the stream
// the way a mid-stream ResEnd does — the status line is already out, so
// the honest maximum is a closed stream the client's parser sees die
// rather than hang — after Cancelling the relay off its stalled engine.
func pumpEdgeResponse(w http.ResponseWriter, e *Edge, conn *fed.Conn, id string, ch <-chan fed.Frame, release func(), head *fed.Res, ctx context.Context, totalTimer *time.Timer) {
	defer release()
	var totalC <-chan time.Time // nil when the cap is disabled: never fires
	if totalTimer != nil {
		totalC = totalTimer.C
	}
	// The idle timer does not exist until the first byte goes out: the
	// option-(b) rule is that silence BEFORE the first body byte is
	// legitimate (headers arrive, the engine computes for minutes),
	// silence AFTER it never is.
	var idleTimer *time.Timer
	var idleC <-chan time.Time
	defer func() {
		if idleTimer != nil {
			idleTimer.Stop()
		}
	}()
	for k, vs := range fed.WireResponseHeader(head.Headers) {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	// The status rides the wire from the relay — validate it before handing
	// it to net/http (ticket #39): WriteHeader(0) trips checkWriteHeaderCode
	// and a hostile or buggy relay would abort this connection with a
	// recovered panic per response instead of an honest 502.
	status := fed.ResponseStatus(head.Status)
	if status != head.Status {
		e.logf("remote: edge: relay sent invalid status %d — answering 502", head.Status)
	}
	w.WriteHeader(status)
	fl, _ := w.(http.Flusher)
	if fl != nil {
		fl.Flush()
	}
	for {
		select {
		case f := <-ch:
			switch t := f.(type) {
			case *fed.ResBody:
				if len(t.Data) == 0 {
					continue
				}
				if _, err := w.Write(t.Data); err != nil {
					// Local client hung up mid-stream: release the slot
					// FIRST (scan-3 #138 — the deferred release is
					// Once-guarded; freeing the slot must never queue
					// behind the Cancel), then tell the relay so its
					// upstream call (and metering) sees the hang-up.
					release()
					_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
					return
				}
				if fl != nil {
					fl.Flush()
				}
				// A byte went out: the stream is alive, so the idle
				// bound arms now (first chunk) or restarts (later
				// chunks). Only non-empty chunks count — an empty
				// ResBody forwards nothing the client could observe.
				if e.bodyIdleTimeout > 0 {
					if idleTimer == nil {
						idleTimer = time.NewTimer(e.bodyIdleTimeout)
						idleC = idleTimer.C
					} else {
						idleTimer.Reset(e.bodyIdleTimeout)
					}
				}
			case *fed.ResEnd:
				// t.Error mid-stream leaves the body truncated; the
				// client's parser sees a closed stream — the honest
				// maximum after the status line already went out.
				return
			}
		case <-idleC:
			// The stream had started, then went silent past the bound:
			// never legitimate (SSE keepalives flow every 20 s at worst,
			// non-streaming bodies arrive in one burst). Release the
			// tunnel slot FIRST — same rule as the head-timeout arm:
			// freeing the slot must never queue behind the Cancel — then
			// Cancel so the relay unwinds its stalled engine call, and
			// close the stream (the honest mid-stream truncation).
			release()
			_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
			e.logf("remote: edge: backend channel %s: request %s went silent for %s after the first body byte — ending the stream",
				e.Addr, id, e.bodyIdleTimeout)
			return
		case <-totalC:
			// The whole-response cap expired mid-stream (#79): bounds
			// the slow-drip that keeps resetting the idle timer. Same
			// release-first ordering and honest truncation as the idle
			// arm above.
			release()
			_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
			e.logf("remote: edge: backend channel %s: request %s exceeded the %s max response time — ending the stream",
				e.Addr, id, e.maxResponse)
			return
		case <-conn.Done():
			return
		case <-ctx.Done():
			// Client hung up: release before the Cancel (scan-3 #138),
			// same rule as every other arm — the slot must not wait out
			// a stalled relay's write queue.
			release()
			_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
			return
		}
	}
}

// writeEdgeError mirrors the relay's error envelope so clients see one
// shape from either end of the tunnel.
func writeEdgeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg}})
}
