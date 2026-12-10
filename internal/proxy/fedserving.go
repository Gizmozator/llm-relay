// Federation integration in the proxy (plan 2026-11-22-relay-federation,
// task 3). Three seams, one per direction:
//
//   - Outbound: a scheme-dispatching RoundTripper on the shared Client —
//     peer:// and hub:// backends are tunneled through the fed channel by
//     the fed.Manager (FedTransport below); every http(s) backend keeps the
//     inner transport untouched.
//   - Inbound: the fed frame server runs a tunneled request through this
//     same pipeline with a FedServe identity injected into the context —
//     the peer's owner user on the hub, an anonymous no-meter identity on a
//     spoke serving the hub's traffic.
//   - Gates: a request carrying OriginPeer is checked against the sharing
//     rules (403) and never routed back to its origin (loop guard); a
//     spoke-side served request (LocalOnly) never re-forwards into the
//     federation.
package proxy

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"llm-relay/internal/store"
)

// FedTransport is the fed.Manager's outbound tunnel surface (implemented by
// *fed.Manager; nil on a standalone relay). RoundTripFed answers one
// peer:// or hub:// request and must return before any response byte is
// consumed, so the group retry loop can still fail over on its errors.
type FedTransport interface {
	RoundTripFed(req *http.Request) (*http.Response, error)
	// IsHub reports whether this relay is the federation hub: only the
	// hub's usage_log is the fairness ledger, so only hub-side rows get
	// the 'consumed' stamp for synthetic-backend traffic.
	IsHub() bool
}

// schemeDispatch routes synthetic schemes to the federation tunnel and
// everything else to the inner transport. It is installed as the shared
// Client's Transport so group members and plain models dispatch identically.
type schemeDispatch struct {
	inner http.RoundTripper
	h     *Handler
}

func (d *schemeDispatch) RoundTrip(req *http.Request) (*http.Response, error) {
	if d.h.Remote != nil && req.URL.Scheme == store.RemoteScheme {
		return d.h.Remote.RoundTrip(req)
	}
	if d.h.Fed != nil && isFedScheme(req.URL.Scheme) {
		return d.h.Fed.RoundTripFed(req)
	}
	return d.inner.RoundTrip(req)
}

// isFedScheme is the transport's dispatch test for the federation schemes.
// It compares against the store's constants (#78): the materializer mints the
// base_urls, so a scheme rename must fail to compile here rather than fall
// through to the plain transport and die as an "unsupported protocol scheme"
// 502 at request time.
func isFedScheme(scheme string) bool {
	return scheme == store.FedSchemePeer || scheme == store.FedSchemeHub
}

// RemoteTransport is the remote.Registry's tunnel seam (implemented by
// *remote.Registry): one tunneled request per RoundTrip, dial-class errors
// so the group retry loop fails over exactly like a refused socket.
type RemoteTransport interface {
	RoundTrip(req *http.Request) (*http.Response, error)
}

// isSyntheticURL reports whether a backend base_url names a federation
// location (peer://<id> / hub://…) instead of a network address: the health
// prober must never dial these, the tunnel owns them.
func isSyntheticURL(baseURL string) bool {
	_, _, ok := store.SyntheticBaseURL(baseURL)
	return ok
}

// isRemoteURL reports whether a backend base_url names a remote-backend
// channel (remote://<id>): no HTTP endpoint to dial, the WebSocket channel
// owns it (health = live channel).
func isRemoteURL(baseURL string) bool {
	_, ok := store.RemoteBackendID(baseURL)
	return ok
}

// joinBackendURL builds the upstream URL for one request path. The plain
// TrimRight would eat the slashes of a synthetic base_url ("hub://" →
// "hub:"), so synthetic and remote bases are appended verbatim. The client's
// query string is carried ONLY for the synthetic/remote seams: their
// receivers (RoundTripFed, the remote Registry) rebuild a frame from this
// URL's Path+RawQuery, so dropping it here would make the frame's Query
// field dead plumbing. Plain engines keep today's contract (query dropped —
// the relay's own API surface never forwarded it).
func joinBackendURL(baseURL, path, query string) string {
	if _, _, ok := store.SyntheticBaseURL(baseURL); ok {
		return withQuery(baseURL+path, query)
	}
	if _, ok := store.RemoteBackendID(baseURL); ok {
		return withQuery(baseURL+path, query)
	}
	return strings.TrimRight(baseURL, "/") + path
}

