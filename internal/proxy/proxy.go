// Package proxy is the OpenAI/Anthropic-compatible request forwarder: it
// authenticates relay API keys, routes the requested model to its backend,
// passes requests and streams through untouched (modulo model rewrite), and
// records metered usage for every request.
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"llm-relay/internal/admission"
	"llm-relay/internal/auth"
	"llm-relay/internal/pricing"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/store"
	"llm-relay/internal/usage"
)

const maxBody = 64 << 20 // 64 MiB request body cap

// statusClientClosed is nginx's non-standard 499: the client hung up.
const statusClientClosed = 499

type Handler struct {
	DB                *sql.DB
	Rec               *usage.Recorder
	TrustProxyHeaders bool
	Client            *http.Client
	Flight            *InFlight
	// Sessions tracks recent session activity for drain mode (which
	// sessions count as "currently running").
	Sessions *SessionTracker
	// Health caches backend reachability for the agent endpoints; the
	// dashboard API keeps its own instance (same rules, same TTL).
	Health *HealthCache
	// Fed tunnels peer:// and hub:// backends through a federation channel
	// (nil = standalone: synthetic schemes fail as unroutable).
	Fed FedTransport
	// Remote tunnels remote:// backends through the remote-backend
	// registry's WebSocket channels (nil = no remote surface: the scheme
	// fails as unroutable).
	Remote RemoteTransport
	// RelayURL is the public relay ROOT (PUBLIC_RELAY_URL, no /v1),
	// used to render the agent guide. Empty renders the placeholder as-is.
	RelayURL string
	// DashboardURL is the public dashboard ROOT (PUBLIC_DASHBOARD_URL),
	// shown in the agent guide so it can point its human at the key
	// creation page. Empty drops the mention.
	DashboardURL string
	// KeyLimit is tier 3b of the abuse-protection stack (ticket #18): a
	// per-identity token bucket applied after authentication and before
	// any proxy work. It is a hook rather than mux middleware because the
	// identity it keys on — the resolved key, or the tunnel's injected
	// federation identity — only exists after authKey (or the tunnel's
	// injected identity) has run; keying middleware on the raw bearer
	// string would re-hash every request a second time and let bad keys
	// mint unbounded buckets. It receives the already-namespaced bucket
	// key (see keyBucket: k:<keyID>, or p:<peerID>/c:<connID> for tunneled
	// federation traffic — ticket #34). nil = tier off.
	// Returns (wait, ok); !ok means shed with wait as the Retry-After.
	KeyLimit func(bucket string) (wait time.Duration, ok bool)
	// Fairness red-limit cache (ticket #26): the settings block and each
	// user's verdict, reused for RedTTL so a steady-state request never
	// touches the ledger. No DB work runs under its lock (see redlimit.go).
	red *redGate
	// Admission is the per-model concurrency gate (ticket #33): rows with
	// concurrency_limit (or an armed fastpass_limit) admit at most that many
	// requests at once, the rest wait in a per-row FIFO queue with an owner
	// fast-pass. nil = gate off entirely (pass-through, unchanged).
	Admission *admission.Manager
	// BodyIdle bounds silence during the PRE-ROUTING request-body read
	// (ticket #275): every generation route buffers the caller's body
	// before routing, and with no server-level ReadTimeout (SSE doctrine,
	// cmd/llm-relay/main.go) a client that sends headers and then stalls
	// mid-body would pin its handler goroutine and connection
	// indefinitely — maxBody caps size, not time. When > 0 the read
	// re-arms an idle deadline per received chunk (the SAME knob as the
	// edge response pump's inter-byte silence,
	// PROXY_BODY_IDLE_TIMEOUT_SECONDS): an honest slow-but-steady upload
	// survives any total duration, silence past the bound aborts the
	// request and frees the slot. <= 0 disables the bound (pre-#275
	// behaviour). Wired from config in main; tests set it directly.
	BodyIdle time.Duration
}

func New(db *sql.DB, rec *usage.Recorder, trustProxyHeaders bool) *Handler {
	h := &Handler{
		DB:                db,
		Rec:               rec,
		TrustProxyHeaders: trustProxyHeaders,
		Flight:            NewInFlight(),
		Sessions:          NewSessionTracker(),
		Health:            NewHealthCache(),
		red:               newRedGate(db),
	}
	inner := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConnsPerHost: 8,
		// Zero would mean "never age out": a backend whose host changes
		// (DNS rotation, container recreate, spoke endpoint moved) would
		// keep being reused over stale sockets, and dead sockets would
		// linger until the OS noticed. Idle connections only — in-flight
		// and long-streaming responses are unaffected (#137).
		IdleConnTimeout: 90 * time.Second,
	}
	// No overall client timeout: generations may run for many minutes
	// (OCR sends 10+ min non-streaming requests). Bounded at the
	// transport level instead: dial and TLS handshake only.
	//
	// Redirects are refused, not followed: OpenAI-compatible backends
	// answer in place, so a 3xx means either a misconfigured base URL or
	// a hostile endpoint. Following it would forward the backend's API
	// key (Authorization / x-api-key) to a host the operator never
	// configured — credential exfiltration with extra steps. The 3xx
	// itself passes through to the caller untouched (the failover loop
	// treats a non-2xx like any other bad answer).
	h.Client = &http.Client{
		Transport: &schemeDispatch{inner: inner, h: h},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return h
}

// readBodyBounded reads at most limit+1 bytes from the request body — the
// pre-routing buffer every generation route needs (#275). With
// h.BodyIdle > 0 it also bounds INTER-BYTE SILENCE: an idle deadline is
// armed before every Read and RE-ARMED after every successful chunk, so an
// honest slow-but-steady upload survives any TOTAL duration while silence
// past the bound surfaces as a deadline error and frees the handler
// goroutine. Same knob as the edge response pump's inter-byte idle bound
// (#79, PROXY_BODY_IDLE_TIMEOUT_SECONDS) — one dial, both sides of the
// body. The arming differs deliberately: the pump waits for the first
// forwarded byte (pre-first-byte silence is a legitimate long generation),
// the request side arms immediately — no client legitimately announces a
// body and then stalls for minutes before its first byte.
//
// The deadline rides the connection via http.ResponseController (#229
// precedent): io.ReadAll cannot re-arm mid-read, so the loop reads
// explicitly. Disclosures:
//   - If the connection cannot carry a deadline (an HTTP/2 conn rejects
//     SetReadDeadline), the read FAILS OPEN to the plain unbounded
//     behavior rather than break routes it cannot bound — every relay
//     listener here is HTTP/1 (SSE doctrine), so this arm is belt.
//   - On SUCCESS the deferred clear removes the bound, scoping it to
//     exactly the read it was armed for. Honest reachability note
//     (mutant M4, SURVIVOR, disclosed): under the shipped stdlib and
//     server config a leaked deadline has NO reachable read to fire
//     against — net/http overwrites the conn's read deadline at every
//     request boundary (readRequest's SetReadDeadline, zero timeouts →
//     cleared), and a fully-consumed body makes the post-handler drain
//     bookkeeping-only (EOF from internal state, never a conn read).
//     The clear stays anyway: the helper should not lean on
//     undocumented stdlib deadline management, and TestRelayConnRe-
//     UsableAfterIdleBoundExpiry guards the invariant regardless.
//   - On ERROR the deadline is deliberately LEFT STANDING (expired, or
//     soon to be): any stray later read on this conn then fails fast
//     instead of waiting on a body that will never complete. net/http's
//     post-header drain (chunkWriter.writeHeader's issue-15527 guard)
//     would otherwise block on the abandoned remainder — pinning the
//     very goroutine the deadline just freed. The abort answer also
//     asks for Connection: close (answerBodyReadFailure), which makes
//     the server skip that drain outright; this is the belt behind
//     those suspenders.
//
// The limit+1 shape keeps the caller's oversize check intact: reading one
// byte past the cap is how "too large" stays distinguishable from "fits".
func (h *Handler) readBodyBounded(w http.ResponseWriter, r *http.Request, limit int64) (body []byte, err error) {
	if h.BodyIdle <= 0 {
		return io.ReadAll(io.LimitReader(r.Body, limit+1))
	}
	rc := http.NewResponseController(w)
	if armErr := rc.SetReadDeadline(time.Now().Add(h.BodyIdle)); armErr != nil {
		// Unsupported transport: fail open, pre-#275 behavior.
		return io.ReadAll(io.LimitReader(r.Body, limit+1))
	}
	defer func() {
		if err == nil {
			_ = rc.SetReadDeadline(time.Time{})
		}
	}()
	buf := make([]byte, 32<<10)
	body = make([]byte, 0, 16<<10)
	for len(body) <= int(limit) {
		// Cap each read so the accumulated body never crosses limit+1 —
		// the documented sentinel bound (#295): an uncapped full-chunk
		// read at len(body) == limit could overshoot by up to len(buf)-1
		// bytes. room >= 1 every iteration (loop entry guarantees
		// len(body) <= limit), so no zero-width read can spin; the cap
		// only ever bites on the chunk that crosses the bound, leaving
		// the per-chunk re-arm above and the deadline semantics of #275
		// untouched.
		room := int(limit) + 1 - len(body)
		n, rerr := r.Body.Read(buf[:min(room, len(buf))])
		if n > 0 {
			body = append(body, buf[:n]...)
			// Re-arm: the idle bound RESETS per received chunk. A mid-stream
			// control failure leaves the previous deadline standing — the
			// read stays bounded, just no longer refreshed.
			_ = rc.SetReadDeadline(time.Now().Add(h.BodyIdle))
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				rerr = nil
			}
			return body, rerr
		}
	}
	return body, nil
}

