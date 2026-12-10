// Package api implements the JWT-authenticated dashboard JSON API.
package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"llm-relay/internal/auth"
	"llm-relay/internal/hoststats"
	"llm-relay/internal/proxy"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/store"
)

type Server struct {
	DB        *sql.DB
	JWTSecret string
	JWTTTL    time.Duration
	// JWTTTLRemember is the TTL of a remember-me login token (ticket #57):
	// the login form's checkbox opts a session into this longer lifetime.
	// Zero (a Server built without it, e.g. in tests) falls back to
	// DefaultRememberTTL — an unset field must never mint an instantly
	// expired "long-lived" token. Config wires JWT_TTL_REMEMBER here.
	JWTTTLRemember time.Duration
	RelayURL       string
	DashboardURL   string
	// Version is this build's stamp (main.buildVersion): shown in the
	// dashboard and compared against connected instances' versions
	// (plan 2026-11-25-version-awareness).
	Version string
	// Update reports whether a newer release is known on GitHub (ticket #86).
	// nil = update checking not wired (UPDATE_CHECK=0): /api/version reports
	// no update and a null latest.
	Update UpdateSource
	// Flight sees the proxy's in-flight request counts (nil = no live data).
	Flight FlightSource
	// Queue sees the proxy's admission gate (ticket #33): waiting depth and
	// armed state per model row (nil = no gate: nothing queues).
	Queue QueueSource
	// Fed drives the federation channel (nil = federation endpoints 404).
	Fed FedController
	// HostStats samples this box's own cgroup CPU/RAM for the perf page's
	// physical-headroom graphs (ticket #54). nil = not wired: the payload
	// reports the section unavailable with a reason, the page degrades to
	// a caption.
	HostStats *hoststats.Sampler
	// Remote drives remote-backend connections (nil = connect 404s and
	// remote probes report not wired).
	Remote RemoteController
	// TrustProxy lets X-Forwarded-Proto: https satisfy the machine-channel
	// TLS gate (the TLS-terminating reverse-proxy deployment). Same trust
	// boundary as the proxy's XFF handling; off by default.
	TrustProxy bool
	// SelfTLS is set when the relay binds its own TLS listener (TLS_PORT!=0).
	// It narrows the TrustProxy branch of the gate: a relay that serves its
	// own TLS has no proxy terminating TLS in front of the machine channels,
	// so a cleartext request on the plain port claiming X-Forwarded-Proto is
	// a forged bypass, not a proxied TLS session — peers must use the wss
	// listener instead. X-Forwarded-Proto is honoured only when SelfTLS is
	// false (the proxied deployment, TLS_PORT=0).
	SelfTLS bool
	// Limits resolves the abuse-protection tiers (ticket #18). nil means
	// ratelimit.DefaultConfig() — every struct-literal build (main wires
	// the env-resolved config; tests take the production defaults).
	Limits *ratelimit.Config
	// UserBackendsMax caps how many backends one user may own via the
	// self-service surface (ticket #35, USER_BACKENDS_MAX). 0 takes the
	// default 5; negative means unlimited.
	UserBackendsMax int
	// Chat dispatches dashboard chat requests into the proxy pipeline
	// (ticket #87). nil = not wired: the chat endpoints answer 404 like
	// they do not exist (ChatGate).
	Chat ChatRunner
	// ChatPage is the CHAT_PAGE kill switch (ticket #87): off = the chat
	// endpoints answer 404 and /api/info omits the flag, so the dashboard
	// hides the page.
	ChatPage bool
	// Features lists the generation features THIS relay serves (ticket
	// #122): wired from the proxy's own mux table (registered ⇒
	// advertised — main.go assigns proxyHandler.Features()). /api/info
	// emits it ALWAYS (the enum is the relay's identity, not a flag): a
	// spoke or SDK can see whether its relay actually has images/audio/
	// moderations before trying, instead of probing-and-guessing. nil =
	// not wired (a struct-literal Server in tests): the field answers the
	// empty set, never null.
	Features []string
	// InviteNow is the invite-expiry guard's clock seam (#266): the guard
	// sampled time.Now() directly, so a test minting an expiry near a
	// second boundary raced the wall clock — the verdict hinged on how
	// far the two clock reads landed from each other, and any stall
	// straddling that window reddened the pin for a timing reason.
	// nil = time.Now(): production builds never set it and observably
	// nothing changes. Set BEFORE the first request on this Server (the
	// same per-test struct-literal discipline as Limits/UserBackendsMax).
	InviteNow func() time.Time

	limitsOnce        sync.Once
	loginLimit        *ratelimit.Store
	connectLimit      *ratelimit.Store
	adminLimit        *ratelimit.Store
	userBackendCreate *ratelimit.Store
	lockout           *ratelimit.FailureTracker
	health            *proxy.HealthCache
	healthOnce        sync.Once
}

// initLimits lazily builds every api-side limiter from the resolved tier
// config (Server is built as a struct literal in main and tests, so the
// stores cannot be constructor state).
func (s *Server) initLimits() {
	s.limitsOnce.Do(func() {
		cfg := ratelimit.DefaultConfig()
		if s.Limits != nil {
			cfg = *s.Limits
		}
		s.loginLimit = ratelimit.NewStore(cfg.Login, ratelimit.StoreMax)
		s.connectLimit = ratelimit.NewStore(cfg.Connect, ratelimit.StoreMax)
		s.adminLimit = ratelimit.NewStore(cfg.Admin, ratelimit.StoreMax)
		// Self-service backend creation (ticket #35) rides the login tier's
		// sizing (0.2/s, burst 10) in its own store keyed per user: backend
		// registration is a rare human action, so the login bucket's shape
		// fits without inventing a new env pair. Separate store from login
		// (different identity class: user id, not source IP).
		s.userBackendCreate = ratelimit.NewStore(cfg.Login, ratelimit.StoreMax)
		s.lockout = ratelimit.NewFailureTracker(cfg.Lockout)
	})
}

// loginLimiter returns the per-source-IP login bucket store (tier 1).
func (s *Server) loginLimiter() *ratelimit.Store {
	s.initLimits()
	return s.loginLimit
}

// connectLimiter returns the per-source-IP store guarding the machine
// channels — /federation/v1/* and /remote/v1/connect share it (token
// guessing costs a hash + DB lookup per attempt on both). Separate bucket
// space from login: a connector flapping on the relay port must not lock
// out dashboard logins from the same address.
func (s *Server) connectLimiter() *ratelimit.Store {
	s.initLimits()
	return s.connectLimit
}