func withQuery(url, query string) string {
	if query == "" {
		return url
	}
	return url + "?" + query
}

// upstreamFor picks the model name to rewrite the forwarded body to. A
// federated (synthetic) backend is a peer's relay, not an engine: the
// serving side resolves the request by the NAME its own catalog carries
// and applies its own upstream mapping locally — so the wire name stays
// the catalog name. Every http(s) backend gets the admin's upstream id as
// always.
//
// Ticket #24 twist: a spoke materializes hub rows under the namespaced name
// <hub-slug>/<owner>/<model>, which the serving relay has never heard of.
// The row's alias IS the name the serving relay's catalog carries, so the
// alias is the wire name whenever a synthetic row has one (hub-side rows
// keep plain names and carry no alias).
//
// Ticket #52 moved the wire name to its own column: an admin may now set a
// local alias on a materialized row, and the row must keep serving under
// the peer's name regardless. fed_wire_name is what the materializer
// recorded as the peer-side name; the alias arm stays as the fallback for
// rows predating the column (and the migration backfill).
func upstreamFor(cand store.GroupMember) string {
	if cand.Backend != nil {
		if _, _, syn := store.SyntheticBaseURL(cand.Backend.BaseURL); syn {
			if cand.Model.FedWireName != "" {
				return cand.Model.FedWireName
			}
			if cand.Model.Alias != "" {
				return cand.Model.Alias
			}
			return cand.Model.Name
		}
	}
	return cand.Model.UpstreamModel
}

// Usage-row federation directions (usage_log.fed_direction).
const (
	FedServed   = "served"   // this relay's capacity went to a peer
	FedConsumed = "consumed" // this relay's account used a peer's capacity
)

// FedServe is the identity a tunneled request carries through the pipeline
// (set by the fed frame server via WithFedServe). It replaces API-key
// authentication for the duration of one served request.
type FedServe struct {
	// User/Key are the identity the usage row is metered against: on the
	// hub, the peer's owner user and a synthetic "federation" key; on a
	// spoke serving the hub, an anonymous federation user (the real
	// consumer's hub-side name rides in FedUser).
	User *store.User
	Key  *store.APIKey
	// OriginPeer is the requesting peer as the receiver sees it (0 = not a
	// peer request): the hub's sharing gate and the loop-guard exclusion
	// both key on it.
	OriginPeer int64
	// LocalOnly restricts member selection to local http(s) backends: a
	// spoke serving a frame never re-forwards into the federation.
	LocalOnly bool
	// FedDirection/FedUser are the usage-row attribution stamped onto
	// every row this served request records: "consumed" on the hub (the
	// peer's account spent; FedPeerID = OriginPeer) or "served" on a
	// spoke (FedUser = the hub-stamped hub-side consumer name, the
	// counterparty has no local peer row → NULL).
	FedDirection string
	FedUser      string
	// FedConnID (ticket #24) is the spoke's hub-connection row the request
	// arrived on, stamped on the spoke's served row so the fairness ledger
	// can bucket it per federation. 0 = none (hub-side serve).
	FedConnID int64
	// LinkID (ticket #46) is the peering link a hub-side served request
	// arrived on: the share gate becomes the link's share list (never the
	// fed_visibility ladder — user allowlists are not bent to a new
	// principal), the rate bucket keys on the link, and the org-level red
	// limit (FedPeerRedCheck) gates the partner instead of a users row.
	// 0 = not a peering request.
	LinkID int64
}

type fedServeKey struct{}

// WithFedServe attaches the served identity to a request context.
func WithFedServe(ctx context.Context, fs *FedServe) context.Context {
	return context.WithValue(ctx, fedServeKey{}, fs)
}

// FedServeFrom returns the served identity, nil for ordinary traffic.
func FedServeFrom(ctx context.Context) *FedServe {
	fs, _ := ctx.Value(fedServeKey{}).(*FedServe)
	return fs
}

