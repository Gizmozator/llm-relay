// Package ratelimit implements the server-wide abuse/DDoS protection tiers
// (ticket #18): in-memory token buckets behind a size-capped keyed store, an
// exponential login-failure lockout, and a global in-flight shed. The relay
// is a single-instance app with no external dependencies, so every limiter
// lives in-process; the price of that is that each structure must bound its
// own memory (see Store's eviction sweep) — a limiter that grows with the
// attack is the attack.
//
// Time is injected (a now passed per call) so tests drive refill and
// lockout windows deterministically instead of sleeping on wall-clock.
package ratelimit

import (
	"encoding/json"
	"math"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// StoreMax is the hard cap on live buckets per keyed store. Buckets are tiny
// (~50 B), so 64k of them is a few MB per tier — bounded memory even when
// every bucket belongs to a distinct spoofed key, while staying far above
// any legitimate deployment's distinct-client count.
const StoreMax = 65536

// maxTTL is the house ceiling for every duration this package derives from
// operator-supplied numbers: 1<<62 ns ≈ 146 years — "effectively never
// expires" (#137). It sits below MaxInt64 because float64 cannot represent
// MaxInt64 exactly, which keeps every float→Duration conversion here exact.
// NewStore clamps its refill window and Store.Allow clamps its derived
// Retry-After wait to it; retryAfter refuses to render beyond it (#254).
const maxTTL = time.Duration(1) << 62

// Rate is one tier's token-bucket shape: a sustained rate (tokens/second)
// and a burst capacity. A non-positive field disables the tier (the "0 =
// that tier off" config escape hatch for dev/LAN deployments).
type Rate struct {
	Rate  float64
	Burst float64
}

func (r Rate) enabled() bool { return r.Rate > 0 && r.Burst > 0 }

// bucket is one keyed token bucket.
type bucket struct {
	tokens float64
	last   time.Time
}

// Store is a set of per-key token buckets with a hard size cap. Eviction
// mirrors the login limiter it grew out of: on every call that finds the map
// at or over cap, buckets idle past the full-refill window (they can no
// longer hold credits, so deleting them is semantically identical to a
// reset) go first, then the fullest-credit ones (deleting a near-full
// bucket is also ≈ a reset; a drained bucket's consumed quota is the last
// thing eviction gives up — scan2 #58) until the map fits one more insert
// — making the cap a hard bound a unique-key flood cannot outgrow.
//
// A single mutex guards the map. Every operation is O(1) amortized (the
// sweep only runs while over cap), and the buckets live behind HTTP handlers
// that already cost orders of magnitude more (bcrypt, DB, upstream proxy),
// so sharding would add complexity without removing a real contention
// point. Callers may share one Store across routes; keys live in one
// namespace per Store, so callers must prefix keys per identity class.
type Store struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	rate    float64
	burst   float64
	ttl     time.Duration // idle past this = refilled to full = evictable
	max     int
	on      bool
}

// NewStore builds a store for one tier's Rate. rate/burst <= 0 yields a
// disabled store whose Allow always passes (tier off). A non-positive max
// falls back to StoreMax: a zero/negative cap would make the eviction sweep
// fire on the first insert and could panic the LRU slice bound (target < 0),
// so an enabled store always has a sane hard bound. Mirrors NewFailureTracker.
func NewStore(r Rate, max int) *Store {
	if max <= 0 {
		max = StoreMax
	}
	s := &Store{buckets: make(map[string]*bucket), rate: r.Rate, burst: r.Burst, max: max, on: r.enabled()}
	if s.on {
		// Full refill time: after this much idle a bucket is back at burst,
		// so an evicted bucket and a fresh one behave identically. The
		// float→int64 conversion is out of range past ~292 years of
		// burst/rate, and the wrap yields a NEGATIVE ttl — which makes the
		// TTL sweep match every bucket and wipe the whole store on each
		// at-cap call, silently stopping the limiting instead of bounding
		// memory. Clamp the window so an absurd operator value degrades to
		// "never expires" (#137). The ceiling is the package-wide maxTTL
		// (see its comment for why 1<<62 and not MaxInt64).
		full := r.Burst / r.Rate * float64(time.Second)
		if !(full > 0) || full > float64(maxTTL) {
			full = float64(maxTTL)
		}
		s.ttl = time.Duration(full) + time.Second
	}
	return s
}

