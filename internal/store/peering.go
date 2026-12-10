// Hub↔hub peering links store layer (ticket #46): the link rows, their
// state machine, the per-link share list, and the virtual peer account the
// partner's consumption is charged to.
//
// Token model (the verbatim-storage precedent is hub_connections.fed_token,
// the hashed-storage precedent is peers.key_hash): each side mints its own
// hp- token and stores ONLY its SHA-256 hex digest (own_hash); the
// partner's token is stored verbatim (peer_token) because this side must
// present it in the handshake. The plaintext never crosses the wire: each
// side proves possession via HMAC(sha256hex(token), session-binding ||
// nonce), so the verifier checks the proof against the digest it already
// holds — the hash doubles as the HMAC key, which is exactly why hashed
// storage and proof-of-possession compose.
//
// The share list is explicit opt-in over LOCAL rows only: the store refuses
// synthetic (materialized) model ids and federated groups, which is the
// depth cap by construction — a hub can only ever advertise what it owns,
// so link-learned models can never be re-advertised down another link.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"llm-relay/internal/auth"
)

// Link row states. pending = configured locally, never handshaked;
// connected = live channel right now; offline = handshaked before, currently
// down. The state is explicit (set at handshake success / channel death),
// not emergent from the live registry, so the UI can tell "never came up"
// from "was up, fell over". A link never returns to pending: once a
// handshake has landed, every later gap is offline.
const (
	PeerLinkPending   = "pending"
	PeerLinkConnected = "connected"
	PeerLinkOffline   = "offline"
)

// Link directions. FIXED at setup, never flips: the CA-valid, publicly
// reachable endpoint is the listener; the other side always dials.
const (
	PeerDirDialer   = "dialer"
	PeerDirListener = "listener"
)

// ErrPeerLinkConfig marks a peering-link validation failure (wrapped with
// the reason); the API maps it to 400.
var ErrPeerLinkConfig = errors.New("invalid peering link config")