// answerBodyReadFailure answers a pre-routing body-read error with the
// existing 400 envelope — the shape every body-read failure on these
// routes already used — and logs the NEW timeout class only (#275):
// ordinary truncations were and stay silent, so the healthy-client wire
// behavior does not move. The response asks for Connection: close: a
// request whose body was not fully consumed can never be kept alive, and
// the explicit close also steers net/http away from its post-header body
// drain (which would block on the abandoned remainder — the #275 wedge
// one layer deeper).
func (h *Handler) answerBodyReadFailure(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		log.Printf("proxy: %s %s: request body stalled past the %s idle bound, aborting",
			r.Method, r.URL.Path, h.BodyIdle)
	}
	w.Header().Set("Connection", "close")
	writeError(w, http.StatusBadRequest, "could not read request body")
}

// Mux returns a handler with all relay routes registered — used by main and
// by tests. Every generation route comes from the GenerationRoutes table
// (#122): the table drives registration AND the Features() advertisement,
// so a POST /v1 route hand-added here outside the table is a pin failure
// (TestMuxNoBareGenerationRoutes) — it would be served but never advertised.
func (h *Handler) Mux() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range h.GenerationRoutes() {
		mux.HandleFunc(rt.Pattern, rt.Handler)
	}
	// GET routes declare no feature (the enum enumerates generation
	// capabilities): the catalog list, the single-model fetch (#122), the
	// notice stack, the agent guide, the utilization view.
	mux.HandleFunc("GET /v1/models", h.Models)
	mux.HandleFunc("GET /v1/models/{rest...}", h.ModelInfo)
	mux.HandleFunc("GET /v1/notices", h.Notices)
	mux.HandleFunc("GET /v1/agent-guide", h.AgentGuide)
	mux.HandleFunc("GET /v1/utilization", h.UtilizationREST)
	mux.HandleFunc("POST /mcp", h.MCP)
	return mux
}

// Route handlers wired by main.

func (h *Handler) Chat(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpChat, true)
}
func (h *Handler) Completions(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpCompletions, true)
}
func (h *Handler) Responses(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpResponses, true)
}
func (h *Handler) Messages(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpMessages, true)
}
func (h *Handler) CountTokens(w http.ResponseWriter, r *http.Request) {
	// Pure pass-through: no generation happens, nothing to meter.
	h.handle(w, r, EpMessages, false)
}
func (h *Handler) Embeddings(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpEmbeddings, true)
}

// Images is the OpenAI image-generation passthrough (#118): plain JSON in,
// plain JSON out, same non-streamed shape as Embeddings — auth, per-key
// buckets, red limit, selection and usage recording all ride handle().
func (h *Handler) Images(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpImages, true)
}

// ImageEdits and ImageVariations are the OpenAI image edits/variations
// passthrough (#121): multipart in (image file + prompt / mask), reply
// shape identical to generations. The #120 multipart plumbing in handle()
// — form-aware peek, byte-surgical model splice, original-Content-Type
// forwarding — is request-driven and covers them unchanged; the mask is
// simply a second file part.
func (h *Handler) ImageEdits(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpImageEdits, true)
}
func (h *Handler) ImageVariations(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpImageVariations, true)
}

// The OpenAI audio passthrough (#120): speech is JSON in / binary audio
// out, transcriptions and translations are multipart in / JSON {text} out.
// Same pipeline as Images (auth, buckets, red limit, selection, recording);
// the bool is the metered flag. The multipart plumbing — form-aware peek,
// byte-surgical model splice, original-Content-Type forwarding — lives in
// handle() and multipart.go.
func (h *Handler) Speech(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpSpeech, true)
}
func (h *Handler) Transcriptions(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpTranscriptions, true)
}
func (h *Handler) Translations(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpTranslations, true)
}

// Moderations is the OpenAI moderations passthrough (#122): plain JSON in
// (`{model, input}` — input is a string or an array of strings), the
// engine's verdict JSON out, byte-faithful through the same pipeline (auth,
// per-key buckets, red limit, selection, recording). The model field is
// REQUIRED here, unlike OpenAI's optional default ("text-moderation-stable"):
// every relayed request is metered against a model row, and there is no
// moderation row to price a defaulted name against — a missing model is the
// standard 400 "missing or invalid 'model' field". The reply is a verdict,
// not content: it never reaches the completion text estimator; the input
// text is estimated instead (see the EpModerations metering rule).
func (h *Handler) Moderations(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, EpModerations, true)
}

// FedRefusedPaths lists the /v1 paths the federation REFUSES on both the
// serve gate (fed/serve.go runServed) and hub transit (transitFrame)
// (#118 images, #120 audio trio, #121 image edits/variations, #122
// moderations). The invariant: the transit meter (fedEndpointFor) does not
// name these endpoints, so a tunneled request it forwarded would move a
// body between relays with NO fairness row — served unmetered (the #118
// invariant). Refusal is the honest answer; metering them is its own
// design (media: multi-MB bodies unbudgeted for tunnel bandwidth;
// moderations: a verdict endpoint with no fed metering design yet).
// The federation refusal consults THIS list (fed/serve.go via
// IsFedRefusedPath) instead of a duplicated literal: one honest statement
// that cannot drift from what the relay actually serves (#120 ocr: two
// hand-maintained lists drift the moment another endpoint lands, and a
// missed entry silently federates an unbilled body). TestRefusedPathsLockStep
// pins both directions, and the fed package pins that every generation
// route is metered-or-refused.
var FedRefusedPaths = []string{
	"/v1/images/generations",
	"/v1/images/edits",
	"/v1/images/variations",
	"/v1/audio/speech",
	"/v1/audio/transcriptions",
	"/v1/audio/translations",
	"/v1/moderations",
}

// IsFedRefusedPath reports whether a path names a federation-refused
// endpoint. Query and fragment are stripped first (same rule as
// fedEndpointFor): the mux routes on the path alone and parks the rest, so
// a sender hiding the path behind "?x=1" must not slip past the federation
// refusal.
func IsFedRefusedPath(path string) bool {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	for _, p := range FedRefusedPaths {
		if p == path {
			return true
		}
	}
	return false
}

// modelEntry is one public-catalog entry in the OpenAI /v1/models shape.
// ONE type behind both the list (GET /v1/models) and the single-model fetch
// (GET /v1/models/{rest...}, #122) — the entry bytes cannot drift between the two
// because there is only one builder (plan Decision 4: what is listed is
// what is fetchable, byte-identical entries).
//
// Beyond the OpenAI trio each entry may carry the engine's own sizing
// fields (context_length, max_tokens_cap, max_tokens_default — #37) so a
// client behind the relay sees at least what it would see at the engine.
// They are OMITTED when unset (0): a model without values answers with
// byte-identical JSON to the pre-#37 shape, and OpenAI-compatible clients
// ignore the unknown fields when present. Field order keeps the trio first,
// so the unset bytes match the old map-shaped output exactly.
//
// Every entry ALWAYS carries input_modalities / output_modalities (#119) —
// unlike the sizing trio, the defaults are meaningful (text/text says the
// model is honestly text↔text, silence would make every client guess).
type modelEntry struct {
	ID               string `json:"id"`
	Object           string `json:"object"`
	OwnedBy          string `json:"owned_by"`
	ContextLength    int64  `json:"context_length,omitempty"`
	MaxTokensCap     int64  `json:"max_tokens_cap,omitempty"`
	MaxTokensDefault int64  `json:"max_tokens_default,omitempty"`
	// Always emitted (#119) — no omitempty: the default is a statement.
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
}

