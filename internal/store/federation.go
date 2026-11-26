// Federation store layer (plan 2026-11-22-relay-federation, task 1):
// instance role + spoke config in the settings table, the peers registry
// (server tokens a spoke dials the hub with), and the per-model federation
// visibility switch with its allowlist.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"llm-relay/internal/auth"
	"llm-relay/internal/tlscert"
)

// ---------------------------------------------------------------- settings

// Settings keys. federation_role is the instance mode; hub_url/hub_token is
// the spoke's dial-in config. hub_token is stored AS ENTERED: the spoke must
// present it to the hub verbatim, so it cannot be hashed at rest. That is
// plaintext-at-rest like every other secret in this DB (backend API keys) —
// the file's permissions are the protection. Peer tokens (below) are the
// hub side and follow the api_keys hashing rule instead.
const (
	SettingFedRole     = "federation_role"
	SettingFedHubURL   = "hub_url"
	SettingFedHubToken = "hub_token"
	// SettingFedHubPin is the optional hub certificate fingerprint pin
	// (plan 2026-11-24-remote-tls-v1): public-ish data (a fingerprint is
	// a hash), stored plaintext like hub_url so the Federation page can
	// echo it back for review.
	SettingFedHubPin = "hub_pin"
	// SettingFedName is the hub's human-readable federation name
	// (ticket #22): public data (every logged-in user sees it in the top
	// bar), stored plaintext and only meaningful while role = hub.
	SettingFedName = "fed_name"
	// SettingFedHubName is a spoke's last-known hub federation name
	// (ticket #23): written from the hub's hello_ack fed_name on every
	// successful handshake (an empty ack name clears it), so the fairness
	// label survives disconnects and restarts. Spoke-side state, owned by
	// the dialer — cleared when the role moves away from spoke.
	SettingFedHubName = "hub_fed_name"

	FedRoleStandalone = "standalone"
	FedRoleHub        = "hub"
	FedRoleSpoke      = "spoke"
)

// fedNameMaxLen bounds the federation name (ticket #22). Generous for a
// display label, small enough that it never wraps the topbar chip.
const fedNameMaxLen = 64

// ErrFedConfig marks a validation failure on the federation settings
// (wrapped with the reason); the API maps it to 400.
var ErrFedConfig = errors.New("invalid federation config")

// FederationSettings is the instance role plus the spoke's dial-in config
// and the hub's federation name (ticket #22).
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
	if v, err := GetSetting(db, SettingFedHubURL); err == nil {
		out.HubURL = v
	} else if !errors.Is(err, ErrNotFound) {
		return out, err
	}
	if v, err := GetSetting(db, SettingFedHubToken); err == nil {
		out.HubToken = v
	} else if !errors.Is(err, ErrNotFound) {
		return out, err
	}
	if v, err := GetSetting(db, SettingFedHubPin); err == nil {
		out.HubPin = v
	} else if !errors.Is(err, ErrNotFound) {
		return out, err
	}
	if v, err := GetSetting(db, SettingFedName); err == nil {
		out.FedName = v
	} else if !errors.Is(err, ErrNotFound) {
		return out, err
	}
	return out, nil
}

