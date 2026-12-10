// Fairness red-limit gate (ticket #26): when a consuming user's fairness
// net (served − consumed) over the configured reset window passes the red
// limit, their /v1 consumption requests are answered 429 + Retry-After
// (seconds to the next window reset). The check runs after authentication
// and before any proxy work, on the hub and the spoke alike — each box
// enforces its own users against its own ledger.
//
// Cost: the settings block and each user's verdict are cached for RedTTL
// (the HealthCache idiom), so a steady-state request costs a mutex and a
// time compare, and the ledger query runs at most once per user per TTL.
// A settings change takes up to one TTL to bite; a failed check FAILS OPEN
// (logged) — a transient DB hiccup must not cut off every consumer, the
// fairness ledger is an accounting tool, not a security boundary.
package proxy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"llm-relay/internal/store"
)

// RedTTL is how long a red-limit verdict — and the settings block behind
// it — is reused. The limit is a slow-moving admin knob, not a per-request
// truth; 30 s bounds both the ledger load and the staleness an operator
// sees after saving a change.
var RedTTL = 30 * time.Second

// redStoreTimeout bounds one red-path store call (#40, re-bounded #204,
// extended to the settings read by #292). It is the deadline of the
// runner's OWN context (see runCheck and refreshConfig): when it expires,
// the flight's queries stop where they stand and their pooled connections
// go back to the pool, instead of an abandoned goroutine holding one of
// the four until the store happens to finish — the accumulation that
// turned a slow store into a starving one. callBounded's wall-clock race
// remains as a belt for the ONE red-path read whose store call still
// takes a bare *sql.DB and cannot be cancelled (the transit user read,
// store.UserByID): on expiry the runner fails open on schedule and the
// waiters go free, and the abandoned call completes once the pool frees.
// 10 s sits above the 5 s SQLite busy timeout so a merely-contended (not
// stalled) read still answers normally. A var so tests can shrink the
// deadline.
var redStoreTimeout = 10 * time.Second

// callBounded runs fn on a helper goroutine and returns its result, or a
// timeout error after redStoreTimeout. A panic inside fn is contained
// (converted to an error) so the caller's singleflight cleanup still runs
// — same wedge class the direct recover() guarded before the call moved
// off the runner's frame.
//
// Since #204 this is a BELT, not the primary bound: the ledger walk runs
// under the runner's own deadline-bound context, so an expired deadline
// stops the query itself and releases the connection. The race stays for
// the store calls that take a bare *sql.DB and ignore any ctx — without
// it those would be unbounded, and a wall clock is the only bound a
// non-cancellable call has.
func callBounded[T any](name string, fn func() (T, error)) (T, error) {
	type box struct {
		v   T
		err error
	}
	done := make(chan box, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- box{err: fmt.Errorf("%s panicked: %v", name, r)}
			}
		}()
		v, err := fn()
		done <- box{v, err}
	}()
	select {
	case b := <-done:
		return b.v, b.err
	case <-time.After(redStoreTimeout):
		var zero T
		return zero, fmt.Errorf("%w: %s timed out after %v (store pool stalled?)", errBoundedTimeout, name, redStoreTimeout)
	}
}

// retagDeadline re-tags a store call's own deadline error as the
// bounded-timeout class (#204). The cause stays wrapped (#218): the #204
// line used one %w and one %v, which kept the sentinel class but left the
// wrapped cause — which pass of the ledger walk failed — as unreachable
// text. Both operands are %w now (Go 1.20+ unwraps to a slice), so
// errors.Is AND errors.As walk the whole chain; the formatted message is
// the same string either way, so the fail-open log line does not move.
func retagDeadline(e error) error {
	return fmt.Errorf("%w: %w", errBoundedTimeout, e)
}

// redCheckProbe, when set (tests only), is called once per REAL
// store.FedRedCheck run — the singleflight test counts it to prove N
// concurrent misses collapse into one ledger walk.
var redCheckProbe func()

// redConfigProbe, when set (tests only), is called once per REAL
// store.GetFedRedLimitConfig run (panic-injection for the wedge test).
var redConfigProbe func()

type redVerdict struct {
	blocked bool
	retry   time.Duration
	at      time.Time
}

// errBoundedTimeout marks a callBounded deadline hit (vs. an ordinary
// store error) so the caller can apply the timeout cooldown (#40 ocr
// round) instead of treating a stall like a transient query failure.
var errBoundedTimeout = errors.New("bounded store call timed out")