// Models lists the public catalog under the OpenAI /v1/models shape:
// enabled groups plus enabled public models — internal members hidden,
// name shadowing and dedupe resolved store-side (ListPublicCatalog).
//
// Group entries carry the modality union over their ELIGIBLE members (a
// group that routes a vision member is vision-capable; a disabled member's
// capabilities are not on offer); an empty fold is text/text.
func (h *Handler) Models(w http.ResponseWriter, r *http.Request) {
	if _, _, err := h.authKey(r); err != nil {
		authError(w, err)
		return
	}
	entries, err := store.ListPublicCatalog(h.DB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": h.catalogRows(entries)})
}

// ModelInfo answers the single-model fetch GET /v1/models/{rest...} (#122):
// the SAME catalog call as the list (ListPublicCatalog) and the SAME entry
// builder (catalogRows), so a fetched entry is byte-identical to the list's
// entry for that name and groups resolve exactly like the list advertises
// them (plan Decision 4 — one truth: what is listed is what is fetchable).
// The reply is the single entry OBJECT (OpenAI shape: the object, not
// wrapped in data[]).
//
// A catch-all pattern ({rest...}, not {id}): catalog names are free-form
// and may contain "/" (e.g. "vendor/model" upstreams — store.CreateModel
// applies no character restrictions), and a single-segment {id} would LIST
// such a name but 404 on fetching it — breaking the invariant above. The
// catch-all matches the full remaining path, decoded, so every listed name
// is fetchable at exactly its listed path.
//
// A miss — unknown name, disabled row, internal-hidden row — answers the
// OpenAI 404 (see writeModelNotFound): the SAME bytes for unknown and
// hidden, so the fetch cannot be used to probe the existence of internal
// rows the catalog deliberately does not list.
func (h *Handler) ModelInfo(w http.ResponseWriter, r *http.Request) {
	if _, _, err := h.authKey(r); err != nil {
		authError(w, err)
		return
	}
	id := r.PathValue("rest")
	entries, err := store.ListPublicCatalog(h.DB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	for _, row := range h.catalogRows(entries) {
		if row.ID == id {
			writeJSON(w, http.StatusOK, row)
			return
		}
	}
	writeModelNotFound(w, id)
}

// writeModelNotFound answers the OpenAI single-model-fetch 404 verbatim:
// {"error":{"message":"The model 'x' does not exist",
// "type":"invalid_request_error"}}. The repo's shared writeError maps 404
// to type "not_found_error" — the OpenAI SDKs' model-fetch contract is
// invalid_request_error here, so this one writer carries the exact shape
// (and one message for unknown AND hidden ids — no existence leak).
func writeModelNotFound(w http.ResponseWriter, id string) {
	writeJSON(w, http.StatusNotFound, map[string]any{
		"error": map[string]string{
			"message": fmt.Sprintf("The model '%s' does not exist", id),
			"type":    "invalid_request_error",
		},
	})
}

// catalogRows renders ListPublicCatalog entries into model entries — the
// ONE builder behind both GET /v1/models and GET /v1/models/{rest...}.
//
// Group modality unions (#119): ONE batched members read for every group
// row (same constant-query shape as /api/models), folded over the eligible
// members only. A failed read degrades to the text/text default with a log
// line — display data, never a gate.
func (h *Handler) catalogRows(entries []store.PublicEntry) []modelEntry {
	var groupIDs []int64
	for _, e := range entries {
		if e.Kind == store.TargetGroup {
			groupIDs = append(groupIDs, e.GroupID)
		}
	}
	membersByGroup := map[int64][]store.GroupMember{}
	if len(groupIDs) > 0 {
		mems, err := store.GroupMembersByIDs(h.DB, groupIDs)
		if err != nil {
			log.Printf("models: group members lookup failed: %v", err)
		} else {
			membersByGroup = mems
		}
	}
	data := []modelEntry{}
	for _, e := range entries {
		row := modelEntry{ID: e.Name, Object: "model", OwnedBy: "llm-relay"}
		if e.Model != nil {
			row.ContextLength = e.Model.ContextLength
			row.MaxTokensCap = e.Model.MaxTokensCap
			row.MaxTokensDefault = e.Model.MaxTokensDefault
			row.InputModalities = e.Model.InputModalities
			row.OutputModalities = e.Model.OutputModalities
		} else {
			in, out := store.UnionModalities(membersByGroup[e.GroupID],
				func(mem store.GroupMember) bool { return store.MemberEligible(mem.Model, mem.Backend) })
			row.InputModalities = in
			row.OutputModalities = out
		}
		data = append(data, row)
	}
	return data
}

func (h *Handler) handle(w http.ResponseWriter, r *http.Request, endpoint string, record bool) {
	start := time.Now()

	// A tunneled request arrives with an injected identity (fed frame
	// server); a dashboard chat request arrives with a pre-resolved local
	// identity the admin handler injected after session auth (#87);
	// ordinary traffic authenticates its relay API key. The fed predicate
	// is shared with keyBucket (fedIdentityActive): the identity chosen
	// here and the tier-3b bucket chosen below must agree.
	fs := FedServeFrom(r.Context())
	ci := ChatIdentityFrom(r.Context())
	var key *store.APIKey
	var user *store.User
	switch {
	case ci != nil:
		// Dashboard chat (#87): the api layer authenticated the session and
		// resolved the key row; the raw secret never existed here. fs stays
		// nil, so every local-traffic rule below (red limit, per-key bucket,
		// fed attribution from the resolved backend) applies unchanged.
		key, user = ci.Key, ci.User
	case fedIdentityActive(fs):
		key, user = fs.Key, fs.User
	default:
		var err error
		key, user, err = h.authKey(r)
		if err != nil {
			authError(w, err)
			return
		}
	}
	// Tier 3b (ticket #18): per-identity bucket after auth, before any
	// proxy work — body reads, resolution, upstream dial all cost
	// something, and a leaked or runaway key must not buy unbounded work.
	// Keyed on the already-resolved identity (no second hash/lookup);
	// tunneled federation traffic keys on the receiver-derived federation
	// identity instead of the synthetic key 0 (ticket #34, see keyBucket).
	// Unknown keys never get here — they are bounded per source by the
	// mux-level tier.
	if h.KeyLimit != nil && key != nil {
		if wait, ok := h.KeyLimit(keyBucket(fs, key)); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			writeError(w, http.StatusTooManyRequests, "rate limit exceeded for this key, slow down")
			return
		}
	}
	// Fairness red limit (ticket #26): consuming federation resources
	// requires contributing — a user whose net (served − consumed) over the
	// reset window passed the red limit gets 429 + Retry-After until the
	// next reset. Only consumption is blocked: serving (FedServed tunnels —
	// the spoke answering a hub, whose identity is the synthetic
	// User{ID:0}) and metering keep running so the ledger can show the user
	// climbing back out. Hub transit frames never reach handle() at all —
	// the hub gates them in fed.Manager.transitFrame instead (SetRedGate),
	// so transit cannot bypass the limit either.
	if record && user != nil && (fs == nil || fs.FedDirection == FedConsumed) {
		// Peering (ticket #46): the partner org's virtual account has no
		// users row, so the per-user gate cannot see it — the ORG-level
		// check (FedPeerRedCheck on the link) is its red limit instead.
		if fs != nil && fs.LinkID > 0 {
			if retry, blocked := h.peerRedCheck(fs.LinkID); blocked {
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
				writeError(w, http.StatusTooManyRequests,
					"fairness red limit reached for this peering partner: their org has consumed more than it serves here")
				return
			}
		} else if user.ID > 0 {
			if retry, blocked := h.redCheck(user); blocked {
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
				writeError(w, http.StatusTooManyRequests,
					"fairness red limit reached: you have consumed more than you serve; host models to earn quota back, or wait for the window to reset")
				return
			}
		}
	}
	// Task 4: served federation traffic is metered too — the spoke records
	// what it served (fed_direction='served' + the hub-stamped consumer),
	// the hub records what its account consumed. Attribution rides on fs /
	// the resolved backend, computed once below into fedOf().
	meter := record
	// The outbound tunnel attributes a hub-direct consumer by name (only
	// the fed layer on a hub ever reads this; a spoke never stamps).
	r = r.WithContext(WithRequestUser(r.Context(), user.Username))

	body, err := h.readBodyBounded(w, r, maxBody)
	if err != nil {
		h.answerBodyReadFailure(w, r, err)
		return
	}
	if int64(len(body)) > maxBody {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}

	// Model-resolution peek. A multipart/form-data request (the STT
	// endpoints, #120) carries `model` as a FORM FIELD — the JSON peek
	// would answer 400 on a perfectly valid upload. The boundary decides
	// both the peek and the splice below; an unparseable multipart header
	// falls into the JSON peek and answers the same 400 envelope (malformed
	// multipart is a 400 either way). peek.Stream stays false for audio:
	// these endpoints are non-streaming.
	reqCT := r.Header.Get("Content-Type")
	mpBoundary, isMultipart := multipartBoundary(reqCT)

	var peek struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if isMultipart {
		model, perr := peekMultipartModel(body, mpBoundary)
		if perr != nil || model == "" {
			writeError(w, http.StatusBadRequest, "missing or invalid 'model' field")
			return
		}
		peek.Model = model
	} else if err := json.Unmarshal(body, &peek); err != nil || peek.Model == "" {
		writeError(w, http.StatusBadRequest, "missing or invalid 'model' field")
		return
	}

	tgt, err := store.ResolveTarget(h.DB, peek.Model)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, fmt.Sprintf("model %q not found", peek.Model))
			return
		}
		// A DB failure is not a typo: a transient SQLITE_BUSY must not
		// masquerade as "model not found" with no trace (ResolveTarget
		// propagates query errors alongside the ErrNotFound sentinel).
		log.Printf("resolve target %q: %v", peek.Model, err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Serving gates for tunneled traffic. A spoke-side served request
	// (LocalOnly) may only touch local engines: a plain model materialized
	// from the federation is not servable here — the spoke must have asked
	// the hub, not the other way around. Ticket #24 isolation point 2: a
	// request arriving on a hub's channel that resolves to a hub-origin
	// (materialized) row is refused 403, so no hub-A→spoke→hub-B transit.
	//
	// Both served sides enforce the sharing rules. The hub keys on the
	// requesting peer's id; the spoke keys on LocalOnly with peer id 0 —
	// the hub's own traffic arrives with OriginPeer=0 (a spoke has no peer
	// rows), and SharedWithPeer(model, 0) is exactly the spoke's semantics:
	// 'all' → true, 'allowlist'/'owner' → no peers row for peer 0 → false,
	// 'off' → false. Without the LocalOnly arm a compromised hub could name
	// an 'off' model in a req frame and get it served. Not shared → 403 with
	// a clear body; for a group, invisible members are dropped before
	// ranking (the catalog only advertises visible ones, so an invisible
	// pick means a stale or forged request).
	//
	// #205: these reads run on the REQUEST's ctx, so a peer that hangs up
	// mid-request stops the gate's query and returns its pooled connection
	// (the pool is 4). A cancellation takes the error arm below — 500, and
	// never the 403: nobody is left to deny, and a disconnect must not read
	// as "the operator revoked this model".
	if fs != nil && (fs.OriginPeer != 0 || fs.LocalOnly || fs.LinkID > 0) {
		switch tgt.Kind {
		case store.TargetGroup:
			keep := make([]store.GroupMember, 0, len(tgt.Members))
			for _, mem := range tgt.Members {
				vis, err := fedShareVisible(r.Context(), h.DB, mem, fs)
				if err != nil {
					log.Printf("fed serve: %v", err)
					writeError(w, http.StatusInternalServerError, "internal error")
					return
				}
				if vis {
					keep = append(keep, mem)
				}
			}
			if len(keep) == 0 {
				writeError(w, http.StatusForbidden,
					fmt.Sprintf("model %q is not shared with this peer", peek.Model))
				return
			}
			tgt.Members = keep
		case store.TargetModel:
			mem := store.GroupMember{Model: tgt.Model, Backend: tgt.Backend}
			vis, err := fedShareVisible(r.Context(), h.DB, mem, fs)
			if err != nil {
				log.Printf("fed serve: %v", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			if !vis {
				writeError(w, http.StatusForbidden,
					fmt.Sprintf("model %q is not shared with this peer", peek.Model))
				return
			}
		}
	}
	// Dashboard chat backend pin (#87): when the chat page pinned this
	// reply to a specific backend, candidate selection is restricted to it —
	// a group keeps only its members on that backend, a plain model must BE
	// on it. The api handler validates the pin against the catalog before
	// dispatch; this is the backstop that fails a stale pin (member moved
	// backend between validation and dispatch) honestly instead of silently
	// routing to a machine the user did not pick. Ordinary traffic never
	// carries a pin and skips this entirely.
	//
	// Night-scan verification (case "full membership" held): ResolveTarget
	// returns the group's FULL membership — disabled and price-gated members
	// included (see Target.Members) — so the backstop re-applies the store's
	// eligibility predicate (store.MemberEligible) alongside the pin match: a pin
	// that names a backend whose only member cannot serve fails the honest
	// 400 HERE, not a downstream 503 from eligibleMembers after every
	// candidate was excluded. Freshness also verified: ResolveTarget builds
	// the Target and its member slice from fresh queries on EVERY call (no
	// cache anywhere on the path), so the tgt.Members reassignment below is
	// request-local and cannot leak into later requests — pinned by
	// TestResolveTargetFreshPerCall in the store package.
	if pin := chatBackendPin(r.Context()); pin != 0 {
		switch tgt.Kind {
		case store.TargetGroup:
			tgt.Members = pinMembersToBackend(tgt.Members, pin)
			if len(tgt.Members) == 0 {
				writeError(w, http.StatusBadRequest,
					fmt.Sprintf("pinned backend does not serve model %q", peek.Model))
				return
			}
		case store.TargetModel:
			if tgt.Backend == nil || tgt.Backend.ID != pin ||
				!store.MemberEligible(tgt.Model, tgt.Backend) {
				writeError(w, http.StatusBadRequest,
					fmt.Sprintf("pinned backend does not serve model %q", peek.Model))
				return
			}
		}
	}
	// Input modality gate (#119): a request carrying content the resolved
	// row does not declare is refused HERE — after model resolution,
	// BEFORE any upstream dial, queue admission or metering. The gate
	// reads the stored row (engine claims are never consulted at request
	// time); text is never blocked; groups gate on their eligible-member
	// union. See modality.go for the per-dialect scanners.
	blocked, carried := modalityGate(endpoint, body, tgt)
	if blocked != "" {
		writeModalityError(w, blocked)
		return
	}
	// The session key uses the REQUESTED name: for a group that is the group
	// name, so affinity (and metering) stays stable across membership edits.
	sessionRaw := r.Header.Get("X-Session-Id")
	session := sessionRaw
	if session == "" {
		if ci != nil {
			// Dashboard chat (#87, night scan): the browser resends the whole
			// conversation every turn, and DeriveSession keys on the FIRST
			// user message — which churns whenever the seed turn changes and
			// is absent entirely for image-only or empty seeds. A flipping
			// session id breaks group member affinity turn to turn AND kills
			// upstream KV-cache reuse (resending the full context only pays
			// off when every turn lands on the same engine). Chat therefore
			// gets a session STABLE per (key, model) — see chatSession.
			session = chatSession(key.ID, peek.Model)
		} else {
			session = DeriveSession(endpoint, body, key.ID, peek.Model)
		}
	} else {
		// #72: the header is client-controlled and uncapped (Go's 1 MiB
		// header default is the only bound) and this value is persisted
		// into usage_log.session_id — retention defaults to forever, so a
		// megabyte id is a megabyte row, forever. Normalize with the
		// sessions tracker's own sessionKey(). #226 made that normalization
		// total: EVERY id — not just over-length ones — collapses to its
		// stable "h:"+SHA-256 digest, so a raw id can never masquerade as
		// another key's digest and cross their entries. The metered id, the
		// affinity key, the drain SessionRecent bind and the in-memory
		// tracker all agree. This is the single storage seam for every usage
		// row: direct clients, fed-served requests (fed/serve.go rebuilds
		// the http.Request and re-enters this handler) and edge tunnels all
		// stamp their session here.
		session = sessionKey(sessionRaw)
	}

	// #137: the drain gate must judge CONVERSATIONS, not affinity keys.
	// The dashboard chat id is stable per (key, model), so marking THAT
	// would make every later turn from a chatty key look like an existing
	// session: a draining backend would keep accepting brand-new chat
	// conversations from anyone active within drainSessionWindow, gutting
	// the drain contract for the dashboard's main traffic source. The
	// drain check therefore runs on a conversation-scoped id (first user
	// message — the same seed DeriveSession uses): a conversation's first
	// turn is new and routes away from a draining backend, its later
	// turns are known and may finish. Affinity, in-flight accounting and
	// metering keep the stable id. The usage row stores the stable id, so
	// after a relay restart mid-drain an ongoing chat conversation looks
	// new — harmless here: the chat page resends the full context every
	// turn, so moving to a healthy backend loses nothing.
	drainID := session
	if ci != nil && sessionRaw == "" {
		drainID = DeriveSession(endpoint, body, key.ID, peek.Model)
	}
	// #226: the tracker normalizes internally (and exactly once), so Mark/
	// Recent must receive the RAW conversation id — handing them the
	// already-normalized `session` would digest the digest a second time
	// and split the tracker's entries from the usage rows. For generated
	// ids (chat, derive) the raw form IS drainID; only the header path
	// differs: raw header here, stored digest in `session`.
	trackID := drainID
	if sessionRaw != "" {
		trackID = sessionRaw
	}

	// Group requests fan out over the group's members: hard exclusions
	// dropped, then ranked by the session hash (least-loaded when there is
	// no session); the ranked list feeds the pre-first-byte retry below.
	// A plain model is a one-member list with today's exact behavior. Note
	// that a group with no eligible members already fell through to the
	// model path inside ResolveTarget — a group name legitimately lands
	// here as TargetModel.
	var candidates []store.GroupMember
	streamID := int64(0)
	streamFor := func(mem store.GroupMember) Stream {
		return Stream{
			UserID:    user.ID,
			User:      user.Username,
			Key:       key.Name,
			ModelID:   mem.Model.ID,
			Model:     mem.Model.Name,
			Endpoint:  endpoint,
			Session:   session,
			IP:        h.clientIP(r),
			Streaming: peek.Stream,
		}
	}
	if tgt.Kind == store.TargetGroup {
		eligible := h.eligibleMembers(r.Context(), tgt.Members)
		if len(eligible) == 0 {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusServiceUnavailable,
				fmt.Sprintf("group %q has no available member: every member is disabled, draining, or unhealthy", tgt.Group.Name))
			return
		}
		// #172: the union gate is permissive by design — the pooled name
		// accepts whatever ANY member declares. Narrow the candidates to the
		// members that can actually keep that promise for THIS request: with
		// the capable member offline, draining or filtered out for this
		// transport, the request must not be dialed to a member that cannot
		// see the content it carries. Before Enter, so a refusal never
		// occupies an InFlight slot.
		capable, gap := capableMembers(eligible, carried)
		if len(capable) == 0 {
			writeGroupModalityUnavailable(w, tgt.Group.Name, gap)
			return
		}
		eligible = capable
		// Enter BEFORE ranking: the session-less ranking reads the InFlight
		// counts, and a burst of siblings must each see the others' streams
		// or they all read identical counts and herd onto one member. The
		// caller's own provisional entry is excluded from its own ranking
		// (no phantom self-count). Provisional identity = first eligible
		// member, corrected right after ranking (and again if a retry moves
		// the request). The deferred Leave covers every exit path from here
		// on; the 503 above stays before Enter so refused requests never
		// enter.
		streamID = h.Flight.Enter(streamFor(eligible[0]))
		defer h.Flight.Leave(streamID)
		candidates = rankMembers(eligible, session, h.Flight, streamID)
		if candidates[0].ModelID != eligible[0].ModelID {
			h.Flight.SetModel(streamID, candidates[0].Model.ID, candidates[0].Model.Name)
		}
	} else {
		candidates = []store.GroupMember{{ModelID: tgt.Model.ID, Model: tgt.Model, Backend: tgt.Backend}}
	}
	model, backend := candidates[0].Model, candidates[0].Backend

	// fedOf derives the usage-row attribution at record time: the backend
	// variable follows the member that actually served (see the walk), so
	// a group that fell over onto a peer:// member stamps the peer that
	// really answered. The hub's ledger is double-entry: EVERY hub row
	// whose resolved member lives on a synthetic peer:// backend carries a
	// mirrored served row crediting that backend's owner (same counts).
	// Transit never reaches this path — the hub pumps those frames outside
	// the pipeline and writes its own pair (meterTransit) — so the two
	// cannot double-write.
	fedOf := func() *fedAttrib { return h.fedAttribFor(backend, fs, user.Username) }

	// Drain gate: a draining backend refuses NEW sessions so the engine's
	// server can be shut down gracefully, but sessions that are currently
	// running (active within drainSessionWindow) may finish their
	// conversation. Memory first; usage_log covers a relay restart while
	// draining. An empty session id (not conversation-shaped) is a new
	// session by definition. Dashboard chat runs this on the
	// conversation-scoped drainID, not the stable affinity id (#137). The
	// tracker consults the RAW id (it normalizes itself, #226); the DB
	// fallback binds the normalized storage form, which is what the usage
	// rows carry.
	if backend.Draining && !h.Sessions.Recent(trackID) {
		old, dbErr := store.SessionRecent(r.Context(), h.DB, drainID, time.Now().Add(-drainSessionWindow))
		if dbErr != nil {
			log.Printf("relay: drain session lookup failed: %v", dbErr)
		}
		if !old {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusServiceUnavailable,
				fmt.Sprintf("backend %q is draining: no new sessions; existing sessions may continue", backend.Name))
			return
		}
	}
	h.Sessions.Mark(trackID)

	// Counted in-flight until the handler returns: the stream is fully
	// copied (or the body read) before this deferred Leave runs. The record
	// carries who/what/where so the admin live view can list active
	// connections; refused (drain) requests never enter it. Group requests
	// already entered above (before ranking, so siblings see this stream in
	// the load counts); the model path enters here, after the drain gate.
	if tgt.Kind != store.TargetGroup {
		streamID = h.Flight.Enter(streamFor(candidates[0]))
		defer h.Flight.Leave(streamID)
	}

	// Forward. Group requests may retry the NEXT ranked member, but only
	// pre-first-byte: Client.Do returns an error only when no response byte
	// arrived, so a retry can never duplicate spent tokens (plan Decision 5).
	// Request-build failures (an admin-edited BaseURL that no longer parses)
	// fan out the same way: one broken member must not abort the rest or
	// skip metering. A plain model has one candidate: today's single-shot
	// behavior.
	//
	// The admission gate (ticket #33) sits at the top of each attempt: the
	// slot is held for the WHOLE request (streams included) and released on
	// every exit path by the defer below — upstream error, client
	// disconnect, normal completion. Queued requests keep their shed slot
	// and their InFlight entry (so session-less ranking already counts
	// queued + running: the InFlight Enter above happened before the wait).
	// A full queue or an expired wait is a pre-first-byte rejection: the
	// walk moves to the next ranked candidate like a dial failure; when the
	// last candidate refuses, the answer is 429 + Retry-After.
	//
	// The WAIT BUDGET is shared across the whole walk, not per candidate:
	// the walk starts one MaxWait clock and each candidate gets what is
	// left (≤0 → admit-now-or-timeout). Without this a group of N gated
	// members could hold the connection N×MaxWait, and failover would only
	// begin after the first member had already consumed the full budget.
	var releaseSlot func()
	defer func() {
		if releaseSlot != nil {
			releaseSlot()
		}
	}()
	var resp *http.Response
	// Per-attempt dial failures, collected for the chat-only 502 enrichment
	// (#101, see upstreamerr.go); ordinary traffic ignores the list.
	var attempts []attemptFailure
	var admissionDeadline time.Time // zero = no gate; else the shared walk budget end
	if h.Admission != nil {
		admissionDeadline = time.Now().Add(h.Admission.MaxWait())
	}
	for i, cand := range candidates {
		if cerr := r.Context().Err(); cerr != nil {
			// Client is gone: stop the walk WITHOUT metering — no upstream
			// call completed and nothing was spent, so there is no cost to
			// record (mid-stream disconnects are the ones that earn a row).
			log.Printf("relay: client gone before upstream attempt: %v", cerr)
			return
		}
		if h.Admission != nil {
			budget := time.Until(admissionDeadline)
			if budget < 0 {
				budget = 0 // shared budget spent: admit-now-or-timeout for this candidate
			}
			rel, aerr := h.Admission.AcquireWait(r.Context(), admissionSpec(cand), user.ID, budget)
			if aerr != nil {
				if errors.Is(aerr, admission.ErrQueueFull) || errors.Is(aerr, admission.ErrQueueTimeout) {
					if i == len(candidates)-1 {
						w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(h.Admission.RetryAfter().Seconds()))))
						if errors.Is(aerr, admission.ErrQueueTimeout) {
							writeError(w, http.StatusTooManyRequests, "model is at capacity: queue wait expired, retry shortly")
						} else {
							writeError(w, http.StatusTooManyRequests, "model is at capacity: admission queue full, retry shortly")
						}
						return
					}
					continue
				}
				// Canceled while queued: the waiter removed itself in O(1),
				// consumed no slot and writes no metering row (same rule as
				// the walk-top guard).
				log.Printf("relay: client gone while queued: %v", aerr)
				return
			}
			releaseSlot = rel
		}
		// Upstream body + Content-Type. JSON endpoints: rewriteBody swaps
		// the model name (as always). Multipart (#120, Decision 1): the
		// ORIGINAL bytes with ONLY the model-field value spliced to the
		// candidate's upstream name — re-encoding would risk corrupting the
		// file bytes — and the client's original Content-Type rides verbatim
		// because the boundary lives there (the hardcoded application/json
		// below would kill the upload).
		var fwdBody []byte
		upCT := "application/json"
		if isMultipart {
			fwdBody = spliceMultipartModel(body, mpBoundary, upstreamFor(cand))
			upCT = reqCT
		} else {
			fwdBody = rewriteBody(body, upstreamFor(cand), endpoint, peek.Stream)
		}
		url := joinBackendURL(cand.Backend.BaseURL, r.URL.Path, r.URL.RawQuery)
		var derr error
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(fwdBody))
		if err != nil {
			derr = err // build failure fans out like a dial failure
		} else {
			req.Header.Set("Content-Type", upCT)
			if cand.Backend.APIKey != "" {
				if endpoint == EpMessages {
					req.Header.Set("x-api-key", cand.Backend.APIKey)
				} else {
					req.Header.Set("Authorization", "Bearer "+cand.Backend.APIKey)
				}
			}
			resp, derr = h.Client.Do(req)
		}
		if derr == nil {
			if cand.Model.ID != model.ID {
				// The request moved to another member: metering and the
				// live in-flight entry follow it (backend too — the
				// consumed stamp names the peer that actually answered).
				model = cand.Model
				backend = cand.Backend
				h.Flight.SetModel(streamID, model.ID, model.Name)
			}
			break
		}
		// Full error (dial targets, internals) goes to the server log only.
		log.Printf("relay: upstream %s failed: %v", url, derr)
		// The caller-facing answer gets at most the failure CLASS (#101);
		// the disclosure rules live in upstreamerr.go.
		fail := attemptFailure{backend: cand.Backend.Name, class: dialFailureClass(derr)}
		fail.overCap = errors.Is(derr, ErrBodyOverCap)
		var boc *BodyOverCapError
		if errors.As(derr, &boc) {
			fail.capBytes = boc.Cap
		}
		attempts = append(attempts, fail)
		if r.Context().Err() != nil {
			// The failure was the client hanging up: same rule as the
			// loop-top guard — no completed call, nothing spent, no row.
			log.Printf("relay: client gone, abandoning group walk")
			return
		}
		if i == len(candidates)-1 {
			// The walk never succeeded: attribute the row to the member
			// that actually failed last, not the first-ranked pick the
			// loop started from — model/backend are only reassigned in the
			// success branch, so on a group whose last attempt was a
			// different member the 502 row (and, via fedOf(), the peer
			// attribution) would name a backend that was never contacted
			// (#137).
			model, backend = cand.Model, cand.Backend
			// The 413 claims EVERY route refused on size — honest only if
			// every candidate was actually attempted. An admission-gate
			// skip (queue full/timeout on a non-last candidate, continue
			// above) never dialed and appended no attempt, and the skipped
			// backend might well serve this body after a short wait: the
			// honest answer then stays the existing 429/502 semantics
			// (round-4 O4).
			if len(attempts) == len(candidates) && allBodyOverCap(attempts) {
				// Every candidate refused the body at the federation cap:
				// that is a request-size problem, not an upstream outage —
				// answering the upstream-down 502 here would send the client
				// retrying forever against a deterministic refusal (#316).
				// The cap is a client-facing contract, so naming it keeps #31
				// discipline; the row records the honest status.
				// The SMALLEST carried cap is the only number every refusing
				// route still honors — name a bigger one and the client
				// shrinks under a limit another candidate refuses, turning
				// this honest 413 into a 502 on retry (round-4 O2; latent
				// while all wrap sites share fed.MaxBody, live the day #317
				// makes caps per-peer).
				var capBytes int64
				for _, a := range attempts {
					if a.capBytes > 0 && (capBytes == 0 || a.capBytes < capBytes) {
						capBytes = a.capBytes
					}
				}
				h.record(meter, start, user, key, r, endpoint, session, model, backend, peek.Model,
					pricing.Tokens{}, pricing.Costs{}, false, false, http.StatusRequestEntityTooLarge, "request body over cap", fedOf())
				writeError(w, http.StatusRequestEntityTooLarge, bodyOverCapMessage(capBytes))
				return
			}
			h.record(meter, start, user, key, r, endpoint, session, model, backend, peek.Model,
				pricing.Tokens{}, pricing.Costs{}, false, false, http.StatusBadGateway, "upstream request failed", fedOf())
			// Chat gets the per-attempt failure classes (#101); ordinary
			// traffic keeps the exact generic phrase (#31). The usage-row
			// status text stays the stable "upstream request failed" for
			// both: the row records the event, the response carries the
			// channel-appropriate detail.
			writeError(w, http.StatusBadGateway, upstreamUnavailableMessage(tgt, attempts, ci != nil))
			return
		}
		// This candidate's admission slot is not needed after all: hand it
		// back before waiting on the next member's queue.
		if releaseSlot != nil {
			releaseSlot()
			releaseSlot = nil
		}
	}
	defer resp.Body.Close()

	// Per-reply diagnostics for the dashboard chat page (#87): name the
	// backend that ACTUALLY served (the failover walk may have moved off the
	// first pick) and the catalog name it served under. They ride response
	// headers so the stream itself stays byte-identical to the upstream;
	// ordinary traffic carries no chat identity and gets no extra headers.
	//
	// Same discipline as the attribution echo below (#31): a group whose
	// membership is NOT exposed keeps its members' model and backend names
	// internal wiring — echoing them here would leak exactly what the echo
	// refuses to. For such groups both headers carry the GROUP name (what
	// the user already sees): the reply says "served by the pool", never
	// "served by member X on box Y". Plain models and expose_members pools
	// keep the real names. The visibility test is memberNamesVisible, shared
	// with the attribution echo and the chat 502 enrichment.
	if ci != nil {
		if !memberNamesVisible(tgt) {
			w.Header().Set("X-Relay-Backend", tgt.Group.Name)
			w.Header().Set("X-Relay-Model", tgt.Group.Name)
		} else {
			w.Header().Set("X-Relay-Backend", backend.Name)
			w.Header().Set("X-Relay-Model", model.Name)
		}
	}

	// Attribution echo (ticket #31): a request that went through an
	// expose_members pool answers with the relay name of the member that
	// ACTUALLY served (the walk may have moved off the hashed pick), so the
	// client can audit the reply against that member's price. Scoped to
	// expose_members groups on purpose: hidden-member pools keep the
	// historical pass-through (their members are not public names — echoing
	// them would churn every existing group's responses for no consumer).
	// The Kind clause scopes the echo to groups; memberNamesVisible is the
	// shared #31 visibility test (see the header echo above).
	attrModel := ""
	if tgt.Kind == store.TargetGroup && memberNamesVisible(tgt) {
		attrModel = model.Name
	}

	stream := strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream")
	ct := resp.Header.Get("Content-Type")

	var (
		tok       pricing.Tokens
		found     bool
		estimated bool
		status    = resp.StatusCode
		errMsg    string
	)

	if resp.StatusCode == http.StatusOK {
		if stream {
			// Headers must go out before the first chunk.
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.WriteHeader(status)
			acc := newSSEAccum(endpoint)
			status = h.copyStream(w, resp.Body, acc, r, attrModel)
			switch status {
			case http.StatusOK:
			case statusClientClosed:
				errMsg = "client disconnected mid-stream"
			default:
				errMsg = "upstream stream interrupted"
			}
			// Record whatever usage is known — partial streams still consumed
			// tokens (plan §7.7); costs stay at zero for non-200 rows.
			if tok, found = acc.result(); !found {
				if endpoint == EpImages || endpoint == EpImageEdits || endpoint == EpImageVariations {
					// #118 decision 3, stream side: image replies are plain
					// JSON, so an upstream that streams at an image request
					// is broken or hostile — it still gets the no-estimate
					// rule: 0 tokens, image count from the request n (the
					// data length of a stream is unknowable here). #121: the
					// multipart endpoints ride the same rule, with n read
					// from the form field.
					tok = pricing.Tokens{Images: ImageCount(endpoint, body, nil, mpBoundary)}
				} else if endpoint == EpSpeech || endpoint == EpTranscriptions || endpoint == EpTranslations {
					// #120, stream side (same discipline as #118 above): an
					// upstream that streams at an audio request is broken or
					// hostile — it still gets the per-endpoint rule, never
					// the SSE text stats (chars/4 over a TTS stream's base64
					// chunks would bill tokens the engine never spent).
					// Speech bills the request's input text; STT can know
					// nothing from a stream → 0.
					tok = audioFallbackTokens(endpoint, body, nil)
					estimated = true
				} else if endpoint == EpModerations {
					// #122, stream side (same discipline): a moderations
					// reply is a verdict JSON, never content — the SSE text
					// stats must not run over it. The input IS text: bill
					// chars/4 of the request's input field, completion 0.
					tok = EstimateTokens(moderationsInputChars(body), 0, 0)
					estimated = true
				} else {
					// #257: the prompt side counts the body's RUNES, the unit
					// EstimateTokens' contract and every text helper here use —
					// len(body) is bytes and inflated multibyte payloads.
					tok = EstimateTokens(requestBodyChars(body), acc.textChars, acc.textWords)
					estimated = true
				}
			} else if endpoint == EpMessages && !acc.anthInF && tok.Prompt == 0 {
				// Delta-only Anthropic capture (#55): message_start was
				// missed, so the upstream never reported the input side.
				// The partial row is honest for the fed hub (a real
				// completion count beats no usage), but the relay knows
				// the prompt size: estimate the input half instead of
				// billing the entire input side at zero.
				// #257: rune-counted body, the estimate's unit contract.
				tok.Prompt = EstimateTokens(requestBodyChars(body), 0, 0).Prompt
				estimated = true
			}
		} else {
			// Buffer the whole body before committing the status line: a
			// mid-body failure then surfaces as an error instead of a silent
			// 200 with a truncated JSON body.
			respBody, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
			switch {
			case rerr != nil:
				// Classify like the stream path (#137): req carries
				// r.Context(), so a client hang-up mid-reply surfaces
				// here as a context-cancelled read error — metering it
				// as a 500 inflates the server-error rate and writes a
				// misleading error string into usage_log. writeError to
				// a gone client is a no-op, so it stays on the true
				// server-error branch only.
				if r.Context().Err() != nil {
					status = statusClientClosed
					errMsg = "client disconnected before the reply completed"
				} else {
					status = http.StatusInternalServerError
					errMsg = "reading upstream response: " + rerr.Error()
					writeError(w, status, "upstream response failed")
				}
			case int64(len(respBody)) > maxBody:
				status = http.StatusBadGateway
				errMsg = "upstream response too large"
				writeError(w, status, "upstream response too large")
			default:
				// Metering reads the ORIGINAL upstream bytes; the
				// attribution rewrite decorates only what goes to the
				// client (ticket #31 review): a rewritten body must
				// never shift ExtractUsage or the text-stat estimate
				// (re-encoding changes byte counts and escaping).
				clientBody := respBody
				if attrModel != "" {
					clientBody = rewriteRespModel(respBody, attrModel)
				}
				if ct != "" {
					w.Header().Set("Content-Type", ct)
				}
				w.WriteHeader(status)
				_, _ = w.Write(clientBody)
				if tok, found = ExtractUsage(endpoint, respBody); !found {
					switch endpoint {
					case EpImages, EpImageEdits, EpImageVariations:
						// #118 decision 3: an image reply without a usage
						// block (DALL-E 3) is a real 0-token billable image
						// event — the chars/4 estimate would invent tokens
						// the engine never spent. The image line carries
						// the bill; estimated stays false. #121: the
						// multipart endpoints answer the same reply shape
						// and ride the same rule.
						tok = pricing.Tokens{}
					case EpSpeech, EpTranscriptions, EpTranslations:
						// #120 decisions 2-3: per-direction honesty. A
						// speech reply is BINARY audio — running the text
						// estimator over MP3 bytes would be a lie, so the
						// row bills the request's input text as prompt and
						// 0 completion. An STT reply bills its `text` field
						// as completion, prompt 0 (duration not measured).
						tok = audioFallbackTokens(endpoint, body, respBody)
						estimated = true
					case EpModerations:
						// #122: a moderations reply is the engine's VERDICT
						// JSON, not content — the text estimator must never
						// run over it (it would bill the client's own
						// flagged/censored categories as generated tokens).
						// The input IS text (like speech): prompt = chars/4
						// of the request's `input` field — string OR
						// string-array, ALL elements (billing only the first
						// would under-bill a batch, Decision 5) — completion
						// 0, estimated.
						tok = EstimateTokens(moderationsInputChars(body), 0, 0)
						estimated = true
					default:
						chars, words := completionTextStats(endpoint, respBody)
						// #257: rune-counted body — the unit contract of
						// EstimateTokens and of every text helper in this
						// package (len(body) is bytes).
						tok = EstimateTokens(requestBodyChars(body), chars, words)
						estimated = true
					}
				}
				if endpoint == EpImages || endpoint == EpImageEdits || endpoint == EpImageVariations {
					// Image count from the ORIGINAL upstream bytes (same
					// rule as ExtractUsage above): the reply's data length,
					// request n as fallback (#118 decision 2; #121 reads the
					// fallback from the multipart form field when the
					// request is one).
					tok.Images = ImageCount(endpoint, body, respBody, mpBoundary)
				}
			}
		}
	} else {
		// Pass the upstream error body through untouched; zero tokens billed.
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		// A refused 3xx (CheckRedirect → ErrUseLastResponse, see New()) is
		// only meaningful with its target: without Location the caller gets
		// a bodiless redirect that OpenAI SDKs surface as an opaque failure
		// instead of the "misconfigured base URL" it is. Location carries
		// no credential, so forwarding it does not reopen the exfiltration
		// concern that refused the redirect in the first place (#137).
		if loc := resp.Header.Get("Location"); loc != "" {
			w.Header().Set("Location", loc)
		}
		w.WriteHeader(status)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, maxBody))
		errMsg = fmt.Sprintf("upstream status %d", resp.StatusCode)
	}

	var costs pricing.Costs
	if status == http.StatusOK {
		// The served row of a tunneled group bills at the group's published
		// price (#145) — see servedBillingModel for the full rule.
		costs = pricing.Compute(servedBillingModel(h, model, tgt, fs), tok)
		pricing.ApplyMultiplier(&costs, user.PriceMultiplier)
	}
	h.record(meter, start, user, key, r, endpoint, session, model, backend, peek.Model,
		tok, costs, stream, estimated, status, errMsg, fedOf())
}

