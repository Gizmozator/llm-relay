// Conn: one federation WebSocket channel. All writes are serialized
// through a single writer goroutine (websocket.Conn allows only one
// concurrent writer/reader); the read pump decodes frames and dispatches
// them to per-type handlers or to the request-id registry. Both sides run
// the same liveness pinger. Hub and spoke wrap the accepted/dialed socket
// in a Conn after their hello handshake.
package fed

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// ReadLimit caps one inbound frame. It is DERIVED from MaxBody (frames.go),
// not a hand-picked number: the tunnel's biggest honest frame is a
// Req/ResBody at MaxBody raw bytes — base64 inflates that to
// ((MaxBody+2)/3)*4 ≈ 42.7 MiB — and the JSON envelope plus a full head of
// forwarded request headers (the Go server default allows 1 MiB of inbound
// headers) ride on top, so the limit sits 2 MiB above the base64 body. A
// peer that honors MaxBody is thus structurally unable to produce a frame
// this pump refuses (a refused frame kills the whole channel, not just the
// request). Worst-case inbound memory: MaxInflight (16) streams × ~45 MiB
// ≈ 720 MiB per peer — acceptable on both federation hosts — and still
// small enough that a hostile peer cannot OOM the relay with one frame.
const ReadLimit = ((MaxBody+2)/3)*4 + (2 << 20)

// MaxInflight is the per-peer cap on concurrent tunneled requests (task 3
// multiplexes req/res streams over the one channel).
const MaxInflight = 16

// MaxRequestIDLen bounds a wire-supplied request id (#228): every honest
// issuer mints 128-bit lowercase hex (newRequestID in tunnel.go and the
// remote registry), so 128 bytes leaves 4× headroom while keeping a map
// key and a log line bounded. An id past the cap is refused, never
// truncated — a clipped id would silently name a DIFFERENT request.
const MaxRequestIDLen = 128

// validWireRequestID reports whether a wire-supplied request id is fit to
// enter the registries, the handlers and the logs (#228). Allowed: the
// alphanumerics plus - _ . : ~ (the uuid/slug seams and the short ids the
// package's own fixtures use). Refused: every control character (newline,
// ANSI escapes — the log-forging class), spaces, quotes, backslashes and
// all non-ASCII (terminal-spoofing codepoints like U+202E ride there),
// the empty id, and anything past MaxRequestIDLen. Nothing honest needs a
// refused byte: ids cross the wire only as newRequestID output.
func validWireRequestID(id string) bool {
	if len(id) == 0 || len(id) > MaxRequestIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-' || c == '_' || c == '.' || c == ':' || c == '~':
		default:
			return false
		}
	}
	return true
}

// ErrClosed is returned by Send once the channel is gone.
var ErrClosed = errors.New("fed channel closed")

// ErrTooManyInflight rejects an OpenRequest beyond MaxInflight.
var ErrTooManyInflight = errors.New("fed too many in-flight requests")

// Options carries the timing knobs. Zero fields get production defaults;
// tests shorten them freely (every timer in this package reads Options).
type Options struct {
	// Liveness envelope (#316 review O6): every frame must FLUSH within
	// WriteTimeout and ARRIVE within the peer's pong watch — both bound
	// the frame size a link can carry. coder/websocket implements the
	// write ctx deadline by closing the WHOLE connection (setupWrite-
	// Timeout → context.AfterFunc → c.close()), and a receiver mid-
	// assembly of one data frame cannot pong (control frames cannot
	// overtake a data frame on the wire, and our own writer is single-
	// threaded), so a frame slower than ~PongTimeout kills the channel
	// from either side. Consequence: the streaming lanes are safe because
	// every res_body producer chunks at ResBodyChunk (3 MiB → ≈4 MiB
	// base64 → needs a sustained ~400 KiB/s, the rate the pre-#316 3 MiB
	// cap implied);
	// the REQUEST lane still sends the whole body as one req frame, so a
	// max-size request (≈42.7 MiB base64) needs ~4.3 MB/s sustained or
	// the channel dies mid-transfer — request-lane chunking is the
	// structural fix (follow-up to #316, see tunnels.md).
	PingInterval  time.Duration // send ping every (default 20s)
	PongTimeout   time.Duration // close if no inbound frame within this after a ping (10s)
	WriteTimeout  time.Duration // per-frame write deadline (10s)
	HelloTimeout  time.Duration // hub: hello must arrive within this (5s)
	TouchThrottle time.Duration // TouchPeer at most once per (30s)
	BackoffMin    time.Duration // spoke reconnect backoff floor (1s)
	BackoffMax    time.Duration // spoke reconnect backoff ceiling (60s)
	StableAfter   time.Duration // connection alive this long resets backoff (60s)
	DialTimeout   time.Duration // spoke: dial+upgrade budget per attempt (10s)
	// CatalogDebounce coalesces a burst of local catalog edits (model
	// toggles, group edits) into one catalog re-push (default 500ms).
	CatalogDebounce time.Duration
	// PeerInflight is the per-peering-link cap on concurrent tunneled
	// requests (RELAY_PEER_MAX_INFLIGHT, ticket #46; 0 = MaxInflight).
	PeerInflight int
	// PeerDialClient overrides the HTTP client the peering dialer uses
	// (#46). nil — the production setting — means coder/websocket's
	// default client: NORMAL public-CA verification, no pin, no opt-out.
	// Tests inject a client whose trust store accepts the test CA (which
	// is exactly what "CA-valid" means to a dialer: a chain its roots
	// accept). Never expose an InsecureSkipVerify client here.
	PeerDialClient *http.Client
	// InflightCap is a per-Conn override of the in-flight cap (set on the
	// per-link Options copy; 0 = MaxInflight).
	InflightCap int
	// InstanceName / Version identify this instance in hello/hello_ack.
	InstanceName string
	Version      string
	// Touch, when set, is the hub-side liveness bookkeeping (TouchPeer).
	// Called from the read pump at most once per TouchThrottle.
	Touch func()
	// RTT, when set, receives the round-trip time of every ping→pong pair
	// measured on this channel (ticket #54 link latency: the pong normally
	// rides the same control lane as the ping, so this is true tunnel
	// latency at zero extra traffic). A window disturbed by a data-lane
	// ping fallback records nothing — its samples are dropped, not
	// mispaired (#242). Called from the read pump once per pong; keep it
	// cheap.
	RTT func(d time.Duration)
	// Log receives protocol-level notices; nil = log.Default().
	Log *log.Logger
}