// Allow consumes one token for key, reporting whether the call may run and,
// when it may not, how long until the next credit (the Retry-After value).
func (s *Store) Allow(key string, now time.Time) (bool, time.Duration) {
	if !s.on {
		return true, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Evict at >= cap (not >): the sweep must leave room for the bucket
	// this call may create, or the cap would be exceeded by one on every
	// other insert.
	if len(s.buckets) >= s.max {
		s.evictLocked(now)
	}
	b := s.buckets[key]
	if b == nil {
		b = &bucket{tokens: s.burst, last: now}
		s.buckets[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * s.rate
	if b.tokens > s.burst {
		b.tokens = s.burst
	}
	b.last = now
	if b.tokens < 1 {
		// Bound the derivation BEFORE the int64 conversion (#254): the
		// quotient scales by an operator-set rate, and a tiny positive
		// RATELIMIT_*_RATE drives it past what Duration can hold — the
		// out-of-range float→int64 step is implementation-defined and
		// wrapped NEGATIVE on amd64, shipping a negative Retry-After and
		// a nonsense wait budget to every caller. Saturate in the float
		// domain at the house ceiling instead: an absurd rate degrades to
		// "essentially never", the same bound NewStore puts on its own
		// refill window. NaN/negative outcomes are unreachable for a
		// positive rate but fold into the ceiling fail-closed; a genuine
		// zero (an instant credit at an infinite rate) stays zero —
		// clamping zeros up would be a self-inflicted denial.
		maxWaitSec := float64(maxTTL) / float64(time.Second)
		secs := (1 - b.tokens) / s.rate
		if math.IsNaN(secs) || secs < 0 || secs > maxWaitSec {
			secs = maxWaitSec
		}
		wait := time.Duration(secs * float64(time.Second))
		if wait > maxTTL { // the float product can round one ulp above
			wait = maxTTL
		}
		return false, wait
	}
	b.tokens--
	return true, 0
}

// Reset drops key's bucket (full credit restored): a successful login or a
// valid connect token proves this client is not the attacker, so their
// history is cleared rather than drained.
func (s *Store) Reset(key string) {
	if !s.on {
		return
	}
	s.mu.Lock()
	delete(s.buckets, key)
	s.mu.Unlock()
}

// Len reports live buckets (test hook for the size bound).
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.buckets)
}

// evictLocked sweeps expired buckets, then LRU-evicts down to a low-water
// mark so the bucket the current call is about to create still fits AND the
// sweep amortizes. Caller holds s.mu.
func (s *Store) evictLocked(now time.Time) {
	for k, b := range s.buckets {
		if now.Sub(b.last) > s.ttl {
			delete(s.buckets, k)
		}
	}
	if len(s.buckets) < s.max {
		return // the TTL sweep already left room for the new bucket
	}
	// Still at/over cap after the TTL sweep: LRU-evict down to ~90% of max,
	// NOT just one slot below it. Evicting a single slot would make Allow
	// re-sweep on EVERY subsequent new-key insert while the store sits pinned
	// at the cap — an O(N) map scan plus an O(N log N) sort of ~StoreMax keys
	// under the mutex per request — so a unique-key flood (spoofed XFF, or
	// many valid keys) collapses latency even though memory stays bounded:
	// the "limiter that grows with the attack" the package doc forbids.
	// Dropping ~10% amortizes one sweep across the next ~max/10 inserts.
	// The target is capped at max-1 so the hard bound still holds for small
	// max (where max/10 rounds to 0).
	target := s.max - s.max/10
	if target >= s.max {
		target = s.max - 1
	}
	if over := len(s.buckets) - target; over > 0 {
		// Evict the FULLEST-credit buckets first (scan2 #58). Evicting a
		// near-full bucket is semantically a no-op — a recreated bucket
		// starts at full burst anyway — while evicting a drained one hands
		// its owner a free refill. Plain LRU let a key-space flood pin the
		// store at the cap and keep a chosen drained victim (older `last`
		// than the fresh flood keys) evicted so its owner refilled forever;
		// fullest-first makes the flood churn its OWN full buckets instead
		// and the victim's drained state survives. Ties break to the old
		// least-recently-seen order. Credit is fixed for the duration of
		// the sort (same `now` throughout), so it is computed ONCE per key
		// (ocr round): the comparator runs ~N·log N times under s.mu, and
		// recomputing the refill math per comparison doubled the sweep's
		// constant factor for no reason.
		type keyed struct {
			key    string
			credit float64
			last   time.Time
		}
		all := make([]keyed, 0, len(s.buckets))
		for k, b := range s.buckets {
			c := b.tokens + now.Sub(b.last).Seconds()*s.rate
			if c > s.burst {
				c = s.burst
			}
			all = append(all, keyed{k, c, b.last})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].credit != all[j].credit {
				return all[i].credit > all[j].credit
			}
			return all[i].last.Before(all[j].last)
		})
		for _, k := range all[:over] {
			delete(s.buckets, k.key)
		}
	}
}