// fedIdentityActive reports whether fs carries a COMPLETE federation identity
// — the single predicate for "does the tunnel's injected identity replace the
// resolved API key?". handle() uses it to pick the metered identity and
// keyBucket uses it to pick the tier-3b bucket; both call sites must agree
// exactly, or tier 3b silently mis-buckets traffic that handle() metered
// under a different identity — so there is exactly one copy of this test.
func fedIdentityActive(fs *FedServe) bool {
	return fs != nil && fs.User != nil && fs.Key != nil
}

// keyBucket picks the tier-3b bucket identity (Handler.KeyLimit) for a
// request that resolved to `key`, optionally under a tunneled federation
// identity fs (ticket #34).
//
// Tunneled traffic carries the synthetic key 0 on BOTH sides, so keying the
// tier on the key id collapses every federation tenant into one shared
// bucket: one loud spoke drains it and 429s every polite peer of the same
// hub. The bucket therefore keys on the federation identity instead — and
// only on the identity the RECEIVER derived from the authenticated channel
// (fed.serveFrame), never on anything the request itself carries: a
// sender-chosen bucket key is a sender-chosen escape hatch.
//
//   - Hub serving a peer (FedConsumed): one bucket per authenticated peer,
//     p:<peerID>. Per-peer rather than per-owner-user by decision: peer
//     identity is what the connection guarantees, and an owner running
//     several peers gets one allowance each.
//   - Peering link (#46): a consumed frame stamped with a peering link id
//     keys l:<linkID> instead — checked BEFORE p:<peerID>, because on a
//     link the partner org is the principal and one loud partner must not
//     drain another link's allowance.
//   - Spoke serving a hub (FedServed): one bucket per hub connection,
//     c:<connID>. The hub-stamped FedUser is a name, not a local identity,
//     and per-connection isolation is what keeps two hubs from draining
//     each other's credits on a multi-hub spoke.
//
// Everything else — local traffic, and any served frame whose identity is
// not connection-derived (peer/conn id missing) — keeps the per-key bucket,
// k:<keyID>. Whether fs replaces the key at all is fedIdentityActive, the
// same predicate handle() runs. A fed-marked frame that reaches here WITHOUT
// its connection-derived id (or without a known direction) is an invariant
// break (no shipped serve path produces one), so it degrades LOUD: the
// warning names what is missing — peer id, connection id, or direction —
// making a future frame path that forgets to stamp identity visible instead
// of silently sharing one bucket again. Failing closed instead was rejected:
// the hook contract is a bucket string, and a stamping bug would then deny
// every tunneled request outright rather than serving it under the
// conservative shared bucket the pre-#34 code always gave it.
func keyBucket(fs *FedServe, key *store.APIKey) string {
	if fedIdentityActive(fs) {
		switch fs.FedDirection {
		case FedConsumed:
			if fs.LinkID > 0 {
				// Peering link (#46): one bucket per link — the partner
				// org is the principal, and one loud partner must not
				// drain another link's allowance.
				return "l:" + strconv.FormatInt(fs.LinkID, 10)
			}
			if fs.OriginPeer > 0 {
				return "p:" + strconv.FormatInt(fs.OriginPeer, 10)
			}
			log.Printf("fed tier-3b: consumed-direction request has no origin peer (owner %q) — falling back to shared bucket k:%d; a serve path forgot to stamp receiver-derived identity (#34)",
				fs.User.Username, key.ID)
		case FedServed:
			if fs.FedConnID > 0 {
				return "c:" + strconv.FormatInt(fs.FedConnID, 10)
			}
			log.Printf("fed tier-3b: served-direction request has no hub-connection id (fed_user %q) — falling back to shared bucket k:%d; a serve path forgot to stamp receiver-derived identity (#34)",
				fs.FedUser, key.ID)
		default:
			log.Printf("fed tier-3b: request carries a federation identity with unknown direction %q — falling back to shared bucket k:%d; a serve path forgot to stamp it (#34)",
				fs.FedDirection, key.ID)
		}
	}
	return "k:" + strconv.FormatInt(key.ID, 10)
}

