// Server side of the remote-backend channel (plan 2026-11-24-remote-backend-v1):
// a registry of live WebSocket channels, one per remote backend id, keyed by
// the backend row that authenticated the connection. A remote box is NOT a
// federation peer: no catalog frames, no role gate, no owner user — it is a
// backend whose transport is a tunnel instead of a dial. The proxy reaches it
// through RoundTrip (remote://<id> URLs); the health cache answers "online =
// live channel"; the admin probe runs /health + /v1/models through the same
// RoundTrip.
//
// The channel itself is the ordinary fed.Conn (writer goroutine, pinger,
// request-id multiplexing) speaking the fed frame codec — hello/hello_ack to
// open, then req/res/res_body/res_end/cancel per request.
package remote

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"llm-relay/internal/fed"
	"llm-relay/internal/proxy"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/store"
	// Aliased: NewRegistry takes a `version string` parameter that would
	// shadow the package name inside it.
	buildver "llm-relay/internal/version"
)

// ErrNotConnected is returned by RoundTrip for a backend with no live
// channel — a dial-class error, so the proxy's group failover treats an
// offline remote backend exactly like a dead socket.
var ErrNotConnected = errors.New("remote backend not connected")

// Options carries the channel timing knobs (fed.Options: hello budget,
// ping/pong, write deadline, body caps come from fed itself).
type Options struct {
	fed.Options
}

// entry pairs a live channel with the backend row that authenticated it.
type entry struct {
	conn        *fed.Conn
	backendID   int64
	name        string
	version     string
	connectedAt time.Time
}

// Registry owns the live remote-backend channels. Always constructible;
// connections are accepted on any relay role (the connect route is not
// role-gated — a remote backend is a backend, not a federation member).
type Registry struct {
	db   *sql.DB
	opts fed.Options

	// Edge serving (ticket #17): the relay's own proxy mux that client
	// requests forwarded over a backend's channel run through, and the
	// tier-5 per-channel limiter keyed on the backend id. Both are nil
	// until AttachServe — a channel that arrives before the wiring is
	// told so explicitly, never silently dropped.
	serveMu    sync.Mutex
	serve      http.Handler
	channelLim *ratelimit.Store

	// edgeServed maps an in-flight forwarded request id to its cancel,
	// so Cancel frames from the connector can abort the served work. The
	// key carries the backend channel too (#70): ids are minted per
	// connection, so one box's id can never refuse or cancel another's.
	edgeMu     sync.Mutex
	edgeServed map[edgeServedKey]context.CancelFunc

	mu      sync.Mutex
	entries map[int64]*entry
}

func NewRegistry(db *sql.DB, opts *Options, name, version string) *Registry {
	o := fed.Options{}
	if opts != nil {
		o = opts.Options
	}
	o = o.WithDefaults()
	if o.InstanceName == "" {
		// Same contract as fed.NewManager (#123): a Docker short container ID
		// (os.Hostname() inside a container) is a meaningless peer name that
		// reads like a version hash, so DisplayInstance turns it into the
		// generic "llm-relay"; a failed or empty hostname lookup keeps the
		// same default. An explicit name below still overrides this.
		if hn, err := os.Hostname(); err == nil && hn != "" {
			o.InstanceName = buildver.DisplayInstance(hn)
		} else {
			o.InstanceName = buildver.DefaultInstanceName
		}
	}
	if name != "" {
		o.InstanceName = name
	}
	if version != "" {
		o.Version = version
	}
	if o.Version == "" {
		o.Version = "dev"
	}
	return &Registry{db: db, opts: o, entries: map[int64]*entry{}, edgeServed: map[edgeServedKey]context.CancelFunc{}}
}

// Online reports whether the backend currently holds a live channel.
func (r *Registry) Online(backendID int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[backendID]
	return ok && !e.conn.Closed()
}

// BackendOnline answers the health cache for a remote:// backend: the
// channel IS the health (no HTTP to probe on a NATted box).
func (r *Registry) BackendOnline(b store.Backend) bool {
	id, ok := store.RemoteBackendID(b.BaseURL)
	if !ok {
		return true
	}
	return r.Online(id)
}

