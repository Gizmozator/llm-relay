// Spoke side (plan 2026-11-22-relay-federation, task 2): dial the hub's
// /federation/v1/connect with the stored server token, run the hello
// handshake, then serve the channel until it dies — and reconnect with
// jittered exponential backoff (BackoffMin→BackoffMax, reset once a
// connection has held for StableAfter).
package fed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"llm-relay/internal/store"
	"llm-relay/internal/tlscert"
)

type dialer struct {
	db      *sql.DB
	mgr     *Manager
	connID  int64 // the hub_connections row this dialer owns
	hubURL  string
	token   string
	pin     string // optional hub cert fingerprint (plan 2026-11-24-remote-tls-v1)
	opts    Options
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	dialSem chan struct{} // cap 1: one attempt at a time; also dial counter seam
	// httpClient is built once from pin (the pin is fixed for the dialer's
	// lifetime) and reused across reconnects, so the backoff loop does not
	// leak a fresh Transport — and its idle sockets — on every dial attempt.
	// nil when no pin (library default client, normal CA verification).
	httpClient *http.Client
	// pinErr holds a pin-parse failure surfaced per dial. The store validates
	// hub_pin on write, so this is nil in practice.
	pinErr error
	// wg tracks the post-connect catalog push goroutines: stop() must not
	// return while one is still inside SpokePublishReport or a bounded Send
	// (ocr #48-low8) — Manager.Close's teardown guarantee is that no DB
	// access outlives it, and a push that escaped would race the sql.DB
	// close (and arm a retry timer into a dead manager).
	wg sync.WaitGroup
	// mu guards the start/stop handshake (ticket #39): ConnStop can be
	// handed a dialer that Reload created but has not started yet (it
	// stops outside m.mu while Reload's start loop is still ahead), and
	// waiting on d.done for a run() that never launched would block until
	// that start loop releases it. started records the launch; stopped
	// makes a later start() a no-op.
	mu      sync.Mutex
	started bool
	stopped bool
}

// sameDial reports whether a live dialer still matches its connection's dial
// triple. Reload keeps the channel when it does — a label-only edit (or a
// sibling connection's edit) must not drop a healthy connection and re-dial.
func (d *dialer) sameDial(c store.HubConnection) bool {
	return d.hubURL == c.HubURL && d.token == c.Token() && d.pin == c.HubPin
}

func newDialer(db *sql.DB, c store.HubConnection, opts Options, mgr *Manager) *dialer {
	ctx, cancel := context.WithCancel(context.Background())
	d := &dialer{
		db: db, mgr: mgr, connID: c.ID, hubURL: c.HubURL, token: c.Token(), pin: c.HubPin,
		opts: opts, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		dialSem: make(chan struct{}, 1),
	}
	if c.HubPin != "" {
		tlsCfg, err := tlscert.DialConfig(c.HubPin)
		if err != nil {
			d.pinErr = err
		} else {
			// coder/websocket takes TLS via the HTTP client's transport.
			d.httpClient = &http.Client{Transport: &http.Transport{TLSClientConfig: tlsCfg}}
		}
	}
	return d
}

func (d *dialer) start() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.started || d.stopped {
		// stopped: a stop() already landed on this dialer before its
		// start (Reload/ConnStop race) — launching now would dial forever.
		return
	}
	d.started = true
	go d.run()
}

// stop cancels the loop and waits for it to exit: after stop returns, no
// dial can still fire (Reload relies on this for "no further dials"). On a
// dialer that was never started there is nothing to wait for — done only
// closes when run() exits, so waiting on it would hang until a (possibly
// still-pending) start() launched the loop just to let it die (ticket #39).
func (d *dialer) stop() {
	d.cancel()
	d.mu.Lock()
	d.stopped = true
	started := d.started
	d.mu.Unlock()
	if started {
		<-d.done
	}
}