// memberNamesVisible is the single #31 visibility predicate: may the names of
// the members that actually served tgt be disclosed to this requester? A
// plain model has no hidden membership (its backend name rides every
// successful reply anyway), and an expose_members group's promise is exactly
// that its member names are public; a hidden-membership group keeps them
// internal wiring.
//
// All three disclosure decisions for one target route through this one test —
// they must agree, or one echo leaks what another hides:
//   - the X-Relay-Backend/Model chat echo in handle (proxy.go);
//   - the attribution echo in handle (proxy.go);
//   - upstreamUnavailableMessage (upstreamerr.go), the chat 502 enrichment.
//
// The Group != nil guard is defensive: ResolveTarget always sets Group for a
// TargetGroup, and handle already dereferences it on the group path.
func memberNamesVisible(tgt *store.Target) bool {
	return tgt.Kind != store.TargetGroup || (tgt.Group != nil && tgt.Group.ExposeMembers)
}

// keepaliveInterval is the maximum upstream silence tolerated in a stream
// before a keepalive comment is injected toward the client. Cloudflare (and
// other edge proxies) cut connections after ~100 s without packets; long
// prefills on big prompts easily exceed that before the first token. SSE
// comment lines are ignored by every compliant parser.
var keepaliveInterval = 20 * time.Second

