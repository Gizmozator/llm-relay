// Client side of the remote-backend channel (plan 2026-11-24-remote-backend-v1):
// the headless box's connector. It dials the relay's /remote/v1/connect with
// the rb- token, then serves req frames against its local engine: the relay
// rewrites the model name and POSTs to remote://<id>/v1/...; the connector
// forwards method + path + body to ENGINE_URL and streams the answer back as
// res/res_body/res_end frames. Cancel frames abort in-flight engine calls.
//
// The connector is a dumb pipe by design: no catalog, no pricing, no state.
// It only ever talks to the relay it was configured with and to its one
// engine URL, and it restricts served paths to /v1/* and /health so a
// hostile or compromised relay cannot use the tunnel to probe its LAN.
package remote

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"llm-relay/internal/fed"
	"llm-relay/internal/tlscert"
	buildver "llm-relay/internal/version"
)

// ClientConfig is one connector's whole configuration.
type ClientConfig struct {
	ServerURL   string // relay root, e.g. http://relay.example.fi:8080
	Token       string // rb- connect token (shown once at backend create)
	EngineURL   string // local engine root, e.g. http://localhost:8080
	EngineToken string // optional upstream API key, sent as Authorization: Bearer
	// Pin is the optional relay certificate fingerprint ("sha256:<hex>"):
	// required in practice for self-signed relays (plan
	// 2026-11-24-remote-tls-v1); empty means normal CA verification, which
	// is the reverse-proxy-with-real-cert case.
	Pin     string
	Name    string // hello identity (default: hostname set by caller)
	Version string
	// Edge, when non-nil, is the opt-in local proxy listener (PROXY_LISTEN,
	// ticket #17): runOnce publishes each live channel to it and unpublishes
	// it on death, so LAN clients can reach the relay through this box.
	// nil (the default) keeps the connector binding nothing.
	Edge *Edge
	// Options tunes the channel (dial timeout, backoff ladder, ping).
	Options fed.Options
}

// RunClient connects and serves until ctx is cancelled, redialing with
// jittered exponential backoff (same ladder as the federation dialer). It
// only returns when ctx is done.
func RunClient(ctx context.Context, c ClientConfig, logf func(string, ...any)) error {
	if logf == nil {
		logf = log.Printf
	}
	if c.Options.InstanceName == "" {
		c.Options.InstanceName = orDefaultStr(c.Name, "llm-relay-headless")
	}
	if c.Options.Version == "" {
		c.Options.Version = orDefaultStr(c.Version, "dev")
	}
	o := c.Options.WithDefaults()
	backoff := o.BackoffMin
	for {
		started := time.Now()
		err := runOnce(ctx, c, o, logf)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(started) >= o.StableAfter {
			backoff = o.BackoffMin // a held connection resets the ladder
		}
		sleep := backoff/2 + time.Duration(rand.Int63n(int64(backoff/2)+1))
		logf("headless: relay link down (%v); redial in %s", err, sleep.Round(time.Millisecond))
		select {
		case <-time.After(sleep):
		case <-ctx.Done():
			return ctx.Err()
		}
		if backoff *= 2; backoff > o.BackoffMax {
			backoff = o.BackoffMax
		}
	}
}