type redCfgEntry struct {
	cfg store.FedRedLimitConfig
	ok  bool
	at  time.Time
}

// redGate caches the settings block and the per-user verdicts. The mutex
// guards ONLY the maps and the snapshot swap — no DB call ever runs under
// it (a TTL expiry must not serialize all /v1 traffic behind three
// settings queries, which on the 4-conn pool could mean blocking on conn
// acquisition while holding a process-wide lock). Concurrent misses
// collapse through singleflight channels: one ledger walk per user per
// TTL, every waiter shares the runner's result instead of stampeding the
// aggregation queries (the FedUserTotals family is heavy on a real
// usage_log).
type redGate struct {
	db       *sql.DB
	mu       sync.Mutex
	cfg      *redCfgEntry
	cfgCall  chan struct{}           // non-nil while a settings refresh is in flight
	verdicts map[int64]redVerdict    // finished verdicts, keyed by user id
	inflight map[int64]chan struct{} // per-user singleflight (mu)
	// cool records per-user timeouts (mu): after a bounded-call timeout,
	// the user's runner does not re-arm for redTimeoutCooldown (below).
	cool map[int64]time.Time
}

// redTimeoutCooldown is how long a user's check stays failed-open after
// its bounded store call timed out (#40 ocr round). Without it, a
// sustained pool stall clears the singleflight slot on every timeout and
// EVERY request spawns a fresh runner plus an abandoned goroutine — the
// stall turns into an unbounded goroutine/query generator. With it, each
// user pays at most one doomed runner per cooldown and the rest fail open
// for free (a stale-negative: fail-open is the honest answer while the
// store is wedged anyway). A var so tests can shrink it.
var redTimeoutCooldown = 5 * time.Second

func newRedGate(db *sql.DB) *redGate {
	return &redGate{
		db:       db,
		verdicts: map[int64]redVerdict{},
		inflight: map[int64]chan struct{}{},
		cool:     map[int64]time.Time{},
	}
}

// redCheck reports whether this consuming user is currently cut off, and
// the Retry-After to hand them. Cheap when the limit is off (the default):
// one cached config read plus one cached PK lookup per user per TTL (the
// override column decides whether a user is limited while the global
// switch is off — an admin may limit one account while everyone else runs
// free), and the ledger query only for users actually under an active
// limit.
func (h *Handler) redCheck(u *store.User) (time.Duration, bool) {
	cfg, ok := h.red.config()
	if !ok {
		return 0, false // settings read failed: fail open (logged there)
	}
	if u.Role == "admin" {
		return 0, false // admins are exempt: no query at all
	}
	return h.red.verdict(u, cfg)
}

// peerRedCheck reports whether the partner ORG behind one peering link is
// over the red limit right now (ticket #46). The virtual account has no
// users row — no admin exemption and no per-account override exist, so the
// GLOBAL limit applies and a disabled global limit means "off" for every
// link. The verdict cache is shared with the per-user gate (keyed by the
// link's virtual id, a band no user id ever reaches): one ledger walk per
// link per TTL, same singleflight, same fail-open contract.
func (h *Handler) peerRedCheck(linkID int64) (time.Duration, bool) {
	cfg, ok := h.red.config()
	if !ok {
		return 0, false
	}
	if cfg.Limit < 0 {
		return 0, false // global red limit off: no per-link override exists
	}
	return h.red.verdictKeyed(store.PeerLinkVirtualID(linkID), cfg, func(ctx context.Context) (bool, time.Duration, error) {
		return store.FedPeerRedCheck(ctx, h.red.db, cfg, linkID, time.Now())
	})
}

// transitCooling reports whether this user's red check sits in the
// post-timeout cooldown (ocr round on #52, same class as the verdict
// path's cool): during a sustained pool stall every transit frame would
// otherwise spawn a fresh callBounded helper whose UserByID keeps waiting
// on the pool — the abandoned queue grows with stall_duration × frame-rate
// and replays against the pool exactly when it recovers. Shares the gate's
// cool map: a stall is a stall, whichever read hit it.
func (g *redGate) transitCooling(id int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	t, ok := g.cool[id]
	return ok && time.Since(t) < redTimeoutCooldown
}