var keepaliveLine = []byte(": keepalive\n\n")

type streamLine struct {
	line []byte
	err  error
}

// copyStream relays SSE bytes line-by-line, flushing every chunk, while the
// accumulator scans data payloads. Lines are capped at 16 MiB (a longer
// "line" is a broken or hostile upstream). During upstream silence a keepalive
// comment is written so edge proxies keep the connection. Returns 499 on
// client hang-up, 500 if the upstream stream broke, 200 on clean EOF.
//
// attrModel (ticket #31) is the attribution echo name: when non-empty, every
// `data:` payload's model field is rewritten to it before the line goes to
// the client (expose_members pools answer as the member that served). Empty
// keeps the stream byte-identical to the upstream — the historical path.
//
// Every non-200 exit logs a diagnostic line. The relay cannot tell WHO hung
// up — an app, a Cloudflare tunnel and an nginx proxy all look identical from
// here — so the log records what the relay did see: time to the upstream's
// first line, how much was forwarded, keepalives sent, and the context error.
// Cross-reference that with the proxy access logs to find the hop that quit.
func (h *Handler) copyStream(w http.ResponseWriter, body io.Reader, acc *sseAccum, r *http.Request, attrModel string) (status int) {
	fl, _ := w.(http.Flusher)
	lines := make(chan streamLine, 1)
	done := make(chan struct{})
	defer close(done)
	start := time.Now()
	var (
		firstLine          time.Duration // when the upstream's first line arrived
		gotFirst           bool
		fwdLines, fwdBytes int
		keeps              int
	)
	defer func() {
		if status == http.StatusOK {
			return
		}
		first := "never"
		if gotFirst {
			first = firstLine.Round(time.Millisecond).String()
		}
		log.Printf("relay: stream %d after %v (client %s): upstream first line %s, forwarded %d lines/%d B, %d keepalives, ctx=%v",
			status, time.Since(start).Round(time.Millisecond), h.clientIP(r), first,
			fwdLines, fwdBytes, keeps, r.Context().Err())
	}()
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(body)
		sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
		for sc.Scan() {
			// Copy out of the scanner buffer: the next Scan() may shift or
			// refill it while the main loop is still writing this line.
			b := sc.Bytes()
			line := make([]byte, len(b)+1)
			copy(line, b)
			line[len(b)] = '\n'
			select {
			case lines <- streamLine{line: line}:
			case <-done:
				return
			}
		}
		if err := sc.Err(); err != nil {
			select {
			case lines <- streamLine{err: err}:
			case <-done:
			}
		}
	}()
	tk := time.NewTicker(keepaliveInterval)
	defer tk.Stop()
	for {
		select {
		case sl, ok := <-lines:
			if !ok {
				return http.StatusOK
			}
			if sl.err != nil {
				switch {
				case errors.Is(sl.err, context.Canceled) || errors.Is(r.Context().Err(), context.Canceled):
					return statusClientClosed
				default:
					return http.StatusInternalServerError
				}
			}
			if !gotFirst {
				gotFirst = true
				firstLine = time.Since(start)
			}
			if trimmed := bytes.TrimSpace(sl.line); bytes.HasPrefix(trimmed, []byte("data:")) {
				// The accumulator feeds on the ORIGINAL payload (ticket
				// #31 review): usage extraction and text stats must see
				// the upstream bytes; the attribution rewrite only
				// decorates the line that goes to the client.
				acc.feed(bytes.TrimSpace(trimmed[5:]))
				if attrModel != "" {
					sl.line = rewriteSSEModel(sl.line, attrModel)
				}
			}
			if _, werr := w.Write(sl.line); werr != nil {
				return statusClientClosed
			}
			fwdLines++
			fwdBytes += len(sl.line)
			if fl != nil {
				fl.Flush()
			}
			tk.Reset(keepaliveInterval)
		case <-tk.C:
			if _, werr := w.Write(keepaliveLine); werr != nil {
				return statusClientClosed
			}
			keeps++
			if fl != nil {
				fl.Flush()
			}
		case <-r.Context().Done():
			return statusClientClosed
		}
	}
}

