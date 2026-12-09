// Federation store layer (plan 2026-11-22-relay-federation, task 1):
// instance role in the settings table (plus, since ticket #24, the spoke's
// hub-connection list in hub_connections — see hubconns.go), the peers
// registry (server tokens a spoke dials the hub with), and the per-model
// federation visibility switch with its allowlist.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"llm-relay/internal/auth"
)

// ---------------------------------------------------------------- settings

// Settings keys. federation_role is the instance mode and fed_name the hub's
// label. The spoke's dial-in config used to live here as hub_url/hub_token/
// hub_pin; ticket #24 moved it to the hub_connections table (a spoke dials a
// LIST of hubs now) and migration 0022 absorbed the old keys into the first
// connection row. FederationSettings still carries the triple: it mirrors the
// PRIMARY connection (the lowest id, i.e. the auto-migrated one) so the
// legacy single-hub API surface keeps working unchanged.
const (
	SettingFedRole = "federation_role"
	// SettingFedName is the hub's human-readable federation name
	// (ticket #22): public data (every logged-in user sees it in the top
	// bar), stored plaintext and only meaningful while role = hub.
	SettingFedName = "fed_name"

	FedRoleStandalone = "standalone"
	FedRoleHub        = "hub"
	FedRoleSpoke      = "spoke"
)

// FedNameMaxLen bounds the federation name (ticket #22). Generous for a
// display label, small enough that it never wraps the topbar chip. Exported
// so the self-service peer-name handler bounds its row to the same size
// (#135) — store.CreatePeer itself inserts the name verbatim.
const FedNameMaxLen = 64

// ErrFedConfig marks a validation failure on the federation settings
// (wrapped with the reason); the API maps it to 400.
var ErrFedConfig = errors.New("invalid federation config")

// FederationSettings is the instance role, the hub's federation name, and
// the spoke's PRIMARY dial-in config — a mirror of the first hub_connections
// row (ticket #24: the spoke's real config is the connection LIST; this view
// keeps the legacy single-hub API contract).
type FederationSettings struct {
	Role     string `json:"role"`
	HubURL   string `json:"hub_url"`
	HubToken string `json:"hub_token"`
	HubPin   string `json:"hub_pin"`
	// FedName is the hub's display name for the federation; set only
	// while role = hub, cleared by any other role (same rule as the
	// spoke dial-in config above).
	FedName string `json:"fed_name"`
}

func GetFederationSettings(db *sql.DB) (FederationSettings, error) {
	out := FederationSettings{Role: FedRoleStandalone}
	role, err := GetSetting(db, SettingFedRole)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return out, err
	}
	if role != "" {
		out.Role = role
	}
	if v, err := GetSetting(db, SettingFedName); err == nil {
		out.FedName = v
	} else if !errors.Is(err, ErrNotFound) {
		return out, err
	}
	if url, token, pin, ok, err := primaryDial(db); err != nil {
		return out, err
	} else if ok {
		out.HubURL, out.HubToken, out.HubPin = url, token, pin
	}
	return out, nil
}

// primaryDial reads the primary (lowest-id) connection's dial triple. ok is
// false when the spoke has no connection at all.
func primaryDial(db *sql.DB) (hubURL, token, pin string, ok bool, err error) {
	err = db.QueryRow(`SELECT hub_url, fed_token, hub_pin FROM hub_connections
		ORDER BY id LIMIT 1`).Scan(&hubURL, &token, &pin)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", false, nil
	}
	if err != nil {
		return "", "", "", false, err
	}
	return hubURL, token, pin, true, nil
}