// ---------------------------------------------------------------- lockout

// Lockout configures the per-(source, username) login-failure backoff:
// after Threshold consecutive failures the pair is locked out for Base,
// doubling per additional failure up to Max; a pair idle past IdleTTL
// forgets its streak (a typo yesterday must not escalate today).
// Threshold/Base <= 0 disables the tracker.
type Lockout struct {
	Threshold  int
	Base       time.Duration
	Max        time.Duration
	IdleTTL    time.Duration
	MaxEntries int
}

func (c Lockout) enabled() bool { return c.Threshold > 0 && c.Base > 0 }

type failEntry struct {
	fails     int
	lockUntil time.Time
	last      time.Time
}

// FailureTracker records consecutive authentication failures per key and
// reports exponential lockouts. Like Store it is size-capped: the key space
// here is (IP, username) and an attacker enumerating usernames must not be
// able to grow the tracker without bound.
type FailureTracker struct {
	mu  sync.Mutex
	m   map[string]*failEntry
	cfg Lockout
}

func NewFailureTracker(cfg Lockout) *FailureTracker {
	// A non-positive cap would make the eviction sweep fire on the first
	// insert (degenerating to a ~1-entry tracker that forgets real streaks).
	// No shipped config does this, but harden the constructor so a zero
	// MaxEntries falls back to the same bound the keyed stores use.
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = StoreMax
	}
	// Same constructor-hardening for the two remaining shape fields
	// (scan2 #60/#61) — exported-struct zero-value hazards the shipped
	// wiring never hits but a programmatic caller can:
	//   • Max <= 0 passes enabled() but clamps every lockout to zero
	//     (dur > Max → dur = Max), so the tier silently never locks; a cap
	//     below Base is the same nonsense (the escalation cap cannot sit
	//     under the first lockout).
	//   • IdleTTL <= 0 makes the idle-reset in Record fire on every
	//     failure (fails resets to 1), so the threshold is unreachable.
	def := DefaultConfig().Lockout
	if cfg.Max <= 0 {
		cfg.Max = def.Max
	}
	if cfg.Max < cfg.Base {
		cfg.Max = cfg.Base
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = def.IdleTTL
	}
	return &FailureTracker{m: make(map[string]*failEntry), cfg: cfg}
}