// WithDefaults returns a copy with zero fields filled with the production
// defaults (exported for the remote-backend registry, which reuses this
// Options struct for its channels).
func (o *Options) WithDefaults() Options { return o.withDefaults() }

func (o *Options) withDefaults() Options {
	d := *o
	if d.PingInterval == 0 {
		d.PingInterval = 20 * time.Second
	}
	if d.PongTimeout == 0 {
		d.PongTimeout = 10 * time.Second
	}
	if d.WriteTimeout == 0 {
		d.WriteTimeout = 10 * time.Second
	}
	if d.HelloTimeout == 0 {
		d.HelloTimeout = 5 * time.Second
	}
	if d.TouchThrottle == 0 {
		d.TouchThrottle = 30 * time.Second
	}
	if d.BackoffMin == 0 {
		d.BackoffMin = time.Second
	}
	if d.BackoffMax == 0 {
		d.BackoffMax = 60 * time.Second
	}
	if d.StableAfter == 0 {
		d.StableAfter = 60 * time.Second
	}
	if d.DialTimeout == 0 {
		d.DialTimeout = 10 * time.Second
	}
	if d.CatalogDebounce == 0 {
		d.CatalogDebounce = 500 * time.Millisecond
	}
	if d.Log == nil {
		d.Log = log.Default()
	}
	return d
}

// Handler processes one inbound frame on the read pump's goroutine; keep
// it short (task 3's handlers hand work to other goroutines).
type Handler func(c *Conn, f Frame)

// inflightRoute is one registered request stream: the frame channel the
// consumer drains, plus a gone signal closed when the consumer deregisters
// (the release func from OpenRequest). routeInflight's bounded delivery
// selects on gone so an ABANDONED stream (consumer unwound, e.g. the
// transit pump after the requester died) drops the frame instead of
// parking on the full channel until the grace fires and tears down the
// SHARED channel every other stream rides.
type inflightRoute struct {
	ch   chan Frame
	gone chan struct{}
}