// Connected reports the live channel's hello-reported identity (admin view).
func (r *Registry) Connected(backendID int64) (connected bool, name, version string, since time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[backendID]
	if !ok || e.conn.Closed() {
		return false, "", "", time.Time{}
	}
	return true, e.name, e.version, e.connectedAt
}

// VersionWarnings lists live remote backends whose reported version
// differs from this relay's (state older = the backend needs the update,
// newer = this relay does). Unparseable versions are skipped.
func (r *Registry) VersionWarnings() []buildver.Warn {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []buildver.Warn{}
	for _, e := range r.entries {
		if e.conn.Closed() {
			continue
		}
		st := buildver.State(r.opts.Version, e.version)
		if st != buildver.Older && st != buildver.Newer {
			continue
		}
		out = append(out, buildver.Warn{
			Name: e.name, Kind: "remote", Version: e.version, State: st,
		})
	}
	return out
}

// Kick closes a backend's live channel (delete / disable / rotate token):
// the revocation lands now, not at the next pong timeout.
func (r *Registry) Kick(backendID int64, reason string) {
	r.mu.Lock()
	e := r.entries[backendID]
	r.mu.Unlock()
	if e != nil {
		go e.conn.Close(websocket.StatusPolicyViolation, reason)
	}
}

// CloseAll closes every live channel (process shutdown).
func (r *Registry) CloseAll(reason string) {
	r.mu.Lock()
	entries := make([]*entry, 0, len(r.entries))
	for _, e := range r.entries {
		entries = append(entries, e)
	}
	r.mu.Unlock()
	for _, e := range entries {
		go e.conn.Close(websocket.StatusPolicyViolation, reason)
	}
}