// adminLimiter returns the per-user store for the authenticated dashboard
// API (tier 4).
func (s *Server) adminLimiter() *ratelimit.Store {
	s.initLimits()
	return s.adminLimit
}

// userBackendCreateLimiter returns the per-user bucket store guarding
// self-service backend creation (ticket #35; login-tier sizing, see
// initLimits).
func (s *Server) userBackendCreateLimiter() *ratelimit.Store {
	s.initLimits()
	return s.userBackendCreate
}

// lockoutTracker returns the per-(source IP, username) login-failure
// backoff (tier 2).
func (s *Server) lockoutTracker() *ratelimit.FailureTracker {
	s.initLimits()
	return s.lockout
}

// ---------------------------------------------------------------- plumbing

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": msg}})
}

func decode(r *http.Request, v any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

// maxPassBytes is bcrypt's hard input limit; longer input errors out in the
// hash function, so reject it as plain input validation instead.
const maxPassBytes = 72

// minPassBytes is the policy floor on every dashboard password writer (the
// env bootstrap mirrors the same floor in cmd). Both password bounds are
// BYTE counts — Go len() on the raw string, and bcrypt's wall is bytes too —
// which is why the rejection texts below say "bytes": #140 settled the same
// question client-side ("password policy mirrors the server's byte rule"),
// and the old "at least 8 characters" floors contradicted both the check
// and the client (#255).
const minPassBytes = 8

// maxUsernameBytes bounds the username at every writer (#83): the public
// signup and admin user create, and — since #134 — the two rename paths
// (self-service PATCH /api/me and admin PATCH /api/admin/users/{id}),
// which route through validateUsername. Uncapped, a leaked invite code buys
// a megabyte user row plus oversized audit copies; 64 bytes is generous for
// any real account name.
const maxUsernameBytes = 64

// maxDisplayNameBytes bounds the display name at its three writers: admin
// create, admin update and self-service UpdateMe — the last already refused
// 64 bytes before #83, so the admin paths were the only way to park a
// megabyte display_name in a row (ocr round: same oversized-row class).
const maxDisplayNameBytes = 64

// maxKeyNameBytes bounds the API key name at its one writer (#135): the
// same oversized-row class maxUsernameBytes exists for — decode caps the
// body at 1 MiB, so uncapped a client parks a megabyte string in
// api_keys.name (and every copy of it into audit/usage surfaces).
const maxKeyNameBytes = 64

// The rejection texts derive the bound from the constants so a future bump
// cannot silently leave stale numbers in the user-facing messages.
var (
	errUsernameTooLong    = fmt.Sprintf("username must be at most %d bytes", maxUsernameBytes)
	errDisplayNameTooLong = fmt.Sprintf("display name must be at most %d bytes", maxDisplayNameBytes)
	errKeyNameTooLong     = fmt.Sprintf("key name must be at most %d bytes", maxKeyNameBytes)
	// The password-bound siblings (#255): the self-service change, the
	// create-form pair shared by admin user create and invite redemption,
	// and the admin-update standalone. All five derive from minPassBytes /
	// maxPassBytes — no writer bakes a number a future bump would strand.
	errNewPasswordTooShort     = fmt.Sprintf("new password must be at least %d bytes", minPassBytes)
	errNewPasswordTooLong      = fmt.Sprintf("new password must be at most %d bytes", maxPassBytes)
	errCreateUserFormPassShort = fmt.Sprintf("username required; password must be at least %d bytes", minPassBytes)
	errPasswordTooShort        = fmt.Sprintf("password must be at least %d bytes", minPassBytes)
	errPasswordTooLong         = fmt.Sprintf("password must be at most %d bytes", maxPassBytes)
)

// validateUsername is the shared username gate for every writer: signup and
// admin create applied these rules inline (#83 byte cap, #135 reserved
// audit actors) and the #134 rename paths route through the same helper, so
// a rename can never park a name create would refuse. Returns the trimmed
// name and "" — or "" and the client-facing rejection text.
func validateUsername(raw string) (string, string) {
	name := strings.TrimSpace(raw)
	switch {
	case name == "":
		return "", "username required"
	case len(name) > maxUsernameBytes:
		return "", errUsernameTooLong
	case reservedActorName(name):
		// The audit actor namespace (#135): "system" and user#<n>.
		return "", "username is reserved"
	case store.ReservedUserLabel(name):
		// The usage identity namespace (#150): the federation/peering labels
		// and "(deleted user)". Same reason as above — a usage row folded
		// into an identity bucket could never be untangled from it later.
		return "", "username is reserved"
	}
	return name, ""
}

// badEpochLogCap bounds badEpochLogged below: past the cap nothing new is
// logged (the token is still rejected — only the line is suppressed), so a
// column of distinct garbage cannot grow the set without bound.
const badEpochLogCap = 64

// badEpochLogged remembers the unparseable tokens_valid_after values already
// reported (#75). The epoch is read on EVERY authenticated request, so a
// corrupt row would otherwise log once per request — a flood that becomes its
// own problem and buries the row it is warning about. One line per distinct
// bad value; the rejection itself is unconditional.
var (
	badEpochMu     sync.Mutex
	badEpochLogged = map[string]struct{}{}
)

// badEpochLogBytes bounds how much of the offending value reaches the log
// (#75): the column is free-form TEXT, so a tampered row could hold megabytes,
// and the line reporting the corruption must not become the bigger problem.
// The dedupe key below is the clipped form too, so the remembered set is
// bounded in bytes as well as in entries — two corrupt rows sharing the first
// 80 bytes are reported once, which is the right trade for a line whose job is
// to point at the column, not to archive it.
const badEpochLogBytes = 80

// clipForLog cuts s at badEpochLogBytes without splitting a UTF-8 rune.
func clipForLog(s string) string {
	if len(s) <= badEpochLogBytes {
		return s
	}
	cut := badEpochLogBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("…(+%d bytes)", len(s)-cut)
}

func logBadEpoch(userID int64, raw string) {
	clip := clipForLog(raw)
	badEpochMu.Lock()
	defer badEpochMu.Unlock()
	if _, done := badEpochLogged[clip]; done || len(badEpochLogged) >= badEpochLogCap {
		return
	}
	badEpochLogged[clip] = struct{}{}
	log.Printf("api: user %d tokens_valid_after %q does not parse as RFC3339 — epoch cannot be checked, token rejected (#75)", userID, clip)
}

// Auth wraps a handler requiring a valid dashboard JWT.
func (s *Server) Auth(next func(w http.ResponseWriter, r *http.Request, c *auth.Claims)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := s.claimsFrom(r)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "authentication required")
			return
		}
		// Re-check the live row: disabled accounts lose access immediately,
		// and the epoch + role checks below revoke stale tokens instead of
		// letting them ride on claims the account no longer holds. The read
		// rides the request ctx under its own bound (#274): this gates EVERY
		// authed endpoint, so under a pool wedge it is the first read of the
		// whole dashboard surface — a departed client must free its place in
		// the conn-acquisition queue at once, and a stuck one at the bound.
		ctx, cancel := context.WithTimeout(r.Context(), hotReadTimeout)
		defer cancel()
		user, err := store.UserByIDContext(ctx, s.DB, c.UserID)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusUnauthorized, "account unavailable")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		if user.Disabled {
			writeErr(w, http.StatusForbidden, "account disabled")
			return
		}
		// Token epoch (ticket #57): every dashboard JWT carries iat; if it
		// predates the user's tokens_valid_after the session was revoked —
		// password change, role change or admin sign-out-all bumped the
		// epoch since. This is what bounds a stolen long-lived remember-me
		// token: it dies at the next epoch bump, not at its one-year exp.
		// A token with no iat cannot be placed on the timeline, so it cannot
		// prove it postdates the epoch: reject it too (SignToken always
		// stamps iat — only a hand-forged token lacks it).
		if user.TokensValidAfter != "" {
			valid, perr := time.Parse(time.RFC3339, user.TokensValidAfter)
			if perr != nil {
				// #75: fail closed. An epoch this relay cannot read is not
				// an epoch that is absent — skipping the check here would
				// switch revocation off on exactly the row that is broken,
				// which is the one state where being strict is cheap. No
				// honest writer produces it (every insert and every epoch
				// bump writes store.now(), and migration 0032 backfilled
				// RFC3339), so arriving here means DB tampering or a future
				// writer bug. Note this is NOT healed by signing in again:
				// login mints a fresh token but the row stays unreadable, so
				// every authed call keeps failing. Repair means stamping a
				// real epoch — an admin password reset, a role change or
				// Sign-out-all (all write now()) — or editing the row. ''
				// above stays fail-open: that value is the documented "no
				// epoch".
				logBadEpoch(user.ID, user.TokensValidAfter)
				writeErr(w, http.StatusUnauthorized, "session expired, sign in again")
				return
			}
			if c.IssuedAt == nil || c.IssuedAt.Before(valid) {
				writeErr(w, http.StatusUnauthorized, "session expired, sign in again")
				return
			}
		}
		// Role belt (ticket #57): the token's role must match the live row.
		// A role change already bumped the epoch above, so this only fires
		// for a token minted inside the epoch's ±1 s second boundary or a
		// hand-crafted claim — but the dashboard must never act on a role
		// the account no longer holds, so verify instead of silently
		// overwriting c.Role with the DB value.
		if c.Role != user.Role {
			writeErr(w, http.StatusUnauthorized, "session expired, sign in again")
			return
		}
		// Tier 4 (ticket #18): per-user bucket on the authenticated admin
		// API, keyed on the resolved identity (not the socket — behind the
		// reverse proxy every dashboard shares the proxy IP). Generous by
		// design: dashboard polling is chatty but human, and this tier
		// exists to bound a runaway script or a stolen session, not to
		// throttle normal use.
		if ok, wait := s.adminLimiter().Allow("u:"+strconv.FormatInt(user.ID, 10), time.Now()); !ok {
			w.Header().Set("Retry-After", retryAfter(wait))
			writeErr(w, http.StatusTooManyRequests, "too many requests, slow down")
			return
		}
		next(w, r, c)
	}
}