func (d *dialer) run() {
	defer close(d.done)
	// LIFO: the push goroutines land before done closes, so stop()'s wait on
	// d.done is also a wait on them (each push is bounded: pushMu is held
	// only across bounded work, SendTimeout caps the queue wait).
	defer d.wg.Wait()
	backoff := d.opts.BackoffMin
	for {
		started := time.Now()
		err := d.dialOnce()
		if d.ctx.Err() != nil {
			return
		}
		if time.Since(started) >= d.opts.StableAfter {
			backoff = d.opts.BackoffMin // a held connection resets the ladder
		}
		sleep := jitter(backoff)
		d.opts.Log.Printf("fed: spoke channel down (%v); redial in %s", err, sleep.Round(time.Millisecond))
		select {
		case <-time.After(sleep):
		case <-d.ctx.Done():
			return
		}
		if backoff *= 2; backoff > d.opts.BackoffMax {
			backoff = d.opts.BackoffMax
		}
	}
}

// jitter spreads a retry over [d/2, d] so a hub restart does not meet a
// synchronized thundering herd of spokes.
func jitter(d time.Duration) time.Duration {
	return d/2 + time.Duration(rand.Int63n(int64(d/2)+1))
}

// dialOnce performs one full connect: upgrade, hello/hello_ack, then
// Serve until the channel dies. A live channel is published on the Manager
// (the tunnel's route to the hub), the spoke's catalog goes out immediately
// (the hub answers with its merged catalog), and when the channel dies every
// materialized backend is disabled — the rows stay so model ids survive the
// reconnect, and the hub's next catalog frames re-enable what still exists.
func (d *dialer) dialOnce() error {
	d.dialSem <- struct{}{}
	defer func() { <-d.dialSem }()

	url := strings.TrimSuffix(d.hubURL, "/") + "/federation/v1/connect"
	// Hard TLS rule: a hub_url that slipped through validation (a DB row
	// predating the https requirement) must never be dialed in the clear.
	if !strings.HasPrefix(d.hubURL, "https://") {
		return fmt.Errorf("hub_url %q is not https://: federation requires TLS (set an https hub_url on the Federation page)", d.hubURL)
	}
	if d.pinErr != nil {
		return fmt.Errorf("hub_pin: %w", d.pinErr)
	}
	dialOpts := &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + d.token}},
		// nil when no pin → coder/websocket's default client (normal CA
		// verification). Built once in newDialer and reused across dials.
		HTTPClient: d.httpClient,
	}
	dctx, dcancel := context.WithTimeout(d.ctx, d.opts.DialTimeout)
	ws, _, err := websocket.Dial(dctx, url, dialOpts)
	dcancel()
	if err != nil {
		return fmt.Errorf("dial %s: %w", url, err)
	}
	// Bound the socket BEFORE the handshake reads: the hub is untrusted
	// input at this point (hello_ack has authenticated nothing), and the
	// Conn's own SetReadLimit only lands after the handshake — the
	// library default must not be the only cap on what a hostile hub can
	// push into this process.
	ws.SetReadLimit(ReadLimit)
	ack, err := d.handshake(ws)
	if err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "handshake failed")
		return err
	}
	// Ticket #23/#24: persist the hub's federation name from its hello_ack so
	// the fairness label and slug survive disconnects and restarts. An ack
	// without a name (old hub, or the hub cleared its name) overwrites the
	// stored one with "" — the last handshake is the truth. A failed write
	// only costs the label; the channel is healthy, so log and go.
	// The ack has authenticated nothing yet (the hub is untrusted input at
	// this point), so every remote-controlled identity string on it is
	// sanitized before it reaches the store or the registry (#82).
	hubName, hubVer, hubFedName := SanitizeVersion(ack.Name), SanitizeVersion(ack.Version), SanitizeVersion(ack.FedName)
	if err := store.SetHubConnectionName(d.db, d.connID, hubFedName); err != nil {
		d.opts.Log.Printf("fed: store hub federation name (conn %d): %v", d.connID, err)
	}
	// #151: the hub also echoes the hub-side account its token maps to, so the
	// fairness folds can tell the owner's own traffic apart from a stranger's
	// (the hub stamps a served row's fed_user with the CONSUMER's hub-side
	// name; without this the spoke cannot know that consumer is itself). Same
	// untrusted-ack discipline: sanitize before it reaches the row, and an ack
	// without the field (an old hub) clears what a previous handshake stored,
	// so the spoke falls back to today's behaviour rather than trusting a
	// stale identity. A failed write only costs the self-use rule; the channel
	// is healthy, so log and go.
	hubOwner := SanitizeVersion(ack.PeerOwner)
	if err := store.SetHubConnectionOwnerName(d.db, d.connID, hubOwner); err != nil {
		d.opts.Log.Printf("fed: store hub owner name (conn %d): %v", d.connID, err)
	}
	// The slug may have moved with the reported name (slugSource prefers it),
	// so re-derive it and read it back: the materializer namespaces this
	// connection's rows with it. A failed read FAILS the attempt (ticket
	// #39): publishing a "" slug through setSpokeConn would materialize
	// this hub's rows un-namespaced until the next frame — a transient DB
	// blip polluting the local namespace. Redialing costs one backoff cycle
	// and re-reads the row; the socket is closed here because the handshake
	// already consumed the upgrade. The slug REFRESH failing fails the
	// attempt too (scan-2 #34): the asymmetry (log-only here, fatal below)
	// meant proceeding under a stale namespace — benign today, but the
	// redial is one backoff cycle and the next attempt reads the truth.
	if err := store.EnsureConnectionSlugs(d.ctx, d.db); err != nil {
		_ = ws.Close(websocket.StatusInternalError, "slug refresh failed")
		return fmt.Errorf("refresh connection slug (conn %d): %w", d.connID, err)
	}
	hc, err := store.HubConnectionByID(d.ctx, d.db, d.connID) // #187: the dialer's own ctx
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "slug lookup failed")
		return fmt.Errorf("read connection slug (conn %d): %w", d.connID, err)
	}
	slug := hc.Slug
	conn := NewConn(ws, d.opts)
	d.mgr.attachChannel(conn, nil, d.connID)
	d.mgr.setSpokeConn(d.connID, conn, hubName, hubVer, slug)
	d.mgr.mat.connOnline(d.connID)
	defer func() {
		d.mgr.clearSpokeConn(d.connID, conn)
		d.mgr.mat.connOffline(d.connID)
	}()
	// Announce our catalog right away; the hub answers with the merged
	// catalog (its own entries + the other spokes' relayed ones). Off the
	// dialer goroutine (scan-2 #29): a slow hub must not delay the read
	// pump's start — the push is queue-bounded (pushSendBudget), but even
	// that bound belongs off the path that brings the pump up. Tracked on
	// d.wg so run()'s exit (and stop()'s wait) covers it (#48-low8).
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.mgr.cats.pushSpokeCatalog(d.connID)
	}()
	return conn.Serve(d.ctx)
}