// Conn wraps a websocket connection with the writer goroutine, read pump,
// pinger and the request-id multiplexing registry.
type Conn struct {
	ws   *websocket.Conn
	opts Options

	out chan rawFrame
	// ctrl is the control lane for ping/pong (scan-2 #30): liveness frames
	// must never queue behind bulk data. A stalled peer fills `out`, and a
	// pong reply stuck in `out` stops the read pump from reading — then
	// lastInbound goes stale and our own pinger closes a live-but-slow
	// peer with "liveness timeout". The writer drains ctrl first; when
	// even ctrl is full the writer is wedged (no frame has landed within
	// one write deadline) and the channel dies on that deadline anyway.
	ctrl chan rawFrame

	mu       sync.Mutex
	handlers map[string]Handler
	inflight map[string]*inflightRoute
	sem      chan struct{}
	// inSem is the INBOUND mirror of sem (#46 M6): the cap on requests this
	// box is SERVING for the far end right now. sem bounds what we OPEN
	// (OpenRequest); without inSem a loud partner could spawn unbounded
	// serve goroutines + upstream calls here. Sized like sem (InflightCap).
	inSem chan struct{}

	lastInbound atomic.Int64 // unix nanos of the last inbound frame
	lastTouch   atomic.Int64

	// slotMisses counts paired slot releases that found their semaphore
	// EMPTY (#272): unreachable in a lawfully paired run — every claim
	// contributes one send, and exactly one receive (the acquire's own
	// refund or release) belongs to it, so the channel always still holds
	// a token when that receive runs. A miss therefore means accounting is
	// ALREADY corrupted upstream (a stray drainer, an unpaired release);
	// the release helpers surface it loudly (log + counter) instead of
	// parking forever or silently skipping. Diagnostic seam only.
	slotMisses atomic.Int64

	// pongWatch is the deadline timer for the ping that most recently went
	// OUT (armed by the writer, see armPongWatch). Exactly one is live at
	// a time; each new ping replaces (and stops) the previous one.
	pongWatch atomic.Pointer[time.Timer]

	// pingQ holds the write timestamps of pings still awaiting their pong,
	// oldest first (ticket #54). A FIFO matches them without a frame id
	// because stamps are taken at WRITE time inside the single writer:
	// queue order is wire order. That correspondence breaks when a ping
	// falls back to the data lane (#242) — a later ctrl ping overtakes it
	// on the wire and the peer's pongs may then answer out of queue order —
	// so a fallback voids the window (rttPoisoned). Guarded by mu, bounded
	// by rttQueueCap (a peer that never pongs is dying, not queueing).
	pingQ []time.Time
	// rttPoisoned marks the RTT window unordered (#242): a ping rode the
	// data-lane fallback, so its wire position relative to ctrl-jumping
	// pings is not vouchable and pending stamps cannot be FIFO-paired.
	// While set, armPongWatch stops stamping and recordPongRTT drops the
	// next pong instead of pairing it; that drop lifts the mark. Liveness
	// never reads this flag — pongWatch arms for every ping that hits the
	// wire. Guarded by mu, like pingQ.
	rttPoisoned bool

	closeOnce sync.Once
	closed    chan struct{}

	serving  atomic.Bool // Serve has started (its defer marks the Conn dead)
	deadOnce sync.Once
	dead     chan struct{} // closed exactly once when the Conn is fully dead
}

// NewConn takes ownership of ws (read limit applied) and starts the
// writer and pinger goroutines. They exit when the Conn closes.
func NewConn(ws *websocket.Conn, opts Options) *Conn {
	o := opts.withDefaults()
	ws.SetReadLimit(ReadLimit)
	capN := MaxInflight
	if o.InflightCap > 0 {
		capN = o.InflightCap
	}
	c := &Conn{
		ws:       ws,
		opts:     o,
		out:      make(chan rawFrame, 64),
		ctrl:     make(chan rawFrame, 8),
		handlers: map[string]Handler{},
		inflight: map[string]*inflightRoute{},
		sem:      make(chan struct{}, capN),
		inSem:    make(chan struct{}, capN),
		closed:   make(chan struct{}),
		dead:     make(chan struct{}),
	}
	c.lastInbound.Store(time.Now().UnixNano())
	go c.writeLoop()
	go c.pinger()
	return c
}

// On registers the handler for one frame type (replaces any previous).
// ping/pong are handled internally and cannot be overridden.
func (c *Conn) On(typ string, h Handler) {
	c.mu.Lock()
	c.handlers[typ] = h
	c.mu.Unlock()
}

// Send queues a frame for the writer goroutine. It blocks while the write
// queue is full (backpressure) and fails once the Conn is closed. Ping and
// pong bypass the data queue via the control lane (see the ctrl field):
// liveness must not head-of-line-block behind bulk data.
func (c *Conn) Send(f Frame) error {
	data, err := Encode(f)
	if err != nil {
		return err
	}
	// A ping carries a deadline marker: the pong watch must start when the
	// frame actually HITS THE WIRE, not when it is queued (see writeLoop).
	_, isPing := f.(*Ping)
	_, isPong := f.(*Pong)
	rf := rawFrame{data: data, pongDeadline: isPing}
	if isPing || isPong {
		select {
		case c.ctrl <- rf:
			return nil
		default:
		}
		if isPong {
			// Control lane full: the writer has not drained a frame in at
			// least one write deadline, so the channel is dying regardless.
			// Dropping the pong is strictly better than stalling the read
			// pump — a stalled pump misattributes the peer as dead.
			c.opts.Log.Printf("fed: dropping pong: control lane full (writer stalled)")
			return nil
		}
		// Ping: the pinger may wait on the data lane — it is not the read
		// pump, and its wait ends the moment the wedged write kills the
		// Conn and frees the queue. Mark the frame: a later ctrl ping can
		// overtake it on the wire, and the RTT window must know (#242).
		rf.fellBack = true
	}
	select {
	case c.out <- rf:
		return nil
	case <-c.closed:
		return ErrClosed
	}
}