// Admin wraps a handler requiring an admin JWT.
func (s *Server) Admin(next func(w http.ResponseWriter, r *http.Request, c *auth.Claims)) http.HandlerFunc {
	return s.Auth(func(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
		if c.Role != "admin" {
			writeErr(w, http.StatusForbidden, "admin access required")
			return
		}
		next(w, r, c)
	})
}

func (s *Server) claimsFrom(r *http.Request) (*auth.Claims, error) {
	h := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || tok == "" {
		return nil, errors.New("missing token")
	}
	return auth.ParseToken(s.JWTSecret, tok)
}

func pathID(r *http.Request) (int64, error) {
	return strconv.ParseInt(r.PathValue("id"), 10, 64)
}

// dummyHash is a fixed bcrypt hash of a random string, used to keep Login
// timing uniform when the username does not exist.
var dummyHash = "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi"

// lockoutNameMax is the byte bound on the username half of a lockout pair
// key. The username is attacker-controlled (only the 1 MiB body cap bounds
// it) and FailureTracker's MaxEntries caps the entry COUNT, not the key
// size — a flood of megabyte usernames would grow the tracker in bytes, not
// entries. Names longer than this are replaced by their SHA-256 digest:
// the key stays a deterministic per-(ip,username) identity (the lockout
// semantics are unchanged, and a collision between a long name and a short
// one is impossible), with a hard byte bound. Short names — every real one
// — pass through untouched.
const lockoutNameMax = 64

