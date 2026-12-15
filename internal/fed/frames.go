// Federation wire protocol (plan 2026-11-22-relay-federation, tasks 2–3):
// JSON text frames over one WebSocket per peer. Every frame is an object
// {"t": <type>, "id"?: <request-id>, ...payload}. Task 2 shipped
// hello/hello_ack/ping/pong; task 3 added the catalog/status/cancel handlers
// and the req/res/res_body/res_end tunnel.
//
// Binary payloads (HTTP body chunks) ride as JSON strings: Go's
// encoding/json encodes []byte as base64 automatically, so ResBody.Data
// and Req.Body are base64 on the wire. Base64 costs ~33% over raw bytes,
// which is acceptable for LAN hops and keeps the codec single-frame-type
// (text only: one code path for logging, size limits and deadlines).
package fed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// Protocol is the wire protocol version negotiated in hello/hello_ack.
// Bump only on incompatible frame changes; a mismatched peer is refused
// (close 1002 "proto mismatch"), never silently served.
const Protocol = 1

// Frame type tags (the "t" field).
const (
	THello    = "hello"
	THelloAck = "hello_ack"
	TCatalog  = "catalog"
	TStatus   = "status"
	TReq      = "req"
	TRes      = "res"
	TResBody  = "res_body"
	TResEnd   = "res_end"
	TCancel   = "cancel"
	TPing     = "ping"
	TPong     = "pong"
	// TNotices (ticket #51): the hub's full active notice set, pushed to
	// every spoke on channel-up and on any create/delete/expiry. PUSH-ONLY
	// hub→spoke: there is no pull, because the set-sync push already
	// converges on every event and on reconnect — a scheduled pull would
	// re-deliver a set that cannot have drifted in between.
	TNotices = "notices"
	// TPeerHello / TPeerHelloAck (ticket #46): the hub↔hub peering
	// handshake — a NEW frame pair rather than new hello/hello_ack fields,
	// so old spokes/hubs are untouched by the wire change (they never see
	// these types: they only travel on the /federation/v1/peer-connect
	// endpoint, which an old relay does not even mount, and a newer peer
	// sending them anywhere else is ignored as forward-compat noise).
	// Each side proves possession of its link token here — the token
	// itself never appears on the wire (see peeringproof.go).
	TPeerHello    = "peer_hello"
	TPeerHelloAck = "peer_hello_ack"
)

// MaxBody caps the raw bytes of one tunneled body frame: a request body
// (Req) or one response chunk (ResBody). The wire form is base64 (~4/3 of
// raw), so base64(MaxBody) lands just under 43 MiB (≈42.7 MiB); ReadLimit
// (see conn.go) is DERIVED from this constant and leaves room on top for
// the JSON envelope and a full head of forwarded headers — a peer that
// honors MaxBody can never produce a frame the read pump refuses. The cap
// is sized for real agent traffic: a session with screenshots serializes
// well past the old 3 MiB value, and a deterministic per-retry refusal
// served as a bogus "upstream down" is worse than the bytes are expensive
// (#316).
const MaxBody = 32<<20 - 4<<10

// Frame is a decoded protocol frame. Every type carries its tag so a
// re-encoded frame keeps its identity.
type Frame interface {
	FrameType() string
}

// Headers ride as ordered key/value pairs (not a JSON object) so repeated
// headers survive the tunnel intact (task 3).
type Headers [][2]string