// SendTimeout is Send with a bound on the queue wait: a caller that must
// not head-of-line-block on one slow destination (the catalog push loop,
// scan-2 #29) gives up after d and reports the failure — the frame is
// dropped, not delayed, and the caller's failure handling (the catalog
// re-arm) retries on the next window. ErrClosed still wins the moment the
// Conn dies. Control frames keep Send's ctrl-lane routing: Ping and Pong
// both upgrade (a pong stuck behind a full bulk queue would head-of-line-
// block exactly like the one on `out` does; scan-3 #138), and a pong is
// dropped — not delayed — when even ctrl is full, same policy as Send.
func (c *Conn) SendTimeout(f Frame, d time.Duration) error {
	data, err := Encode(f)
	if err != nil {
		return err
	}
	_, isPing := f.(*Ping)
	_, isPong := f.(*Pong)
	rf := rawFrame{data: data, pongDeadline: isPing}
	if isPing || isPong {
		select {
		case c.ctrl <- rf:
			return nil
		default:
		}
		if isPong {
			// Control lane full: the writer has not drained a frame in at
			// least one write deadline, so the channel is dying regardless.
			// Dropping the pong is strictly better than stalling the caller
			// — same reasoning as Send.
			c.opts.Log.Printf("fed: dropping pong: control lane full (writer stalled)")
			return nil
		}
		// Ping: fall through to the bounded data-lane wait — the pinger is
		// not the read pump, and its wait ends when the wedged write kills
		// the Conn. Marked for the RTT window: a later ctrl ping can
		// overtake it on the wire (#242).
		rf.fellBack = true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case c.out <- rf:
		return nil
	case <-c.closed:
		return ErrClosed
	case <-timer.C:
		return fmt.Errorf("fed: send queue full for %v", d)
	}
}

// rawFrame pre-renders into the queue so the writer never marshals.
type rawFrame struct {
	data         []byte
	pongDeadline bool // this frame is a ping: arm the pong watch once written
	// fellBack marks a PING that had to queue on the data lane because the
	// control lane was full (#242): a later ctrl ping can cross the wire
	// ahead of it, so pongs may not answer in queue order and the RTT
	// window they land in is void.
	fellBack bool
}

func (c *Conn) writeLoop() {
	for {
		// Control frames preempt the data queue (see the ctrl field): a
		// plain select would pick between two ready lanes at random.
		select {
		case rf := <-c.ctrl:
			if !c.writeFrame(rf) {
				return
			}
			continue
		default:
		}
		select {
		case rf := <-c.ctrl:
			if !c.writeFrame(rf) {
				return
			}
		case rf := <-c.out:
			if !c.writeFrame(rf) {
				return
			}
		case <-c.closed:
			return
		}
	}
}

// writeFrame writes one queued frame with the per-frame deadline and arms
// the pong watch when the frame was a ping. It reports whether the writer
// may continue.
func (c *Conn) writeFrame(rf rawFrame) bool {
	ctx, cancel := context.WithTimeout(context.Background(), c.opts.WriteTimeout)
	err := c.ws.Write(ctx, websocket.MessageText, rf.data)
	cancel()
	if err != nil {
		c.Close(websocket.StatusInternalError, "write failed")
		return false
	}
	if rf.pongDeadline {
		c.armPongWatch(rf.fellBack)
	}
	return true
}

// armPongWatch starts the pong deadline for the ping that just went out:
// if no inbound frame lands within PongTimeout of the WRITE, the peer is
// silent and the channel closes. Stamping at write time (not at Send /
// enqueue time, as the first cut did) is the whole point: a ping queued
// behind a full out-queue of large frames can sit there far longer than
// PongTimeout, and a deadline measured from the enqueue would close a
// perfectly healthy channel before the peer ever saw the ping.
//
// fellBack says the ping rode the data-lane fallback (#242): the liveness
// watch arms exactly the same — every ping that hits the wire gets one —
// but the RTT window is voided instead of stamped, because a later ctrl
// ping can overtake it and the peer's pongs may then answer out of queue
// order.
func (c *Conn) armPongWatch(fellBack bool) {
	sent := time.Now()
	old := c.pongWatch.Swap(time.AfterFunc(c.opts.PongTimeout, func() {
		if c.lastInbound.Load() <= sent.UnixNano() {
			c.Close(websocket.StatusPolicyViolation, "pong timeout")
		}
	}))
	if old != nil {
		old.Stop()
	}
	if c.opts.RTT == nil {
		return
	}
	// Ticket #54: remember when this ping hit the wire so the pong can be
	// matched to it. Bounded: a peer that never pongs is torn down by the
	// watch above long before the queue fills, but the cap keeps a
	// pathological peer from growing it.
	c.mu.Lock()
	switch {
	case fellBack:
		// #242: this ping queued behind bulk data while a later ctrl ping
		// could jump it — every pending stamp is now unpairable (their
		// pongs may arrive out of order). Drop the window: stamps out, no
		// stamp for this one, and the next pong is dropped by
		// recordPongRTT instead of FIFO-paired.
		c.rttPoisoned = true
		c.pingQ = c.pingQ[:0]
	case !c.rttPoisoned:
		c.pingQ = append(c.pingQ, sent)
		if len(c.pingQ) > rttQueueCap {
			c.pingQ = c.pingQ[len(c.pingQ)-rttQueueCap:]
		}
	}
	// While poisoned, clean pings stay unstamped on purpose: the window's
	// pongs are not vouched for until recordPongRTT drops one and lifts the
	// mark, and a stamp written before that could be eaten by a pong
	// answering an older, already-voided ping.
	c.mu.Unlock()
}