// Locked reports whether key is currently locked out and how long remains
// (the Retry-After value). Observing an expired window clears the lockout
// but KEEPS the streak: the only caller checks Locked before Record and
// returns early while locked, so zeroing fails here restarted the ladder at
// Base on every window and made the documented exponential escalation
// unreachable — a password guesser would settle permanently at Threshold
// attempts per Base (#137). Forgetting a streak that went quiet is the
// IdleTTL reset in Record's job: escalation keeps reflecting a sustained
// attack, a typo yesterday still does not escalate today.
func (f *FailureTracker) Locked(key string, now time.Time) (bool, time.Duration) {
	if !f.cfg.enabled() {
		return false, 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	e := f.m[key]
	if e == nil {
		return false, 0
	}
	if !e.lockUntil.IsZero() {
		if now.Before(e.lockUntil) {
			return true, e.lockUntil.Sub(now)
		}
		e.lockUntil = time.Time{}
	}
	return false, 0
}

// Record notes one authentication failure for key and returns the lockout
// it triggered (0 when the failure did not lock the pair).
func (f *FailureTracker) Record(key string, now time.Time) time.Duration {
	if !f.cfg.enabled() {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.m) >= f.cfg.MaxEntries {
		f.evictLocked(now)
	}
	e := f.m[key]
	if e == nil {
		e = &failEntry{}
		f.m[key] = e
	}
	if now.Sub(e.last) > f.cfg.IdleTTL {
		e.fails, e.lockUntil = 0, time.Time{}
	}
	e.last = now
	e.fails++
	if e.fails < f.cfg.Threshold {
		return 0
	}
	dur := f.cfg.Base
	for i := e.fails - f.cfg.Threshold; i > 0 && dur < f.cfg.Max; i-- {
		// Saturating double (#254): Base arrives from an operator-tunable
		// env knob and Lockout is an exported struct, so a programmatic
		// shape with Max above MaxInt64/2 could double straight past
		// int64 — the wrap yields a NEGATIVE lockout that silently kills
		// the tier (the #60/#61 hazard class, one layer down in the
		// arithmetic; the terminal clamp cannot catch a wrapped negative).
		// Folding anything that cannot double within half the cap straight
		// to Max is terminal-equivalent: the old chain's overshoot was
		// clamped to Max anyway, and doubling only ever happens at
		// dur <= Max/2, so every safe path stays bit-identical.
		if dur > f.cfg.Max/2 {
			dur = f.cfg.Max
			break
		}
		dur *= 2
	}
	if dur > f.cfg.Max {
		dur = f.cfg.Max
	}
	e.lockUntil = now.Add(dur)
	return dur
}

// Clear forgets key's streak (a successful login).
func (f *FailureTracker) Clear(key string) {
	if !f.cfg.enabled() {
		return
	}
	f.mu.Lock()
	delete(f.m, key)
	f.mu.Unlock()
}

// Len reports live entries (test hook for the size bound).
func (f *FailureTracker) Len() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.m)
}