// markTransitTimeout arms the cooldown and logs the FIRST timeout per
// window (ocr round: the verdict path logs its stalls; silence here left a
// wedged pool with zero log evidence on the transit gate).
func (g *redGate) markTransitTimeout(id int64) {
	g.mu.Lock()
	if t, ok := g.cool[id]; ok && time.Since(t) < redTimeoutCooldown {
		g.mu.Unlock()
		return // already cooling — the arming call logged it
	}
	g.cool[id] = time.Now()
	g.mu.Unlock()
	// Logged AFTER the unlock (#137): nothing blocking may run under this
	// mutex — a stalled stderr would park every /v1 request in config().
	log.Printf("relay: red limit transit user read timed out for user %d (store pool stalled?); failing open for %v", id, redTimeoutCooldown)
}

// RedCheckUser is the exported entry for the federation manager's transit
// gate (ticket #26 review): resolve the consuming hub-side user and run
// the same cached verdict. An unknown id or a failed read fails open.
// The user read runs bounded (scan2 #52, same wedge class #40 bounded for
// the other red reads): store.UserByID takes a bare *sql.DB, so under pool
// exhaustion it would park the transit frame indefinitely instead of
// failing open.
func (h *Handler) RedCheckUser(userID int64) (time.Duration, bool) {
	if h.red.transitCooling(userID) {
		return 0, false
	}
	u, err := callBounded("red limit transit user read", func() (*store.User, error) {
		return store.UserByID(h.DB, userID)
	})
	if err != nil {
		switch {
		case errors.Is(err, errBoundedTimeout):
			h.red.markTransitTimeout(userID)
		case !errors.Is(err, store.ErrNotFound):
			log.Printf("relay: red limit transit user %d: %v", userID, err)
		}
		return 0, false
	}
	return h.redCheck(u)
}

// config returns the cached settings block, refreshing it on TTL expiry.
// The refresh runs OUTSIDE the mutex; a per-slot channel makes concurrent
// refreshers wait for the one in flight instead of each re-reading. A
// failed read is cached too (ok=false) so a DB hiccup is not hammered —
// and it fails open at the caller.
func (g *redGate) config() (store.FedRedLimitConfig, bool) {
	now := time.Now()
	for {
		g.mu.Lock()
		if g.cfg != nil && now.Sub(g.cfg.at) < RedTTL {
			e := g.cfg
			g.mu.Unlock()
			return e.cfg, e.ok
		}
		if g.cfgCall != nil {
			ch := g.cfgCall
			g.mu.Unlock()
			<-ch
			now = time.Now()
			continue
		}
		ch := make(chan struct{})
		g.cfgCall = ch
		g.mu.Unlock()
		return g.refreshConfig(ch)
	}
}

// refreshConfig runs the one in-flight settings read and publishes the
// result. The defer is the invariant: publish + clear cfgCall + close the
// waiters' channel happens on EVERY exit — including a panic inside the
// store call — because a slot left registered with an unclosed channel
// wedges every later request for the full TTL... forever (the waiters
// park on a channel whose runner is gone). A panic is treated as a failed
// read: cached as ok=false (not hammered), logged, and the caller fails
// open like for any other failure.
func (g *redGate) refreshConfig(ch chan struct{}) (cfg store.FedRedLimitConfig, ok bool) {
	var err error
	defer func() {
		failed := err != nil
		if r := recover(); r != nil {
			log.Printf("relay: red limit settings read panicked: %v", r)
			failed = true
		}
		e := &redCfgEntry{cfg: cfg, ok: !failed, at: time.Now()}
		// The failure line is captured here and logged after the unlock
		// (#137): a stalled stderr must not park every /v1 request behind
		// this mutex.
		var failLog string
		g.mu.Lock()
		if failed {
			if err != nil {
				failLog = fmt.Sprintf("relay: red limit settings read failed: %v", err)
			}
		} else if g.cfg == nil || g.cfg.cfg != cfg {
			// The block moved: every cached verdict was computed under the
			// old limit/unit/window, so all of them are stale — drop the
			// whole map (also bounds it against user churn, review #8).
			g.verdicts = map[int64]redVerdict{}
		}
		g.cfg = e
		g.cfgCall = nil
		close(ch)
		g.mu.Unlock()
		if failLog != "" {
			log.Print(failLog)
		}
	}()
	// #292: the settings read runs under the FLIGHT'S OWN deadline-bound
	// context — the shape runCheck already carries for the ledger walk
	// (#204): created per runner invocation, which is exactly one per
	// singleflight, cancelled at this frame's exit, and never any
	// waiter's ctx. Every waiter of this flight shares the one published
	// entry, so a disconnected reader must not be able to fail the read
	// for the others; and when the deadline expires the queued-or-running
	// query STOPS (database/sql honors ctx during conn acquisition) and
	// its pooled connection goes back to the pool, instead of an abandoned
	// helper holding its place until the store happens to finish — the
	// wall clock frees the waiter, it never freed the query.
	ctx, cancel := context.WithTimeout(context.Background(), redStoreTimeout)
	defer cancel()
	// The probe runs INSIDE the bounded call so a test stall lands where a
	// real stalled query lands (off the runner's frame, under the deadline).
	cfg, err = callBounded("red limit settings read", func() (store.FedRedLimitConfig, error) {
		if redConfigProbe != nil {
			redConfigProbe()
		}
		c, e := store.GetFedRedLimitConfig(ctx, g.db)
		if e != nil && errors.Is(e, context.DeadlineExceeded) {
			// The flight's own deadline expired inside the store call:
			// the same re-tag ruling runCheck carries (#204/#218) —
			// which of the two bounds fired first must not change the
			// verdict, the log class or the cooldown.
			e = retagDeadline(e)
		}
		return c, e
	})
	ok = err == nil
	return cfg, ok
}