// rttQueueCap bounds the unanswered-ping FIFO (ticket #54).
const rttQueueCap = 8

// recordPongRTT matches the pong that just landed to the OLDEST unanswered
// ping and reports the round trip through opts.RTT. The FIFO is sound only
// while the window is vouched for: queue order is wire order (stamps ride
// the single writer) and pongs answer in receive order — but a ping that
// fell back to the data lane lets a later ctrl ping overtake it, after
// which the peer's pongs may arrive out of queue order (#242). A poisoned
// window drops the sample instead of pairing it, and the drop lifts the
// mark. A pong with no outstanding ping (stray) and a non-positive duration
// (clock oddity) were always dropped — the chart must never see a
// fabricated zero, let alone a fabricated inflation.
func (c *Conn) recordPongRTT() {
	if c.opts.RTT == nil {
		return
	}
	c.mu.Lock()
	if c.rttPoisoned {
		// #242: unordered window — this pong cannot be vouched for against
		// any stamp. Drop it, lift the mark, and clear defensively: the
		// production writer keeps the queue empty while poisoned, but a
		// stamp that slipped in (test seam, future path) must never be
		// paired either.
		c.rttPoisoned = false
		c.pingQ = c.pingQ[:0]
		c.mu.Unlock()
		return
	}
	var sent time.Time
	if len(c.pingQ) > 0 {
		sent = c.pingQ[0]
		c.pingQ = c.pingQ[1:]
	}
	c.mu.Unlock()
	if sent.IsZero() {
		return
	}
	if rtt := time.Since(sent); rtt > 0 {
		c.opts.RTT(rtt)
	}
}

// pinger runs the liveness loop: every PingInterval, an idle channel is
// closed (idle = no inbound frame for PingInterval+PongTimeout); otherwise
// a ping goes out and the channel must show *some* inbound frame within
// PongTimeout (any frame counts as liveness evidence, not just pong). The
// pong deadline itself is armed by the writer when the ping actually goes
// out (armPongWatch) — a ping stuck behind a full out-queue must not be
// timed from its enqueue.
func (c *Conn) pinger() {
	tick := time.NewTicker(c.opts.PingInterval)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
		case <-c.closed:
			return
		}
		now := time.Now()
		if now.UnixNano()-c.lastInbound.Load() > int64(c.opts.PingInterval+c.opts.PongTimeout) {
			c.Close(websocket.StatusPolicyViolation, "liveness timeout")
			return
		}
		if err := c.Send(&Ping{T: TPing}); err != nil {
			return
		}
	}
}

// Serve runs the read pump until the connection dies or is closed. It
// blocks, so callers that want to keep serving run it in a goroutine.
func (c *Conn) Serve(ctx context.Context) error {
	c.serving.Store(true)
	defer c.markDead() // Done fires exactly when the pump is gone
	select {
	case <-c.closed:
		return ErrClosed
	default:
	}
	// The pump reads on a ctx that dies shortly after Close: cancelling a
	// pending websocket.Read is the only exported way to free the
	// library's readMu, and ws.Close's close handshake needs it — without
	// this, Close wedges behind the pump for the full 5s handshake
	// timeout. The delay lets Close's close frame reach the wire first
	// (an instant cancel would kill the socket before it flushes).
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-c.closed:
			select {
			case <-time.After(closeForceDelay):
				cancel()
			case <-readCtx.Done():
			}
		case <-readCtx.Done():
		}
	}()
	for {
		if ctx.Err() != nil {
			c.Close(websocket.StatusNormalClosure, "bye")
			return ctx.Err()
		}
		_, data, err := c.ws.Read(readCtx)
		if err != nil {
			c.Close(websocket.StatusNormalClosure, "read ended")
			// A real close frame (code > 0) is a clean peer goodbye;
			// anything else (EOF, ctx cancel, transport rot) propagates
			// honestly — CloseStatus returns -1 (NoStatusReceived), never
			// 0, for non-close errors.
			if websocket.CloseStatus(err) > 0 {
				return ErrClosed
			}
			return err
		}
		c.lastInbound.Store(time.Now().UnixNano())
		c.maybeTouch()
		typ, id, err := Peek(data)
		if err != nil {
			c.Close(websocket.StatusUnsupportedData, "bad frame")
			return err
		}
		// #228: sanitize the wire-supplied request id AT THE DECODE
		// BOUNDARY — before it can reach the inflight registry, a
		// handler, or a log line raw. An id outside the minted charset
		// (or oversized) is a per-frame drop with the id %-quoted, the
		// same never-kill-the-channel philosophy as the unknown-type and
		// t-consistency guards below. Honest ids are 32-byte lowercase
		// hex (newRequestID) and pass untouched; id-less frames (ping/
		// pong/status) have nothing to validate.
		if id != "" && !validWireRequestID(id) {
			c.opts.Log.Printf("fed: dropping frame %q: invalid request id %q", typ, id)
			continue
		}
		// Request-id routed frames (task 3's res/res_body/res_end) go to
		// the opener's channel; the registry decides before handlers do.
		if id != "" && c.routeInflight(id, typ, data) {
			continue
		}
		f, err := decodeWith(typ, data)
		if err != nil {
			// Unknown types are forward-compat noise from a newer peer:
			// ignore, never kill the channel over them.
			if typ != "" {
				c.opts.Log.Printf("fed: dropping frame: %v", err)
			}
			continue
		}
		// Mirror of decodeWith's t-consistency check onto the request id
		// (scan-2 #33): the peek fast path reads the FIRST "id" in
		// canonical position while encoding/json lets a duplicate key
		// win, so {"t":"cancel","id":"decoy","id":"victim"} would
		// dispatch to onCancel with id=victim while the pump routed on
		// "decoy". routeInflight already refuses the divergence for
		// routed frames; handlers get the same guard.
		if id != "" && frameIDField(f) != id {
			c.opts.Log.Printf("fed: dropping frame %q: peeked id %q, parsed id %q",
				typ, id, frameIDField(f))
			continue
		}
		switch f.(type) {
		case *Ping:
			_ = c.Send(&Pong{T: TPong})
			continue
		case *Pong:
			c.recordPongRTT() // ticket #54: link latency rides the keepalive
			continue          // liveness already recorded
		}
		c.mu.Lock()
		h := c.handlers[typ]
		c.mu.Unlock()
		if h != nil {
			c.dispatch(h, f, typ)
		}
		// Frames this channel does not serve (e.g. a Status arriving at a
		// hub, which only ever sends them — see attachChannel) are ignored:
		// a channel stays alive even if one feature is dark.
	}
}