// PeerLink is one configured peering link (this side's view of it).
// PeerToken is never a field: the verbatim secret leaves this layer only
// at mint time; every read reports PeerTokenSet instead.
type PeerLink struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	PartnerURL  string `json:"partner_url"`
	Direction   string `json:"direction"`
	State       string `json:"state"`
	Enabled     bool   `json:"enabled"`
	PartnerName string `json:"partner_name"`
	LastSeen    string `json:"last_seen"`
	Version     string `json:"version"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	// PeerTokenSet reports that a partner token is stored (always true for
	// rows created through this API; kept honest for hand-edited DBs).
	PeerTokenSet bool `json:"peer_token_set"`
	// SharedModels/SharedGroups count the link's share list (list time).
	SharedModels int `json:"shared_models"`
	SharedGroups int `json:"shared_groups"`
}

const peerLinkCols = `p.id, p.name, p.partner_url, p.direction, p.state,
	p.enabled, p.partner_name, COALESCE(p.last_seen,''), p.version,
	p.created_at, p.updated_at, (p.peer_token != '')`

const peerLinkShareCounts = `(SELECT COUNT(*) FROM peering_share_models s JOIN models m ON m.id=s.model_id
		WHERE s.link_id=p.id) + 0,
	(SELECT COUNT(*) FROM peering_share_groups s WHERE s.link_id=p.id)`

// scanPeerLink scans one row of peerLinkCols. The optional extra targets
// carry any columns appended AFTER the shared list (the share-count
// subqueries in ListPeerLinks), so the 12-field order lives here once —
// a peerLinkCols change can only ever break this one Scan (#136).
func scanPeerLink(row interface{ Scan(...any) error }, extra ...any) (*PeerLink, error) {
	l := &PeerLink{}
	var en int
	targets := append([]any{&l.ID, &l.Name, &l.PartnerURL, &l.Direction, &l.State,
		&en, &l.PartnerName, &l.LastSeen, &l.Version, &l.CreatedAt, &l.UpdatedAt,
		&l.PeerTokenSet}, extra...)
	if err := row.Scan(targets...); err != nil {
		return nil, err
	}
	l.Enabled = en != 0
	return l, nil
}

// validatePeerLinkURL canonicalizes a partner URL: https only (peering
// crosses public networks — TLS is not optional), no userinfo (same #71
// hole as hub_url: an @-suffix would hide the real dial target).
func validatePeerLinkURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	u, err := url.Parse(s)
	// u.Host is NOT a hostname check: "https://:8443" parses with Host=":8443"
	// (non-empty) but Hostname()=="" — a host-less URL that would store fine
	// yet be permanently undialable (and, pre-fix, made the save-probe dial
	// this box's own loopback). Hostname() is the real gate.
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("%w: partner_url must be an https:// URL — peering requires a publicly CA-valid TLS endpoint", ErrPeerLinkConfig)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: partner_url must not carry userinfo", ErrPeerLinkConfig)
	}
	// #136: strip trailing slashes on the PATH only, then rebuild. The old
	// whole-string TrimRight ran before parsing and ate slashes wherever they
	// sat — "https://hub.example/v1?via=a/" lost the query's slash, changing
	// the value that is stored, audited, probed and dialed. url.Parse already
	// lowercases the scheme, so u.String() also carries the case fix the old
	// manual "https://" splice did on the raw string.
	for strings.HasSuffix(u.Path, "/") {
		u.Path = strings.TrimSuffix(u.Path, "/")
	}
	return u.String(), nil
}

// CreatePeerLink mints this side's hp- token, stores the link (state
// pending) and returns the row plus the plaintext token — shown ONCE, the
// hash is all that survives at rest. Peering requires the hub's fed_name:
// the slug falls back to the literal "hub" when unset, which would collide
// across orgs, so an unnamed hub is refused with a clear error.
func CreatePeerLink(db *sql.DB, name, partnerURL, peerToken, direction string) (*PeerLink, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", fmt.Errorf("%w: link name is required", ErrPeerLinkConfig)
	}
	switch direction {
	case PeerDirDialer, PeerDirListener:
	default:
		return nil, "", fmt.Errorf("%w: direction must be dialer or listener", ErrPeerLinkConfig)
	}
	peerToken = strings.TrimSpace(peerToken)
	// An empty partner token is legal and means "not swapped in yet": the
	// FIRST side to configure the link cannot have the partner's token
	// (it is minted at the partner's own create), so the bootstrap is
	// create-without → hand over this side's token → PATCH the partner's
	// in. A listener accepts without it (it verifies proofs against its
	// own digest); a dialer without it is not dialable (see
	// ListDialablePeerLinks) and simply waits for the swap.
	//
	// The partner URL follows the same bootstrap logic (#90): a LISTENER
	// link may be created with an empty partner_url — the partner dials
	// THIS box, so the listener-side operator often has no partner address
	// yet; they hand over their own URL+token and PATCH the partner's in
	// later. A dialer link without a URL has nothing to dial, so it stays
	// required there.
	u := strings.TrimSpace(partnerURL)
	if u != "" {
		var verr error
		if u, verr = validatePeerLinkURL(partnerURL); verr != nil {
			return nil, "", verr
		}
	} else if direction == PeerDirDialer {
		return nil, "", fmt.Errorf("%w: partner_url is required for a dialer link — this box dials the partner", ErrPeerLinkConfig)
	}
	if err := requireFedNameForPeering(db); err != nil {
		return nil, "", err
	}
	plain, hash, err := auth.GeneratePeerToken()
	if err != nil {
		return nil, "", err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	// #96: until the handshake names the partner, this link's namespace is
	// the fallback literal — refuse the create if a hub connection OR another
	// peering link already owns it (see checkLinkSlugFree for why create is
	// the only door here). Inside the tx (immediate lock): a connection or
	// link create committing while this link mints cannot slip its own
	// cross-check past a stale read.
	if err := checkLinkSlugFree(tx, PeerLinkSlug("")); err != nil {
		return nil, "", err
	}
	res, err := tx.Exec(`INSERT INTO peering_links(name, partner_url, own_hash, peer_token,
			direction, state, enabled, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`,
		name, u, hash, peerToken, direction, PeerLinkPending, 1, now(), now())
	if err != nil {
		return nil, "", err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, "", err
	}
	l, err := peerLinkByIDQ(tx, id)
	if err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	return l, plain, nil
}

// requireFedNameForPeering refuses peering on a relay that is not a named
// hub. The unnamed slug falls back to the literal "hub" (HubOwnSlug), so
// two unnamed orgs would mint colliding <slug>/<model> namespaces; the
// handshake also needs the name to label the virtual account.
func requireFedNameForPeering(db *sql.DB) error {
	role, err := GetSetting(db, SettingFedRole)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if role != FedRoleHub {
		return fmt.Errorf("%w: peering links require role=hub", ErrPeerLinkConfig)
	}
	fedName, err := GetSetting(db, SettingFedName)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if strings.TrimSpace(fedName) == "" {
		return fmt.Errorf("%w: peering requires fed_name to be set (the federation name namespaces every shared model)", ErrPeerLinkConfig)
	}
	return nil
}

// checkLinkSlugFree is the #96 mirror of checkConnSlugFree (hubconns.go) on
// the peering-link side: the link's namespace is PeerLinkSlug of the
// partner's handshake-reported federation name, so a FRESH link — no
// handshake yet — claims the fallback literal "partner". Refuse the create
// when a hub connection already materializes under that slug: the two
// teardown prunes (linkRemoved / connRemoved) sweep <slug>/ wholesale and
// would delete each other's federated groups.
//
// #136: the check also scans the OTHER peering links (the mirror of
// checkConnSlugFree, which walks every link for a connection mint): a fresh
// link claims "partner", and any HANDSHAKED link whose partner_name
// sanitizes to that slug already holds the namespace — two links under one
// <slug>/ means deleting either sweeps the survivor's materialized groups
// with it. Never-handshaked links are deliberately NOT counted: their
// "partner" is a placeholder, not a claim (nothing materializes under a slug
// until the link carries a catalog), and excluding them keeps the normal
// bootstrap — configuring two links before either handshakes — legal. The residual stands as documented
// in peering.md: a partner that renames its federation INTO a live slug
// arrives through the handshake, which no local validation door can
// pre-empt; the fix there is renaming or deleting one side, and a colliding
// row's PATCH/edits stay allowed so the operator is never locked out.
func checkLinkSlugFree(q dbExec, slug string) error {
	var id int64
	var holder string
	err := q.QueryRow(`SELECT id, COALESCE(NULLIF(hub_name,''), NULLIF(label,''), slug)
		FROM hub_connections WHERE slug=? LIMIT 1`, slug).Scan(&id, &holder)
	if errors.Is(err, sql.ErrNoRows) {
		// no connection holds it — fall through to the link scan
	} else if err != nil {
		return err
	} else {
		return fmt.Errorf("%w: namespace %q is already used by hub connection %d (%s) — hub connections and peering links share one federated <slug>/ namespace",
			ErrPeerLinkConfig, slug, id, holder)
	}
	lrows, err := q.Query(`SELECT id, name, partner_name FROM peering_links WHERE partner_name != ''`)
	if err != nil {
		return err
	}
	defer lrows.Close()
	for lrows.Next() {
		var lid int64
		var name, pname string
		if err := lrows.Scan(&lid, &name, &pname); err != nil {
			return err
		}
		if PeerLinkSlug(pname) == slug {
			return fmt.Errorf("%w: namespace %q is already used by peering link %d (%s) — every link namespaces its materialized rows under one <slug>/",
				ErrPeerLinkConfig, slug, lid, name)
		}
	}
	return lrows.Err()
}

// peerLinkByIDSQL is the ONE text of "read one link row by id". peerLinkByIDQ
// runs it inside a transaction and PeerLinkByID runs it on a pooled connection;
// before #213 they each spelled the SELECT out, so a change to one (a JOIN, a
// WHERE predicate, a column) silently left the other on the stale form — the
// divergence scanPeerLink was introduced to prevent (#136).
const peerLinkByIDSQL = `SELECT ` + peerLinkCols + ` FROM peering_links p WHERE p.id=?`

func peerLinkByIDQ(q interface {
	QueryRow(string, ...any) *sql.Row
}, id int64) (*PeerLink, error) {
	l, err := scanPeerLink(q.QueryRow(peerLinkByIDSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return l, err
}

// PeerLinkByID reads one link row by id — the read the peering handlers
// check before they answer.
//
// ctx (#187): every caller is an HTTP handler or the fed transit path, so
// this is a read a reader can walk away from. It shares its column list, its
// SELECT and its scanner with peerLinkByIDQ above, which the write paths keep:
// that one runs inside a transaction, which already owns its connection, so a
// ctx there would cancel nothing but the shape of the call.
func PeerLinkByID(ctx context.Context, db *sql.DB, id int64) (*PeerLink, error) {
	l, err := scanPeerLink(db.QueryRowContext(ctx, peerLinkByIDSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return l, err
}

// PeerLinkOwnHash reads the stored own digest (the handshake verifier's
// HMAC key). Never part of the public view.
func PeerLinkOwnHash(db *sql.DB, id int64) (string, error) {
	var h string
	err := db.QueryRow(`SELECT own_hash FROM peering_links WHERE id=?`, id).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return h, err
}

// PeerLinkPeerToken reads the verbatim partner token — the secret this
// side PRESENTS in the handshake. Exported for the fed package only in
// spirit: like HubConnection's token it never rides any API view.
func PeerLinkPeerToken(db *sql.DB, id int64) (string, error) {
	var t string
	err := db.QueryRow(`SELECT peer_token FROM peering_links WHERE id=?`, id).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return t, err
}

// ctx (#187): this is a federation read on a request path — the admin link
// list (GET /api/admin/peering/links) — so it must stop with the reader
// instead of finishing on a pooled connection nobody waits for. The other
// caller is the peering handshake matcher, which has no request to hang a
// ctx on and passes context.Background() (see internal/fed/peering.go).
func ListPeerLinks(ctx context.Context, db *sql.DB) ([]PeerLink, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+peerLinkCols+`, `+peerLinkShareCounts+`
		FROM peering_links p ORDER BY p.name, p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PeerLink{}
	for rows.Next() {
		var sharedModels, sharedGroups int
		l, err := scanPeerLink(rows, &sharedModels, &sharedGroups)
		if err != nil {
			return nil, err
		}
		l.SharedModels, l.SharedGroups = sharedModels, sharedGroups
		out = append(out, *l)
	}
	return out, rows.Err()
}