// verdict runs the per-user ledger walk (the shape every user caller
// uses); the generic singleflight lives in verdictKeyed. The ctx the runner
// hands the closure is the flight's own deadline-bound context (#204) —
// never the calling request's: every waiter of the flight shares this one
// walk, so one disconnected browser must not be able to fail it for the
// others.
func (g *redGate) verdict(u *store.User, cfg store.FedRedLimitConfig) (time.Duration, bool) {
	return g.verdictKeyed(u.ID, cfg, func(ctx context.Context) (bool, time.Duration, error) {
		if redCheckProbe != nil {
			redCheckProbe()
		}
		return store.FedRedCheck(ctx, g.db, cfg, u.ID, time.Now())
	})
}

// verdictKeyed runs the ledger walk at most once per identity per TTL: the
// first miss registers itself as the runner and computes outside the lock;
// any concurrent request for the same id waits on the runner's channel and
// then reads the published verdict. A failed check is NOT cached (fail
// open for this request; the next one may retry).
//
// The id is a user id OR a peering virtual id (#46) — both are int64 keys
// into the same maps and the bands are disjoint by construction. check is
// the store call (FedRedCheck for users, FedPeerRedCheck for links); it
// runs exactly once per miss, outside every lock, and receives the flight's
// own deadline-bound ctx (#204) — the runner's, shared by every waiter of
// this flight, never a waiter's request ctx.
func (g *redGate) verdictKeyed(id int64, cfg store.FedRedLimitConfig,
	check func(ctx context.Context) (blocked bool, retry time.Duration, err error)) (time.Duration, bool) {
	for {
		now := time.Now()
		g.mu.Lock()
		if v, ok := g.verdicts[id]; ok && now.Sub(v.at) < RedTTL {
			g.mu.Unlock()
			return v.retry, v.blocked
		}
		if t, ok := g.cool[id]; ok && now.Sub(t) < redTimeoutCooldown {
			// The last check for this id timed out; the store is
			// wedged — fail open without arming another doomed runner
			// (#40 ocr round).
			g.mu.Unlock()
			return 0, false
		}
		if ch, ok := g.inflight[id]; ok {
			g.mu.Unlock()
			<-ch // runner publishes (or fails); loop re-reads or becomes the runner
			continue
		}
		ch := make(chan struct{})
		g.inflight[id] = ch
		g.mu.Unlock()
		return g.runCheck(id, cfg, ch, check)
	}
}