// dispatch runs one frame handler under a recover guard: a panicking
// handler must not take the read pump — and with it the whole process —
// down. The frame is dropped and the panic logged with a stack.
func (c *Conn) dispatch(h Handler, f Frame, typ string) {
	defer func() {
		if r := recover(); r != nil {
			c.opts.Log.Printf("fed: frame handler panic on %q: %v\n%s", typ, r, debug.Stack())
		}
	}()
	h(c, f)
}

// maybeTouch runs the throttled liveness bookkeeping (hub side).
func (c *Conn) maybeTouch() {
	if c.opts.Touch == nil {
		return
	}
	now := time.Now()
	last := c.lastTouch.Load()
	if now.UnixNano()-last < int64(c.opts.TouchThrottle) {
		return
	}
	if c.lastTouch.CompareAndSwap(last, now.UnixNano()) {
		c.opts.Touch()
	}
}

// ---------------------------------------------------------------- multiplexing

// OpenRequest registers a request id and returns the channel its routed
// frames arrive on, plus a done func that must be called when the request
// finishes (releases the per-peer in-flight slot). Task 3's tunnel is the
// consumer; the registry and the cap exist now so the wire format and the
// backpressure story are settled. NOTE: the frame channel receives no
// sentinel when the Conn dies — consumers must select on c.Done().
func (c *Conn) OpenRequest(id string) (<-chan Frame, func(), error) {
	// Closed FIRST, deterministically (scan-2 #31): with a free slot and a
	// Conn that closed BEFORE this call, a single select would pick between
	// them at random and surface ErrTooManyInflight for a Conn that is
	// simply gone.
	select {
	case <-c.closed:
		return nil, nil, ErrClosed
	default:
	}
	select {
	case c.sem <- struct{}{}:
		// Re-check (scan-3 #138): if the Conn closed between the pre-check
		// and taking the slot, both cases above were ready and select could
		// still pick the slot — registering a route on a dead Conn (the
		// slot held until done, the caller handed a channel that can never
		// receive). With the re-check the verdict is deterministic for a
		// Conn that is dead by the time the slot is claimed; a close that
		// lands after it is a live race the OpenRequest contract already
		// covers (consumers select on Done). The hand-back is NON-BLOCKING
		// (#272, the #225 refundInboundSlot pattern): a plain receive
		// would park this caller — a tunnel consumer or the transit
		// forwarder — forever if a concurrent release had already eaten
		// the element; skipping loses at most one slot on a dead Conn.
		select {
		case <-c.closed:
			c.refundOutboundSlot()
			return nil, nil, ErrClosed
		default:
		}
	case <-c.closed:
		return nil, nil, ErrClosed
	default:
		// Cap is a hard limit: callers must not queue behind it (task 3
		// surfaces this as a routing backpressure signal).
		return nil, nil, ErrTooManyInflight
	}
	ch := make(chan Frame, 32)
	route := &inflightRoute{ch: ch, gone: make(chan struct{})}
	c.mu.Lock()
	if _, dup := c.inflight[id]; dup {
		c.mu.Unlock()
		// Hand-back, not a release (#272): the same non-blocking refund as
		// the re-check above — on a LIVE conn too, where a concurrent
		// done() may have eaten the element this refund meant to return.
		c.refundOutboundSlot()
		return nil, nil, errors.New("fed duplicate request id")
	}
	c.inflight[id] = route
	c.mu.Unlock()
	var once sync.Once
	done := func() {
		once.Do(func() {
			c.mu.Lock()
			delete(c.inflight, id)
			c.mu.Unlock()
			// Signal any routeInflight grace wait that this id has no
			// consumer anymore: a frame parked on the full channel must
			// unwind as "consumer gone", never as "peer stalled".
			close(route.gone)
			c.releaseOutboundSlot()
		})
	}
	return ch, done, nil
}