// ServeConn is the /remote/v1/connect body, reached behind RemoteAuth (the
// backend row is authenticated already): WS upgrade → hello within
// HelloTimeout → proto check → hello_ack → registry (replacing any previous
// channel for the same backend — a connector restart takes over at once).
// tokenHash is the hash RemoteAuth matched the bearer token against — the
// baseline the channel's revocation sweep revalidates against.
func (r *Registry) ServeConn(w http.ResponseWriter, req *http.Request, b *store.Backend, tokenHash string) {
	// InsecureSkipVerify: the client is a headless box, not a browser — it
	// sends no Origin header. The rb- bearer token is the authenticator
	// (RemoteAuth already checked it); cross-site WS hijacking does not
	// apply to a non-cookie auth surface.
	ws, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		log.Printf("remote: accept backend %d: %v", b.ID, err)
		return
	}
	// Bound the socket BEFORE the handshake read: fed.NewConn's own
	// SetReadLimit only lands after the handshake, so without this an
	// oversized hello is buffered in full (#71).
	ws.SetReadLimit(fed.ReadLimit)
	ver, err := r.handshake(ws, b)
	if err != nil {
		log.Printf("remote: handshake backend %d: %v", b.ID, err)
		return
	}
	// Per-connection opts: Touch is this backend's revocation sweep, so
	// r.opts itself is never mutated (concurrent connects share it). At
	// most once per TouchThrottle it revalidates the row — deleted,
	// disabled, or rotated past tokenHash closes the channel with
	// "revoked". That catches revocations that raced past the kick
	// endpoints (auth passed, then rotate kicked an empty slot, then this
	// registration landed). Touch only runs from the read pump, which
	// starts after conn is assigned.
	opts := r.opts
	var conn *fed.Conn
	opts.Touch = func() {
		live, err := store.RemoteTokenLive(r.db, b.ID, tokenHash)
		if err != nil {
			// Transient DB error: keep the channel and retry next sweep —
			// same contract as the fed hub's Touch revalidation. Folding a
			// query blip into "revoked" would kick every live connector at
			// once and stamp a false revocation into the audit trail
			// (ticket #39).
			log.Printf("remote: revalidate backend %d: %v (keeping channel, retry next sweep)", b.ID, err)
			return
		}
		if !live {
			conn.Close(websocket.StatusPolicyViolation, "revoked")
			return
		}
	}
	conn = fed.NewConn(ws, opts)
	// Edge proxy serving (ticket #17): Req frames arriving on this
	// channel are client traffic forwarded by the box's local listener,
	// and Cancel frames abort them. Registered unconditionally — before
	// AttachServe the handler answers an explicit "not wired" error,
	// and a channel that connected before the wiring still gains the
	// handlers. remoteAddr is the connector box's socket address: the
	// honest peer metering sees when the relay does not trust forwarded
	// headers (the edge listener appends the LAN client to XFF).
	remoteAddr := req.RemoteAddr
	conn.On(fed.TReq, func(c *fed.Conn, f fed.Frame) { r.onEdgeReq(c, b.ID, b.Name, remoteAddr, f) })
	conn.On(fed.TCancel, func(c *fed.Conn, f fed.Frame) { r.onEdgeCancel(b.ID, f) })
	e := &entry{conn: conn, backendID: b.ID, name: b.Name, version: ver, connectedAt: time.Now()}
	r.register(e)
	log.Printf("remote: backend %q (#%d) connected (client %s)", b.Name, b.ID, orUnknown(ver))
	if err := store.InsertAudit(r.db, store.AuditSystem, "remote.backend.connect", b.Name, "version="+orUnknown(ver)); err != nil {
		log.Printf("AUDIT: remote.backend.connect: %v", err)
	}
	// Version awareness (plan 2026-11-25-version-awareness): a backend
	// newer than this relay means THIS server is the old one (error line;
	// the dashboard shows the red banner). An older backend is a note for
	// the Federation page only.
	switch st := buildver.State(r.opts.Version, ver); st {
	case buildver.Newer:
		log.Printf("VERSION WARNING: remote backend %q runs %s, newer than this server (%s) - update this relay", b.Name, ver, r.opts.Version)
	case buildver.Older:
		log.Printf("remote: backend %q runs %s, older than this server (%s)", b.Name, ver, r.opts.Version)
	}
	// The handler returns while the channel lives: Accept hijacked the
	// connection and the pumps run on their own context (never req.Context,
	// which dies with the request).
	go func() {
		conn.Serve(context.Background())
		if r.unregister(b.ID, conn) {
			log.Printf("remote: backend %q (#%d) disconnected", b.Name, b.ID)
			if err := store.InsertAudit(r.db, store.AuditSystem, "remote.backend.disconnect", b.Name, ""); err != nil {
				log.Printf("AUDIT: remote.backend.disconnect: %v", err)
			}
		}
	}()
}

// handshake reads+validates hello and replies hello_ack with raw socket
// reads (the Conn pumps only start afterwards). Returns the client's
// reported version, sanitized at this seam (#82). Same shape as the hub's:
// a proper 1008 close on timeout, because cancelling a pending Read tears
// the socket down without one.
func (r *Registry) handshake(ws *websocket.Conn, b *store.Backend) (string, error) {
	type readRes struct {
		data []byte
		err  error
	}
	reads := make(chan readRes, 1)
	go func() {
		_, data, err := ws.Read(context.Background())
		reads <- readRes{data, err}
	}()
	var data []byte
	select {
	case res := <-reads:
		if res.err != nil {
			_ = ws.Close(websocket.StatusPolicyViolation, "hello required")
			return "", errors.New("hello not received")
		}
		data = res.data
	case <-time.After(r.opts.HelloTimeout):
		go func() { _ = ws.Close(websocket.StatusPolicyViolation, "hello required") }()
		return "", errors.New("hello timeout")
	}
	f, err := fed.Decode(data)
	if err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "hello required")
		return "", err
	}
	hello, ok := f.(*fed.Hello)
	if !ok {
		_ = ws.Close(websocket.StatusPolicyViolation, "hello required")
		return "", errors.New("first frame is not hello")
	}
	if hello.Proto != fed.Protocol {
		_ = ws.Close(websocket.StatusProtocolError, "proto mismatch")
		return "", fmt.Errorf("proto mismatch: %d", hello.Proto)
	}
	ack, err := fed.Encode(&fed.HelloAck{T: fed.THelloAck, Proto: fed.Protocol,
		Name: r.opts.InstanceName, Version: r.opts.Version})
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "encode ack")
		return "", err
	}
	wctx, wcancel := context.WithTimeout(context.Background(), r.opts.WriteTimeout)
	defer wcancel()
	if err := ws.Write(wctx, websocket.MessageText, ack); err != nil {
		_ = ws.Close(websocket.StatusInternalError, "ack write failed")
		return "", err
	}
	// The connector's version string is remote-controlled: sanitize at this
	// seam so every downstream consumer — the registry entry (admin page,
	// VersionWarnings), the connect log line, the audit row and the
	// buildver.State compare — sees one bounded, single-line value (#82).
	// The shared helper lives in fed (the federation handshakes apply the
	// same seam rule); remote already imports fed for the frame codec.
	return fed.SanitizeVersion(hello.Version), nil
}