// runOnce performs one full connect: upgrade, hello/hello_ack, then serve
// frames until the channel dies.
func runOnce(ctx context.Context, c ClientConfig, o fed.Options, logf func(string, ...any)) error {
	// Hard TLS rule (plan 2026-11-24-remote-tls-v1): the connect token and
	// all tunneled traffic ride this URL — cleartext is never acceptable.
	// config.Load already refuses a non-https RELAY_URL at boot; this is the
	// belt-and-braces check so RunClient is safe for any caller, mirroring
	// the spoke dialer.
	if !strings.HasPrefix(c.ServerURL, "https://") {
		return fmt.Errorf("relay URL %q is not https://: remote connections require TLS", c.ServerURL)
	}
	url := strings.TrimSuffix(c.ServerURL, "/") + "/remote/v1/connect"
	tlsCfg, err := tlscert.DialConfig(c.Pin)
	if err != nil {
		return fmt.Errorf("relay pin: %w", err)
	}
	dialOpts := &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.Token}},
	}
	if tlsCfg != nil {
		// coder/websocket takes TLS via the HTTP client's transport.
		dialOpts.HTTPClient = &http.Client{Transport: &http.Transport{TLSClientConfig: tlsCfg}}
	}
	dctx, dcancel := context.WithTimeout(ctx, o.DialTimeout)
	ws, _, err := websocket.Dial(dctx, url, dialOpts)
	dcancel()
	if err != nil {
		return fmt.Errorf("dial %s: %w", url, err)
	}
	// Bound the socket BEFORE the handshake reads: hello_ack has
	// authenticated nothing yet, and the Conn's own SetReadLimit only lands
	// after the handshake.
	ws.SetReadLimit(fed.ReadLimit)
	if err := handshakeClient(ctx, ws, o, logf); err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "handshake failed")
		return err
	}
	conn := fed.NewConn(ws, o)
	// The edge listener (if configured) rides this channel: publish it now
	// that the handshake proved the relay, unpublish when it dies. The
	// detach CAS in Edge.detach keeps a replaced channel safe (see the
	// registry's unregister for the same rule).
	if c.Edge != nil {
		c.Edge.attach(conn)
		defer c.Edge.detach(conn)
	}
	srv := &engineServer{
		cfg:  c,
		conn: conn,
		logf: logf,
		client: &http.Client{
			// No overall timeout: generations run for minutes. The
			// request context (Cancel frame / channel death) is the bound.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		served: map[string]context.CancelFunc{},
	}
	logf("headless: connected to %s; engine %s", c.ServerURL, c.EngineURL)
	// The channel dying aborts everything it was serving: a generation must
	// not keep burning the engine into a socket that can no longer deliver.
	go func() {
		<-conn.Done()
		srv.cancelAll()
	}()
	conn.On(fed.TReq, srv.onReq)
	conn.On(fed.TCancel, srv.onCancel)
	return conn.Serve(ctx)
}

// sendQueueBudget bounds one connector-side shed/forward send's wait for
// queue space (scan-3 #138, the fed pushSendBudget rule at a tighter
// scale): the rejection paths run ON the read pump (dispatch is
// synchronous), so a bare Send on a full out lane parks the pump — inbound
// Cancels for other streams go unprocessed until the writer's WriteTimeout
// kills the Conn. A shed frame that never ships is harmless: the relay's
// own request deadline/failover covers it.
const sendQueueBudget = time.Second

// handshakeClient sends hello and waits for a matching hello_ack (raw reads
// — the Conn pumps start after this returns). logf is the connector's log
// sink (scan-3 #138): the version warning must land in the caller's log,
// not the log.Default() that fed.Options.withDefaults fills o.Log with.
func handshakeClient(ctx context.Context, ws *websocket.Conn, o fed.Options, logf func(string, ...any)) error {
	hello, err := fed.Encode(&fed.Hello{T: fed.THello, Proto: fed.Protocol,
		Name: o.InstanceName, Version: o.Version})
	if err != nil {
		return err
	}
	wctx, wcancel := context.WithTimeout(ctx, o.WriteTimeout)
	defer wcancel()
	if err := ws.Write(wctx, websocket.MessageText, hello); err != nil {
		return fmt.Errorf("send hello: %w", err)
	}
	rctx, rcancel := context.WithTimeout(ctx, o.HelloTimeout)
	defer rcancel()
	_, data, err := ws.Read(rctx)
	if err != nil {
		return fmt.Errorf("hello_ack: %w", err)
	}
	f, err := fed.Decode(data)
	if err != nil {
		return err
	}
	ack, ok := f.(*fed.HelloAck)
	if !ok {
		return fmt.Errorf("expected hello_ack")
	}
	if ack.Proto != fed.Protocol {
		return fmt.Errorf("relay proto mismatch: %d", ack.Proto)
	}
	// Version awareness (plan 2026-11-25-version-awareness): the hub's
	// hello_ack version tells this connector box whether IT is the old
	// one — an error line for its operator (the hub's own dashboard shows
	// the matching note/banner).
	switch st := buildver.State(o.Version, ack.Version); st {
	case buildver.Newer:
		logf("VERSION WARNING: hub %q runs %s, newer than this server (%s) - update this relay", ack.Name, ack.Version, o.Version)
	case buildver.Older:
		logf("remote: hub %q runs %s, older than this server (%s)", ack.Name, ack.Version, o.Version)
	}
	return nil
}