// Hello is the first frame a spoke sends after the upgrade; it names the
// instance and negotiates the protocol version.
type Hello struct {
	T       string `json:"t"`
	Proto   int    `json:"proto"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

// HelloAck is the hub's reply: its own identity plus the (agreed) proto.
// FedName (ticket #23) is the hub's human-readable federation name
// (store.FedName, set only while role=hub) so spokes can label their
// fairness view. It is an optional addition: an old spoke ignores the
// unknown field, and an old hub simply never sends it. Absence and empty
// mean the same thing — the hub has no name — so the spoke falls back to
// its plain "Federation" label either way.
type HelloAck struct {
	T       string `json:"t"`
	Proto   int    `json:"proto"`
	Name    string `json:"name"`
	Version string `json:"version"`
	// FedName is omitted when the hub has no name set (and by every hub
	// predating ticket #23); the spoke persists it verbatim, so an empty
	// ack name clears a previously stored one.
	FedName string `json:"fed_name,omitempty"`
	// PeerOwner (ticket #151) is the hub-side USERNAME this spoke's fed- token
	// maps to — the account the hub meters this connection's traffic against
	// (peers.owner_user_id). The spoke cannot derive it: the hub stamps a
	// served row's fed_user with the CONSUMER's hub-side name, and the spoke
	// has no idea which hub account its own token belongs to. Having it lets
	// the spoke see self-use (owner consumes their own spoke hardware through
	// the hub) and leave those rows out of its fairness ledger, the way the
	// hub already drops self-use on its own side.
	//
	// Additive and optional, the #23/#113 pattern: an old spoke ignores the
	// unknown field and behaves exactly as today, and an old hub never sends
	// it so a new spoke stores nothing and behaves exactly as today. No
	// version pairing is forced in either direction. Absence and empty mean
	// the same thing — the spoke stores NULL and the self-use comparison can
	// never match.
	PeerOwner string `json:"peer_owner,omitempty"`
}

// CatalogModel is one advertised model: everything the receiving side needs
// to materialize it as an ordinary model row (pricing, context, bench,
// concurrency meta). Names are the advertising relay's local names; ids
// never cross the wire.
type CatalogModel struct {
	Name             string  `json:"name"`
	UpstreamModel    string  `json:"upstream_model"`
	PriceIn          int64   `json:"price_in"`
	PriceOut         int64   `json:"price_out"`
	PriceCacheRead   int64   `json:"price_cache_read"`
	PriceCacheWrite  int64   `json:"price_cache_write"`
	ContextLength    int64   `json:"context_length"`
	BenchTokPerS     float64 `json:"bench_tok_per_s,omitempty"`
	ConcurrencyLimit int64   `json:"concurrency_limit,omitempty"`
	BusyThresholdPct int64   `json:"busy_threshold_pct,omitempty"`
	// Output-token limits (#37) ride the catalog like the other numeric
	// meta: the receiver materializes the provider engine's output
	// ceiling/default onto the borrowed row, so clients behind the receiver
	// size max_tokens against the same numbers as at the provider. Optional
	// and backward-compatible: an old receiver ignores the unknown fields
	// and the row keeps its defaults (0 = unset = today's behaviour).
	MaxTokensCap     int64 `json:"max_tokens_cap,omitempty"`
	MaxTokensDefault int64 `json:"max_tokens_default,omitempty"`
	// Owner is the provider username behind this model (ticket #24): the
	// hub-side backend owner for the hub's own hardware, or the peer
	// registration owner for a spoke's hardware. The spoke builds the
	// namespaced name <hub-slug>/<owner>/<model> from it. It is an optional,
	// backward-compatible addition: an old spoke ignores the unknown field,
	// and an ownerless model (backend owner NULL) simply sends nothing, so
	// the spoke falls back to the two-segment <hub-slug>/<model> name.
	Owner string `json:"owner,omitempty"`
	// GlobalName is the hub's canonical federation name for a spoke-origin
	// row (hub-side global naming): <hub-slug>/<owner>/<model>, uniquified
	// at the hub (-2, -3 …) so two spokes owned by the same user sharing one
	// model name, or a spoke share colliding with a hub-local row's built
	// name, still get distinct names. A receiving spoke uses it VERBATIM as
	// the materialized key — no local construction, no parsing — which is
	// what makes the string identical on the hub and on every spoke. Only
	// the hub sets it, and only on relayed spoke-origin frames; the hub's
	// own frame and spoke uploads never carry it. Optional and
	// backward-compatible: an old spoke ignores it, and a spoke receiving it
	// from an old hub (absent) falls back to local construction from Owner.
	GlobalName string `json:"global_name,omitempty"`
	// Fast-pass admission meta (ticket #33) travels with the catalog like
	// the other meta: a receiving relay gates the borrowed row at the
	// provider's own limits. The allowlist side (fastpass_user_ids) NEVER
	// crosses — user ids never cross the wire (same rule as the sharing
	// allowlist), and the fast-pass only ever favours LOCAL priority users:
	// a materialized row's synthetic backend has no local owner, so an
	// allowlist-mode row degrades to plain gated service on the receiving
	// side, which is exactly the intended semantics. Optional and
	// backward-compatible: an old receiver ignores the unknown fields and
	// the row keeps its defaults (mode off = today's behaviour).
	FastpassMode     string `json:"fastpass_mode,omitempty"`
	FastpassSchedule string `json:"fastpass_schedule,omitempty"`
	FastpassLimit    int64  `json:"fastpass_limit,omitempty"`
	FastpassSlots    int64  `json:"fastpass_slots,omitempty"`
	// ServerOwned (ticket #47) marks a model the advertising relay itself
	// owns — its backend has no fairness owner. Such a model is free within
	// the provider's own federation family: a spoke receiving it on a hub
	// frame zeroes its local fairness charge for the row (and the hub skips
	// the consume stamp on peer traffic for its own server-owned models).
	// Optional and backward-compatible: an old receiver ignores the unknown
	// field and keeps today's billing, and a frame from an old sender never
	// sets it — absent = not server-owned, unchanged behaviour.
	//
	// Rollout caveat (mixed-version window): the two halves gate
	// differently. The spoke-side exemption is SENDER-gated — an old hub
	// never sets the flag, so an upgraded spoke keeps billing exactly as
	// before. The hub-side skip is UNCONDITIONAL: it keys on the local
	// backend's owner, not on the peer's version. So a hub upgraded AHEAD
	// of its spokes stops consumed-stamping its server-owned models while
	// old spokes still charge their own users for them (they ignore the
	// flag) — the pre-#47 status quo persists there, nobody is worse off
	// than today, and the asymmetry self-heals when the spoke upgrades and
	// the rows roll out of the window. Honest rollout order: UPGRADE SPOKES
	// BEFORE HUBS for the free rule to take effect. (A peer-version gate on
	// the hub-side skip was considered and rejected: version reporting is
	// best-effort — dev builds and pre-handshake peers read "unknown" — and
	// the state it would protect is "old billing persists", not corruption;
	// the complexity is not bought for that.)
	ServerOwned bool `json:"server_owned,omitempty"`
	// Online is the PROVIDER's own health verdict for the backend behind
	// this model (ticket #113): the provider stamps it from its health
	// cache when the frame is built, and a health transition re-pushes the
	// catalog so the flag stays honest. A receiving relay persists it on
	// the borrowed row (models.fed_provider_online), and the row's
	// effective online is "channel alive AND provider says online" —
	// without this a borrowed row shows online while the provider's engine
	// is down (the terom case: 502s behind a live tunnel). Pointer +
	// omitempty so explicit false survives the wire, and ABSENT means
	// "assume online": an old sender (pre-#113) never sets it and its rows
	// keep today's behaviour — old receivers ignore unknown fields, so
	// this is patch-compatible with no version pairing. Honest caveat: the
	// stamp is probe-granularity (at most one probe per backend per
	// minute), so a just-died engine can stay flagged online briefly.
	Online *bool `json:"online,omitempty"`
	// InputModalities / OutputModalities (ticket #147) are the provider's
	// declared capability pair — what its engine accepts as input and emits
	// as output, over the closed enum text|image|video|audio. A receiving
	// relay persists them on the borrowed row (models.input_modalities /
	// output_modalities), and its proxy input gate enforces them: without the
	// fields every borrowed row read ["text"] and the relay answered
	// `400 unsupported_modality` for image traffic the provider would happily
	// serve, with no local repair (re-detect is refused for synthetic
	// backends and the borrowed-row PATCH cannot write modalities). Optional
	// and backward-compatible: an old receiver ignores the unknown fields and
	// the row keeps its 'text' column default, and a frame from an old sender
	// never sets them — absent = text = today's behaviour, so no hub↔spoke
	// version pairing is forced. A group's merged entry (ticket #30) carries
	// the UNION over its shareable members, the same union the spoke's own
	// catalog and gate show for that name.
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
	// ModelUID is the origin's stable identity for this model (#169): a
	// UUID v4 minted once at the advertising box and carried on every frame
	// about the model, so a receiver can tell "the same model
	// re-advertised" from "a different model that happens to share a name"
	// even when the canonical name changed (a slug/owner/uniquify rename),
	// and usage rows written before a row death re-attribute to the model
	// after it comes back. The hub's relay passes it through VERBATIM — it
	// is the origin's identity, not the hub's (unlike Owner, which the hub
	// restamps and the spoke clears). Optional and backward-compatible: an
	// old receiver ignores the unknown field, and a frame from an old
	// sender never sets it — absent = fall back to name/alias/legacy
	// matching = today's behaviour, byte for byte. No hub<->spoke version
	// pairing is forced. Per-origin on purpose: two peers advertising the
	// same logical model carry DIFFERENT UUIDs.
	ModelUID string `json:"model_uid,omitempty"`
}

// CatalogGroupMember is one group member by MODEL NAME (ids are local to
// the advertising relay): the receiving side maps names to its own rows,
// which is what makes local-first resolution fall out. Owner (ticket #24) is
// the member's provider username, the same value CatalogModel carries, so a
// spoke can map the member to its namespaced row (<slug>/<owner>/<model>).
// Optional and backward-compatible: an old spoke ignores it and maps by the
// plain name; an ownerless member sends nothing.
//
// Neither this nor CatalogGroup carries a modality pair (#147) — deliberately:
// a group's modalities are a read-time fold over its members on every box
// (store.UnionModalities), and since #147 every member row crosses the wire
// with its own pair, so the receiver derives the same union from the rows it
// actually holds. A group-level declaration would be a second source of truth
// that can disagree with the members it names (and a spoke's group never
// arrives as a group frame at all — ticket #30 folds it into one model entry,
// which does carry the union).
type CatalogGroupMember struct {
	ModelName string  `json:"model_name"`
	Weight    float64 `json:"weight"`
	Owner     string  `json:"owner,omitempty"`
}

// CatalogGroup is one federated group: a public name over several members,
// materialized on the spoke as an ordinary (federated-marked) group.
type CatalogGroup struct {
	Name    string               `json:"name"`
	Members []CatalogGroupMember `json:"members"`
}

// Catalog advertises the sender's shared model list. Origin labels whose
// catalog the entries are: 0 = the sender's own (a spoke always sends 0;
// the hub labels relayed spoke entries with the advertising peer's id so a
// spoke can hang them off per-peer synthetic backends).
//
// Models and Groups deliberately carry NO omitempty: JSON null means "this
// frame carries no data for that section" (a partial or malformed frame —
// the receiver must skip it, never prune), while [] is a legitimate
// "shares nothing" and does prune. An omitted field would decode to nil
// and be indistinguishable from no-data, letting one failed list query
// wipe every materialized row on the peer.
type Catalog struct {
	T      string         `json:"t"`
	Origin int64          `json:"origin,omitempty"`
	Models []CatalogModel `json:"models"`
	Groups []CatalogGroup `json:"groups"`
}

// Status propagates one peer's liveness through the hub (task 3): the hub
// broadcasts it when a peer connects or its channel dies, and a spoke maps
// it onto the peer's synthetic backend (offline → disabled backend, rows
// kept so model ids survive the reconnect).
type Status struct {
	T      string `json:"t"`
	PeerID int64  `json:"peer_id"`
	Online bool   `json:"online"`
}

// Req is a tunneled HTTP request, keyed by its request id. TargetPeer 0
// means "serve here"; a non-zero id means "forward to that peer" (spoke →
// spoke transit via the hub). OriginPeer is the requesting peer — but it
// is RECEIVER-derived, never sender-trusted: each side labels a frame with
// the peer id of the channel it arrived on (the hub stamps it onward on
// transit), so a spoke cannot claim another peer's id to inherit its
// sharing rights. The loop guard never routes a request back to its
// origin, and the hub's sharing gate checks against the derived origin.
// Body is capped at MaxBody raw bytes.
type Req struct {
	T          string `json:"t"`
	ID         string `json:"id"`
	TargetPeer int64  `json:"target,omitempty"`
	OriginPeer int64  `json:"origin,omitempty"`
	// FedUser is the hub-stamped hub-side identity on whose behalf the
	// request rides: a hub-direct user's name, or the origin peer's owner
	// name for spoke-originated traffic (the hub holds that identity; a
	// spoke sends nothing — spoke-local usernames never leave the spoke).
	// A serving spoke records it on its served usage row.
	FedUser string `json:"fed_user,omitempty"`
	Method  string `json:"method"`
	Path    string `json:"path"`
	// Query is the raw query string (no leading "?"), carried separately so
	// Path stays the clean routing key every gate matches on (serve gate,
	// endpoint metering, servedPathOK). Without it a LAN client's query —
	// e.g. GET /v1/files?purpose= — is silently dropped at the hop.
	// Optional and backward-compatible: an old peer ignores the unknown
	// field, and "" (the fed tunnel today) means unchanged behavior.
	Query   string  `json:"query,omitempty"`
	Headers Headers `json:"headers,omitempty"`
	Body    []byte  `json:"body,omitempty"` // base64 on the wire
}

// Res is the response head of a tunneled request (task 3).
type Res struct {
	T       string  `json:"t"`
	ID      string  `json:"id"`
	Status  int     `json:"status"`
	Headers Headers `json:"headers,omitempty"`
}

// ResBody is one streaming response chunk (task 3); Data is base64 on the
// wire (see package comment).
type ResBody struct {
	T    string `json:"t"`
	ID   string `json:"id"`
	Data []byte `json:"data,omitempty"`
}

// ResEnd terminates a tunneled response; Error carries a transport-level
// failure message instead of a real response (task 3).
type ResEnd struct {
	T     string `json:"t"`
	ID    string `json:"id"`
	Error string `json:"error,omitempty"`
}

// Cancel aborts an in-flight tunneled request (task 3): the client sends it
// when its own consumer hung up, the hub forwards it along the transit path.
// The serving side maps the id to the served request's context cancel.
type Cancel struct {
	T  string `json:"t"`
	ID string `json:"id"`
}

// Ping is the liveness probe; any inbound frame answers it, but an
// explicit Pong keeps the channel honest when nothing else flows.
type Ping struct {
	T string `json:"t"`
}

// Pong answers Ping.
type Pong struct {
	T string `json:"t"`
}

// Notice is one entry of the hub's active notice set (ticket #51). IDs are
// the HUB's local row ids — the receiving spoke namespaces them with its
// own connection id (hub:<conn>:<id>), so two hubs' id spaces never
// collide. Timestamps are UTC RFC3339 strings, exactly as stored at the
// hub; ExpiresAt is omitted when the notice never expires.
type Notice struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Body      string `json:"body,omitempty"`
	Severity  string `json:"severity"`
	CreatedAt string `json:"created_at"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// PeerHello is the first frame of a peering handshake (ticket #46), sent
// by the dialer and answered by PeerHelloAck. Both carry the sender's
// identity (instance name/version + federation name for labeling) and the
// proof-of-possession pair: a fresh random Nonce and Proof =
// HMAC(sha256hex(presented token), TLS session binding || nonce). The
// token itself never crosses; a rogue-cert MITM cannot compute the proof
// (it needs the secret digest) nor relay one (it is bound to a TLS session
// it does not hold), and captured transcripts are worthless — the nonce is
// fresh per handshake and the binding changes per session.
//
// Forward-compat note: the Nonce/Proof slots can later carry Ed25519
// signatures (keypairs replacing shared tokens) without any frame-shape
// change — same slots, different proof scheme, negotiated by proto.
type PeerHello struct {
	T       string `json:"t"`
	Proto   int    `json:"proto"`
	Name    string `json:"name"`
	Version string `json:"version"`
	FedName string `json:"fed_name,omitempty"`
	Nonce   string `json:"nonce"`
	Proof   string `json:"proof"`
}

// PeerHelloAck is the listener's answer: same shape, same proof contract
// in the other direction (mutual proof-of-possession — the link is usable
// only after BOTH proofs verify).
type PeerHelloAck struct {
	T       string `json:"t"`
	Proto   int    `json:"proto"`
	Name    string `json:"name"`
	Version string `json:"version"`
	FedName string `json:"fed_name,omitempty"`
	Nonce   string `json:"nonce"`
	Proof   string `json:"proof"`
}

// Notices carries the hub's FULL active set — a snapshot, not a delta.
// Like Catalog, the slice deliberately carries NO omitempty: JSON null
// means "this frame carries no data" (malformed — the spoke must keep its
// cache), while [] is a legitimate "nothing to announce" and DOES clear
// the cache. That distinction is what makes deletions propagate for free:
// the hub never sends a frame it could not build completely (a failed read
// aborts the push and re-arms), so a delivered frame is always the truth.
type Notices struct {
	T       string   `json:"t"`
	Notices []Notice `json:"notices"`
}

// FrameType is declared on POINTER receivers on purpose (attack scan): the
// codec (frameTField, frameFactories) only ever handles *T frames, so a
// value-typed frame would satisfy Frame while frameTField read "" — a
// confusing runtime refusal instead of a compile error. Pointer receivers
// make the value form not satisfy Frame at all.
func (*Hello) FrameType() string        { return THello }
func (*HelloAck) FrameType() string     { return THelloAck }
func (*Catalog) FrameType() string      { return TCatalog }
func (*Status) FrameType() string       { return TStatus }
func (*Req) FrameType() string          { return TReq }
func (*Res) FrameType() string          { return TRes }
func (*ResBody) FrameType() string      { return TResBody }
func (*ResEnd) FrameType() string       { return TResEnd }
func (*Cancel) FrameType() string       { return TCancel }
func (*Ping) FrameType() string         { return TPing }
func (*Pong) FrameType() string         { return TPong }
func (*Notices) FrameType() string      { return TNotices }
func (*PeerHello) FrameType() string    { return TPeerHello }
func (*PeerHelloAck) FrameType() string { return TPeerHelloAck }

// frameFactories is the decode registry: every wire type maps to a fresh
// pointer of its Go type. Task 3's handlers dispatch off the same map.
var frameFactories = map[string]func() Frame{
	THello:        func() Frame { return &Hello{} },
	THelloAck:     func() Frame { return &HelloAck{} },
	TCatalog:      func() Frame { return &Catalog{} },
	TStatus:       func() Frame { return &Status{} },
	TReq:          func() Frame { return &Req{} },
	TRes:          func() Frame { return &Res{} },
	TResBody:      func() Frame { return &ResBody{} },
	TResEnd:       func() Frame { return &ResEnd{} },
	TCancel:       func() Frame { return &Cancel{} },
	TPing:         func() Frame { return &Ping{} },
	TPong:         func() Frame { return &Pong{} },
	TNotices:      func() Frame { return &Notices{} },
	TPeerHello:    func() Frame { return &PeerHello{} },
	TPeerHelloAck: func() Frame { return &PeerHelloAck{} },
}

// Encode marshals a frame to its wire bytes. It REFUSES a frame whose t
// tag is missing or wrong for its Go type (ticket #39): such a frame would
// make the PEER's Peek fail and tear down the whole channel with a 1008 —
// a local bug must not be able to poison a healthy channel, so it fails
// at the call site instead, where the bug actually is. A nil or typed-nil
// frame is refused the same way (attack scan): frameTField would panic on
// the nil pointer's T field, and a panic on a send path is a worse local
// bug than an error at the call site.
func Encode(f Frame) ([]byte, error) {
	if f == nil {
		return nil, errors.New("fed: refusing to encode a nil frame")
	}
	if rv := reflect.ValueOf(f); rv.Kind() == reflect.Ptr && rv.IsNil() {
		return nil, fmt.Errorf("fed: refusing to encode a nil %T frame", f)
	}
	if t := frameTField(f); t != f.FrameType() {
		return nil, fmt.Errorf("fed: refusing to encode %T with t=%q (want %q)", f, t, f.FrameType())
	}
	// SetEscapeHTML(false) (#316 review O5): json.Marshal escapes &<> to
	// 6-byte \u00XX sequences, and forwarded header values ride through a
	// denylist — a spoke's client can stuff ~1 MiB of raw header bytes
	// that inflate ~6× right here, pushing a MaxBody-compliant frame past
	// the peer's derived ReadLimit headroom and killing the channel. The
	// frame is never embedded in HTML; unescaped output is still valid
	// JSON, so old peers decode it identically (wire-compatible).
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// frameTField reads the wire t field off a decoded frame (the structs all
// declare T first; a type switch keeps this allocation-free on the hot
// decode path). "" for an unregistered type.
func frameTField(f Frame) string {
	switch x := f.(type) {
	case *Hello:
		return x.T
	case *HelloAck:
		return x.T
	case *Catalog:
		return x.T
	case *Status:
		return x.T
	case *Req:
		return x.T
	case *Res:
		return x.T
	case *ResBody:
		return x.T
	case *ResEnd:
		return x.T
	case *Cancel:
		return x.T
	case *Ping:
		return x.T
	case *Pong:
		return x.T
	case *Notices:
		return x.T
	case *PeerHello:
		return x.T
	case *PeerHelloAck:
		return x.T
	}
	return ""
}

// frameIDField reads the request id off a frame ("" for id-less types).
func frameIDField(f Frame) string {
	switch x := f.(type) {
	case *Req:
		return x.ID
	case *Res:
		return x.ID
	case *ResBody:
		return x.ID
	case *ResEnd:
		return x.ID
	case *Cancel:
		return x.ID
	}
	return ""
}

// envelope peeks the routing fields without committing to a frame type.
type envelope struct {
	T  string `json:"t"`
	ID string `json:"id"`
}

// Peek reads the type tag and request id of a raw frame.
//
// Hot path first (ticket #39): our own Encode emits {"t":"…","id":"…",…}
// with t (and id, when present) as the leading fields, so a canonical
// prefix scan reads both without touching the (up to ~43 MiB base64) body
// — the read pump then does exactly ONE full parse (decodeWith) per
// streamed chunk instead of two. Any deviation — different field order,
// escapes, spacing, or a duplicate "t"/"id" key riding later (fastPeek
// detects those and bails) — falls back to the full envelope unmarshal,
// which keeps last-duplicate-key semantics identical to decodeWith's
// parse. So Peek's verdict always agrees with decodeWith's: callers never
// see the fast path's first-key read disagree with the decoded frame.
func Peek(data []byte) (typ, id string, err error) {
	if t, i, ok := fastPeek(data); ok {
		return t, i, nil
	}
	var e envelope
	if err = json.Unmarshal(data, &e); err != nil {
		return "", "", fmt.Errorf("fed frame envelope: %w", err)
	}
	if e.T == "" {
		return "", "", fmt.Errorf("fed frame missing t field")
	}
	return e.T, e.ID, nil
}

// fastPeek extracts t (and id when it follows in canonical encoder order)
// from the canonical prefix. ok=false means "use the full parse" — it is
// NOT an error verdict. A value containing a backslash escape bails to the
// slow path so escape semantics stay identical to encoding/json's. A
// duplicate top-level "t" or "id" riding after the prefix also bails
// (attack scan, ocr round: including escaped and case-folded spellings
// like "\u0074" or "ID", which encoding/json decodes to the same field):
// the fast path reads the FIRST key while the full parse
// lets the LAST win, and a frame whose peeked header disagrees with its
// decoded body is exactly the cross-stream injection this codec refuses —
// so the fast path must never produce a first-wins verdict the full parse
// would contradict.
func fastPeek(data []byte) (typ, id string, ok bool) {
	const tag = `{"t":"`
	if len(data) < len(tag)+1 || string(data[:len(tag)]) != tag {
		return "", "", false
	}
	t, n, ok := scanJSONString(data[len(tag):])
	if !ok || t == "" {
		return "", "", false
	}
	rest := data[len(tag)+n:]
	if len(rest) == 0 {
		return "", "", false
	}
	if rest[0] == '}' {
		return t, "", true // tag-only frame (ping/pong): no id follows
	}
	if rest[0] != ',' {
		return "", "", false
	}
	const idTag = `,"id":"`
	if len(rest) < len(idTag) || string(rest[:len(idTag)]) != idTag {
		return "", "", false // some other field first: full parse decides
	}
	id, n2, ok := scanJSONString(rest[len(idTag):])
	if !ok {
		return "", "", false
	}
	end := rest[len(idTag)+n2:]
	if len(end) == 0 || (end[0] != ',' && end[0] != '}') {
		return "", "", false
	}
	if hasDupKey(end) {
		return "", "", false // a second t/id rides later: full parse decides
	}
	return t, id, true
}

// hasDupKey reports whether a second top-level "t" or "id" key rides in the
// bytes after the canonical prefix. This is a top-level key enumeration:
// every top-level key after the first is preceded by a comma, so the walk
// visits EVERY comma in the frame — it resumes just after each one and the
// key lookahead never advances the walk (review round: an earlier version
// skipped forward past a scanned "key", and a comma inside a string value
// followed by the value's closing quote started a false scan that swallowed
// the next top-level comma and that key's opening quote — hiding the
// duplicate riding on it). A real duplicate always sits right after a real
// top-level comma, which is always visited, so it is always read; comma
// positions inside array or string values can only add false-positive
// bails (or no-ops), and a false positive just falls back to the full
// parse — the enumeration can never miss a real duplicate.
//
// The comparison must agree with encoding/json's key matching, which
// UNQUOTES keys and falls back to CASE-INSENSITIVE field matching (ocr
// round): {"t":"a","T":"b"} and {"t":"a","\u0074":"b"} both decode
// last-wins to t="b". So a plain ASCII key is compared with EqualFold, and
// a key carrying a backslash escape or a non-ASCII byte is refused
// CONSERVATIVELY (treated as a duplicate) rather than reimplementing
// encoding/json's unquote and Unicode fold here — honest frames never
// write escaped or non-ASCII keys, so the conservative arm costs the hot
// path nothing.
//
// The walk stays allocation-free and SIMD-friendly: IndexByte finds the
// commas (base64 body chunks contain none, so an honest streamed chunk is
// one pass over the body) and keys are compared in place. A
// map[string]json.RawMessage top-level parse was considered and rejected:
// RawMessage COPIES every value — a ~43 MiB body copy per streamed chunk —
// and the check must run inside the fast path (it is what decides whether
// the fast path may be trusted), so it cannot be deferred to a mismatch
// only the check itself could reveal.
func hasDupKey(b []byte) bool {
	for i := 0; i < len(b); {
		j := bytes.IndexByte(b[i:], ',')
		if j < 0 {
			return false
		}
		i += j + 1 // resume JUST after the comma — every comma is visited
		k := i
		for k < len(b) && (b[k] == ' ' || b[k] == '\t' || b[k] == '\n' || b[k] == '\r') {
			k++ // tolerate spacing a hostile frame puts after the comma
		}
		if k >= len(b) || b[k] != '"' {
			continue // not a key position (a value comma): nothing to match
		}
		// Compare the candidate key IN PLACE (scan-3 #138): the two keys
		// that matter are 1 and 2 bytes, so materializing a string here
		// (scanJSONString's copy) would allocate once per comma-quoted
		// position — ~20 small allocations per federated Req frame. The
		// conservative arms match scanJSONString's old verdict exactly:
		// unterminated, backslash-escaped or non-ASCII keys are refused.
		rest := b[k+1:]
		q := bytes.IndexByte(rest, '"')
		if q < 0 {
			return true // unterminated key: cannot cheaply unquote
		}
		key := rest[:q]
		if bytes.IndexByte(key, '\\') >= 0 || !isASCII(key) {
			return true // escaped or non-ASCII key: cannot cheaply unquote
		} // or fold — refuse conservatively, full parse decides
		// ASCII-only, so the fold is an explicit two-case compare (a
		// blanket |0x20 would fold digits and punctuation into letters).
		switch len(key) {
		case 1:
			if key[0] == 't' || key[0] == 'T' {
				return true
			}
		case 2:
			if (key[0] == 'i' || key[0] == 'I') && (key[1] == 'd' || key[1] == 'D') {
				return true
			}
		}
	}
	return false
}

func isASCII(s []byte) bool {
	for _, c := range s {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

// scanJSONString reads a plain JSON string body (the opening quote is
// already consumed) and returns the raw value plus the bytes consumed
// INCLUDING the closing quote. Any backslash or premature end bails with
// ok=false (the slow path handles escapes exactly).
func scanJSONString(b []byte) (string, int, bool) {
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			return string(b[:i]), i + 1, true
		case '\\':
			return "", 0, false
		}
	}
	return "", 0, false
}

// Decode unmarshals a raw frame into its registered Go type. Unknown type
// tags are an error at the codec level; the read pump treats them as
// forward-compat noise and ignores them (a newer peer must not kill an
// older one's channel).
func Decode(data []byte) (Frame, error) {
	typ, _, err := Peek(data)
	if err != nil {
		return nil, err
	}
	return decodeWith(typ, data)
}

// decodeWith unmarshals a frame whose type was already peeked: the hot
// path (read pump, id routing) peeks once and parses once instead of
// re-running the envelope unmarshal inside Decode.
//
// The t-consistency check (ticket #39): the peek fast path reads the FIRST
// "t" in canonical position, while encoding/json's unmarshal lets the LAST
// duplicate key win. A hostile frame like {"t":"res_body","t":"req",…}
// would otherwise be routed and dispatched as one type while its payload
// was built for another; a decoded frame whose own t disagrees with the
// type it was parsed as is refused here (per-frame drop, never channel
// death). Honest frames always agree, so this costs one type switch.
func decodeWith(typ string, data []byte) (Frame, error) {
	factory, ok := frameFactories[typ]
	if !ok {
		return nil, fmt.Errorf("unknown fed frame type %q", typ)
	}
	f := factory()
	if err := json.Unmarshal(data, f); err != nil {
		return nil, fmt.Errorf("fed frame %s: %w", typ, err)
	}
	if got := frameTField(f); got != typ {
		return nil, fmt.Errorf("fed frame %s: payload carries t=%q", typ, got)
	}
	return f, nil
}