func (f *FailureTracker) evictLocked(now time.Time) {
	for k, e := range f.m {
		if now.Sub(e.last) > f.cfg.IdleTTL && (e.lockUntil.IsZero() || !now.Before(e.lockUntil)) {
			delete(f.m, k)
		}
	}
	if len(f.m) < f.cfg.MaxEntries {
		return // the TTL sweep already left room for the new entry (#137)
	}
	// Evict down to a ~90% low-water mark, not one slot below the cap
	// (#40, the Store.evictLocked idiom): at the cap, evicting a single
	// slot makes EVERY subsequent new-pair failure re-enter this sweep —
	// an O(N) map scan plus an O(N log N) sort of ~MaxEntries keys under
	// f.mu per failed login. A username-spray flood (one failure per fresh
	// name) is exactly the traffic that pins the tracker at the cap, so
	// the per-entry cost would collapse login latency box-wide even though
	// memory stays bounded. Dropping ~10% amortizes one sweep across the
	// next ~cap/10 inserts. The target is capped at cap-1 so the hard
	// bound still holds for small caps (where cap/10 rounds to 0).
	target := f.cfg.MaxEntries - f.cfg.MaxEntries/10
	if target >= f.cfg.MaxEntries {
		target = f.cfg.MaxEntries - 1
	}
	if over := len(f.m) - target; over > 0 {
		// Evict UNLOCKED entries first (scan2 #59): the TTL sweep already
		// refuses to drop a live lockout, and the LRU pass undoing that let
		// a distributed username-spray pinned at the cap keep evicting a
		// victim pair's live lockout — the protection the sweep grants was
		// worth nothing under spray. Only when the unlocked pool cannot
		// cover the overage do live lockouts go (the cap stays the hard
		// bound); within each class, least-recently-seen first.
		// {locked, last} computed ONCE per key (#137, the Store.evictLocked
		// idiom): the comparator runs ~N·log N times under f.mu, and two
		// map probes per comparison is ~2M probes for a full tracker.
		type ent struct {
			key    string
			locked bool
			last   time.Time
		}
		all := make([]ent, 0, len(f.m))
		for k, e := range f.m {
			all = append(all, ent{k, !e.lockUntil.IsZero() && now.Before(e.lockUntil), e.last})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].locked != all[j].locked {
				return !all[i].locked
			}
			return all[i].last.Before(all[j].last)
		})
		for _, e := range all[:over] {
			delete(f.m, e.key)
		}
	}
}

// ---------------------------------------------------------------- shed

// Shed is the server-wide in-flight cap: the last-resort bound on total
// concurrent work. Long LLM streams and live WS channels legitimately hold
// a slot for their whole duration, so the cap must sit far above normal
// concurrency; it exists to fail fast (503) instead of melting when
// something floods the box.
type Shed struct {
	cur atomic.Int64
	max int64
}

func NewShed(max int64) *Shed { return &Shed{max: max} }

// Enter claims an in-flight slot, reporting false when saturated.
func (s *Shed) Enter() bool {
	if s == nil || s.max <= 0 {
		return true
	}
	if s.cur.Add(1) > s.max {
		s.cur.Add(-1)
		return false
	}
	return true
}

// Leave releases a slot. Handlers must call it via defer immediately after
// a successful Enter so a panicking or hijacked handler cannot leak counts.
func (s *Shed) Leave() {
	if s == nil || s.max <= 0 {
		return
	}
	s.cur.Add(-1)
}

// InFlight reports the current count (test/observability hook).
func (s *Shed) InFlight() int64 { return s.cur.Load() }

// ---------------------------------------------------------------- HTTP

// writeJSONError mirrors the api/proxy error envelope
// ({"error":{"message":…}}) so limited clients see one shape.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg}})
}

// retryAfter renders a wait as the Retry-After header (whole seconds,
// rounded up — a client that retries early just burns another bucket
// credit). Total over every input (#254): the wait is clamped to
// [0, maxTTL], so a negative (clock adjustment, programmatic misuse) can
// never emit an RFC-invalid negative header and nothing beyond the house
// horizon can ship. The render is int64-WIDE (FormatInt, not Itoa-on-int):
// maxTTL is ≈ 4.61e9 whole seconds, past MaxInt32, so an int-width
// conversion is arch-dependent — implementation-defined truncation on a
// 32-bit GOARCH would reopen the very garbage this clamp kills. The house
// ships amd64/arm64 only, where both forms are byte-identical; the width
// law is pinned structurally in clamp254_test.go because no 64-bit run can
// observe it.
func retryAfter(wait time.Duration) string {
	if wait < 0 {
		wait = 0
	}
	if wait > maxTTL {
		wait = maxTTL
	}
	return strconv.FormatInt(int64(math.Ceil(wait.Seconds())), 10)
}