// lockoutKey builds the tier-2 pair key (source IP, NUL, username) with the
// username half size-bounded per lockoutNameMax.
func lockoutKey(ip, username string) string {
	if len(username) <= lockoutNameMax {
		return ip + "\x00" + username
	}
	sum := sha256.Sum256([]byte(username))
	return ip + "\x00" + "sha256:" + hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------- auth

// DefaultRememberTTL is the fallback remember-me token lifetime when
// Server.JWTTTLRemember is unset (one year; config's JWT_TTL_REMEMBER
// default matches). The revocation story is the token epoch (#57): a
// long-lived token dies at the next password/role change or admin
// sign-out-all, not at its exp.
const DefaultRememberTTL = 8760 * time.Hour

// rememberTTL resolves the remember-me token lifetime.
func (s *Server) rememberTTL() time.Duration {
	if s.JWTTTLRemember > 0 {
		return s.JWTTTLRemember
	}
	return DefaultRememberTTL
}

func (s *Server) Login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		// Remember opts the session into the long (JWT_TTL_REMEMBER) TTL
		// (ticket #57). Absent/false — every older client and the signup
		// flow — keeps the default JWTTTL.
		Remember bool `json:"remember"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// Tier 2 (ticket #18): per-(source IP, username) failure backoff.
	// Checked before the DB lookup and the bcrypt compare — the whole point
	// of the lockout is that a locked-out guesser costs nothing. The pair
	// key is NUL-joined so no (ip, username) split can collide with
	// another, and the username half is size-bounded (lockoutKey): the
	// tracker caps entries, not key bytes. This is what the per-IP bucket
	// alone cannot do: a distributed guesser sprays one password per source
	// IP and never drains any single bucket, yet each source hammers one
	// account.
	pair := lockoutKey(ratelimit.SourceIP(r, s.TrustProxy), in.Username)
	if locked, wait := s.lockoutTracker().Locked(pair, time.Now()); locked {
		w.Header().Set("Retry-After", retryAfter(wait))
		writeErr(w, http.StatusTooManyRequests, "too many failed attempts, try again later")
		return
	}
	user, hash, err := store.UserByName(s.DB, in.Username)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			// A DB failure is not a bad password: collapsing it into 401
			// hides an outage behind "invalid credentials" and leaves no
			// trace in the log. It must not feed the lockout either.
			// The username is attacker-chosen and bounded only by decode's
			// body cap, so it reaches the log clipped (#135).
			log.Printf("api: login user lookup failed (%q): %v", clipForLog(in.Username), err)
			writeErr(w, http.StatusInternalServerError, "login unavailable")
			return
		}
		// Constant-ish time: still run a bcrypt compare so a missing username
		// cannot be distinguished by response timing.
		_ = auth.CheckPassword(dummyHash, in.Password)
		s.lockoutTracker().Record(pair, time.Now())
		writeErr(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	if !auth.CheckPassword(hash, in.Password) {
		s.lockoutTracker().Record(pair, time.Now())
		writeErr(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	// Correct password: the streak is over whatever else follows (a
	// disabled account proved its user, too).
	s.lockoutTracker().Clear(pair)
	if user.Disabled {
		writeErr(w, http.StatusForbidden, "account disabled")
		return
	}
	ttl := s.JWTTTL
	if in.Remember {
		ttl = s.rememberTTL()
	}
	tok, err := auth.SignToken(s.JWTSecret, user.ID, user.Role, ttl)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "token signing failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": tok, "user": userView(user)})
}

// userView is the user-facing shape of a user: price_multiplier is admin-only
// and must never reach the user's own client (login, /api/me, PATCH /api/me).
// Neither does previous_username (#134): the original name of a renamed
// account is an admin-only fact.
func userView(u *store.User) map[string]any {
	return map[string]any{
		"id": u.ID, "username": u.Username, "display_name": u.DisplayName,
		"role": u.Role, "disabled": u.Disabled, "created_at": u.CreatedAt,
	}
}

func (s *Server) Me(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	ctx, cancel := context.WithTimeout(r.Context(), hotReadTimeout)
	defer cancel()
	user, err := store.UserByIDContext(ctx, s.DB, c.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, userView(user))
}

// currencySetting returns the configured currency, or the documented EUR
// default when unset. ok=false means the store failed (caller: 500).
// The read rides a request-bound ctx under its own bound (#274): both
// callers (Info, UsageSummary) are dashboard handlers, and under a pool
// wedge the handler must answer its 500 at hotReadTimeout instead of
// parking on conn acquisition.
func (s *Server) currencySetting(r *http.Request) (string, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), hotReadTimeout)
	defer cancel()
	cur, err := store.GetSettingContext(ctx, s.DB, "currency")
	switch {
	case errors.Is(err, store.ErrNotFound), err == nil && cur == "":
		return "EUR", true
	case err != nil:
		return "", false
	}
	return cur, true
}

// infoTLSTimeout bounds the /api/info fingerprint read (#243). The request
// context alone cannot: it carries no deadline of its own (the same gap
// remoteProbeTimeout documents), so a client that never hangs up — a script,
// a monitor, a stuck tab — would park the handler, and its place in the
// pool's conn-acquisition queue, for as long as a wedge lasts. 5 s sits
// orders of magnitude above any healthy single-row read and well inside the
// dashboard's 30 s client abort (web/src/api.ts DEFAULT_REQUEST_TIMEOUT_MS,
// #41), so a wedged pool degrades to an honest answer instead of spinning
// forever — this leg's documented tls_fingerprint_error flag when only the
// TLS read fails, or, since #274 bounded this endpoint's earlier currency /
// user-backend reads the same way, the handler's 500 when the WHOLE pool is
// wedged. It self-heals on the next call. The
// r.Context() parent keeps the client-disconnect wake: hanging up frees the
// queued read immediately instead of waiting out the bound.
var infoTLSTimeout = 5 * time.Second

// hotReadTimeout bounds ONE request-scoped hot-path store read (#274): the
// Auth middleware's user re-check, the Me/UpdateMe user reads, the admin
// keys existence check, and the currency/user-backend settings reads.
// Same reasoning class as infoTLSTimeout (#243): r.Context() alone carries
// no deadline (the server deliberately sets no blanket WriteTimeout — SSE
// must survive, main.go), so a client that never hangs up would park the
// handler, and its place in the pool's conn-acquisition queue, for as long
// as a wedge lasts. Defense in depth: the nested-reader source behind
// #243's probes was refuted (#230) and no reachable production saturation
// is claimed — the wedge class is real (#49), and whatever causes it,
// these reads must not ride it out. 5 s matches infoTLSTimeout: orders of
// magnitude above a healthy single-row read (WAL readers never block on
// writers, so the bound only ever fires under a genuine wedge) and well
// inside the dashboard's 30 s client abort — a wedged pool degrades to the
// handlers' documented error paths instead of spinning forever.
// PER-REQUEST by construction: unlike the red-limit gate (#292), where the
// deadline belongs to the singleflight flight and never to a waiter, none
// of these reads is shared between waiters — every request runs its own,
// so each mint gets its own clock and its own r.Context() parent (a client
// disconnect frees the queued read immediately). A var, matching
// infoTLSTimeout/redStoreTimeout, so tests may shrink it.
var hotReadTimeout = 5 * time.Second

// Info exposes the public endpoint URLs (for copy buttons in the UI) and the
// install currency.
func (s *Server) Info(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	currency, ok := s.currencySetting(r)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := map[string]any{
		"relay_url":     s.RelayURL,
		"dashboard_url": s.DashboardURL,
		"currency":      currency,
	}
	// The feature enum (#122): what THIS relay serves, derived from the
	// proxy's own mux table (registered ⇒ advertised). Emitted ALWAYS —
	// unlike the ON-only flags below, the enum is the relay's identity,
	// not a feature flag, and clients branch on absence = old relay (plan
	// Decision 2). A Server built without the wiring answers the empty
	// set, never null. Additive: no existing field changes.
	if s.Features != nil {
		out["features"] = s.Features
	} else {
		out["features"] = []string{}
	}
	// Self-service backends (ticket #35): the flag the dashboard gates the
	// "My backends" nav entry on (the settings pair itself is admin-only).
	// Added only when ON, so an off deployment's /api/info stays byte-for-
	// byte the pre-feature payload.
	if s.userBackendsEnabled(r) {
		out["user_backends"] = true
	}
	// Dashboard chat page (#87): the flag the Chat nav entry gates on.
	// Added only when on AND wired, so an off deployment's /api/info stays
	// the pre-feature payload (same additive rule as user_backends).
	if s.ChatPage && s.Chat != nil {
		out["chat_page"] = true
	}
	// The instance cert fingerprint, when one is configured (plan
	// 2026-11-24-remote-tls-v1). Public-safe: a fingerprint is a hash of a
	// public certificate, and the SetupGuide must show it to any user
	// connecting a spoke to a self-signed hub (they need it as hub_pin).
	// Absent only when no cert exists (a CA-cert / proxied hub); a real
	// lookup failure is logged, not silently rendered as "no cert" (which
	// would tell a spoke admin to skip hub_pin on a transient DB error).
	// The read rides the request context under its own deadline (#243):
	// this endpoint is re-fired by every dashboard page load, and the
	// context-free form parked the handler exactly the way #49's certCache
	// comment warns ("a pool-exhaustion wedge cannot park the single-flight
	// leader forever"). Expiry or cancel lands the tls_fingerprint_error
	// branch below — an honest 200, never a hang.
	ctx, cancel := context.WithTimeout(r.Context(), infoTLSTimeout)
	defer cancel()
	switch t, err := store.RemoteTLSGetContext(ctx, s.DB); {
	case err == nil:
		out["tls_fingerprint"] = t.Fingerprint
	case errors.Is(err, store.ErrNotFound):
		// no certificate configured — omit the key
	default:
		log.Printf("api: info TLS fingerprint lookup failed: %v", err)
		// A real lookup failure must be distinguishable from "no cert" on
		// the wire, or a transient DB error tells a spoke admin to skip
		// hub_pin — the exact failure this branch exists to avoid (#135).
		out["tls_fingerprint_error"] = true
	}
	writeJSON(w, http.StatusOK, out)
}

// PublicModels serves GET /api/models: the catalog every user may call —
// the same entries the proxy advertises on /v1/models (enabled groups plus
// enabled public models, store.ListPublicCatalog) — with the prices models
// are billed at. Internal wiring (backend, upstream id) stays hidden.
// Internal group members never appear; an expose_members pool lists its
// members beside the pool as ordinary model rows, each with its own flat
// price (ticket #31). A group row carries no single price of its own
// (billing follows the member that serves), so instead of zeros it carries
// `ranges`: per-column min–max over its billable members — the Models page
// renders "0.10–0.30" where a plain row shows one number. Model rows also
// carry the dashboard's health badge (#112): `online`/`draining` from the
// shared health cache (cached read, never a probe from this path), folded
// with the provider stamp exactly as the live view folds it; group rows
// carry neither — a pool has no per-row status.
func (s *Server) PublicModels(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	entries, err := store.ListPublicCatalog(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	type pubModel struct {
		Kind             string             `json:"kind"` // "model" | "group"
		Name             string             `json:"name"`
		Ranges           *store.GroupRanges `json:"ranges,omitempty"`
		PriceIn          int64              `json:"price_in"`
		PriceOut         int64              `json:"price_out"`
		PriceCacheRead   int64              `json:"price_cache_read"`
		PriceCacheWrite  int64              `json:"price_cache_write"`
		ContextLength    int64              `json:"context_length"`
		ConcurrencyLimit int64              `json:"concurrency_limit"`
		// Output-token limits (#37), 0 = unset — same rule as
		// context_length; group rows carry zeros (their numbers live in
		// `ranges`, which folds only the price/speed columns).
		MaxTokensCap     int64 `json:"max_tokens_cap"`
		MaxTokensDefault int64 `json:"max_tokens_default"`
		// Declared modalities (#119): ALWAYS emitted — the text/text
		// default is a statement, not an absence. Group rows carry the
		// union over their eligible members (a pool routing a vision
		// member IS vision-capable; a disabled member contributes nothing,
		// and an empty fold is text/text).
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
		BenchTokPerS     float64  `json:"bench_tok_per_s"`
		BenchPPTokPerS   float64  `json:"bench_pp_tok_per_s"`
		BenchAt          string   `json:"bench_at"`
		// Fed marks a federated entry (#87): a materialized row (its
		// backend is a synthetic peer://…/hub://… location), or a group
		// with at least one federated member. Additive field — clients
		// that predate it ignore it.
		Fed bool `json:"fed,omitempty"`
		// Health (#112): the dashboard's online/offline badge on the
		// Models page. Same source (the shared health cache, read cached
		// — this path never probes) and the same fold as the live view:
		// effectiveOnline(backend verdict, provider stamp), so a borrowed
		// row can never read online here while the dashboard reads it
		// offline. Group rows carry NEITHER (pointers stay nil): a pool
		// has no per-row status — the dashboard dashes it too, and the
		// client dashes on absence rather than inventing an aggregate.
		Online   *bool `json:"online,omitempty"`
		Draining *bool `json:"draining,omitempty"`
	}
	// Synthetic-backend id set for the fed marker: one cheap full read,
	// not a per-row lookup. A failure degrades to "nothing marked" with a
	// log line (display data, not a gate — same idiom as the group
	// members lookup below), never to a 500 of the whole catalog.
	synth, err := store.SyntheticBackendIDs(s.DB)
	if err != nil {
		log.Printf("api: /api/models synthetic backend lookup failed: %v", err)
		synth = map[int64]bool{}
	}
	// Pool ranges are batched (ticket #31 review): ONE members query for
	// every group row and ONE cached health read, so the listing costs a
	// constant number of queries regardless of group count and never
	// issues a probe from this path — ranges use last-known health (they
	// are display data, not a routing gate; see HealthCache.StatusCached).
	var groupIDs []int64
	for _, en := range entries {
		if en.Kind == store.TargetGroup {
			groupIDs = append(groupIDs, en.GroupID)
		}
	}
	membersByGroup := map[int64][]store.GroupMember{}
	if len(groupIDs) > 0 {
		mems, err := store.GroupMembersByIDs(s.DB, groupIDs)
		if err != nil {
			// Not a not-found: a group deleted between the catalog query
			// and this fetch simply has no member rows (it renders
			// count-0 ranges). Any other failure is logged, not silently
			// rendered as "no ranges" (same idiom as Info's TLS lookup).
			log.Printf("api: /api/models group members lookup failed: %v", err)
		} else {
			membersByGroup = mems
		}
	}
	// Per-backend health and draining (#112): the shared cached read —
	// modelHealthFolds' comment carries the constant-query shape and the
	// never-probes rule. A failed read degrades to "nothing known" with a
	// log line, never a 500: ranges fall back to all members
	// (ComputeGroupRanges) and rows render offline — display data, not a
	// gate (same idiom as the fed marker above).
	online, draining := s.modelHealthFolds()
	out := make([]pubModel, 0, len(entries))
	for _, en := range entries {
		if en.Kind == store.TargetGroup {
			p := pubModel{Kind: "group", Name: en.Name}
			p.InputModalities, p.OutputModalities = store.UnionModalities(
				membersByGroup[en.GroupID],
				func(mem store.GroupMember) bool { return store.MemberEligible(mem.Model, mem.Backend) })
			r := store.ComputeGroupRanges(membersByGroup[en.GroupID], func(mem store.GroupMember) bool {
				return memberBillable(mem, online)
			})
			p.Ranges = &r
			for _, mem := range membersByGroup[en.GroupID] {
				// Only PUBLIC members may mark the pool fed. A hidden
				// membership's members are forced internal by the store,
				// and their names — including "one of them is a federation
				// member" — are internal wiring (same rule as the live.go
				// internal-member fold: those names must never surface).
				// An expose_members pool keeps its members public, so a
				// fed marker there only ever reflects rows the catalog
				// already lists beside the pool.
				if mem.Model == nil || mem.Model.Visibility == "internal" {
					continue
				}
				if mem.Backend != nil && synth[mem.Backend.ID] {
					p.Fed = true
					break
				}
			}
			out = append(out, p)
			continue
		}
		m := en.Model
		// The dashboard's exact fold (#113): health-cache verdict AND the
		// provider's stamp — a borrowed row reads offline here too when
		// its provider's engine is down even though the channel is up.
		// Local rows always carry the stamp true, so this is their plain
		// backend verdict.
		on := effectiveOnline(online[m.BackendID], m.FedProviderOnline)
		dr := draining[m.BackendID]
		out = append(out, pubModel{
			Kind: "model", Name: m.Name,
			PriceIn: m.PriceIn, PriceOut: m.PriceOut,
			PriceCacheRead: m.PriceCacheRead, PriceCacheWrite: m.PriceCacheWrite,
			ContextLength: m.ContextLength, ConcurrencyLimit: m.ConcurrencyLimit,
			MaxTokensCap: m.MaxTokensCap, MaxTokensDefault: m.MaxTokensDefault,
			InputModalities: m.InputModalities, OutputModalities: m.OutputModalities,
			BenchTokPerS: m.BenchTokPerS, BenchPPTokPerS: m.BenchPPTokPerS, BenchAt: m.BenchAt,
			Fed:    synth[m.BackendID],
			Online: &on, Draining: &dr,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": out})
}

// UpdateMe lets a user edit their own display name.
// UpdateMe serves PATCH /api/me: the display name, and since #134 the
// account's OWN username. A rename is validated with the same gate create
// uses (400), collision-checked against login semantics (409 on a taken
// name), keeps the original in previous_username — admin-visible only,
// userView never carries it — and touches no token epoch: the caller's
// session and API keys survive the rename, and login uses the new name
// immediately. At least one field must be present; both may move in one
// PATCH.
func (s *Server) UpdateMe(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		DisplayName *string `json:"display_name"`
		Username    *string `json:"username"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if in.DisplayName == nil && in.Username == nil {
		writeErr(w, http.StatusBadRequest, "display_name or username required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), hotReadTimeout)
	defer cancel()
	user, err := store.UserByIDContext(ctx, s.DB, c.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update failed")
		return
	}
	// Validate every field BEFORE anything lands (same rule as the admin
	// PATCH): a combined rename + display_name request that trips a later
	// guard must not have renamed the account already. The rename itself
	// rides one store tx with the display_name write, so even a collision
	// discovered at write time refuses the whole PATCH (review #134).
	var disp *string
	if in.DisplayName != nil {
		name := strings.TrimSpace(*in.DisplayName)
		if len(name) > maxDisplayNameBytes {
			writeErr(w, http.StatusBadRequest, errDisplayNameTooLong)
			return
		}
		disp = &name
	}
	var rename *string
	if in.Username != nil {
		name, bad := validateUsername(*in.Username)
		if bad != "" {
			writeErr(w, http.StatusBadRequest, bad)
			return
		}
		if name != user.Username {
			rename = &name
		}
	}
	if rename != nil || disp != nil {
		old := user.Username
		updated, err := store.UpdateUserWithUsername(s.DB, c.UserID, rename, nil, nil, nil, disp, nil)
		switch {
		case errors.Is(err, store.ErrExists):
			writeErr(w, http.StatusConflict, "username taken")
			return
		case err != nil:
			writeErr(w, http.StatusInternalServerError, "update failed")
			return
		}
		user = updated
		if rename != nil {
			// Actor snapshot = the OLD name: the identity that acted was
			// that account until this very call renamed it; the detail
			// carries old → new either way.
			s.auditAs(old, "user.self.rename", *rename, old+" → "+*rename)
		}
		if disp != nil {
			s.audit(c, "user.self.update", user.Username, "display_name")
		}
	}
	writeJSON(w, http.StatusOK, userView(user))
}

// ChangePassword verifies the current password before setting a new one.
func (s *Server) ChangePassword(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if len(in.NewPassword) < minPassBytes {
		writeErr(w, http.StatusBadRequest, errNewPasswordTooShort)
		return
	}
	if len(in.NewPassword) > maxPassBytes {
		writeErr(w, http.StatusBadRequest, errNewPasswordTooLong)
		return
	}
	hash, err := store.PasswordHashByUserID(s.DB, c.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !auth.CheckPassword(hash, in.OldPassword) {
		writeErr(w, http.StatusUnauthorized, "current password is incorrect")
		return
	}
	newHash, err := auth.HashPassword(in.NewPassword)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if _, err := store.UpdateUser(s.DB, c.UserID, &newHash, nil, nil, nil, nil); err != nil {
		writeErr(w, http.StatusInternalServerError, "password change failed")
		return
	}
	s.audit(c, "user.self.password", s.actorName(c), "password changed")
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- keys

func (s *Server) ListKeys(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	keys, err := store.ListKeys(s.DB, c.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

// adminKeyRow is the minimal non-secret projection of one key row for the
// admin keys-by-user surface (#44 review round): the cascading dropdown
// consumes exactly these three fields. store.APIKey.Prefix is a literal
// substring of the SECRET key — it (and the timestamps) never leave the
// own-keys surface, so the full row shape must not ride a cross-user one.
type adminKeyRow struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	RevokedAt *string `json:"revoked_at"`
}

// AdminListUserKeys serves GET /api/admin/keys?user_id=N: one user's key
// rows — the option list for the cascading Key filter on the admin
// usage/history views (#44). Rows are projected to adminKeyRow: id + name +
// revoked_at, nothing that could be key material.
func (s *Server) AdminListUserKeys(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := strconv.ParseInt(r.URL.Query().Get("user_id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad user_id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), hotReadTimeout)
	defer cancel()
	if _, err := store.UserByIDContext(ctx, s.DB, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "user not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	keys, err := store.ListKeys(s.DB, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := []adminKeyRow{}
	for _, k := range keys {
		out = append(out, adminKeyRow{ID: k.ID, Name: k.Name, RevokedAt: k.RevokedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": out})
}

func (s *Server) CreateKey(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "key name required")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		writeErr(w, http.StatusBadRequest, "key name required")
		return
	}
	if len(in.Name) > maxKeyNameBytes {
		writeErr(w, http.StatusBadRequest, errKeyNameTooLong)
		return
	}
	plain, hash, prefix, err := auth.GenerateAPIKey()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "key generation failed")
		return
	}
	k, err := store.CreateKey(s.DB, c.UserID, strings.TrimSpace(in.Name), hash, prefix)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "key create failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": k.ID, "name": k.Name, "key": plain, "prefix": k.Prefix,
	})
}

func (s *Server) RevokeKey(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	err = store.RevokeKey(s.DB, id, c.UserID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "key not found")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "key revoke failed")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// PurgeKey is the hard delete: it removes the caller's own key ROW, where
// DELETE /api/keys/{id} above only revokes. That route is the published
// contract for "kill this key" and stays as it is, so the removal needs its own
// path — "purge" is the word that says which of the two a client called
// (#148). Two refusals, both 409 and both with the reason: a key that ever
// served cannot be deleted at all (its usage rows would lose the key name —
// see store.PurgeKey), and a live one must be revoked first, which is the order
// the page already enforces and the order that keeps an in-flight request from
// billing to a row that is already gone. The list carries has_usage so the page
// shows the verdict before the user tries. Like RevokeKey, a foreign or
// already-gone id is a plain 404 with no existence leak, and like the other key
// mutations on this surface it writes no audit line: the trail covers account,
// settings, backend/model and peer changes, not per-key self-service edits
// (CreateKey and RevokeKey are not audited either — see audit-log.md).
func (s *Server) PurgeKey(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	err = store.PurgeKey(s.DB, id, c.UserID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "key not found")
	case errors.Is(err, store.ErrKeyHasUsage):
		writeErr(w, http.StatusConflict, "key has usage history — it can be revoked, not deleted")
	case errors.Is(err, store.ErrKeyNotRevoked):
		writeErr(w, http.StatusConflict, "key is still active — revoke it first, then delete it")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "key delete failed")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---------------------------------------------------------------- usage

// maxPage bounds the page parameter so (page-1)*page_size cannot overflow
// the int64 OFFSET (page_size is clamped to 500 in the store).
const maxPage = 10_000_000

// The two window anchors this API serves, echoed as the "anchor" field of
// every windowed payload (#154). They are DIFFERENT on purpose and the value
// tells a reader which one a panel is showing:
//
//	anchorUTC   — the fairness ledger: rolling now−N×24h / UTC calendar week /
//	              month, bounded in UTC. It is an accounting artifact reconciled
//	              across boxes, so anchoring it to a viewer's clock would make
//	              one ledger read differently per viewer (worse for audit and
//	              for hub↔spoke reconciliation than a UTC-stable window).
//	anchorLocal — the Usage page: N local calendar days on the viewer's
//	              tz_offset, the friendlier personal view.
//
// Same "last 30 days" label, different instants. Unifying them is an open
// owner decision; until then every panel states its own anchor.
const (
	anchorUTC   = "utc"
	anchorLocal = "local"
)

func usageFilter(r *http.Request, scopeUserID int64) (*store.UsageFilter, error) {
	// scopeUserID == 0 is the admin all-users view (see usageScope): say so
	// explicitly, the store refuses a silent zero scope.
	f := &store.UsageFilter{UserID: scopeUserID, AllUsers: scopeUserID == 0}
	// tz_offset: the viewer's UTC offset in minutes, east-positive (the
	// dashboard sends it so day buckets and the default range follow the
	// viewer's clock). Absent = 0 = UTC, the historical behaviour.
	if v := r.URL.Query().Get("tz_offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < -1440 || n > 1440 {
			return nil, errors.New("tz_offset must be integer minutes east of UTC (-1440..1440)")
		}
		f.TZOffset = n
	}
	// Contract default: last 30 days when a bound is omitted. With an
	// offset the anchor is the viewer's local now, so "today" is theirs.
	now := time.Now().UTC().Add(time.Duration(f.TZOffset) * time.Minute)
	if v := r.URL.Query().Get("from"); v != "" {
		if _, err := time.Parse("2006-01-02", v); err != nil {
			return nil, errors.New("from must be YYYY-MM-DD")
		}
		f.From = v
	} else {
		f.From = now.AddDate(0, 0, -29).Format("2006-01-02")
	}
	if v := r.URL.Query().Get("to"); v != "" {
		if _, err := time.Parse("2006-01-02", v); err != nil {
			return nil, errors.New("to must be YYYY-MM-DD")
		}
		f.To = v
	} else {
		f.To = now.Format("2006-01-02")
	}
	if f.From > f.To {
		return nil, errors.New("from must not be after to")
	}
	if v := r.URL.Query().Get("key_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		// Non-positive ids are rejected, not dropped: 0 is the store's
		// "no filter" sentinel, and an explicit key_id=0 silently widening
		// to the whole unfiltered set (every user's rows on the admin
		// routes) would read as a working filter (#44 ocr round).
		if err != nil || id <= 0 {
			return nil, errors.New("key_id must be a positive key id")
		}
		f.KeyID = id
	}
	f.Model = r.URL.Query().Get("model")
	return f, nil
}

// adminUserIDFilter parses the admin-scope user_id drill-down with the
// exact rule key_id has in usageFilter (one rule, one place — the #44
// sibling): a present value must be a POSITIVE id. 0 is the store's
// no-filter sentinel — accepting it silently widens the admin view to ALL
// users while the query looks filtered — and a negative matches no row
// (the derived Federation buckets are never stored), so both are refused
// at the boundary instead of answering an honest-looking empty/wide
// result (#scan2 ocr round).
func adminUserIDFilter(r *http.Request) (int64, error) {
	v := r.URL.Query().Get("user_id")
	if v == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("bad user_id")
	}
	return id, nil
}

// The key_id ownership check has two failure classes and they must not share
// a wire shape (ocr #44 round): a foreign/unknown id is a bad filter (400,
// honest message), a store failure behind the check is a server fault (500,
// generic message — the driver text never reaches a public boundary, same
// rule as every other DB read here).
var (
	errKeyNotOwned = errors.New("unknown or foreign key_id")
	errKeyStore    = errors.New("key_id check failed")
)

// validateKeyScope rejects a key_id the caller does not own on the personal
// usage routes (#44): a foreign (or nonexistent) key id is answered with the
// same 400 shape as every other bad filter, so the filter never doubles as a
// probe for whether some other user holds a given key id. scope == 0 is the
// admin all-users view, which may name any key; scope != 0 is the caller's
// own id (admins included — the personal routes scope to self). Returns
// errKeyNotOwned (map to 400) or a wrapped errKeyStore (map to 500) — see
// writeUsageFilterError.
func (s *Server) validateKeyScope(f *store.UsageFilter, scope int64) error {
	if scope == 0 || f.KeyID == 0 {
		return nil
	}
	ok, err := store.KeyBelongsToUser(s.DB, f.KeyID, scope)
	if err != nil {
		return fmt.Errorf("%w: %v", errKeyStore, err)
	}
	if !ok {
		return errKeyNotOwned
	}
	return nil
}

// writeUsageFilterError maps a usage filter/validation error to the wire:
// the ownership sentinel is the honest 400, a store failure behind the
// key_id check is a 500 with the real cause logged, and every other parse
// error keeps the existing 400 message.
func writeUsageFilterError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errKeyNotOwned):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errKeyStore):
		log.Printf("api: usage key_id check failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		writeErr(w, http.StatusBadRequest, err.Error())
	}
}