type reqUserKey struct{}

// WithRequestUser carries the authenticated relay user's name into the
// outbound request context, so the federation tunnel can attribute a
// hub-direct consumer on the wire (the fed layer only reads it when this
// relay is the hub; spoke-local names never leave the spoke).
func WithRequestUser(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, reqUserKey{}, name)
}

// RequestUserFrom returns the name injected by WithRequestUser ("" when
// absent).
func RequestUserFrom(ctx context.Context) string {
	s, _ := ctx.Value(reqUserKey{}).(string)
	return s
}

// fedMemberFilter decides which group members a served (tunneled) request
// may use: the loop guard (never route back to the origin peer) and, on a
// spoke, LocalOnly (never re-forward to the hub or another peer). Returns
// nil when no filter applies (ordinary local traffic).
func fedMemberFilter(fs *FedServe) func(mem store.GroupMember) bool {
	if fs == nil {
		return nil
	}
	keepLocalOnly := fs.LocalOnly
	var origin int64
	if fs.OriginPeer != 0 {
		origin = fs.OriginPeer
	}
	if !keepLocalOnly && origin == 0 {
		return nil
	}
	return func(mem store.GroupMember) bool {
		if mem.Backend == nil {
			return true
		}
		kind, peerID, syn := store.SyntheticBaseURL(mem.Backend.BaseURL)
		if !syn {
			return true
		}
		if keepLocalOnly {
			return false
		}
		// Hub side serving a peer request: a member on the ORIGIN's own
		// backend would route the request straight back where it came from.
		// Peering-link rows (peer://p<link>) report peerID 0 (see the
		// SyntheticBaseURL contract): 0 never equals a real origin peer,
		// and a link id must never be compared to one — forwarding onward
		// to a partner is not a loop back to the requesting spoke.
		if kind == store.FedSchemePeer && peerID == origin {
			return false
		}
		return true
	}
}

// fedShareVisible reports whether a served peer request may use one model
// row: local rows must be explicitly shared with the peer; materialized
// rows are shareable to everyone except their own origin (the hub relays a
// spoke's models to the rest of the federation — that is the merged pool).
// A non-nil err is a DB failure, NOT "not shared": the caller must answer
// 500, because a 403 for a broken query tells the peer its access was
// revoked when nothing of the sort happened. A cancelled ctx lands in that
// same arm (#205) — the peer hung up, so there is nobody to deny, and the
// gate's read gives its pooled connection back instead of holding one of the
// pool's four until the query finishes.
//
// Ticket #46: a peering-link request (fs.LinkID > 0) gates on the LINK's
// share list instead of the fed_visibility ladder — the share list is the
// explicit per-link opt-in, and user allowlists are never bent to a new
// principal. Synthetic members stay unservable either way (LocalOnly is the
// depth-cap backstop: a hub never routes a partner request onward), and the
// link case is refused by the gate itself (#77) rather than by a flag another
// package promises to set beside LinkID.
func fedShareVisible(ctx context.Context, db *sql.DB, mem store.GroupMember, fs *FedServe) (bool, error) {
	if mem.Model == nil || mem.Backend == nil {
		return false, nil
	}
	kind, peerID, syn := store.SyntheticBaseURL(mem.Backend.BaseURL)
	if syn {
		// A spoke serving a frame (LocalOnly) may only use its own engines:
		// a materialized (hub-origin) member is never servable here (ticket
		// #24 isolation point 2). On the hub, a materialized member is
		// shareable to everyone except its own origin — but never onward on
		// a peering link, whose share list can name no synthetic row (#77).
		// Peering-link rows (peer://p<link>, peerID 0 per the
		// SyntheticBaseURL contract) land on the SHAREABLE side for spoke
		// traffic by design: the hub relays a partner's catalog down to its
		// own spokes (negative-Origin frames, #46), so a spoke consuming a
		// partner member — relayed onward over the link — is the intended
		// flow, and the partner is never the spoke's origin anyway.
		if fs.LocalOnly || fs.LinkID > 0 {
			return false, nil
		}
		if kind != store.FedSchemePeer || peerID == fs.OriginPeer {
			return false, nil
		}
		// #116: the hub's own admin flags gate the borrowed row it is about
		// to forward onward — disabled, fed_visibility 'off', or an
		// allowlist without the requesting peer all refuse here, so serving
		// can never outrun the relay filter's advertisement (both read the
		// same store.fedBorrowVisible verdict). Rows born before #116 carry
		// 'all' via migration 0034, so untouched behavior is unchanged.
		return store.FedBorrowVisible(db, mem.Model.ID, fs.OriginPeer)
	}
	if fs.LinkID > 0 {
		// #205: the request's ctx rides this read (the serve path is the only
		// reader). The two sibling gates below still take no ctx — they are
		// #187's remaining exceptions, not this ticket's.
		ok, err := store.PeerLinkSharesModel(ctx, db, fs.LinkID, mem.Model.ID)
		if err != nil {
			return false, fmt.Errorf("peering share check (model %d, link %d): %w", mem.Model.ID, fs.LinkID, err)
		}
		return ok, nil
	}
	ok, err := store.SharedWithPeer(db, mem.Model.ID, fs.OriginPeer)
	if err != nil {
		return false, fmt.Errorf("fed share check (model %d, peer %d): %w", mem.Model.ID, fs.OriginPeer, err)
	}
	return ok, nil
}