// Middleware wraps handlers with a Store: the key function extracts the
// bucket identity from the request; denials answer 429 + Retry-After.
func Middleware(s *Store, key func(*http.Request) string, msg string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ok, wait := s.Allow(key(r), time.Now())
			if !ok {
				w.Header().Set("Retry-After", retryAfter(wait))
				writeJSONError(w, http.StatusTooManyRequests, msg)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// PathPrefix applies wrap only to requests whose path starts with one of
// prefixes; everything else reaches next untouched. Used to scope the /v1
// per-IP tier to the relay surface without touching /healthz or the
// machine-channel endpoints (which carry their own stricter buckets).
func PathPrefix(prefixes []string, wrap func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		limited := wrap(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, p := range prefixes {
				if strings.HasPrefix(r.URL.Path, p) {
					limited.ServeHTTP(w, r)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Middleware sheds saturated servers with 503 + Retry-After. The slot is
// released by defer so every completion path — normal write, panic, hijacked
// WebSocket, finished SSE stream — decrements exactly once.
func (s *Shed) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Enter() {
			w.Header().Set("Retry-After", "1")
			writeJSONError(w, http.StatusServiceUnavailable, "server at capacity, try again shortly")
			return
		}
		defer s.Leave()
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- identity

// SourceIP resolves the client address a per-IP tier keys on.
//
// X-Forwarded-For is consulted ONLY when trust is on (TRUST_PROXY_HEADERS):
// without that gate an attacker mints one fresh bucket per spoofed header
// value and every per-IP tier evaporates. When trust is on the RIGHTMOST
// entry of the LAST header line wins — everything left of it was appended
// by clients or earlier hops and is spoofable; the last line is the one our
// own reverse proxy appended (Go's ReverseProxy uses Add, which creates a
// SEPARATE header line rather than extending an existing one), and its
// rightmost entry is the address our proxy saw. Header.Get would return
// only the FIRST line — an attacker's own XFF line — handing the identity
// choice back to the client (per-IP tiers bypassed, lockouts forged onto
// victim IPs). Same rule the proxy's metering uses.
//
// The trust gate here is TrustProxy alone, deliberately NOT the narrower
// TrustProxy && !SelfTLS gate the X-Forwarded-Proto TLS check uses: that
// gate guards a TLS bypass (a relay bound to its own TLS port has no proxy
// in front of its machine channels), while IP identity follows the
// codebase-wide rule that TRUST_PROXY_HEADERS means "every request arrives
// through my proxy" — including the plain relay port of a relay that also
// binds its own TLS listener for machine channels. Requiring !SelfTLS here
// would silently collapse every proxied client onto the proxy's IP, which
// is exactly the mass-lockout the flag exists to prevent.
// RightmostXFF applies the trust-proxy identity rule to the collected
// X-Forwarded-For header lines (pass r.Header.Values(...)): the RIGHTMOST
// entry of the LAST line is the address our own reverse proxy appended
// (Go's ReverseProxy appends via Add — a SEPARATE header line — so Get
// would return the client's own first line instead). Returns "" when no
// line carries a usable address: an empty rightmost entry (trailing comma)
// or a non-IP token ("unknown", junk) must NOT become a shared identity —
// every client sending it would collapse onto one bucket key / one
// metering row — so callers fall back to the socket address. The rule
// lives here, in one place, because ratelimit.SourceIP and the proxy's
// metering must never drift (#scan2 ocr round).
func RightmostXFF(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	parts := strings.Split(lines[len(lines)-1], ",")
	ip := strings.TrimSpace(parts[len(parts)-1])
	if net.ParseIP(ip) == nil {
		return ""
	}
	return ip
}

func SourceIP(r *http.Request, trust bool) string {
	if trust {
		if ip := RightmostXFF(r.Header.Values("X-Forwarded-For")); ip != "" {
			return ip
		}
		// No usable XFF address: fall through to the socket peer. A header
		// must never mint the shared "" identity (cross-client 429/lockout
		// interference driven by a request header).
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