// PutFederationSettings validates and persists the whole settings block.
// Leaving spoke mode clears the dial-in config (a stale hub_url/token must
// not survive a role change), and leaving hub mode clears the federation
// name (ticket #22 — the name belongs to the hub role). Live-safe semantics
// of the change (dropping the channel, reconnecting) are task 2's job — this
// just persists truth.
func PutFederationSettings(db *sql.DB, in FederationSettings) error {
	in.Role = strings.TrimSpace(in.Role)
	switch in.Role {
	case FedRoleStandalone, FedRoleHub, FedRoleSpoke:
	default:
		return fmt.Errorf("%w: role must be standalone, hub or spoke", ErrFedConfig)
	}
	// The federation name (ticket #22): optional, trimmed, ≤64 chars
	// (runes, so a non-ASCII label gets the same honest bound). It is a
	// hub-side label: any other role DROPS it (a client round-tripping a
	// GET payload while switching role away from hub must not be
	// rejected over a value the server is about to discard), and the
	// length bound is validated hub-only for the same reason.
	in.FedName = strings.TrimSpace(in.FedName)
	if in.Role != FedRoleHub {
		in.FedName = ""
	} else if utf8.RuneCountInString(in.FedName) > fedNameMaxLen {
		return fmt.Errorf("%w: federation name must be at most %d characters", ErrFedConfig, fedNameMaxLen)
	}
	if in.Role == FedRoleSpoke {
		in.HubURL = strings.TrimRight(strings.TrimSpace(in.HubURL), "/")
		u, err := url.Parse(in.HubURL)
		// Hard TLS rule (plan 2026-11-24-remote-tls-v1): the fed- token
		// and all tunneled traffic ride this URL — https only, no
		// opt-out. Existing http hub_urls stop working at upgrade by
		// design (see plan Decisions).
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("%w: spoke requires an https:// hub_url — federation connections require TLS", ErrFedConfig)
		}
		// Canonicalize the scheme to lowercase https. url.Parse lowercases
		// u.Scheme for the check above, but the raw string keeps its case;
		// a stored "HTTPS://…" would pass here yet fail the spoke dialer's
		// case-sensitive https:// prefix check and never connect.
		if i := strings.Index(in.HubURL, "://"); i >= 0 {
			in.HubURL = "https://" + in.HubURL[i+len("://"):]
		}
		if strings.TrimSpace(in.HubToken) == "" {
			return fmt.Errorf("%w: spoke requires the hub server token", ErrFedConfig)
		}
		in.HubToken = strings.TrimSpace(in.HubToken)
		in.HubPin = strings.TrimSpace(in.HubPin)
		if in.HubPin != "" {
			normalized, err := tlscert.ParsePin(in.HubPin)
			if err != nil {
				return fmt.Errorf("%w: hub_pin: %w", ErrFedConfig, err)
			}
			in.HubPin = normalized
		}
	} else {
		in.HubURL, in.HubToken, in.HubPin = "", "", ""
	}
	// The last-known hub name (ticket #23) is NOT part of the settings
	// form below: while the role STAYS spoke the dialer owns that key (a
	// settings re-save must not wipe a name the hub reported), and leaving
	// spoke mode drops it with the rest of the spoke's dial-in state.
	// One tx: the keys are one logical block, so a half-written state
	// (role=spoke with a stale or missing token) must never be observable.
	// SetSetting is autocommit-only, so its UPSERT is inlined here.
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	keys := map[string]string{
		SettingFedRole: in.Role, SettingFedHubURL: in.HubURL,
		SettingFedHubToken: in.HubToken, SettingFedHubPin: in.HubPin,
		SettingFedName: in.FedName,
	}
	if in.Role != FedRoleSpoke {
		keys[SettingFedHubName] = ""
	} else if old, err := GetSetting(db, SettingFedHubURL); err == nil && old != in.HubURL {
		// Re-pointing at a different hub invalidates the last-known name:
		// the previous hub's label must not decorate the new hub's row
		// until the new handshake reports the truth. (Same URL = same
		// hub identity, so a token-only re-pair keeps the name.)
		keys[SettingFedHubName] = ""
	}
	for k, v := range keys {
		if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetHubFedName returns a spoke's last-known hub federation name ("" when
// the hub never reported one or the name was cleared). A settings read
// failure reads as "no name": the value only decorates the fairness
// label, and a transient DB error must not turn the stats page into a 500.
func GetHubFedName(db *sql.DB) string {
	v, err := GetSetting(db, SettingFedHubName)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return ""
	}
	return v
}

// SetHubFedName persists a spoke's last-known hub federation name
// (ticket #23); empty clears it (the hub's hello_ack carried no name).
// The hub caps its own name at fedNameMaxLen on write; a hostile or
// buggy hub is truncated to the same bound rather than stuffing the
// settings table through the handshake.
func SetHubFedName(db *sql.DB, name string) error {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > fedNameMaxLen {
		name = string([]rune(name)[:fedNameMaxLen])
	}
	return SetSetting(db, SettingFedHubName, name)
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
	id, _ := res.LastInsertId()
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
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeletePeer drops the peer; fed_allowlist rows cascade away with it.
func DeletePeer(db *sql.DB, id int64) error {
	res, err := db.Exec(`DELETE FROM peers WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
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
	if n, _ := res.RowsAffected(); n == 0 {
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
	res, err := tx.Exec(`UPDATE models SET fed_visibility=? WHERE id=?`, visibility, modelID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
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