// register installs e, closing any previous channel for the same backend.
func (r *Registry) register(e *entry) {
	r.mu.Lock()
	old := r.entries[e.backendID]
	r.entries[e.backendID] = e
	r.mu.Unlock()
	if old != nil && old.conn != e.conn {
		go old.conn.Close(websocket.StatusPolicyViolation, "replaced")
	}
}

// unregister drops the backend only if the entry is still this conn (a
// replacement must not be evicted by the old channel's exit). Reports
// whether the live channel was really this one's.
func (r *Registry) unregister(backendID int64, c *fed.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[backendID]
	if ok && e.conn == c {
		delete(r.entries, backendID)
		return true
	}
	return false
}

// connFor returns a backend's live channel (nil when offline).
func (r *Registry) connFor(backendID int64) *fed.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.entries[backendID]; ok && !e.conn.Closed() {
		return e.conn
	}
	return nil
}

// newRequestID mints a 128-bit hex id for one tunneled request.
func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "deadbeefdeadbeefdeadbeefdeadbee1"
	}
	return hex.EncodeToString(b[:])
}

// RoundTrip answers one remote://<id>/... request (the proxy's Remote seam
// and the admin probe's transport). Errors are dial-class: the group walk
// fails over to the next member on them, exactly like a refused TCP connect.
func (r *Registry) RoundTrip(req *http.Request) (*http.Response, error) {
	backendID, err := parseRemoteHost(req.URL)
	if err != nil {
		return nil, err
	}
	// Loop guard (ticket #17): a request that arrived over backend X's
	// channel must never be routed back to X. The edge frame handler
	// stamps the origin channel on the internal request's context (the
	// fed path's fedMemberFilter pattern, applied at the transport seam:
	// receiver-derived, never sender-supplied). A dial-class error here
	// makes the group walk fail over to the next member exactly like a
	// refused socket; a single-model request surfaces as a 502.
	if origin := edgeOriginFrom(req.Context()); origin != 0 && origin == backendID {
		return nil, fmt.Errorf("remote: loop guard: request arrived over backend %d", backendID)
	}
	conn := r.connFor(backendID)
	if conn == nil {
		return nil, ErrNotConnected
	}
	id := newRequestID()
	ch, release, err := conn.OpenRequest(id)
	if err != nil {
		return nil, err // ErrTooManyInflight / ErrClosed: failover signal
	}
	var body []byte
	if req.Body != nil {
		body, err = io.ReadAll(io.LimitReader(req.Body, fed.MaxBody+1))
		if err != nil {
			release()
			return nil, err
		}
	}
	if len(body) > fed.MaxBody {
		release()
		// Same sentinel as the fed tunnel's refusal (#316): the proxy walk
		// answers an honest 413 on it instead of the upstream-down 502 —
		// a size refusal is the client's to act on, not an outage. The
		// typed error carries the cap so the client-facing text derives
		// from it, never a second hardcoded spelling (#316 review F1).
		return nil, fmt.Errorf("remote: request body %d bytes over the %d cap: %w", len(body), fed.MaxBody, &proxy.BodyOverCapError{Cap: fed.MaxBody})
	}
	frame := &fed.Req{T: fed.TReq, ID: id, Method: req.Method, Path: req.URL.Path,
		Query: req.URL.RawQuery, Headers: fed.StripRequestHeaders(req.Header), Body: body}
	if err := conn.Send(frame); err != nil {
		release()
		return nil, err
	}
	for {
		select {
		case f := <-ch:
			switch t := f.(type) {
			case *fed.Res:
				pr, pw := io.Pipe()
				hung := make(chan struct{})
				go pump(conn, id, ch, release, pw, req.Context(), hung)
				code := fed.ResponseStatus(t.Status)
				return &http.Response{
					Status:        http.StatusText(code),
					StatusCode:    code,
					Proto:         "HTTP/1.1",
					ProtoMajor:    1,
					ProtoMinor:    1,
					Header:        fed.WireResponseHeader(t.Headers),
					Body:          &closeNotify{PipeReader: pr, hung: hung},
					ContentLength: -1,
					Request:       req,
				}, nil
			case *fed.ResEnd:
				release()
				if t.Error != "" {
					return nil, fmt.Errorf("remote: %s", t.Error)
				}
				return nil, errors.New("remote: response ended before headers")
			case *fed.ResBody:
				// Mirror of fed.RoundTripFed (#39), applied to the remote
				// path (scan-2 #63): a body chunk before the head is a
				// protocol violation — the old silent drop lost the first
				// chunk while a later Res still started the pump, so the
				// client got a truncated body with a success status.
				// Cancel (the connector would otherwise stream into a
				// routing id nobody reads) and fail dial-class so the
				// group walk fails over.
				_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
				release()
				return nil, errors.New("remote: body chunk before response head")
			}
		case <-conn.Done():
			release()
			return nil, ErrNotConnected
		case <-req.Context().Done():
			_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
			release()
			return nil, req.Context().Err()
		}
	}
}