// usageScope returns the user_id scope for a usage query: 0 means all users.
// The all-users view is a property of the endpoint, not of the role: only the
// /api/admin/* routes are unscoped for admins; the personal routes always show
// the caller their own rows, even when the caller is an admin.
func usageScope(r *http.Request, c *auth.Claims) int64 {
	if c.Role == "admin" && strings.HasPrefix(r.URL.Path, "/api/admin/") {
		return 0
	}
	return c.UserID
}

// UsageSummary serves /api/usage/summary and the admin variant: the admin
// endpoint is unscoped with an optional user_id filter; the personal endpoint
// always scopes to the caller, admins included.
func (s *Server) UsageSummary(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	scope := usageScope(r, c)
	f, err := usageFilter(r, scope)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.validateKeyScope(f, scope); err != nil {
		writeUsageFilterError(w, err)
		return
	}
	if scope == 0 {
		id, err := adminUserIDFilter(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		f.UserID = id
	}
	groupBy := r.URL.Query().Get("group_by")
	if groupBy == "" {
		groupBy = "day"
	}
	if !store.ValidGroupBy(groupBy) {
		writeErr(w, http.StatusBadRequest, "bad group_by")
		return
	}
	totals, groups, truncated, err := store.SummarizeUsage(r.Context(), s.DB, f, groupBy)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	currency, ok := s.currencySetting(r)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The interval this payload actually bounds (#154). The Usage page is
	// anchored on the VIEWER's local calendar days: from/to are their dates,
	// since/until the UTC instants those dates compile to at tz_offset
	// (until exclusive). The fairness ledger next door is UTC-anchored on
	// purpose — an accounting artifact must not read differently depending on
	// who is looking — so the two pages can bound different instants under one
	// "last 30 days" label. The payload therefore says which anchor it used
	// and hands back the resolved bounds, instead of the UI re-deriving a
	// window it cannot see (the duplicated-predicate drift #95/#106 ban).
	since, until := f.ResolvedBounds()
	writeJSON(w, http.StatusOK, map[string]any{
		"currency": currency, "totals": totals, "groups": groups,
		// scan2 #74: the bucket list is capped (client-mintable dimensions
		// like session/ip can otherwise grow without bound); totals stay
		// exact. Additive field — clients that predate it ignore it.
		"truncated": truncated,
		"anchor":    anchorLocal,
		"since":     since,
		"until":     until,
		"from":      f.From,
		"to":        f.To,
		"tz_offset": f.TZOffset,
	})
}

func (s *Server) UsageDetail(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	scope := usageScope(r, c)
	f, err := usageFilter(r, scope)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.validateKeyScope(f, scope); err != nil {
		writeUsageFilterError(w, err)
		return
	}
	if scope == 0 {
		id, err := adminUserIDFilter(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		f.UserID = id
	}
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil && r.URL.Query().Get("page") != "" {
		writeErr(w, http.StatusBadRequest, "bad page")
		return
	}
	if page > maxPage {
		writeErr(w, http.StatusBadRequest, "page out of range")
		return
	}
	size, err := strconv.Atoi(r.URL.Query().Get("page_size"))
	if err != nil && r.URL.Query().Get("page_size") != "" {
		writeErr(w, http.StatusBadRequest, "bad page_size")
		return
	}
	total, rows, err := store.UsageDetail(r.Context(), s.DB, f, page, size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if scope != 0 {
		// model_upstream is internal wiring (the engine-side model id, which
		// tells group members apart) and fed_peer names another user's
		// hosting peer: personal views must not learn either, so they are
		// zeroed here rather than filtered in the frontend.
		for i := range rows {
			rows[i].ModelUpstream = nil
			rows[i].FedPeer = nil
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "rows": rows})
}