// PutFederationSettings validates and persists the whole settings block.
// Leaving spoke mode drops every hub connection (a stale dial-in list must
// not survive a role change), and leaving hub mode clears the federation
// name (ticket #22 — the name belongs to the hub role). Live-safe semantics
// of the change (dropping channels, reconnecting) are the Manager's job —
// this just persists truth.
//
// Validation rules (#90): role=hub REQUIRES a non-empty fed_name (the
// federation identity every spoke/peer sees); role=spoke is savable with
// ZERO connections — a standby spoke that adds hubs afterwards through the
// connection endpoints. And since #217, role=spoke is REFUSED while any
// local (federated=0) group holds a non-local member: refuse, never clear
// or mutate — see assertSpokeMembershipLegal.
//
// The dial triple is the PRIMARY connection's view: a spoke PUT that carries
// a hub_url upserts that row (creating it when the spoke has none yet), which
// is what keeps the pre-#24 single-hub client working. A spoke PUT that
// carries no triple is a role/name save — the connection list is managed
// through its own endpoints, and a role save must not wipe it.
//
// One tx (repo rule: one logical block, one tx — cf. PutFedRedLimitConfig):
// the role key and the hub_connections mutation commit together, so a failed
// write can never leave the connection list dropped while the role still
// says spoke (a spoke with nothing to dial) or a new primary row under a
// role that was never saved.
func PutFederationSettings(db *sql.DB, in FederationSettings) error {
	in.Role = strings.TrimSpace(in.Role)
	switch in.Role {
	case FedRoleStandalone, FedRoleHub, FedRoleSpoke:
	default:
		return fmt.Errorf("%w: role must be standalone, hub or spoke", ErrFedConfig)
	}
	// The federation name (ticket #22): trimmed, ≤64 chars (runes, so a
	// non-ASCII label gets the same honest bound). It is a hub-side label:
	// any other role DROPS it (a client round-tripping a GET payload while
	// switching role away from hub must not be rejected over a value the
	// server is about to discard), and the length bound is validated
	// hub-only for the same reason. Since #90 the name is REQUIRED for a
	// hub: it is the identity every spoke and peer sees (the topbar chip,
	// the <slug>/<model> namespace), so an unnamed hub is refused at the
	// save door rather than minting the literal "hub" slug fallback.
	in.FedName = strings.TrimSpace(in.FedName)
	if in.Role != FedRoleHub {
		in.FedName = ""
	} else {
		if in.FedName == "" {
			return fmt.Errorf("%w: hub role requires a federation name — it is what spokes and peers see as this federation's identity", ErrFedConfig)
		}
		if utf8.RuneCountInString(in.FedName) > FedNameMaxLen {
			return fmt.Errorf("%w: federation name must be at most %d characters", ErrFedConfig, FedNameMaxLen)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if in.Role == FedRoleSpoke {
		// #217: becoming a spoke is refused while any LOCAL (federated=0)
		// group holds a non-local (borrowed) member — refuse, never clear
		// or mutate. Destination role only: hub→standalone and
		// standalone→hub leave local groups perfectly legal, so they
		// pass; federated=1 groups are exempt (the frame path governs
		// them). The check runs INSIDE the settings tx, before any write,
		// in the same door-validation style as the unnamed hub above — a
		// refused switch cannot half-write.
		if err := assertSpokeMembershipLegal(tx); err != nil {
			return err
		}
		if strings.TrimSpace(in.HubURL) != "" {
			token, pin := in.HubToken, in.HubPin
			if strings.TrimSpace(token) == "" {
				// Patch semantics for the token (scan2 #12, ocr round),
				// mirroring UpdateHubConnection: the settings view never
				// echoes the stored token (#24), so a GET→edit→PUT
				// round-trip always carries an empty token — and a PUT
				// that re-sends the SAME url with an empty token means
				// "same credential", not "wipe it". The patch is scoped
				// to exactly that round-trip: re-pointing the primary at
				// a DIFFERENT hub_url with an empty token is NOT the same
				// credential — silently carrying the old hub's fed- secret
				// to a new endpoint would disclose it to a host the
				// operator just added, and the handshake would 401 forever
				// while the view still reported hub_token_set. That case
				// falls through to validateHubDial's honest 400. The PIN
				// is NOT patched: unlike the token it IS echoed by the
				// view, so an empty pin is a representable intent
				// (CA-issued cert).
				var storedTok, storedURL string
				err := tx.QueryRow(`SELECT fed_token, hub_url FROM hub_connections ORDER BY id LIMIT 1`).Scan(&storedTok, &storedURL)
				switch {
				case err == nil:
					if storedTok != "" && normHubDialURL(in.HubURL) == normHubDialURL(storedURL) {
						token = storedTok
					}
				case !errors.Is(err, sql.ErrNoRows):
					return err
				}
			}
			hubURL, token, pin, err := validateHubDial(in.HubURL, token, pin)
			if err != nil {
				return err
			}
			if err := upsertPrimaryConnection(tx, hubURL, token, pin); err != nil {
				return err
			}
		}
	} else if err := DeleteHubConnections(tx); err != nil {
		return err
	}
	// The keys are one logical block with the connection change above, so a
	// half-written state (role=spoke with a stale or missing token, or a
	// dropped list under a surviving spoke role) must never be observable.
	// SetSetting is autocommit-only, so its UPSERT is inlined here.
	keys := map[string]string{
		SettingFedRole: in.Role,
		SettingFedName: in.FedName,
	}
	for k, v := range keys {
		if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// assertSpokeMembershipLegal is #217's door: a node may not BECOME a spoke
// while any local (federated=0) group holds a non-local (borrowed,
// synthetic peer://…/hub://…) member. On a spoke a group pools THIS box's
// own machines (#24 isolation); a borrowed member makes the group
// unshareable — the publish fold holds it whole and reports the offenders
// — and the membership write that created it would be refused on a spoke
// today. The door therefore REFUSES the transition and never clears or
// mutates: the error names every offending group and member and says what
// to do (remove the member or re-point its backend, then retry), and the
// operator keeps agency over their own configuration.
//
// Population: EVERY local group, enabled or not — the join guard polices
// membership writes with no enabled qualifier, and the door judges the
// same membership legality (the publish report's narrower enabled-only
// population is a reporting surface choice, not a second definition).
// federated=1 groups never appear: materialized hub groups are pruned /
// re-materialized by frames on role change (migration 0012's machinery) —
// they are not the operator's local configuration.
//
// The non-local predicate is the ONE definition both #217 doors share
// (localGroupNonLocalHoldings, read off the live resolved backend row —
// #201's shape), so the door and the publish fold can never disagree
// about what counts as non-local. ErrFedConfig (→400) is the same
// sentinel the unnamed-hub rule uses: this is a validation failure on the
// settings save, not a clash with another row.
func assertSpokeMembershipLegal(q dbExec) error {
	holds, err := localGroupNonLocalHoldings(q)
	if err != nil {
		return err
	}
	if len(holds) == 0 {
		return nil
	}
	// The holdings arrive ordered by group name, membership position, model
	// id — fold them into one deterministic clause per group.
	order := []int64{}
	names := map[int64]string{}
	members := map[int64][]string{}
	for _, h := range holds {
		if _, ok := members[h.GroupID]; !ok {
			order = append(order, h.GroupID)
			names[h.GroupID] = h.GroupName
		}
		members[h.GroupID] = append(members[h.GroupID], h.ModelName)
	}
	parts := make([]string, 0, len(order))
	for _, gid := range order {
		quoted := make([]string, 0, len(members[gid]))
		for _, m := range members[gid] {
			quoted = append(quoted, fmt.Sprintf("%q", m))
		}
		parts = append(parts, fmt.Sprintf("group %q holds non-local member(s) %s",
			names[gid], strings.Join(quoted, ", ")))
	}
	return fmt.Errorf("%w: cannot become a spoke while local groups hold non-local members: %s — remove the members or re-point their backends to local engines, then retry",
		ErrFedConfig, strings.Join(parts, "; "))
}

// normHubDialURL mirrors validateHubDial's URL normalization (trim, strip
// trailing slashes, lowercase the scheme) so the token-patch comparison
// treats a cosmetic edit of the same hub as the same hub, and only a real
// re-point loses the stored token.
func normHubDialURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if i := strings.Index(s, "://"); i > 0 {
		s = strings.ToLower(s[:i]) + s[i:]
	}
	return s
}

// upsertPrimaryConnection writes the dial triple onto the primary connection,
// creating it when the spoke has none. Runs on the caller's executor
// (PutFederationSettings' tx). Two behaviours reviewers must not miss:
// the legacy PUT expresses intent to BE connected, so it RE-ENABLES
// (enabled=1) a primary a PATCH had disabled; and the slug follows the #40
// stability rule — it is re-derived only when the row's own slug stopped
// being a variant of its own base (the identity moved) or was never set,
// so a token-only PUT can never re-mint a freed base and churn every
// materialized name. Re-pointing at a different URL still invalidates the
// last-known hub name: the previous hub's label must not decorate the new
// hub's row until the new handshake reports the truth.
func upsertPrimaryConnection(q dbExec, hubURL, token, pin string) error {
	var id int64
	var oldURL, oldName, label, curSlug string
	err := q.QueryRow(`SELECT id, hub_url, hub_name, label, slug FROM hub_connections
		ORDER BY id LIMIT 1`).Scan(&id, &oldURL, &oldName, &label, &curSlug)
	if errors.Is(err, sql.ErrNoRows) {
		_, err := insertHubConnection(q, "Primary hub", hubURL, token, pin, true)
		return err
	}
	if err != nil {
		return err
	}
	newName := oldName
	// #257 (mirrors #136's rule in UpdateHubConnection): compare the
	// CANONICAL forms. The incoming hubURL arrives normalized (validateHubDial
	// trims, strips trailing slashes, lowercases the scheme) while the stored
	// value can carry migration-era cosmetics — 0022's residue, the class the
	// hubconns.go comment documents — and the token-patch check in
	// PutFederationSettings normalizes BOTH sides for exactly that reason.
	// The raw-vs-normalized compare made a cosmetic PUT look like a re-point:
	// the last-known hub name wiped, the #151 owner name NULLed and the slug
	// stability rule re-minted for an edit that re-pointed at nothing.
	if normHubDialURL(oldURL) != normHubDialURL(hubURL) {
		newName = ""
		// #151: the hub-side owner name follows the same rule as in
		// UpdateHubConnection — it belongs to the hub that echoed it, so a
		// re-point drops it and the next handshake re-fills it. Benign in
		// practice (dialOnce writes the column before the channel is
		// published, so no served row can be stamped under a stale value),
		// but both re-point doors must implement the documented rule, not
		// one of them.
		if _, err := q.Exec(`UPDATE hub_connections SET hub_owner_name=NULL WHERE id=?`, id); err != nil {
			return err
		}
	}
	// The legacy single-hub PUT expresses intent to BE connected (create
	// semantics: insertHubConnection enables), so it re-enables a primary
	// that a PATCH had disabled — otherwise the PUT reports "spoke
	// configured" while Reload dials only enabled rows: a silent no-dial
	// state the operator cannot see from the legacy form.
	res, err := q.Exec(`UPDATE hub_connections SET hub_url=?, fed_token=?, hub_pin=?, hub_name=?, enabled=1 WHERE id=?`,
		hubURL, token, pin, newName, id)
	if err != nil {
		return err
	}
	// The row was read a moment ago on this same executor — a zero-row UPDATE
	// means it vanished under us (a concurrent delete). Silently succeeding
	// would drop the dial triple with it: role says spoke, list says nothing.
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("%w: primary connection vanished mid-write", ErrNotFound)
	}
	// The slug follows the identity inputs — but with the SAME stability
	// rule as UpdateHubConnection and EnsureConnectionSlugs (#40, scan2 #64):
	// re-derive only when the row's own slug stopped being a variant of its
	// own base (identity moved) or was never set. Re-deriving unconditionally
	// let a legacy token-only PUT re-mint a `hub-2` primary back onto a base
	// a sibling had freed — namespace churn for every materialized name,
	// reachable through the untouched-row path this rule exists to guard.
	base := slugSource(hubURL, label, newName)
	if curSlug != "" && slugIsOwnVariant(curSlug, base) {
		return nil
	}
	slug, err := uniqueSlug(q, id, base)
	if err != nil {
		return err
	}
	// #96: the fourth mint door — the legacy PUT re-deriving an EXISTING
	// primary's slug (identity moved or slug never set) must hit the same
	// cross-namespace check as every other mint, on the same executor/tx
	// (the settings block rolls back whole when this refuses).
	if err := checkConnSlugFree(q, slug); err != nil {
		return err
	}
	_, err = q.Exec(`UPDATE hub_connections SET slug=? WHERE id=?`, slug, id)
	return err
}

// ---------------------------------------------------------------- peers

// Peer is one federation server token: a spoke's right to dial in, owned by
// the user who created it (plan Decision 2: a peer maps to exactly one hub
// user; its traffic is that user's).
type Peer struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	OwnerUserID int64  `json:"owner_user_id"`
	OwnerName   string `json:"owner_name"`
	Enabled     bool   `json:"enabled"`
	LastSeen    string `json:"last_seen"`
	Version     string `json:"version"`
	CreatedAt   string `json:"created_at"`
	// SharedModels counts the models this peer may see: every fed_visibility
	// 'all' model, the user-allowlist rows its owner is on, and the 'owner'
	// rows its owner's backends carry. Computed at list time so the Servers
	// page needs no per-peer round-trips.
	SharedModels int `json:"shared_models"`
	// VersionState is stamped by the API layer (not stored): this build vs
	// the peer's last reported version — older|newer|same|unknown
	// (plan 2026-11-25-version-awareness). The Federation page shows a
	// small note when a connected peer is "older".
	VersionState string `json:"version_state"`
	// Online is the live-channel flag the API layer stamps from the hub
	// registry (list time). False on a standalone/spoke box: peers only
	// dial a hub, so their channels never live there.
	Online bool `json:"online"`
}

const peerCols = `p.id, p.name, p.owner_user_id, u.username, p.enabled,
	p.last_seen, p.version, p.created_at`

// scanPeer reads peerCols + sharedModelsExpr; extra receives any additional
// projection columns appended after them (GetPeerByKeyHash's owner flag).
func scanPeer(row interface{ Scan(...any) error }, extra ...any) (*Peer, error) {
	p := &Peer{}
	var en int
	targets := append([]any{&p.ID, &p.Name, &p.OwnerUserID, &p.OwnerName, &en,
		&p.LastSeen, &p.Version, &p.CreatedAt, &p.SharedModels}, extra...)
	if err := row.Scan(targets...); err != nil {
		return nil, err
	}
	p.Enabled = en != 0
	return p, nil
}

// sharedModelsExpr counts what a peer may see; 'all' models are global, so
// the same constant term rides every row — fine at homelab scale and it
// keeps the count honest for every visibility mode. The allowlist term
// resolves through the peer's OWNER user (ticket #21), and the 'owner' term
// counts models whose backend fairness owner is the peer's owner. Both
// terms require the servable filter (model AND backend enabled, cf.
// ListPublicModels): a disabled model is not shareable, so counting it
// would overstate the Servers page. Draining still counts — draining models
// stay servable.
const sharedModelsExpr = `(SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.fed_visibility='all' AND m.enabled=1 AND b.enabled=1) +
	(SELECT COUNT(*) FROM fed_allowlist fa JOIN models m ON m.id=fa.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE fa.user_id = p.owner_user_id AND m.fed_visibility='allowlist'
			AND m.enabled=1 AND b.enabled=1) +
	(SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.fed_visibility='owner' AND m.enabled=1 AND b.enabled=1
			AND b.owner_user_id IS NOT NULL AND b.owner_user_id = p.owner_user_id)`

func CreatePeer(db *sql.DB, name string, ownerUserID int64) (*Peer, string, error) {
	// #136: the same store-bound validation every other user-supplied label
	// in this file gets (fed_name, the connection label): trim, non-empty,
	// rune-capped. The API handler already trims, but the store is the
	// contract — any other caller (or a loosened handler) must not be able
	// to persist a whitespace-only or arbitrarily long peer name that then
	// renders in the Servers table and the audit trail.
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", fmt.Errorf("%w: peer name required", ErrInvalid)
	}
	if utf8.RuneCountInString(name) > FedNameMaxLen {
		return nil, "", fmt.Errorf("%w: peer name must be at most %d characters", ErrInvalid, FedNameMaxLen)
	}
	plain, hash, err := auth.GenerateServerToken()
	if err != nil {
		return nil, "", err
	}
	// INSERT and read-back in ONE transaction: with separate statements a
	// transient read-back error returned "failure" to the caller after the
	// row was already durable — the retry created a second peer. Inside the
	// tx a failed read-back rolls the insert back too.
	tx, err := db.Begin()
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO peers(name, owner_user_id, key_hash, created_at) VALUES(?,?,?,?)`,
		name, ownerUserID, hash, now())
	if err != nil {
		return nil, "", err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, "", err
	}
	p, err := peerByIDQ(tx, id)
	if err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	// The raw token is returned exactly once (create/rotate responses);
	// everything after this call only ever sees the hash.
	return p, plain, nil
}

// queryRower lets a peer read run on the db or on an open tx.
type queryRower interface {
	QueryRow(string, ...any) *sql.Row
}

func peerByIDQ(q queryRower, id int64) (*Peer, error) {
	p, err := scanPeer(q.QueryRow(`SELECT `+peerCols+`, `+sharedModelsExpr+`
		FROM peers p JOIN users u ON u.id=p.owner_user_id WHERE p.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

func PeerByID(db *sql.DB, id int64) (*Peer, error) {
	return peerByIDQ(db, id)
}

// GetPeerByKeyHash resolves a server token for auth. Same contract as
// KeyByHash: the owner's live row is part of the lookup, so disabling a
// user revokes their fed- tokens immediately (ErrNotFound → the
// middleware's 401), exactly like disabling an account kills its API keys
// and dashboard sessions. The peer's own enabled check lives in the
// middleware so it can answer "disabled" distinctly.
func GetPeerByKeyHash(db *sql.DB, hash string) (*Peer, error) {
	var ownerDisabled int
	p, err := scanPeer(db.QueryRow(`SELECT `+peerCols+`, `+sharedModelsExpr+`, u.disabled
		FROM peers p JOIN users u ON u.id=p.owner_user_id WHERE p.key_hash=?`, hash),
		&ownerDisabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if ownerDisabled != 0 {
		return nil, ErrNotFound
	}
	return p, nil
}

func ListPeers(db *sql.DB) ([]Peer, error) {
	return queryPeers(db, `SELECT `+peerCols+`, `+sharedModelsExpr+`
		FROM peers p JOIN users u ON u.id=p.owner_user_id ORDER BY p.name, p.id`)
}

func ListPeersByOwner(db *sql.DB, userID int64) ([]Peer, error) {
	return queryPeers(db, `SELECT `+peerCols+`, `+sharedModelsExpr+`
		FROM peers p JOIN users u ON u.id=p.owner_user_id
		WHERE p.owner_user_id=? ORDER BY p.name, p.id`, userID)
}

func queryPeers(db *sql.DB, q string, args ...any) ([]Peer, error) {
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Peer{}
	for rows.Next() {
		p, err := scanPeer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// RotatePeer replaces the token and returns the new raw token (shown once).
func RotatePeer(db *sql.DB, id int64) (string, error) {
	plain, hash, err := auth.GenerateServerToken()
	if err != nil {
		return "", err
	}
	res, err := db.Exec(`UPDATE peers SET key_hash=? WHERE id=?`, hash, id)
	if err != nil {
		return "", err
	}
	return rotateResult(res, plain)
}

func rotateResult(res sql.Result, plain string) (string, error) {
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n == 0 {
		return "", ErrNotFound
	}
	return plain, nil
}

func SetPeerEnabled(db *sql.DB, id int64, enabled bool) error {
	res, err := db.Exec(`UPDATE peers SET enabled=? WHERE id=?`, b2i(enabled), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeletePeer drops the peer. The peer-keyed share table is
// fed_peer_allowlist (0034) — its rows cascade away with the peer. The
// older fed_allowlist is keyed on (model_id, user_id) since 0018 and
// cascades from users, so deleting a peer cascades nothing there (#136:
// the old comment claimed that cascade; it never existed).
func DeletePeer(db *sql.DB, id int64) error {
	res, err := db.Exec(`DELETE FROM peers WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// PeerAuthState reports the live revocation facts for a peer id: whether
// the row exists, is enabled, and whether its owner is disabled. The hub
// sweep (plan 2026-11-22-relay-federation task 2 review) runs it on the
// Touch throttle so revocations that did not pass through the peer
// endpoints — e.g. a user disabled via the admin users API — still drop
// the live channel within one sweep interval.
func PeerAuthState(db *sql.DB, peerID int64) (exists, enabled, ownerDisabled bool, err error) {
	var en, dis int
	err = db.QueryRow(`SELECT p.enabled, u.disabled FROM peers p
		JOIN users u ON u.id=p.owner_user_id WHERE p.id=?`, peerID).Scan(&en, &dis)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, false, nil
	}
	if err != nil {
		return false, false, false, err
	}
	return true, en != 0, dis != 0, nil
}

// TouchPeer records liveness bookkeeping (WS channel, task 2).
func TouchPeer(db *sql.DB, id int64, lastSeen, version string) error {
	res, err := db.Exec(`UPDATE peers SET last_seen=?, version=? WHERE id=?`, lastSeen, version, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------------------------------------------------------- model sharing

// FedVisibility values: off shares nothing (default), all shares with every
// peer, allowlist shares with the fed_allowlist USERS' peers (a spoke may
// use the model iff its owner user is listed — ticket #21), owner shares
// only with the backend's fairness owner (ticket #12): that account's
// relays may pull the model, nobody else.
const (
	FedVisOff       = "off"
	FedVisAll       = "all"
	FedVisAllowlist = "allowlist"
	FedVisOwner     = "owner"
)

// SetModelFedVisibility writes the per-model sharing switch and, for
// 'allowlist', replaces the user allowlist wholesale. userIDs must be
// existing users (the whole call is one tx, so a bad id leaves nothing
// half-written). Passing a non-allowlist visibility clears the list.
func SetModelFedVisibility(db *sql.DB, modelID int64, visibility string, userIDs []int64) error {
	switch visibility {
	case FedVisOff, FedVisAll, FedVisAllowlist, FedVisOwner:
	default:
		return fmt.Errorf("%w: fed_visibility must be off, all, allowlist or owner", ErrFedConfig)
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setModelFedVisibilityTx(tx, modelID, visibility, userIDs); err != nil {
		return err
	}
	return tx.Commit()
}

func setModelFedVisibilityTx(tx *sql.Tx, modelID int64, visibility string, userIDs []int64) error {
	// Validate here, not only in the exported SetModelFedVisibility (#40,
	// defense in depth): UpdateModelPatch reaches this fn directly with the
	// admin-supplied string, and today's admin API pre-validates — a
	// future caller (or a loosened handler) must not be able to store a
	// fed_visibility the sharing logic has no case for.
	switch visibility {
	case FedVisOff, FedVisAll, FedVisAllowlist, FedVisOwner:
	default:
		return fmt.Errorf("%w: fed_visibility must be off, all, allowlist or owner", ErrFedConfig)
	}
	res, err := tx.Exec(`UPDATE models SET fed_visibility=? WHERE id=?`, visibility, modelID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM fed_allowlist WHERE model_id=?`, modelID); err != nil {
		return err
	}
	if visibility == FedVisAllowlist {
		uniq := slices.Clone(userIDs)
		slices.Sort(uniq)
		uniq = slices.Compact(uniq)
		for _, uid := range uniq {
			var one int
			if err := tx.QueryRow(`SELECT 1 FROM users WHERE id=?`, uid).Scan(&one); errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: user %d does not exist", ErrNotFound, uid)
			} else if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO fed_allowlist(model_id, user_id) VALUES(?,?)`,
				modelID, uid); err != nil {
				return err
			}
		}
	}
	return nil
}

// ModelFedAllowlist returns the user ids a model is shared with (the
// allowlist side; empty for 'off'/'all'/'owner').
func ModelFedAllowlist(db *sql.DB, modelID int64) ([]int64, error) {
	return modelFedAllowlistTx(db, modelID)
}

// modelFedAllowlistTx reads the allowlist on any query executor (db or tx),
// so UpdateModelPatch can pick up the stored list inside its transaction.
func modelFedAllowlistTx(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, modelID int64) ([]int64, error) {
	rows, err := q.Query(`SELECT user_id FROM fed_allowlist WHERE model_id=? ORDER BY user_id`, modelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SharedWithPeer reports whether peerID may use modelID under the sharing
// rules — the check task 2's hub side runs before serving a peer request,
// and the spoke's LocalOnly gate reuses it with peer id 0 (no peers row
// exists for 0, so both list modes are false there — a forged 'off' or
// allowlist request from the hub cannot sneak through).
//
// Ticket #21: the allowlist names USERS, and a peer passes it through its
// owner ('share with these accounts' relays'); 'owner' shares only with
// the backend's fairness owner — a backend without one shares with nobody
// (fail-closed, same direction as 'off').
func SharedWithPeer(db *sql.DB, modelID, peerID int64) (bool, error) {
	var vis string
	err := db.QueryRow(`SELECT fed_visibility FROM models WHERE id=?`, modelID).Scan(&vis)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	switch vis {
	case FedVisAll:
		return true, nil
	case FedVisAllowlist:
		var one int
		err := db.QueryRow(`SELECT 1 FROM fed_allowlist fa
			JOIN peers p ON p.owner_user_id = fa.user_id
			WHERE fa.model_id=? AND p.id=?`, modelID, peerID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	case FedVisOwner:
		var one int
		err := db.QueryRow(`SELECT 1 FROM models m
			JOIN backends b ON b.id = m.backend_id
			JOIN peers p ON p.id = ?
			WHERE m.id = ? AND b.owner_user_id IS NOT NULL
				AND b.owner_user_id = p.owner_user_id`, peerID, modelID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	default:
		return false, nil
	}
}