// engineServer serves req frames against one local engine.
type engineServer struct {
	cfg    ClientConfig
	conn   *fed.Conn
	logf   func(string, ...any)
	client *http.Client

	mu     sync.Mutex
	served map[string]context.CancelFunc
}

func (s *engineServer) cancelAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, cancel := range s.served {
		cancel()
		delete(s.served, id)
	}
}

// servedPaths gates what the relay may ask this connector to do: the OpenAI
// surface plus the health endpoint. Anything else (LAN hosts, other ports,
// file paths) are refused — the tunnel must never become a proxy into this
// box's network. Dot segments are rejected outright in BOTH forms: req.Path
// may arrive decoded ("/v1/../admin" — a relay rebuilding from URL.Path) or
// escaped ("/v1/%2e%2e/admin" — what the edge listener forwards since the
// EscapedPath fix, scan-3 #138), and Go's http.Client forwards dot segments
// verbatim, so an engine behind a normalizing front (nginx, ServeMux) would
// serve either. The gate therefore checks the raw path AND its unescaped
// form. path.Clean equality is too strict (it would reject a legitimate
// trailing slash); the segment check is exact.
func servedPathOK(method, path string) bool {
	if !strings.HasPrefix(path, "/") || !noDotSegments(path) {
		return false
	}
	if dec, err := url.PathUnescape(path); err == nil && !noDotSegments(dec) {
		return false
	}
	if path == "/health" && method == http.MethodGet {
		return true
	}
	return strings.HasPrefix(path, "/v1/")
}

func noDotSegments(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func (s *engineServer) onReq(_ *fed.Conn, f fed.Frame) {
	req, ok := f.(*fed.Req)
	if !ok {
		return
	}
	if !servedPathOK(req.Method, req.Path) {
		// SendTimeout, not Send (scan-3 #138): this handler runs ON the
		// read pump (dispatch is synchronous) — a full out lane would
		// park the pump and stall inbound Cancels for every other stream.
		_ = s.conn.SendTimeout(&fed.ResEnd{T: fed.TResEnd, ID: req.ID,
			Error: fmt.Sprintf("path %q not served by this connector", req.Path)}, sendQueueBudget)
		return
	}
	if len(req.Body) > fed.MaxBody {
		_ = s.conn.SendTimeout(&fed.ResEnd{T: fed.TResEnd, ID: req.ID,
			Error: fmt.Sprintf("request body %d bytes over the %d cap", len(req.Body), fed.MaxBody)}, sendQueueBudget)
		return
	}
	s.mu.Lock()
	// A reused in-flight id would overwrite the first request's cancel
	// entry (cancellation lost), hide the true concurrency from the cap
	// below, and let the first request's deferred delete remove the
	// second's entry — the same duplicate OpenRequest rejects on the fed
	// side. But inbound frames route BY id: a ResEnd under the duplicate
	// id would be delivered to the FIRST request's consumer, aborting a
	// healthy stream to punish the sender. The duplicate has no consumer
	// of its own — drop the frame and log it.
	if _, dup := s.served[req.ID]; dup {
		s.mu.Unlock()
		s.logf("remote: dropping Req with duplicate in-flight id %q (first request keeps its slot)", req.ID)
		return
	}
	// Backpressure mirror of the relay side: an honest relay never exceeds
	// fed.MaxInflight (OpenRequest's semaphore caps it), but the package
	// treats a hostile relay as in scope — each req frame costs a goroutine
	// plus an engine generation, so the connector caps its own concurrency
	// and sheds the excess instead of being resource-exhausted.
	if len(s.served) >= fed.MaxInflight {
		s.mu.Unlock()
		_ = s.conn.SendTimeout(&fed.ResEnd{T: fed.TResEnd, ID: req.ID,
			Error: fmt.Sprintf("connector at capacity (%d in flight)", fed.MaxInflight)}, sendQueueBudget)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.served[req.ID] = cancel
	s.mu.Unlock()
	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.served, req.ID)
			s.mu.Unlock()
			cancel()
		}()
		s.serveFrame(ctx, req)
	}()
}