// closeNotify wraps the response body so the pump can notice a consumer
// hang-up even when the upstream has gone silent: io.Pipe only reports a
// closed reader on the NEXT write, and a stalled engine never writes again
// — without this, the connector's engine call would leak until the channel
// died.
type closeNotify struct {
	*io.PipeReader
	hung chan struct{}
	once sync.Once
}

func (c *closeNotify) Close() error {
	c.once.Do(func() { close(c.hung) })
	return c.PipeReader.Close()
}

// pump copies the backend's answer frames into the response pipe until the
// stream ends, the channel dies, or the consumer hangs up (then a Cancel
// tells the connector to abort its engine call).
func pump(conn *fed.Conn, id string, ch <-chan fed.Frame, release func(), pw *io.PipeWriter, ctx context.Context, hung <-chan struct{}) {
	defer release()
	defer pw.Close()
	for {
		select {
		case f := <-ch:
			switch t := f.(type) {
			case *fed.ResBody:
				if len(t.Data) == 0 {
					continue
				}
				if len(t.Data) > fed.MaxBody {
					// Over-cap chunk from a non-conforming connector: abort
					// the pipe AND cancel the engine call (scan-2 #45's
					// remote twin) — the other abort paths all cancel.
					_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
					pw.CloseWithError(fmt.Errorf("remote: body chunk %d over cap", len(t.Data)))
					return
				}
				if _, err := pw.Write(t.Data); err != nil {
					_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
					return
				}
			case *fed.ResEnd:
				if t.Error != "" {
					pw.CloseWithError(errors.New(t.Error))
				}
				return
			}
		case <-hung:
			// Consumer hung up while the engine was mid-generation: abort
			// it instead of streaming tokens into a closed pipe.
			_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
			return
		case <-conn.Done():
			pw.CloseWithError(ErrNotConnected)
			return
		case <-ctx.Done():
			_ = conn.Send(&fed.Cancel{T: fed.TCancel, ID: id})
			pw.CloseWithError(ctx.Err())
			return
		}
	}
}

// parseRemoteHost reads the backend id out of a remote://<id>/... URL.
func parseRemoteHost(u *url.URL) (int64, error) {
	if u.Scheme != store.RemoteScheme {
		return 0, fmt.Errorf("not a remote scheme: %q", u.Scheme)
	}
	id, err := strconv.ParseInt(u.Host, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("bad remote backend %q", u.String())
	}
	return id, nil
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