// fedAttribFor computes one usage row's federation attribution for the
// member that actually served (backend follows the retry walk; fs is the
// injected tunnel identity or nil for local traffic; consumer names the
// local user for the hub-side mirror of a hub-direct request). nil = plain
// local traffic (fed columns stay at their empty defaults).
func (h *Handler) fedAttribFor(backend *store.Backend, fs *FedServe, consumer string) *fedAttrib {
	ref, syn := store.ParseSynthetic(backend.BaseURL)
	kind, hostPeer := ref.Kind, ref.PeerID
	syn = syn && kind == store.FedSchemePeer
	// linkRow: a peering-link backend (hub-side peer://p<link>, spoke-side
	// relayed peer://c<conn>.p<link>). Its identity is the LINK, not a peer:
	// ref.PeerID is 0 for these rows (the link id lives in ref.LinkID, a
	// DISJOINT id space), so no peer-id stamp and no peer-owner mirror may
	// key on hostPeer for them — that would write a dangling fed_peer_id=0
	// and chase a mirror crediting peer 0's nonexistent owner.
	linkRow := syn && ref.LinkID != 0
	if fs != nil {
		if fs.FedDirection == "" {
			return nil
		}
		// Server-owned free rule (ticket #47): a hub serving its OWN
		// server-owned model (backend with no fairness owner) to a peer
		// answers from the family's shared capacity — nobody pays, so the
		// ledger stays silent on the consume side: no consumed stamp (the
		// row lands plain, invisible to every ledger pass: pass 3 needs an
		// owner, pass 4 a synthetic backend), and no credit accrues either.
		// The usage row itself still records the nominal cost as info.
		// User-owned hub backends keep the consumed stamp (as today), and
		// spoke-hosted members (syn) keep theirs + the peer-owner mirror.
		//
		// The rule is a FAMILY rule (#47): it must NOT apply to peering
		// (fs.LinkID > 0) — a partner org is not family. The partner's
		// consumption always lands on its virtual account, owned backends
		// and server-owned ones alike, so the org cap sees every byte.
		if fs.FedDirection == FedConsumed && !syn && backend.OwnerUserID == nil && fs.LinkID == 0 {
			return nil
		}
		a := &fedAttrib{direction: fs.FedDirection, user: fs.FedUser, connID: fs.FedConnID, linkID: fs.LinkID}
		if fs.FedDirection == FedConsumed && syn && !linkRow {
			// Uniform convention: a consumed row names the peer whose
			// hardware SERVED (the resolved member's host); hub
			// hardware has no peer row, so a spoke→hub-local serve
			// leaves fed_peer_id NULL — the spender is already the
			// row's user. A partner-hub serve (linkRow) leaves it NULL
			// too: the partner has no peers row here — the link is the
			// identity, and the partner's side of the pair is its own
			// served row on its own box (the meterTransitLink
			// convention, applied to the served-in-place shape).
			p := hostPeer
			a.peerID = &p
			a.mirror = &fedMirror{hostPeer: hostPeer, originPeer: fs.OriginPeer}
		}
		return a
	}
	if h.Fed != nil && h.Fed.IsHub() && syn {
		// Peering link rows (peer://p<link>, #46) stay PLAIN: this box's
		// own user consuming the PARTNER's capacity is the credit side of
		// the org cap (FedPeerRedCheck's served fold reads these unstamped
		// rows), not a spoke-style consumed flow — there is no local peer
		// row to mirror and the spend belongs to no local account.
		if linkRow {
			return nil
		}
		p := hostPeer
		return &fedAttrib{direction: FedConsumed, peerID: &p,
			mirror: &fedMirror{hostPeer: hostPeer, consumer: consumer}}
	}
	return nil
}