func (s *engineServer) onCancel(_ *fed.Conn, f fed.Frame) {
	c, ok := f.(*fed.Cancel)
	if !ok {
		return
	}
	s.mu.Lock()
	cancel := s.served[c.ID]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// serveFrame forwards one request to the engine and pumps the answer back
// as frames. Every failure path ends in a ResEnd carrying the reason, so
// the relay's failover logic sees an honest error instead of a hang.
func (s *engineServer) serveFrame(ctx context.Context, req *fed.Req) {
	w := &frameWriter{conn: s.conn, id: req.ID}
	url := strings.TrimRight(s.cfg.EngineURL, "/") + req.Path
	if req.Query != "" {
		url += "?" + req.Query
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, url,
		bytes.NewReader(req.Body))
	if err != nil {
		// The parse error embeds the target — the local EngineURL. Log
		// the detail here, send a stable reason over the tunnel
		// (scan-3 #138, same rule as the two arms below).
		s.logf("headless: bad request for %s%s: %v", req.Path, req.Query, err)
		w.fail("bad request")
		return
	}
	httpReq.Header = fed.WireRequestHeader(req.Headers)
	if httpReq.Header.Get("Content-Type") == "" && len(req.Body) > 0 {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if s.cfg.EngineToken != "" {
		httpReq.Header.Set("Authorization", "Bearer "+s.cfg.EngineToken)
	}
	resp, err := s.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			w.fail("cancelled")
			return
		}
		// The transport error embeds the local dial target (host, port,
		// proxy/DNS detail — the box's network topology), and a hostile
		// relay is in scope (see the onReq capacity comment): the detail
		// stays in this box's log, the frame carries a stable reason
		// (scan-3 #138). The relay's failover only needs an honest error.
		s.logf("headless: engine request %s %s failed: %v", req.Method, req.Path, err)
		w.fail("engine request failed")
		return
	}
	defer resp.Body.Close()
	w.head(resp.StatusCode, resp.Header)
	buf := make([]byte, 128<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if werr := w.body(buf[:n]); werr != nil {
				s.logf("headless: streaming %s %s aborted: %v", req.Method, req.Path, werr)
				return
			}
		}
		if rerr == io.EOF {
			w.end()
			return
		}
		if rerr != nil {
			if ctx.Err() != nil {
				w.fail("cancelled")
			} else {
				// Same rule as the Do arm: raw stream errors stay local
				// (scan-3 #138).
				s.logf("headless: engine stream %s %s failed: %v", req.Method, req.Path, rerr)
				w.fail("engine stream failed")
			}
			return
		}
	}
}

// frameWriter emits res/res_body/res_end for one served request.
type frameWriter struct {
	conn   *fed.Conn
	id     string
	headAt sync.Once
}

func (w *frameWriter) head(status int, hdr http.Header) {
	w.headAt.Do(func() {
		_ = w.conn.Send(&fed.Res{T: fed.TRes, ID: w.id, Status: status,
			Headers: fed.ResponseHeaders(hdr)})
	})
}

func (w *frameWriter) body(p []byte) error {
	w.head(http.StatusOK, nil)
	for len(p) > 0 {
		// Shared res_body policy (#316 F7): today this is fed by 128 KiB
		// reads so the ceiling is latent, but the cap must not sit on
		// MaxBody waiting for a larger read to make it live.
		c := min(len(p), fed.ResBodyChunk)
		if err := w.conn.Send(&fed.ResBody{T: fed.TResBody, ID: w.id, Data: p[:c]}); err != nil {
			return err
		}
		p = p[c:]
	}
	return nil
}

func (w *frameWriter) end() {
	_ = w.conn.Send(&fed.ResEnd{T: fed.TResEnd, ID: w.id})
}

func (w *frameWriter) fail(reason string) {
	_ = w.conn.Send(&fed.ResEnd{T: fed.TResEnd, ID: w.id, Error: reason})
}

func orDefaultStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