// TryAcquireInbound claims one INBOUND serving slot (#46 M6): the cap on
// requests this box serves for the far end at once. Non-blocking — a full
// cap is a backpressure signal, never a queue (the caller answers the Req
// with a busy error). Returns a release func to call when the served request
// finishes, and false when the link is at its cap. A closed Conn reports
// false (nothing to serve into) — checked before AND after the claim
// (#225, mirroring OpenRequest).
func (c *Conn) TryAcquireInbound() (func(), bool) {
	select {
	case <-c.closed:
		return nil, false
	default:
	}
	select {
	case c.inSem <- struct{}{}:
		// Re-check (#225, the shape OpenRequest's scan-3 #138 re-check
		// set): if the Conn closed between the pre-check and taking the
		// slot, both cases above were ready and select could still pick
		// the slot — handing a serving token to a dead Conn. Release it
		// and report nothing to serve into; a close that lands after the
		// re-check is a live race the caller's Done()-select contract
		// already covers.
		select {
		case <-c.closed:
			c.refundInboundSlot()
			return nil, false
		default:
		}
	case <-c.closed:
		return nil, false
	default:
		return nil, false
	}
	var once sync.Once
	return func() { once.Do(func() { c.releaseInboundSlot() }) }, true
}

// refundInboundSlot gives a just-taken inbound slot back WITHOUT waiting:
// tokens are fungible, so a concurrent release (or anything else draining
// the channel) may already have consumed the element this call added, and
// a plain receive would then park forever — on the read pump, stalling
// frame dispatch and pong draining until the pinger tears a live channel
// down as "dead". Skipping the drain on an already-dead Conn loses at
// most one inbound slot, which is harmless; hanging is not. Non-blocking
// by construction; pinned by TestRefundInboundSlotCannotBlock.
func (c *Conn) refundInboundSlot() {
	select {
	case <-c.inSem:
	default:
	}
}

// refundOutboundSlot is the #225 hand-back pattern applied to sem (#272):
// OpenRequest's re-check and duplicate-id refund return the just-claimed
// slot WITHOUT waiting. Same reasoning as refundInboundSlot, same theft
// scenario (tokens fungible, a concurrent done()/refund may already have
// eaten the element), different blast radius: the caller here is a tunnel
// consumer or the transit forwarder, so a park wedges that request's
// completion instead of the read pump. A skipped drain loses at most one
// slot on an already-broken conn — harmless; hanging is not. Non-blocking
// by construction; pinned by TestRefundOutboundSlotCannotBlock.
func (c *Conn) refundOutboundSlot() {
	select {
	case <-c.sem:
	default:
	}
}

// releaseOutboundSlot / releaseInboundSlot return a paired completion's
// slot. The caller's sync.Once owns "exactly once per acquire" (#272's
// pairing law); these own "never park". In a lawfully paired run the
// channel ALWAYS still holds a token when the release runs: every claim
// contributes one send, every receive (refund or release) belongs to
// exactly one claim and follows that claim's own send, and nothing else
// drains the channels — so at any acquire's release the occupancy is at
// least one (its own). An EMPTY semaphore at release time therefore means
// accounting is ALREADY corrupted upstream, and the old bare receive
// answered that state by parking the completing goroutine forever — an
// undebuggable stall (serve goroutines would pile up until the serving
// capacity wedges). The sanctioned response is a loud, countable event
// instead: log + slotMisses. This never silently breaks pairing — the
// select ALWAYS takes the token when one is there; the miss branch only
// fires when there is nothing left to take. Pinned by
// TestOutboundReleaseNeverParksOnStolenSlot and
// TestInboundReleaseNeverParksOnStolenSlot (loud legs + hang bounds).
func (c *Conn) releaseOutboundSlot() {
	select {
	case <-c.sem:
		return
	default:
	}
	c.slotMisses.Add(1)
	c.opts.Log.Printf("fed: outbound slot release found sem empty: slot accounting corrupted (stolen token or unpaired release); surfacing loudly instead of hanging")
}

func (c *Conn) releaseInboundSlot() {
	select {
	case <-c.inSem:
		return
	default:
	}
	c.slotMisses.Add(1)
	c.opts.Log.Printf("fed: inbound slot release found inSem empty: slot accounting corrupted (stolen token or unpaired release); surfacing loudly instead of hanging")
}