// fedAttrib is one usage row's federation attribution (nil = plain local
// traffic, fed columns stay at their empty defaults).
type fedAttrib struct {
	direction string // proxy.FedServed | proxy.FedConsumed
	user      string // hub-stamped hub-side consumer name (served rows)
	peerID    *int64 // counterparty peer (nil = none)
	// connID (ticket #24) is the spoke's hub-connection a spoke-side served
	// row belongs to (0 = none: a hub row). Stamped as usage_log.fed_conn_id
	// so the fairness ledger buckets spoke traffic per federation.
	connID int64
	// linkID (ticket #46) is the peering link a hub-side served row
	// belongs to, stamped as usage_log.fed_link_id: the org-level red
	// limit and the Peer-account ledger fold key on it.
	linkID int64
	// mirror is the hub's double-entry counterpart of a consumed row: a
	// served row crediting the hosting peer's owner with the same counts
	// (nil = no mirror: local members, spoke-side rows).
	mirror *fedMirror
}

// fedMirror names one mirrored served row: hostPeer's owner is credited
// with serving; originPeer is the requesting peer (0 = a hub-direct user,
// whose own name rides in consumer).
type fedMirror struct {
	hostPeer   int64
	originPeer int64
	consumer   string
}

// fedMirrorRow builds the mirrored served row from the primary (consumed)
// event: same counts, model row and endpoint, credited to the hosting
// peer's owner under the synthetic federation key. nil (with a log line)
// when the identities cannot be resolved — a peer deleted mid-flight; the
// primary row still stands.
func (h *Handler) fedMirrorRow(m *fedMirror, ev *store.UsageEvent) *store.UsageEvent {
	host, err := store.FedPeerOwner(h.DB, m.hostPeer)
	if err != nil {
		log.Printf("relay: fed mirror host peer %d: %v", m.hostPeer, err)
		return nil
	}
	// fed_user carries the consumer side: the origin peer's owner name for
	// a spoke-originated request, the hub user's own name for a direct one.
	name := m.consumer
	if m.originPeer != 0 {
		o, err := store.FedPeerOwner(h.DB, m.originPeer)
		if err != nil {
			log.Printf("relay: fed mirror origin peer %d: %v", m.originPeer, err)
			return nil
		}
		name = o.Username
	}
	mir := *ev
	mir.UserID = host.ID
	mir.KeyID = 0 // synthetic federation key (usage_log.api_key_id has no FK)
	// Belt and braces: the mirror has no local key of its own, so it carries no
	// key name. Handler.record already refuses to snapshot a name for the
	// synthetic key (k.ID != 0), but this row is built by copying the primary
	// event — an inherited consumer key name would mislabel the host's credit row
	// and leak another account's key name onto its ledger (#152).
	mir.KeyName = ""
	mir.FedDirection = FedServed
	mir.FedUser = name
	p := m.hostPeer
	mir.FedPeerID = &p // uniform: a served row names the HOST it credits
	// #165: this is the CREDIT leg — the primary consumed row above is already
	// on this box and carries the busy window, so the mirror must not add a
	// second one. Everything the busy math reads (ts, model_id, latency_ms)
	// stays byte-identical to the primary on purpose: the ledger's
	// reconciliation depends on the copy (#146), so the pairing is stamped
	// rather than smuggled in as a divergence of a shared field.
	mir.FedCredit = true
	// #173: the credit leg names a PEER's capacity, so it carries no local
	// serving owner even if the primary row's stamp is set — the ledger reads
	// fed_peer_id here, and a stamp on a peer-credited row would be a second,
	// contradictory credit for the same request.
	mir.ServedOwner = nil
	return &mir
}