// handshake sends hello and waits for a matching hello_ack (raw reads —
// the Conn pumps start after this returns). The accepted ack is returned so
// the caller can publish the hub's identity (name/version) with the channel.
func (d *dialer) handshake(ws *websocket.Conn) (*HelloAck, error) {
	hello, err := Encode(&Hello{T: THello, Proto: Protocol,
		Name: d.opts.InstanceName, Version: d.opts.Version})
	if err != nil {
		return nil, err
	}
	wctx, wcancel := context.WithTimeout(d.ctx, d.opts.WriteTimeout)
	defer wcancel()
	if err := ws.Write(wctx, websocket.MessageText, hello); err != nil {
		return nil, fmt.Errorf("send hello: %w", err)
	}
	rctx, rcancel := context.WithTimeout(d.ctx, d.opts.HelloTimeout)
	defer rcancel()
	_, data, err := ws.Read(rctx)
	if err != nil {
		return nil, fmt.Errorf("hello_ack: %w", err)
	}
	f, err := Decode(data)
	if err != nil {
		return nil, err
	}
	ack, ok := f.(*HelloAck)
	if !ok {
		return nil, errors.New("expected hello_ack")
	}
	if ack.Proto != Protocol {
		return nil, fmt.Errorf("hub proto mismatch: %d", ack.Proto)
	}
	return ack, nil
}