// routeInflight decodes and delivers a frame to the registry entry for id.
// Returns false when no request owns the id. typ is the already-peeked
// frame type (single-parse path, see decodeWith).
//
// The delivery is BOUNDED (ticket #39): the read pump is shared by every
// request on the channel, so a consumer that stopped draining its own
// stream must never hold it. The old unbounded wait head-of-line-blocked
// every other stream and every liveness read until the pinger tore the
// channel down ~PingInterval+PongTimeout later — misattributing a live
// peer as dead. A consumer given PongTimeout without draining a single
// frame is treated as dead: the channel closes with an honest reason and
// every consumer unwinds off Done() (the OpenRequest contract already
// requires selecting on it, so no consumer hangs).
func (c *Conn) routeInflight(id, typ string, data []byte) bool {
	c.mu.Lock()
	route, ok := c.inflight[id]
	c.mu.Unlock()
	if !ok {
		return false
	}
	f, err := decodeWith(typ, data)
	if err != nil {
		c.opts.Log.Printf("fed: dropping routed frame: %v", err)
		return true
	}
	// The peek fast path reads the FIRST "id" in canonical position while
	// encoding/json lets a duplicate key win; a frame routed to request A
	// but carrying a different id after the full parse is a hostile
	// cross-stream injection attempt — refuse it (ticket #39).
	if got := frameIDField(f); got != id {
		c.opts.Log.Printf("fed: dropping routed frame: routed to %q but carries id %q", id, got)
		return true
	}
	select {
	case route.ch <- f:
		return true
	case <-c.closed:
		return true
	default:
	}
	// The consumer's buffer is full: give it PongTimeout (the same budget a
	// silent peer gets) to take a frame before the channel is dropped. The
	// gone arm unwinds an ABANDONED stream: the consumer deregistered
	// (release ran) while this frame waited for buffer space, so nobody
	// will ever drain ch again — the request is over, the frame is moot,
	// and the SHARED channel is healthy: dropping the frame must never
	// tear down the channel every other stream on this peer rides.
	grace := time.NewTimer(c.opts.PongTimeout)
	defer grace.Stop()
	select {
	case route.ch <- f:
	case <-c.closed:
	case <-route.gone:
		c.opts.Log.Printf("fed: request %q: consumer gone — dropping the frame, not the channel", id)
	case <-grace.C:
		// The consumer's release may have run at (almost) the same moment
		// the grace timer expired: both cases are then ready and select
		// picks at random. Re-check gone first so the abandoned-stream case
		// always wins — tearing down the SHARED channel for a stream that
		// merely ended is the spurious, misattributed teardown this arm
		// exists to avoid (scan-3 #138).
		select {
		case <-route.gone:
			c.opts.Log.Printf("fed: request %q: consumer gone — dropping the frame, not the channel", id)
		default:
			c.opts.Log.Printf("fed: request %q: consumer drained nothing within %v — dropping the channel, not blaming the peer", id, c.opts.PongTimeout)
			c.Close(websocket.StatusInternalError, "request consumer stalled")
		}
	}
	return true
}

// ---------------------------------------------------------------- close

// closeForceDelay bounds Conn.Close: after Close, the read pump's socket
// is torn down at most this long later (see Serve), so Done — and anything
// waiting on it, like dialer.stop — lands within ~1s even against a dead
// peer that never answers the close handshake.
const closeForceDelay = time.Second

// Close shuts the channel down once: pumps stop, the socket closes with
// code+reason. It returns immediately — close-frame delivery is
// best-effort and happens in the background (the frame itself goes out
// within milliseconds; the handshake reply wait is bounded by the pump's
// forced teardown). Safe from any goroutine, including the pumps.
func (c *Conn) Close(code websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		close(c.closed)
		// A pending pong watch has nothing left to police: stop it so it
		// does not fire (and re-Close) after the channel is already gone.
		if t := c.pongWatch.Swap(nil); t != nil {
			t.Stop()
		}
		// Detached: ws.Close writes our close frame right away, then
		// waits for the peer's reply — a wait that can outlive the
		// socket (the pump force-cancel frees the library's readMu at
		// closeForceDelay). Callers must not pay for it.
		go func() { _ = c.ws.Close(code, reason) }()
		if !c.serving.Load() {
			// Nobody runs the read pump to mark death (Serve was never
			// called, or races just after this check — its defer then
			// fires the same once).
			c.markDead()
		}
	})
}

// Done returns a channel closed exactly once when the Conn is fully dead
// (after the read pump exits). In-flight request channels get NO sentinel
// frame on death — task 3's tunnel consumers must always select on Done()
// alongside their frame channel.
func (c *Conn) Done() <-chan struct{} { return c.dead }

func (c *Conn) markDead() {
	c.deadOnce.Do(func() { close(c.dead) })
}

// Closed reports whether the channel has been closed.
func (c *Conn) Closed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}