func (h *Handler) record(record bool, start time.Time, u *store.User, k *store.APIKey, r *http.Request,
	endpoint, session string, m *store.Model, served *store.Backend, requested string,
	tok pricing.Tokens, costs pricing.Costs, stream, estimated bool, status int, errMsg string, fed *fedAttrib) {
	if !record {
		return
	}
	ev := &store.UsageEvent{
		TS:        time.Now().UTC().Format(time.RFC3339),
		UserID:    u.ID,
		KeyID:     k.ID,
		ClientIP:  h.clientIP(r),
		SessionID: session,
		Endpoint:  endpoint,
		ModelID:   m.ID,
		// #169: stamp the resolved model's identity so the usage row
		// re-attributes to it after a row death (the fairness passes'
		// COALESCE(mi.model_id, u.model_id) join). "" on a pre-#169 row
		// or a model with no identity — stores NULL, falls back to
		// model_id, exactly today's behaviour.
		ModelUID: m.ModelUID,
		// #173: stamp the fairness owner of the backend that ACTUALLY served
		// (the resolved candidate, so a group row credits the member's owner,
		// not the pool's nominal one). The ledger's served side is otherwise
		// derived by joining models→backends, and usage_log.model_id has no
		// FK: hard-delete the model row and the served leg vanishes while the
		// consumed leg keeps charging, driving the account's Net negative for
		// traffic that credits nobody. The join still wins at read time
		// (COALESCE(b.owner_user_id, this)), so a row whose model row lives
		// is attributed exactly as before.
		ServedOwner:   store.ServedOwnerOf(served),
		ModelRequ:     requested,
		ModelUpstream: m.UpstreamModel,
		Prompt:        tok.Prompt,
		Completion:    tok.Completion,
		Cached:        tok.Cached,
		CacheWrite:    tok.CacheWrite,
		// Images rides the normalized token struct (pricing.Tokens.Images):
		// the recording path set it from the reply's data length (request n
		// as fallback), and pricing.Compute billed costs.Images from it.
		Images:     tok.Images,
		CostIn:     costs.In,
		CostOut:    costs.Out,
		CostCache:  costs.Cache,
		CostWrite:  costs.Write,
		CostImages: costs.Images,
		CostTotal:  costs.Total,
		Streamed:   stream,
		Estimated:  estimated,
		Status:     status,
		LatencyMS:  time.Since(start).Milliseconds(),
		Error:      errMsg,
	}
	if fed != nil {
		ev.FedDirection = fed.direction
		ev.FedUser = fed.user
		ev.FedPeerID = fed.peerID
		if fed.connID != 0 {
			c := fed.connID
			ev.FedConnID = &c
		}
		if fed.linkID != 0 {
			l := fed.linkID
			ev.FedLinkID = &l
		}
	}
	// The name snapshot is for a REAL key row only (#152). Federation traffic
	// authenticates as the synthetic key (store.APIKey{ID: 0, Name:
	// "federation"}, internal/fed/serve.go), and a name on an api_key_id 0 row
	// would beat the federation marker in every reader: the admin by-key bucket
	// would lose its " · <peer>" suffix, the History badge would degrade to plain
	// text, and the CSV would gain a key name that never existed. Empty means "no
	// name", which is what migration 0041 and the docs promise for those rows.
	if k.ID != 0 {
		ev.KeyName = k.Name
	}
	// Console mirror of every error row: the usage table shows these, but a
	// `docker logs` tail should catch them too — with the fields that tell a
	// client hang-up from an upstream break at a glance (a 499 with out>0
	// died mid-generation; out=0 with a big prompt died during prefill).
	if status >= 400 {
		log.Printf("relay: %d %s model=%s user=%s key=%q ip=%s %dms stream=%v in=%d cached=%d out=%d est=%v err=%q",
			status, endpoint, requested, u.Username, k.Name, ev.ClientIP, ev.LatencyMS,
			stream, tok.Prompt, tok.Cached, tok.Completion, estimated, errMsg)
	}
	if fed != nil && fed.mirror != nil {
		// The hub's double-entry counterpart, submitted as ONE pair so the
		// recorder writes both legs in a single transaction (#167): a partial
		// pair — a stamped credit leg with no primary, or a primary whose
		// credit was dropped by a full buffer — can no longer reach the
		// ledger. The primary row still stands alone when the mirror's
		// identities cannot be resolved.
		if mir := h.fedMirrorRow(fed.mirror, ev); mir != nil {
			h.Rec.SubmitPair(ev, mir)
			return
		}
	}
	h.Rec.Submit(ev)
}

// ErrNoKey signals "no credentials supplied" (as opposed to a bad key or a
// lookup failure) so callers can answer it without string matching.
var ErrNoKey = errors.New("no API key supplied")

// authKey resolves the relay API key from Authorization: Bearer sk-... or,
// for Anthropic-dialect clients, x-api-key. A returned error distinguishes
// the caller's problem (ErrNoKey, store.ErrNotFound for unknown/revoked/
// disabled) from ours (raw DB error) — see authError.
func (h *Handler) authKey(r *http.Request) (*store.APIKey, *store.User, error) {
	key := ""
	if authz := r.Header.Get("Authorization"); strings.HasPrefix(authz, "Bearer ") {
		key = strings.TrimPrefix(authz, "Bearer ")
	} else if xk := r.Header.Get("x-api-key"); xk != "" {
		key = xk
	}
	if key == "" {
		return nil, nil, ErrNoKey
	}
	return store.KeyByHash(h.DB, auth.HashKey(key))
}

// authError answers a failed key authentication. A missing or unknown key is
// the caller's problem (401, fixed phrase — never leak which half failed);
// a lookup failure is ours: 500, logged, because answering 401 for a DB
// error sends the operator chasing a nonexistent key problem while the real
// one (SQLITE_BUSY, corrupt schema, closed DB) stays hidden.
func authError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNoKey) || errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "invalid API key")
		return
	}
	log.Printf("relay: API key lookup failed: %v", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func (h *Handler) clientIP(r *http.Request) string {
	if h.TrustProxyHeaders {
		// Values, not Get: our own ReverseProxy appends via Add, which
		// creates a SEPARATE header line — Get returns only the first, so
		// a client-supplied XFF line would win and the metered IP would be
		// attacker-chosen. One rule with ratelimit.SourceIP, one helper:
		// the last line's rightmost entry, empty/junk entries falling back
		// to the socket address so no header can collapse every such
		// client onto one "" ClientIP in the metering rows.
		if ip := ratelimit.RightmostXFF(r.Header.Values("X-Forwarded-For")); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// rewriteBody swaps the model name for the upstream id and, for streaming
// chat requests, asks the upstream to include usage in the final chunk.
func rewriteBody(body []byte, upstreamModel, endpoint string, stream bool) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		// non-JSON or JSON null body: nothing to rewrite
		return body
	}
	mu, err := json.Marshal(upstreamModel)
	if err != nil {
		return body
	}
	m["model"] = mu
	if endpoint == EpChat && stream {
		m["stream_options"] = forceIncludeUsage(m["stream_options"])
	}
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// forceIncludeUsage merges include_usage:true into the client's
// stream_options (overriding an explicit false — usage capture is mandatory).
func forceIncludeUsage(raw json.RawMessage) json.RawMessage {
	opts := map[string]json.RawMessage{}
	if len(raw) > 0 {
		// "null" unmarshals to a nil map — reset it before writing.
		if err := json.Unmarshal(raw, &opts); err != nil || opts == nil {
			opts = map[string]json.RawMessage{}
		}
	}
	opts["include_usage"] = json.RawMessage("true")
	if out, err := json.Marshal(opts); err == nil {
		return out
	}
	return json.RawMessage(`{"include_usage":true}`)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	// OpenAI-style error type, chosen by status so clients can branch on it.
	typ := "invalid_request_error"
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		typ = "authentication_error"
	case http.StatusNotFound:
		typ = "not_found_error"
	case http.StatusRequestEntityTooLarge:
		typ = "request_too_large"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
	case http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		typ = "api_error"
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"message": msg, "type": typ},
	})
}