// runCheck performs the one in-flight ledger walk for u and publishes the
// verdict. The defer is the invariant (same wedge class as refreshConfig):
// close the waiters' channel and clear the map entry on EVERY exit — a
// panic inside the store call must not leave the slot registered with an
// unclosed channel, or every later request for this user parks forever.
// A panic is a failed check: not cached, logged, fail open.
//
// The verdict is published ONLY while the settings block it was computed
// under is still current (#40): config() can refresh (and the refresh drops
// the verdict map) while this walk runs, and stamping a stale-cfg verdict
// with at=now would stand for a full RedTTL after an admin's change — the
// wrong limit, unit or window enforced for that whole window. A moved cfg
// means: answer this request with what was computed (it is at most one
// request late), but do not cache it; the next request recomputes under
// the new block.
// verdictRes packs FedRedCheck's two answers for the bounded call
// (callBounded speaks (T, error)).
type verdictRes struct {
	blocked bool
	retry   time.Duration
}

func (g *redGate) runCheck(id int64, cfg store.FedRedLimitConfig, ch chan struct{},
	check func(ctx context.Context) (blocked bool, retry time.Duration, err error)) (retry time.Duration, blocked bool) {
	var err error
	defer func() {
		failed := err != nil
		if r := recover(); r != nil {
			log.Printf("relay: red limit check %d panicked: %v", id, r)
			failed = true
			retry, blocked = 0, false
		}
		// The failure line is captured here and logged after the unlock
		// (#137): nothing blocking may run under this mutex — a stalled
		// stderr would park every /v1 request in config()/verdictKeyed,
		// the exact wedge the singleflight and callBounded removed.
		var failLog string
		g.mu.Lock()
		if failed {
			if errors.Is(err, errBoundedTimeout) {
				// A stall, not a transient query error: hold this id's
				// runner off for the cooldown so a sustained wedge cannot
				// spawn a runner+goroutine per request (#40 ocr round).
				g.cool[id] = time.Now()
			}
			if err != nil {
				// Fail open: a broken check is not evidence the account is in the red.
				failLog = fmt.Sprintf("relay: red limit check %d failed: %v", id, err)
			}
		} else if g.cfg != nil && g.cfg.cfg == cfg {
			g.pruneLocked(time.Now())
			g.verdicts[id] = redVerdict{blocked: blocked, retry: retry, at: time.Now()}
		}
		close(ch)
		delete(g.inflight, id)
		g.mu.Unlock()
		if failLog != "" {
			log.Print(failLog)
		}
	}()
	// #204: the deadline belongs to the FLIGHT, not to any waiter and not
	// to the gate. One context per runner invocation — which is exactly
	// one per singleflight, because check runs once and every waiter reads
	// the published verdict — so a disconnected browser can never fail the
	// check for the others (#187's reason for keeping the verdict off the
	// request path), and when the deadline expires the store call's queries
	// STOP: the connection goes back to the pool instead of being held by
	// an abandoned goroutine. The cancel is deferred to this frame's exit,
	// which includes callBounded's timeout path. Cancelling does NOT kill
	// anything, though: Go has no way to stop a goroutine, so a check that
	// ignores the ctx keeps running — and holding its pooled connection —
	// until it finishes on its own. For those calls the wall clock is the
	// only bound there is (callBounded's whole reason to exist).
	ctx, cancel := context.WithTimeout(context.Background(), redStoreTimeout)
	defer cancel()
	v, err := callBounded("red limit check", func() (verdictRes, error) {
		b, rt, e := check(ctx)
		if e != nil && errors.Is(e, context.DeadlineExceeded) {
			// The flight's own deadline expired inside the store call.
			// That is the same failure class as callBounded's wall-clock
			// race (#40 ocr round): a stall, not a transient query error
			// or a policy decision — fail open, log, and arm the cooldown
			// so a sustained wedge cannot spawn a runner per request.
			// Which of the two bounds fired first must not change the
			// verdict, the log class or the cooldown, so the deadline
			// error is re-tagged as the bounded timeout.
			e = retagDeadline(e)
		}
		return verdictRes{blocked: b, retry: rt}, e
	})
	if err != nil {
		return 0, false
	}
	return v.retry, v.blocked
}

// pruneLocked drops verdicts whose TTL expired. Called on every fresh
// publish: without it the map grows across user create/delete cycles
// forever (review #8). The map holds one small entry per active user, so
// a full scan is the cheap honest bound.
func (g *redGate) pruneLocked(now time.Time) {
	for id, v := range g.verdicts {
		if now.Sub(v.at) >= RedTTL {
			delete(g.verdicts, id)
		}
	}
	for id, t := range g.cool {
		if now.Sub(t) >= redTimeoutCooldown {
			delete(g.cool, id)
		}
	}
}