// servedBillingModel returns the price row a SERVED usage line bills under.
//
// Tunneled group traffic bills at the group's PUBLISHED price (#145): when
// the group carries a hub-price source, the merged catalog entry carries
// that source member's prices and the hub charges its consumers from them —
// so the spoke's served row mirrors the same four wire fields instead of
// whatever member happened to answer. Without a source the publish gate
// holds mixed prices (a group only publishes on uniform member prices), so
// the served member's row already IS the published price and there is
// nothing to override.
//
// Scope is deliberately narrow: only the served direction (a spoke's
// fed_direction='served' row — the mirror of what the hub charged), only
// groups, only with a source. Local traffic, plain models, hub consumed
// rows and peering keep billing the resolved member's own row.
//
// The source is read fresh through store.GroupPriceSourceModel — the same
// membership-checked lookup shape the publish fold applies, so the served
// row can never bill a price the group no longer publishes (a source that
// left the membership falls back to the served member, exactly as the fold
// falls back to the uniform rule). The source's own share state is not the
// filter here: the publish fold deliberately does not filter it, so an
// unshared source still labels the entry the hub charges from.
//
// Only the four wire fields are overridden: the published price is the
// source's, everything else — identity and PriceImage — stays the served
// member's. Image prices never cross the federation wire for any model
// (CatalogShareableModel carries no such field), so the override mirrors
// exactly the four fields the hub can charge and leaves that pre-existing
// gap untouched rather than widening it.
func servedBillingModel(h *Handler, served *store.Model, tgt *store.Target, fs *FedServe) *store.Model {
	if fs == nil || fs.FedDirection != FedServed || tgt == nil || tgt.Group == nil ||
		tgt.Kind != store.TargetGroup || tgt.Group.PriceModelID == nil {
		return served
	}
	src, err := store.GroupPriceSourceModel(h.DB, tgt.Group.ID)
	if err != nil {
		log.Printf("fed billing: price source lookup for group %d failed: %v (served row bills the served member)",
			tgt.Group.ID, err)
		return served
	}
	if src == nil {
		// The source was cleared, its row deleted (the FK SET NULLs), or a
		// membership replacement dropped it (UpdateGroup NULLs it in-tx) —
		// either way after this request's target resolved, so the snapshot
		// still carries the old id. Bill as before, out loud — silently
		// dropping the override would misprice the row with no trace.
		log.Printf("fed billing: price source %d of group %d no longer resolves (served row bills the served member)",
			*tgt.Group.PriceModelID, tgt.Group.ID)
		return served
	}
	bill := *served // everything stays the served member's...
	bill.PriceIn, bill.PriceOut = src.PriceIn, src.PriceOut
	bill.PriceCacheRead, bill.PriceCacheWrite = src.PriceCacheRead, src.PriceCacheWrite
	return &bill
}