// ListDialablePeerLinks lists the links this side must run a dialer for:
// enabled, direction=dialer, AND holding a partner token (a link created
// before the token swap cannot present a proof — it starts dialing when
// the PATCH lands the token).
func ListDialablePeerLinks(db *sql.DB) ([]PeerLink, error) {
	rows, err := db.Query(`SELECT `+peerLinkCols+` FROM peering_links p
		WHERE p.enabled=1 AND p.direction=? AND p.peer_token != '' ORDER BY p.id`, PeerDirDialer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PeerLink{}
	for rows.Next() {
		l, err := scanPeerLink(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

// PeerLinkPatch is a partial edit. Every field is optional; nil keeps the
// stored value. An edit to URL/direction/token/enabled takes the link
// down both ways (the API layer kicks the live channel; the partner's
// channel then dies and its link goes offline — unilateral revocation).
type PeerLinkPatch struct {
	Name       *string
	PartnerURL *string
	Direction  *string
	PeerToken  *string
	Enabled    *bool
}

// UpdatePeerLink applies a partial edit inside ONE transaction (#136): the
// read and the write must not be two separate implicit transactions, or a
// concurrent PATCH silently reverts the other's fields — the UPDATE writes
// every column from the snapshot it read, so a rename racing a revocation
// (enabled=false) could write enabled=1 back from a stale snapshot and even
// restart the dialer the operator just disabled. BEGIN IMMEDIATE (DSN
// _txlock) serializes writers, and the re-read inside the tx sees every write
// that committed before the lock — the same #72 shape UpdateHubConnection
// uses.
func UpdatePeerLink(db *sql.DB, id int64, p PeerLinkPatch) (*PeerLink, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	cur, err := peerLinkByIDQ(tx, id)
	if err != nil {
		return nil, err
	}
	name, url, dir, tok, enabled := cur.Name, cur.PartnerURL, cur.Direction, "", cur.Enabled
	if p.Name != nil {
		name = strings.TrimSpace(*p.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: link name is required", ErrPeerLinkConfig)
		}
	}
	if p.Direction != nil {
		dir = *p.Direction
		switch dir {
		case PeerDirDialer, PeerDirListener:
		default:
			return nil, fmt.Errorf("%w: direction must be dialer or listener", ErrPeerLinkConfig)
		}
	}
	if p.PartnerURL != nil {
		// #90: an empty partner_url is a legitimate LISTENER state (the
		// partner dials THIS box; their address arrives later). Whether the
		// resulting state is dialable is decided once, by the effective-state
		// guard below — this block only resolves the value.
		if strings.TrimSpace(*p.PartnerURL) == "" {
			url = ""
		} else if url, err = validatePeerLinkURL(*p.PartnerURL); err != nil {
			return nil, err
		}
	}
	// Effective-state guard (#90 review): after this PATCH lands — absent
	// fields keep their stored values — a dialer link must have a URL to
	// dial, or its dialer sits in a permanent redial backoff. This catches
	// BOTH ways of getting there: clearing the URL on a dialer, and a
	// DIRECTION-ONLY flip of a URL-less listener to dialer (neither half
	// alone is illegal; the combination is).
	if dir == PeerDirDialer && strings.TrimSpace(url) == "" {
		return nil, fmt.Errorf("%w: partner_url is required for a dialer link — this box dials the partner", ErrPeerLinkConfig)
	}
	if p.PeerToken != nil {
		tok = strings.TrimSpace(*p.PeerToken)
		if tok == "" {
			return nil, fmt.Errorf("%w: the partner's link token is required", ErrPeerLinkConfig)
		}
	}
	if p.Enabled != nil {
		enabled = *p.Enabled
	}
	sets := []string{"name=?", "partner_url=?", "direction=?", "enabled=?", "updated_at=?"}
	args := []any{name, url, dir, b2i(enabled), now()}
	if tok != "" {
		sets = append(sets, "peer_token=?")
		args = append(args, tok)
	}
	args = append(args, id)
	if _, err := tx.Exec(`UPDATE peering_links SET `+strings.Join(sets, ", ")+` WHERE id=?`, args...); err != nil {
		return nil, err
	}
	l, err := peerLinkByIDQ(tx, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return l, nil
}

// RotatePeerLinkToken mints a fresh own token (shown once). The old proof
// dies with the row update: the partner's stored copy of the OLD token no
// longer verifies, so the API layer must kick the live channel AND the
// partner must swap in the new token (re-link needs a fresh swap).
func RotatePeerLinkToken(db *sql.DB, id int64) (string, error) {
	plain, hash, err := auth.GeneratePeerToken()
	if err != nil {
		return "", err
	}
	res, err := db.Exec(`UPDATE peering_links SET own_hash=?, updated_at=? WHERE id=?`, hash, now(), id)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n == 0 {
		return "", ErrNotFound
	}
	return plain, nil
}

func DeletePeerLink(db *sql.DB, id int64) error {
	res, err := db.Exec(`DELETE FROM peering_links WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetPeerLinkState runs the state machine:
//
//	pending ──handshake ok──▶ connected ◀──rehandshake── offline
//	                             │
//	                             └──channel died──▶ offline
//
// →connected is allowed from any state (first handshake, or a reconnect;
// same-state writes are idempotent for racing connect/disconnect events).
// →offline is only honest from connected: a link that never handshaked
// stays pending ("configured, never came up") — that distinction is the
// whole point of the explicit state. →pending is never a runtime move.
func SetPeerLinkState(db *sql.DB, id int64, state string) error {
	switch state {
	case PeerLinkConnected:
		res, err := db.Exec(`UPDATE peering_links SET state=?, updated_at=? WHERE id=?`,
			state, now(), id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		return nil
	case PeerLinkOffline:
		res, err := db.Exec(`UPDATE peering_links SET state=?, updated_at=? WHERE id=? AND state=?`,
			state, now(), id, PeerLinkConnected)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		// Zero rows: either already offline (idempotent — the death of an
		// old channel after a fresh one came up must not error) or the
		// link never reached connected (refused: pending must stay honest).
		var cur string
		if err := db.QueryRow(`SELECT state FROM peering_links WHERE id=?`, id).Scan(&cur); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if cur == PeerLinkOffline {
			return nil
		}
		if cur == PeerLinkConnected {
			// #136: a reconnect committed between the guarded UPDATE and this
			// re-read (SetPeerLinkState(→connected) is allowed from any state
			// and runs on another pooled connection). The UPDATE saw the
			// pre-reconnect state and matched nothing; the honest outcome is
			// "a live channel exists, this disconnect event lost the race" —
			// NOT the old error, which claimed "never handshaked", the exact
			// opposite of the truth.
			return nil
		}
		return fmt.Errorf("%w: link %d cannot go offline from %s (never handshaked)", ErrPeerLinkConfig, id, cur)
	default:
		return fmt.Errorf("%w: state %q cannot be set at runtime", ErrPeerLinkConfig, state)
	}
}

// TouchPeerLink records liveness bookkeeping (channel sweep). The identity
// columns follow the empty-means-UNCHANGED rule (#232): every caller feeds
// this the sanitized fed_name/version of the partner's handshake, and a frame
// that omits the field (fed_name is omitempty on the wire — a legal shape
// for a conforming partner) sanitizes to "". An unconditional write would
// let ONE such handshake blank a previously stored name, and the link's
// slug — PeerLinkSlug(partner_name), the namespace every materialized row
// and every relayed global name derives from — would move on the next push,
// renaming entries the spokes already know. Treating empty as "no new
// information" keeps the last-known identity; a NON-empty report still
// overwrites (the rule is preserve-on-omission, never frozen). The guard
// rides INSIDE the single UPDATE (#250 lineage): one statement, no
// check-then-act window, and every current and future caller is covered at
// the one choke point — TouchPeerLink is the only writer of partner_name
// (the admin API never patches it). last_seen/updated_at are liveness, not
// identity: they always land.
func TouchPeerLink(db *sql.DB, id int64, lastSeen, version, partnerName string) error {
	res, err := db.Exec(`UPDATE peering_links SET last_seen=?,
		version=CASE WHEN ?='' THEN version ELSE ? END,
		partner_name=CASE WHEN ?='' THEN partner_name ELSE ? END,
		updated_at=? WHERE id=?`,
		lastSeen, version, version, partnerName, partnerName, now(), id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// PeerLinkAuthState reports the live revocation facts for the ≤30 s sweep:
// a link row that is gone or disabled closes the channel ("revoked"), the
// same contract as PeerAuthState for spokes.
func PeerLinkAuthState(db *sql.DB, linkID int64) (exists, enabled bool, err error) {
	var en int
	err = db.QueryRow(`SELECT enabled FROM peering_links WHERE id=?`, linkID).Scan(&en)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, en != 0, nil
}

// ---------------------------------------------------------------- share list

// SetPeerLinkShare replaces the link's share list wholesale. Every id must
// name a LOCAL row: synthetic (materialized) models and federated groups
// are refused — that refusal is the depth cap enforced at the write door,
// on top of the read-side filters (a hub advertises only its local share
// list, never link-learned rows).
func SetPeerLinkShare(db *sql.DB, linkID int64, modelIDs, groupIDs []int64) error {
	// Dedupe first: a body like {"model_ids":[7,7]} would otherwise hit the
	// PRIMARY KEY (link_id, model_id) and surface a raw SQLite constraint
	// error (which the API maps to a 500) for what is ordinary malformed
	// admin input. A repeated id names one share, so collapsing is the honest
	// interpretation.
	modelIDs = dedupeIDs(modelIDs)
	groupIDs = dedupeIDs(groupIDs)
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := peerLinkByIDQ(tx, linkID); err != nil {
		return err
	}
	if err := applyPeerLinkShare(tx, linkID, modelIDs, groupIDs); err != nil {
		return err
	}
	return tx.Commit()
}

// SetPeerLinkSharePatch applies a patch-shaped share update: a nil half
// keeps the stored half, resolved INSIDE this transaction. The handler used
// to read the list, overlay the body and write both halves back — two
// separate transactions, so two concurrent partial PUTs each merged a stale
// half and whichever committed last silently reverted the other, invisibly
// to its own response (#135). Returns the resolved halves so the caller's
// audit line names what actually landed.
func SetPeerLinkSharePatch(db *sql.DB, linkID int64, modelIDs, groupIDs *[]int64) ([]int64, []int64, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	if _, err := peerLinkByIDQ(tx, linkID); err != nil {
		return nil, nil, err
	}
	m, g := []int64{}, []int64{}
	if modelIDs != nil {
		m = *modelIDs
	}
	if groupIDs != nil {
		g = *groupIDs
	}
	if modelIDs == nil || groupIDs == nil {
		curM, curG, err := peerLinkShareTx(tx, linkID)
		if err != nil {
			return nil, nil, err
		}
		if modelIDs == nil {
			m = curM
		}
		if groupIDs == nil {
			g = curG
		}
	}
	m, g = dedupeIDs(m), dedupeIDs(g)
	if err := applyPeerLinkShare(tx, linkID, m, g); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return m, g, nil
}

// peerLinkShareTx reads the link's share list inside an open transaction —
// the patch setter's defaulting step must see the same snapshot the write
// lands on (the standalone PeerLinkShare is the read-only sibling).
func peerLinkShareTx(tx *sql.Tx, linkID int64) (modelIDs, groupIDs []int64, err error) {
	mrows, err := tx.Query(`SELECT model_id FROM peering_share_models WHERE link_id=? ORDER BY model_id`, linkID)
	if err != nil {
		return nil, nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var id int64
		if err := mrows.Scan(&id); err != nil {
			return nil, nil, err
		}
		modelIDs = append(modelIDs, id)
	}
	if err := mrows.Err(); err != nil {
		return nil, nil, err
	}
	mrows.Close()
	grows, err := tx.Query(`SELECT group_id FROM peering_share_groups WHERE link_id=? ORDER BY group_id`, linkID)
	if err != nil {
		return nil, nil, err
	}
	defer grows.Close()
	for grows.Next() {
		var id int64
		if err := grows.Scan(&id); err != nil {
			return nil, nil, err
		}
		groupIDs = append(groupIDs, id)
	}
	return modelIDs, groupIDs, grows.Err()
}

// applyPeerLinkShare writes one resolved share list on an open transaction
// (shared by the wholesale replace and the patch setter): every id must
// name a LOCAL row — the depth-cap refusal lives here.
func applyPeerLinkShare(tx *sql.Tx, linkID int64, modelIDs, groupIDs []int64) error {
	if _, err := tx.Exec(`DELETE FROM peering_share_models WHERE link_id=?`, linkID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM peering_share_groups WHERE link_id=?`, linkID); err != nil {
		return err
	}
	for _, mid := range modelIDs {
		var one int
		err := tx.QueryRow(`SELECT 1 FROM models m JOIN backends b ON b.id=m.backend_id
			WHERE m.id=? AND NOT (`+syntheticWhereB+`)`, mid).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: model %d does not exist or is a federated (materialized) row — only local models may be shared on a link", ErrPeerLinkConfig, mid)
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO peering_share_models(link_id, model_id) VALUES(?,?)`, linkID, mid); err != nil {
			return err
		}
	}
	for _, gid := range groupIDs {
		var one int
		err := tx.QueryRow(`SELECT 1 FROM model_groups WHERE id=? AND federated=0`, gid).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: group %d does not exist or is a federated group — only local groups may be shared on a link", ErrPeerLinkConfig, gid)
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO peering_share_groups(link_id, group_id) VALUES(?,?)`, linkID, gid); err != nil {
			return err
		}
	}
	return nil
}

// dedupeIDs collapses repeated ids preserving first-seen order (nil stays
// nil). Used by SetPeerLinkShare so a duplicated id in the request body is
// one share, not a PRIMARY KEY collision.
func dedupeIDs(ids []int64) []int64 {
	if len(ids) < 2 {
		return ids
	}
	seen := make(map[int64]struct{}, len(ids))
	out := ids[:0:0]
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// PeerLinkShare reads the link's share list (model ids, group ids).
//
// ctx (#187): the share editor is an admin read on the request path, so
// it stops with the reader instead of finishing on a pooled connection.
func PeerLinkShare(ctx context.Context, db *sql.DB, linkID int64) (modelIDs, groupIDs []int64, err error) {
	mrows, err := db.QueryContext(ctx, `SELECT model_id FROM peering_share_models WHERE link_id=? ORDER BY model_id`, linkID)
	if err != nil {
		return nil, nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var id int64
		if err := mrows.Scan(&id); err != nil {
			return nil, nil, err
		}
		modelIDs = append(modelIDs, id)
	}
	if err := mrows.Err(); err != nil {
		return nil, nil, err
	}
	// #267: close between the phases even though exhaustion already released
	// the connection (database/sql closes drained rows at io.EOF) — the tx
	// sibling peerLinkShareTx has always done this, and an explicit close
	// keeps the one-connection-at-a-time shape textual, not just semantic.
	mrows.Close()
	grows, err := db.QueryContext(ctx, `SELECT group_id FROM peering_share_groups WHERE link_id=? ORDER BY group_id`, linkID)
	if err != nil {
		return nil, nil, err
	}
	defer grows.Close()
	for grows.Next() {
		var id int64
		if err := grows.Scan(&id); err != nil {
			return nil, nil, err
		}
		groupIDs = append(groupIDs, id)
	}
	return modelIDs, groupIDs, grows.Err()
}

// ShareCandidate is one row a share editor can offer: id to store, name to
// show, and whether it is currently enabled (disabled rows are listed —
// the editor is an inventory, and the push filters them out).
type ShareCandidate struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// PeerLinkShareCandidates lists what MAY go on a link's share list: local
// (non-synthetic) models and local (non-federated) groups — the same
// local-only rule SetPeerLinkShare enforces at the write door, so the
// editor can never offer a row the save would refuse.
func PeerLinkShareCandidates(ctx context.Context, db *sql.DB) (models, groups []ShareCandidate, err error) {
	// #298: m.id secondary — cross-backend name twins must not reshuffle
	// the editor's inventory between loads. (The groups leg orders by
	// model_groups.name, globally UNIQUE since 0010 — cannot tie.)
	mrows, err := db.QueryContext(ctx, `SELECT m.id, m.name, m.enabled FROM models m
		JOIN backends b ON b.id=m.backend_id
		WHERE NOT (`+syntheticWhereB+`) ORDER BY m.name, m.id`)
	if err != nil {
		return nil, nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var c ShareCandidate
		var en int
		if err := mrows.Scan(&c.ID, &c.Name, &en); err != nil {
			return nil, nil, err
		}
		c.Enabled = en != 0
		models = append(models, c)
	}
	if err := mrows.Err(); err != nil {
		return nil, nil, err
	}
	mrows.Close() // #267: explicit phase boundary — see PeerLinkShare
	grows, err := db.QueryContext(ctx, `SELECT id, name, enabled FROM model_groups
		WHERE federated=0 ORDER BY name`)
	if err != nil {
		return nil, nil, err
	}
	defer grows.Close()
	for grows.Next() {
		var c ShareCandidate
		var en int
		if err := grows.Scan(&c.ID, &c.Name, &en); err != nil {
			return nil, nil, err
		}
		c.Enabled = en != 0
		groups = append(groups, c)
	}
	return models, groups, grows.Err()
}

// PeerLinkSharedRows resolves a link's share list to {id,name,enabled} rows
// for the editor's "what is ON" view (the ids come from PeerLinkShare; this
// names them). Rows deleted out from under the list simply vanish — the FK
// cascade makes that impossible through this API, but a hand-edited DB must
// not 500 the editor.
func PeerLinkSharedRows(ctx context.Context, db *sql.DB, linkID int64) (models, groups []ShareCandidate, err error) {
	// #298: m.id secondary — the share PK scan delivers the tie in id
	// order today, but the listing must not depend on that plan.
	mrows, err := db.QueryContext(ctx, `SELECT m.id, m.name, m.enabled FROM models m
		JOIN peering_share_models s ON s.model_id=m.id WHERE s.link_id=? ORDER BY m.name, m.id`, linkID)
	if err != nil {
		return nil, nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var c ShareCandidate
		var en int
		if err := mrows.Scan(&c.ID, &c.Name, &en); err != nil {
			return nil, nil, err
		}
		c.Enabled = en != 0
		models = append(models, c)
	}
	if err := mrows.Err(); err != nil {
		return nil, nil, err
	}
	mrows.Close() // #267: explicit phase boundary — see PeerLinkShare
	grows, err := db.QueryContext(ctx, `SELECT g.id, g.name, g.enabled FROM model_groups g
		JOIN peering_share_groups s ON s.group_id=g.id WHERE s.link_id=? ORDER BY g.name`, linkID)
	if err != nil {
		return nil, nil, err
	}
	defer grows.Close()
	for grows.Next() {
		var c ShareCandidate
		var en int
		if err := grows.Scan(&c.ID, &c.Name, &en); err != nil {
			return nil, nil, err
		}
		c.Enabled = en != 0
		groups = append(groups, c)
	}
	return models, groups, grows.Err()
}

// PeerLinkSharesModel is the serve-side gate: may this link use this local
// model? (The share list replaces fed_visibility for the peering
// principal — user allowlists are never bent to a new principal.)
//
// #205: the gate runs on the REQUEST's ctx — it is the one federation read on
// the /v1 serve path, and a peer that hangs up mid-request must give its
// pooled connection back instead of finishing a verdict nobody will act on
// (the pool is 4; #187 did the same for every admin read).
//
// A cancelled ctx is NOT an answer. Only sql.ErrNoRows reads as "not shared";
// every other failure — context.Canceled included — comes back as an error,
// because "this model is not shared with you" is a policy verdict the request
// never got to make. The caller keeps that distinction: proxy.fedShareVisible
// wraps a non-nil err and handle() answers 500 for it, while the 403 is
// reserved for a real denial — so a disconnect can never be logged or seen as
// a revocation. (database/sql checks the ctx before it takes a connection at
// all, so a caller that was already gone never runs the query: pinned by
// TestPeerLinkSharesModelCancelIsNotADenial.)
func PeerLinkSharesModel(ctx context.Context, db *sql.DB, linkID, modelID int64) (bool, error) {
	var one int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM peering_share_models WHERE link_id=? AND model_id=?`,
		linkID, modelID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// PeerLinkShareModels builds the catalog push set for one link: the shared
// LOCAL models that are servable (model AND backend enabled). The Owner
// column is selected only to satisfy the shared catalogModelCols list and is
// blanked before the frame is built (#136): usernames never cross a peering
// link, so the frame carries no owner segment and rows land as
// <partner-slug>/<model>. Do NOT delete the blanking as dead code — the
// LEFT JOIN users o is what feeds c.Owner.
func PeerLinkShareModels(db *sql.DB, linkID int64) ([]CatalogShareableModel, error) {
	// #298: m.id secondary — the push set must not reorder same-name
	// rows between builds (the share-PK scan delivers id order today;
	// the contract now lives in the query text, not the plan).
	rows, err := db.Query(`SELECT `+catalogModelCols+` FROM models m
		JOIN backends b ON b.id=m.backend_id
		LEFT JOIN users o ON o.id=b.owner_user_id
		JOIN peering_share_models s ON s.model_id=m.id
		WHERE s.link_id=? AND m.enabled=1 AND b.enabled=1 AND NOT (`+syntheticWhereB+`)
		ORDER BY m.name, m.id`, linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CatalogShareableModel{}
	for rows.Next() {
		c, err := scanCatalogModel(rows)
		if err != nil {
			return nil, err
		}
		c.Owner = ""
		out = append(out, c)
	}
	return out, rows.Err()
}

// PeerLinkShareGroups builds the link's shared-group frames: only groups
// explicitly listed, enabled, local (federated=0), with servable LOCAL
// members only (a federated or materialized member never rides a peering
// frame — the same depth cap as the model list).
func PeerLinkShareGroups(db *sql.DB, linkID int64) ([]CatalogGroup, error) {
	rows, err := db.Query(`SELECT g.name, m.name, gm.weight
		FROM model_groups g
		JOIN peering_share_groups s ON s.group_id=g.id
		JOIN model_group_members gm ON gm.group_id=g.id
		JOIN models m ON m.id=gm.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE s.link_id=? AND g.enabled=1 AND m.enabled=1 AND b.enabled=1
			AND g.federated=0 AND NOT (`+syntheticWhereB+`)
		ORDER BY g.name, gm.position, gm.model_id`, linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CatalogGroup{}
	idx := map[string]int{}
	for rows.Next() {
		var gname, mname string
		var w float64
		if err := rows.Scan(&gname, &mname, &w); err != nil {
			return nil, err
		}
		i, ok := idx[gname]
		if !ok {
			idx[gname] = len(out)
			out = append(out, CatalogGroup{Name: gname})
			i = idx[gname]
		}
		out[i].Members = append(out[i].Members, FedGroupMember{ModelName: mname, Weight: w})
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- virtual account

// PeerLinkVirtualID is the ledger identity of one peering partner — the
// org on the other end of the link (the #23 FedVirtualUserID pattern: a
// negative id, never a users row, no login, no key). The band is disjoint
// from FedVirtualUserID (-1) and FedConnVirtualID (-1-connID, i.e. -2 and
// down): link ids map at -1e9 and below, a range no connection id will
// ever reach. ALL partner-side consumption charges here; the red limit on
// the account is the org-level cap.
func PeerLinkVirtualID(linkID int64) int64 { return -1_000_000_000 - linkID }

// InPeerLinkBand reports whether a user id is a peering virtual account.
func InPeerLinkBand(userID int64) bool { return userID <= -1_000_000_000 }

// PeerLinkVirtualLinkID is the inverse of PeerLinkVirtualID: the local
// peering_links id a partner account was built from (the band a labeler has
// already recognised with InPeerLinkBand).
func PeerLinkVirtualLinkID(id int64) int64 { return -1_000_000_000 - id }

// peerLabelPrefix is the fixed half of PeerLinkVirtualUser. A constant (not an
// inline literal) so ReservedUserLabel can reserve the whole family.
const peerLabelPrefix = "Peer: "

// PeerLinkVirtualUser is that account's display label: "Peer: <partner>".
// The partner's real usernames NEVER cross the link — the org is the
// principal here, so the label is the partner hub's name, nothing more.
func PeerLinkVirtualUser(name string) string { return peerLabelPrefix + name }

// PeerLinkNames maps link id → display name (partner name when the
// handshake reported one, else the admin's link label).
//
// ctx (#187): same reason as HubConnectionNames — it is one of the two
// reads the ledger's labeler warms itself with, on the stats path.
func PeerLinkNames(ctx context.Context, db *sql.DB) (map[int64]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, name, partner_name FROM peering_links`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var name, pname string
		if err := rows.Scan(&id, &name, &pname); err != nil {
			return nil, err
		}
		if pname != "" {
			out[id] = pname
		} else {
			out[id] = name
		}
	}
	return out, rows.Err()
}

// fedPeerLinkModels is one link's model set: every model row this box serves
// through the link's synthetic backend. base_url is NOT unique, so the set is the
// union over every backend that carries the URL — the same set the old join form
// reached through b.base_url=?.
const fedPeerLinkModels = `SELECT m.id FROM models m JOIN backends b ON b.id=m.backend_id WHERE b.base_url=?`

// fedPeerServedFold builds the served fold as ONE statement whose two arms each
// get an access path of their own, and returns it with its args in placeholder
// order (#196). It folds the same two shapes the old single query folded:
//
//   - arm 1, plain local rows: this box's own users (user_id > 0, no
//     fed_direction) routed to the partner, attributed to the link by the row's
//     serving model — the #169 identity when one exists, the row's own model_id
//     when it does not;
//   - arm 2, stamped transit rows: fed_direction='served' AND fed_link_id=link.
//
// WHY IT MOVED. The fold was one query with the two shapes OR-ed across three
// LEFT JOINs (usage_log → model_identity → models → backends). A disjunction over
// joined columns is not seekable, so the planner walked EVERY row of the window
// through idx_usage_ts and, to test arm 1, resolved the serving model of every
// one of them with three index seeks (identity by uid, models by rowid, backends
// by rowid). Measured on a 300 k-row / 90-day fixture: 270 ms at a month window,
// and no index helps it — 0047's idx_usage_link_ts cannot be picked when the
// fed_link_id test is buried inside an OR, which is exactly what 0047's own
// header says happens to a reader that does that.
//
// Split, each arm is cheap for a different reason:
//
//   - arm 2 is `fed_link_id=? AND ts>=?`, which is what idx_usage_link_ts seeks:
//     1.3 ms, and the stamped rows no longer walk the window at all;
//   - arm 1 still walks the window — nothing indexes usage_log.model_id and its
//     rows carry no federation stamp, so no index can find them — but it stops
//     paying a catalog walk per row. The link's model set is evaluated once per
//     COPY OF THE SET, not once per row: the text below spells the set out three
//     times, and EXPLAIN QUERY PLAN shows three LIST SUBQUERYs, each building its
//     own index and bloom filter (`CREATE BLOOM FILTER`) before the walk starts, so
//     a row is tested against a ready filter instead of joining the catalog. The
//     per-row identity seek survives only for the handful of rows whose own
//     model_id is already on the link (the correlated NOT EXISTS); the first
//     disjunct's uid set is a separate one-off `SCAN mi` of the whole identity
//     table (~6 ms at 60 k identity rows), not a seek. 270 → 173 ms at a month
//     window, and that is the floor: the bare window walk (a COUNT(*) over the
//     same window, nothing else) measured ~130–165 ms across two independent runs
//     and the fold lands ~20–40 ms above it, so what is left is the walk, not the
//     fold's own work.
//
// UNION ALL, not UNION. The arms are disjoint by construction — a row's
// fed_direction is either the empty string or 'served', never both — so no row is
// counted twice, while each arm returns exactly ONE aggregate row that a UNION
// would de-duplicate whenever the two arms agree digit for digit, silently
// dropping one side of the credit. TestFedPeerRedCheckServedArmsAreDisjoint pins
// both halves of that.
//
// Arm 1's model test is the old COALESCE rewritten as set membership. Writing S
// for the link's model set, the old predicate kept a row when
// backend_of(COALESCE(mi.model_id, u.model_id)) was the link's backend, mi being
// the unique identity row for u.model_uid. model_identity.model_id is NOT NULL,
// so the fallback happens exactly when there is no identity row at all:
//
//	u.model_uid ∈ {uids whose identity points into S}        (the identity decides)
//	OR (u.model_id ∈ S AND (u.model_uid IS NULL OR no identity row for that uid
//	    points outside S))                                   (the row's own model decides)
//
// Row for row: an identity that exists always wins — including one pointing at a
// dead row (model_id 0, which is in no S) — and the row's own model_id is only
// consulted when no identity outranks it. That is also why the CORRELATED identity
// seek is off the hot path: it runs only for rows already on the link. (The first
// disjunct's `SCAN mi` is a per-statement build of the uid set, not a per-row seek
// — see the cost note above.)
//
// Two schema facts hold this equivalence up, both from 0045:
//
//   - `model_identity.model_id` is NOT NULL, so the COALESCE falls back to the
//     row's own model_id exactly when there is no identity row — which is what the
//     two disjuncts assume;
//   - `model_identity.uid` is the table's PRIMARY KEY, i.e. UNIQUE, so a usage row
//     joins to AT MOST ONE identity row. That is what makes the old `COUNT(*)` a
//     count of usage rows at all — the same argument that keeps the two UNION ALL
//     arms from double-counting. If uid ever became non-unique, one row could match
//     two identities and the old join would count it twice while this membership
//     still counted it once — silently, and the number feeds the red limit. A
//     schema change there must revisit this fold; the old-form differential in
//     TestFedPeerRedCheckServedFoldMatchesJoinForm is where such a change would
//     first disagree.
//
// TestFedPeerRedCheckServedFoldMatchesJoinForm is the differential pin.
func fedPeerServedFold(linkID int64, since, until string) (string, []any) {
	upper, upperArgs := untilBound("u.ts", until)
	url := PeerBackendURLLink(linkID)
	query := `SELECT ` + fedCountAggs + ` FROM usage_log u
		WHERE u.fed_direction='' AND u.user_id>0 AND u.ts>=?` + upper + `
		  AND (u.model_uid IN (SELECT mi.uid FROM model_identity mi
		                        WHERE mi.model_id IN (` + fedPeerLinkModels + `))
		       OR (u.model_id IN (` + fedPeerLinkModels + `)
		           AND (u.model_uid IS NULL OR NOT EXISTS (
		                 SELECT 1 FROM model_identity mi
		                  WHERE mi.uid = u.model_uid
		                    AND mi.model_id NOT IN (` + fedPeerLinkModels + `)))))
		UNION ALL
		SELECT ` + fedCountAggs + ` FROM usage_log u
		WHERE u.fed_direction='served' AND u.fed_link_id=? AND u.ts>=?` + upper
	args := append([]any{since}, upperArgs...)
	args = append(args, url, url, url, linkID, since)
	return query, append(args, upperArgs...)
}

// FedPeerRedCheck answers whether the partner org behind one link is over
// the red limit right now (the org-level cap, ticket #46). The virtual
// account has no users row, so there is no role exemption and no
// per-account override: the GLOBAL limit applies. Net folds exactly two
// honest sides of the link:
//
//   - consumed: stamped rows this box wrote charging the partner's virtual
//     account (their consumption of our capacity), keyed by fed_link_id;
//   - served: this box's own local consumption of the partner's capacity
//     (plain unstamped rows on the link's synthetic backend) — the credit
//     side that makes contribute-to-consume work across orgs. Folded by
//     fedPeerServedFold, which is two index-friendly arms rather than one
//     OR-ed join (#196); the numbers and the equivalence argument are there.
//
// ctx is the proxy red gate's singleflight runner context — deadline-bound
// per flight, shared by every waiter of that link's verdict, never a
// waiter's request ctx (the same contract FedRedCheck carries; #204
// converted this read alongside the user one, because the abandonment it
// removes is identical and the gate's bound is the same wall).
func FedPeerRedCheck(ctx context.Context, db *sql.DB, cfg FedRedLimitConfig, linkID int64, now time.Time) (blocked bool, retry time.Duration, err error) {
	if cfg.Limit < 0 {
		return false, 0, nil // red limit off
	}
	since, until, retry := FedRedWindowBounds(cfg.Window, now)
	var served, consumed FedCounts
	consumedArgs := append([]any{linkID, since}, untilArgs(until)...)
	if err := db.QueryRowContext(ctx, `SELECT `+fedCountAggs+` FROM usage_log
		WHERE fed_direction='consumed' AND fed_link_id=? AND ts>=?`+untilSQL(until),
		consumedArgs...).Scan(&consumed.Requests, &consumed.Prompt,
		&consumed.Completion, &consumed.Cached, &consumed.CacheWrite, &consumed.CostMicro); err != nil {
		return false, 0, err
	}
	// Served folds two honest shapes of "this box consumed the partner's
	// capacity": plain local rows on the link's synthetic backend (this
	// box's own users routed to the partner), and stamped 'served' rows
	// keyed by fed_link_id (this box's hub transit crediting the partner
	// for serving one of its spokes). Both are capacity the partner gave
	// this box; both buy the partner's cap back. One statement, two arms —
	// see fedPeerServedFold for why the shape is what it is (#196).
	servedQuery, servedArgs := fedPeerServedFold(linkID, since, until)
	rows, err := db.QueryContext(ctx, servedQuery, servedArgs...)
	if err != nil {
		return false, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var c FedCounts
		if err := rows.Scan(&c.Requests, &c.Prompt, &c.Completion,
			&c.Cached, &c.CacheWrite, &c.CostMicro); err != nil {
			return false, 0, err
		}
		addFedCounts(&served, c)
	}
	if err := rows.Err(); err != nil {
		return false, 0, err
	}
	if cfg.Unit == FedRedUnitTokens {
		net := float64(served.Prompt+served.Completion) - float64(consumed.Prompt+consumed.Completion)
		return net < -cfg.Limit, retry, nil
	}
	netMicro := served.CostMicro - consumed.CostMicro
	return float64(netMicro) < -cfg.Limit*1e6, retry, nil
}

func untilSQL(until string) string {
	if until == "" {
		return ""
	}
	return ` AND ts<?`
}

func untilArgs(until string) []any {
	if until == "" {
		return nil
	}
	return []any{until}
}

// LinkGlobalNames reads the materialized rows' canonical names for one
// link's backend (frame name → global name), so the hub can relay its
// learned entries to its own spokes under the SAME string it uses
// (hub-side global naming, mirror of PeerGlobalNames). The frame-name key
// prefers fed_wire_name (#52): the alias may be an admin's local nickname,
// which must never travel to another box. Rows with no wire name at all
// (neither column) stay out of the map, as before.
func LinkGlobalNames(db *sql.DB, linkID int64) (map[string]string, error) {
	rows, err := db.Query(`SELECT COALESCE(NULLIF(fed_wire_name,''), alias), name FROM models
		WHERE backend_id=(SELECT id FROM backends WHERE base_url=?)
		  AND COALESCE(NULLIF(fed_wire_name,''), alias, '') != ''`,
		PeerBackendURLLink(linkID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var wire, name string
		if err := rows.Scan(&wire, &name); err != nil {
			return nil, err
		}
		out[wire] = name
	}
	return out, rows.Err()
}

// LinkModel resolves a name to this box's materialized row for one
// peering link (the peer://p<link> backend) — the link mirror of
// FedPeerModel, used by the hub to attribute spoke→link transit traffic
// to the row its own catalog carries. nil (no error) when no such row
// exists: the partner may have un-shared the model mid-flight.
func LinkModel(db *sql.DB, linkID int64, name string) (*Model, error) {
	row := db.QueryRow(`SELECT `+modelCols+` FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.name=? AND b.base_url=?`, name, PeerBackendURLLink(linkID))
	m, err := scanModel(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

// PeerLinkSlug is the namespace segment a partner's models land under on
// THIS box: the partner's federation name sanitized exactly like every
// other federation slug (HubOwnSlug's rule), so per-org namespaces fall
// out of the existing canonical naming. The fallback names the bucket
// honestly when the handshake never reported a name.
func PeerLinkSlug(name string) string {
	if s := sanitizeSlug(name); s != "" {
		return s
	}
	return "partner"
}

// PeerLinkPartnerName reads the partner's reported federation name (the
// virtual account label; falls back to the link name at the call site).
func PeerLinkPartnerName(db *sql.DB, linkID int64) (string, error) {
	var name, pname string
	err := db.QueryRow(`SELECT name, partner_name FROM peering_links WHERE id=?`, linkID).Scan(&name, &pname)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if pname != "" {
		return pname, nil
	}
	return name, nil
}
