// Materialization store layer (plan 2026-11-22-relay-federation, task 3):
// the synthetic backends a peer's advertised models hang off, the upsert /
// prune helpers for those rows, the federated-group helpers, and the
// catalog queries both sides push from. The fed package owns WHEN these run
// (frame arrival, connect/die, peer delete); this file owns the SQL.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"llm-relay/internal/admission"
)

// MaxMemberWeight bounds a group member weight — and the bench_tok_per_s a
// blank weight seeds from. Why a ceiling at all when a float64 carries up to
// ~1.8e308: because a weight the web editor cannot spell back makes the WHOLE
// group uneditable. The member editor pre-fills each field with the raw stored
// weight (a rounded seed would rewrite it on every unrelated edit — #160/#162),
// and the strict number parser refuses every value at or above 1e21: there the
// fixed spelling of the digits names a DIFFERENT double, and silently rounding
// is what #50/#140 forbid. That refusal is correct and stays, so the value has
// to be bounded where it is created instead — and because the group PATCH
// replaces the entire member list, ONE such weight blocks every membership
// edit: adding a member, reordering, changing another row (#163).
//
// 1e12 is absurd as a weight but comfortably below that refusal band. A weight
// is only a relative share of new sessions (HRW scores compare members), and a
// bench speed is whole tokens/second since #161 — no engine comes near 1e12 of
// either — so the ceiling never refuses a value an operator could mean, while
// every stored weight stays inside the band the editor round-trips exactly.
//
// The ceiling lives HERE — in the store package that owns the two columns
// (model_group_members.weight, models.bench_tok_per_s) — because BOTH doors
// that create these values must agree on it: the admin doors (group PATCH,
// model PATCH — internal/api) and the federation wire path (the materializer —
// internal/fed, #166). A second copy of 1e12 in either package is exactly the
// duplicated-rule drift #95/#106 forbid, so there is ONE ceiling in the tree
// and both doors consult MemberWeightInBounds rather than re-deriving it.
const MaxMemberWeight = 1e12

// MinMemberWeight is the LOWER edge of the storable band: the smallest NORMAL
// float64, 2^-1022 (~2.2250738585072014e-308). Positive values below it are
// SUBNORMAL (#238): they carry reduced precision, they arise from a
// decimal-point or exponent typo rather than intent — no operator means a
// routing share of 1e-320 — and HRW scoring gives them effectively zero
// share, so the member is enabled-but-never-chosen: a zombie row no one
// sees. Refusing them loudly is the #160 lesson applied: snapping one to a
// plausible value would store a wrong share that LOOKS legitimate, and the
// web parser already refuses the same band client-side (web/src/numinput.ts,
// MIN_NORMAL), so this is the server-side half of one rule — a hand-built
// JSON client, a Go caller or a peer frame never meets the parser.
// The literal is exactly math.Float64frombits(1 << 52); the store pin
// asserts that identity so the spelling cannot drift.
const MinMemberWeight = 2.2250738585072014e-308

// MemberWeightInBounds reports whether w is a storable group member weight —
// or the bench_tok_per_s a blank weight seeds from: finite, at or below
// MaxMemberWeight, and NOT a positive subnormal (#238). Non-finite is
// refused first and on purpose: encoding/json cannot carry NaN or +Inf, but
// a Go caller can, and NaN fails every comparison — so it would slip past
// both a ≤0 seed branch and the ceiling. Zero and negative are NOT refusals
// here: on the admin path they keep their meaning of "seed this member from
// the model's benchmark speed", and on the wire path the store normalises
// ≤0 to 1. That sentinel meaning extends to the whole ≤0 band — including
// negative subnormals — because the defect class (#238) is the share a
// POSITIVE subnormal would claim, not the sign. A tiny-but-NORMAL weight
// (1e-300 and up to the floor 2^-1022) is an honest, full-precision number
// and stays storable: refusing it would be over-broad. This ONE predicate is
// what both the admin guard and the federation wire path call, so neither
// edge of the band can drift between them (#166).
func MemberWeightInBounds(w float64) bool {
	if math.IsNaN(w) || math.IsInf(w, 0) {
		return false
	}
	if w > MaxMemberWeight {
		return false
	}
	// #238: a positive subnormal is refused; w > 0 keeps ±0 and the negative
	// seed sentinels out of the arm (and NaN is already gone above).
	if w > 0 && w < MinMemberWeight {
		return false
	}
	return true
}

// Synthetic backend schemes. A peer's advertised models are ordinary model
// rows on a backend whose base_url names the federation location instead of
// a network address: peer://<peer-id> on the hub, and on a spoke the
// per-connection forms hub://c<conn> (that hub's own catalog) and
// peer://c<conn>.<peer-id> (another spoke's catalog relayed by that hub).
// The connection segment is what ticket #24 needs: two hubs may each relay a
// peer whose id they happen to number the same, and a spoke must know which
// of its N channels a request belongs to. The proxy's scheme-dispatching
// transport turns requests against these into tunneled frames; nothing else
// may dial them.
const (
	FedSchemePeer = "peer"
	FedSchemeHub  = "hub"

	// FedHubBaseURL is the pre-#24 spoke-side backend for "the hub". It
	// never appears in a fresh DB (the startup purge removes synthetic rows
	// before anything re-materializes them) but the parser still accepts it
	// so an old row can never be misread as a local backend.
	FedHubBaseURL = "hub://federation"
)

// SyntheticRef is a parsed synthetic backend URL: which side of the
// federation it names, the hub connection it rides (0 = none: a hub-side
// peer:// row or a pre-#24 row), the origin peer id (0 for a hub's own
// catalog), and the peering link id (ticket #46: the p<id> form — a
// partner hub's catalog learned over one peering link; 0 = not a link row).
type SyntheticRef struct {
	Kind   string
	ConnID int64
	PeerID int64
	LinkID int64
}

// SyntheticBaseURL parses a synthetic base_url back into its scheme and peer
// id (hub:// carries no id → 0). ok=false for every http(s) backend.
//
// CONTRACT (night scan): peerID is the NUMERIC peer id only. Peering-link
// rows (peer://p<link>, peer://c<conn>.p<link>) report peerID 0 — the link
// id is a DISJOINT id space and must never be compared against a peer id.
// Callers that must tell a link row from a plain peer row (or that stamp
// peer ids) must use ParseSynthetic and read ref.LinkID instead: kind=peer
// with peerID=0 means "link row", never "peer zero".
func SyntheticBaseURL(baseURL string) (kind string, peerID int64, ok bool) {
	ref, ok := ParseSynthetic(baseURL)
	return ref.Kind, ref.PeerID, ok
}

// SyntheticBackendIDs returns the id set of backends whose base_url names a
// federation location (peer://… / hub://…) — the hosts of materialized rows.
// One cheap full-table read so a caller can mark federated catalog entries
// without a per-row lookup (the chat page marks fed models, #87).
func SyntheticBackendIDs(db *sql.DB) (map[int64]bool, error) {
	rows, err := db.Query(`SELECT id, base_url FROM backends`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		var base string
		if err := rows.Scan(&id, &base); err != nil {
			return nil, err
		}
		if _, _, ok := SyntheticBaseURL(base); ok {
			out[id] = true
		}
	}
	return out, rows.Err()
}

// ParseSynthetic is SyntheticBaseURL with the connection id: the spoke's
// tunnel needs it to pick the channel, the hub's callers never do.
//
// It accepts a base_url with the API path already appended (a routed request
// URL is "peer://c1/2/v1/chat/completions"), so callers can hand it either
// the stored base_url or the full URL. The identity is the leading segments;
// everything after them is the path. A hub:// URL that carries no numeric
// connection segment is the pre-#24 "hub://federation" shape: still synthetic
// (matching syntheticWhere), just with no connection to key on.
func ParseSynthetic(baseURL string) (SyntheticRef, bool) {
	if rest, found := strings.CutPrefix(baseURL, "hub://"); found {
		id := idPart(rest)
		if n, err := strconv.ParseInt(strings.TrimPrefix(id, "c"), 10, 64); err == nil && n > 0 &&
			strings.HasPrefix(id, "c") {
			return SyntheticRef{Kind: FedSchemeHub, ConnID: n}, true
		}
		return SyntheticRef{Kind: FedSchemeHub}, true
	}
	if rest, found := strings.CutPrefix(baseURL, "peer://"); found {
		id := idPart(rest)
		// Spoke form: peer://c<conn>.<peer> (relayed by one hub connection),
		// or peer://c<conn>.p<link> (a partner hub's catalog relayed by one
		// hub connection, ticket #46).
		// Hub form: peer://<peer>, or peer://p<link> (learned over a link).
		if head, tail, found := strings.Cut(id, "."); found && strings.HasPrefix(head, "c") {
			conn, err := strconv.ParseInt(strings.TrimPrefix(head, "c"), 10, 64)
			if err != nil || conn <= 0 {
				return SyntheticRef{}, false
			}
			if link, ok := parseLinkSeg(tail); ok {
				return SyntheticRef{Kind: FedSchemePeer, ConnID: conn, LinkID: link}, true
			}
			peer, perr := strconv.ParseInt(tail, 10, 64)
			if perr == nil && peer > 0 {
				return SyntheticRef{Kind: FedSchemePeer, ConnID: conn, PeerID: peer}, true
			}
			return SyntheticRef{}, false
		}
		if link, ok := parseLinkSeg(id); ok {
			return SyntheticRef{Kind: FedSchemePeer, LinkID: link}, true
		}
		n, err := strconv.ParseInt(id, 10, 64)
		if err == nil && n > 0 {
			return SyntheticRef{Kind: FedSchemePeer, PeerID: n}, true
		}
	}
	return SyntheticRef{}, false
}

// parseLinkSeg reads the p<id> link segment of a peering synthetic URL
// (ticket #46). The p prefix keeps the link id space disjoint from the
// numeric peer ids a plain peer:// authority carries.
func parseLinkSeg(s string) (int64, bool) {
	if !strings.HasPrefix(s, "p") {
		return 0, false
	}
	n, err := strconv.ParseInt(s[1:], 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// idPart returns s up to its first '/': the identity segment of a synthetic
// URL, whether or not the API path is already appended.
func idPart(s string) string {
	if i := strings.IndexByte(s, '/'); i >= 0 {
		return s[:i]
	}
	return s
}

// SyntheticConnID reports the hub connection a synthetic backend rides
// (0 = none).
func SyntheticConnID(baseURL string) int64 {
	ref, _ := ParseSynthetic(baseURL)
	return ref.ConnID
}

// PeerBackendURL is the synthetic base_url for one peer id (hub side).
func PeerBackendURL(peerID int64) string {
	return "peer://" + strconv.FormatInt(peerID, 10)
}

// HubBackendURL is a spoke's synthetic backend for one hub connection's own
// catalog.
func HubBackendURL(connID int64) string {
	return "hub://c" + strconv.FormatInt(connID, 10)
}

// PeerBackendURLVia is a spoke's synthetic backend for a peer's catalog as
// relayed by one hub connection. The two ids are joined with a DOT, not a
// slash: the synthetic identity must live entirely in the URL's authority, so
// that the path of a routed request URL is still the API path the serving
// relay dispatches on ("peer://c1.2/v1/chat/completions").
func PeerBackendURLVia(connID, peerID int64) string {
	return "peer://c" + strconv.FormatInt(connID, 10) + "." + strconv.FormatInt(peerID, 10)
}

// PeerBackendURLLink is the synthetic base_url for one peering link's
// learned catalog (hub side, ticket #46): peer://p<link-id>. The p prefix
// keeps the authority disjoint from numeric spoke peer ids.
func PeerBackendURLLink(linkID int64) string {
	return "peer://p" + strconv.FormatInt(linkID, 10)
}

// PeerBackendURLViaLink is a spoke's synthetic backend for a partner hub's
// catalog as relayed by one hub connection (ticket #46): the hub forwards
// its link-learned entries down its own spoke channels, and the spoke
// materializes them under this per-connection identity.
func PeerBackendURLViaLink(connID, linkID int64) string {
	return "peer://c" + strconv.FormatInt(connID, 10) + ".p" + strconv.FormatInt(linkID, 10)
}

// syntheticWhere matches synthetic backends in SQL (mirrors
// SyntheticBaseURL: keep the two in sync). Two variants: bare for statements
// that address `backends` directly (UPDATE/DELETE/subselect), b.-qualified
// for the model-join queries below.
const syntheticWhere = `base_url LIKE 'peer://%' OR base_url LIKE 'hub://%'`

const syntheticWhereB = `b.base_url LIKE 'peer://%' OR b.base_url LIKE 'hub://%'`

// serverOwnedWhereB (ticket #47): the POSITIVE server-owned claim on a
// spoke — a hub:// row whose frame carried the server-owned flag is the
// hub's OWN capacity, free within the hub's federation family. The fairness
// Local column (#56) reads exactly this set: the consumption the ledger
// stays silent about.
const serverOwnedWhereB = `m.server_owned=1 AND b.base_url LIKE 'hub://%'`

// serverOwnedFreeWhereB (ticket #47): the canonical server-owned exemption —
// NOT(serverOwnedWhereB), composed from it so the two halves of the same
// fold can never drift: the ledger excludes exactly what the Local column
// shows. FedUserTotals pass 4 and FedConsumedSlice are two views of this
// ONE fold and interpolate this ONE predicate: hand-copied variants could
// silently desynchronize the ledger net from its consumed view (SQL strings
// are opaque to the compiler), so the single-definition rule is pinned by
// TestServerOwnedPredicateShared. Scheme-scoped on purpose: a
// peer://c<conn>.<p> row flagged server-owned is ANOTHER spoke's capacity —
// reaching it crossed this box's boundary, so it is billed normally.
const serverOwnedFreeWhereB = `NOT (` + serverOwnedWhereB + `)`

// connSyntheticWhere matches the synthetic backends that ride ONE hub
// connection (ticket #24: a channel died, so only ITS materialized rows go
// offline — the other hubs stay reachable).
func connSyntheticWhere(connID int64) string {
	c := strconv.FormatInt(connID, 10)
	return `base_url = 'hub://c` + c + `' OR base_url LIKE 'peer://c` + c + `.%'`
}

// ------------------------------------------------------------- backends

// EnsureSyntheticBackend finds the backend with this exact base_url or
// creates it. backends.name is UNIQUE but two peers may share a display
// name (that is the grouping use case), so a name collision falls back to
// "name (base_url)" — base_url is unique per synthetic backend by
// construction.
func EnsureSyntheticBackend(db *sql.DB, name, baseURL string) (*Backend, error) {
	var id int64
	err := db.QueryRow(`SELECT id FROM backends WHERE base_url=?`, baseURL).Scan(&id)
	if err == nil {
		return BackendByID(db, id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	b, err := CreateBackend(db, name, baseURL, "")
	if errors.Is(err, ErrExists) {
		b, err = CreateBackend(db, fmt.Sprintf("%s (%s)", name, baseURL), baseURL, "")
	}
	return b, err
}

// BackendByBaseURL resolves a backend by its exact base_url (synthetic
// backends are keyed this way).
func BackendByBaseURL(db *sql.DB, baseURL string) (*Backend, error) {
	var id int64
	err := db.QueryRow(`SELECT id FROM backends WHERE base_url=?`, baseURL).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return BackendByID(db, id)
}

// SetBackendEnabled flips a backend's enabled flag (materialization: peer
// offline disables the synthetic backend — its model rows stay so model ids
// survive the reconnect; peer deleted removes them via DeleteBackendCascade).
func SetBackendEnabled(db *sql.DB, id int64, enabled bool) error {
	res, err := db.Exec(`UPDATE backends SET enabled=? WHERE id=?`, b2i(enabled), id)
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

// SetSyntheticBackendsEnabled enables/disables every synthetic backend in
// one statement (spoke channel died: everything materialized is unreachable).
func SetSyntheticBackendsEnabled(db *sql.DB, enabled bool) error {
	_, err := db.Exec(`UPDATE backends SET enabled=? WHERE `+syntheticWhere, b2i(enabled))
	return err
}

// SetConnSyntheticBackendsEnabled enables/disables the synthetic backends that
// ride ONE hub connection (ticket #24: that channel died or was disabled, so
// only ITS materialized rows go offline — the other hubs stay reachable).
func SetConnSyntheticBackendsEnabled(db *sql.DB, connID int64, enabled bool) error {
	_, err := db.Exec(`UPDATE backends SET enabled=? WHERE `+connSyntheticWhere(connID), b2i(enabled))
	return err
}

// DeleteConnSynthetic removes every materialized artifact (synthetic backends
// + model rows + federated-group memberships) that rides ONE hub connection
// (ticket #24: the connection was deleted, so nothing will re-materialize it).
// Federated GROUPS are not touched here: they are namespaced by the hub's
// slug, not keyed by the connection id, so the fed layer prunes them in the
// same teardown via DeleteFederatedGroupsNotIn(nil, slug) — a deleted
// connection sends no more frames, and the frame-time prune would never run
// for its <slug>/ groups again.
func DeleteConnSynthetic(db *sql.DB, connID int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	mods := `SELECT id FROM models WHERE backend_id IN
		(SELECT id FROM backends WHERE ` + connSyntheticWhere(connID) + `)`
	if _, err := tx.Exec(`DELETE FROM model_group_members WHERE model_id IN (` + mods + `)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM fed_allowlist WHERE model_id IN (` + mods + `)`); err != nil {
		return err
	}
	// #128: forget the durable acceptances for the names this teardown frees
	// (before the model delete: the subselect reads the rows). The connection
	// is gone for good, so its slug can be handed to a different provider —
	// that stranger must not inherit an approval the admin gave to someone
	// else. PurgeSynthetic deliberately does NOT do this: a restart keeps the
	// decisions, that is the whole point of #128.
	if _, err := tx.Exec(`DELETE FROM fed_price_accepted WHERE name IN
		(SELECT name FROM models WHERE backend_id IN
			(SELECT id FROM backends WHERE ` + connSyntheticWhere(connID) + `))`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM models WHERE backend_id IN
		(SELECT id FROM backends WHERE ` + connSyntheticWhere(connID) + `)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM backends WHERE ` + connSyntheticWhere(connID)); err != nil {
		return err
	}
	return tx.Commit()
}

// SetPeerBackendEnabled enables/disables one peer's synthetic backend on
// either side (peer://<id>), no-op when the backend does not exist yet.
func SetPeerBackendEnabled(db *sql.DB, peerID int64, enabled bool) error {
	_, err := db.Exec(`UPDATE backends SET enabled=? WHERE base_url=?`,
		b2i(enabled), PeerBackendURL(peerID))
	return err
}

// SetConnPeerBackendEnabled enables/disables one relayed peer's synthetic
// backend as it rides ONE hub connection (peer://c<conn>.<id>), no-op when
// the backend does not exist yet (ticket #24: a StatusFrame about a third
// spoke arriving on connection X flips only X's copy of that peer).
func SetConnPeerBackendEnabled(db *sql.DB, connID, peerID int64, enabled bool) error {
	_, err := db.Exec(`UPDATE backends SET enabled=? WHERE base_url=?`,
		b2i(enabled), PeerBackendURLVia(connID, peerID))
	return err
}

// SetPeerLinkBackendEnabled enables/disables one peering link's synthetic
// backend (peer://p<id>): the link channel died → disabled (rows kept for
// model-id stability), channel came back → re-enabled. No-op when the
// backend does not exist yet.
func SetPeerLinkBackendEnabled(db *sql.DB, linkID int64, enabled bool) error {
	_, err := db.Exec(`UPDATE backends SET enabled=? WHERE base_url=?`,
		b2i(enabled), PeerBackendURLLink(linkID))
	return err
}

// SetConnPeerLinkBackendEnabled enables/disables one relayed link's
// synthetic backend as it rides ONE hub connection (peer://c<conn>.p<id>):
// a spoke received a Status frame about a link of its hub, so only THIS
// connection's copy of that partner's catalog flips (mirror of
// SetConnPeerBackendEnabled, ticket #46).
func SetConnPeerLinkBackendEnabled(db *sql.DB, connID, linkID int64, enabled bool) error {
	_, err := db.Exec(`UPDATE backends SET enabled=? WHERE base_url=?`,
		b2i(enabled), PeerBackendURLViaLink(connID, linkID))
	return err
}

// DeleteLinkSynthetic removes every materialized row learned over ONE
// peering link (the link was deleted: nothing will re-materialize it).
func DeleteLinkSynthetic(db *sql.DB, linkID int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	mods := `SELECT id FROM models WHERE backend_id IN
		(SELECT id FROM backends WHERE base_url=?)`
	if _, err := tx.Exec(`DELETE FROM model_group_members WHERE model_id IN (`+mods+`)`,
		PeerBackendURLLink(linkID)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM fed_allowlist WHERE model_id IN (`+mods+`)`,
		PeerBackendURLLink(linkID)); err != nil {
		return err
	}
	// #128: forget the durable acceptances for the names this teardown frees
	// (before the model delete: the subselect reads the rows). A deleted link
	// can be re-paired with a partner whose slug sanitizes to the same value,
	// and that stranger must not inherit an approval made for the old one.
	if _, err := tx.Exec(`DELETE FROM fed_price_accepted WHERE name IN
		(SELECT name FROM models WHERE backend_id IN
			(SELECT id FROM backends WHERE base_url=?))`,
		PeerBackendURLLink(linkID)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM models WHERE backend_id IN (`+mods+`)`,
		PeerBackendURLLink(linkID)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM backends WHERE base_url=?`,
		PeerBackendURLLink(linkID)); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteBackendCascade removes a backend with every model row hanging off
// it (group memberships first: model_group_members has no cascade). The
// plain DeleteBackend refuses a backend that still has models — synthetic
// backends are always torn down wholesale, so this is their path.
func DeleteBackendCascade(db *sql.DB, id int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM model_group_members
		WHERE model_id IN (SELECT id FROM models WHERE backend_id=?)`, id); err != nil {
		return err
	}
	// Allowlist rows first: the FK cascade would also drop them with the
	// models, but running the sweep BEFORE the model delete keeps this
	// statement honest on its own terms (after it, the subselect is empty
	// and the statement silently deletes nothing).
	if _, err := tx.Exec(`DELETE FROM fed_allowlist WHERE model_id IN
		(SELECT id FROM models WHERE backend_id=?)`, id); err != nil {
		return err
	}
	// #128: forget the durable acceptances for the names this teardown frees
	// (same before-the-model-delete rule as the allowlist sweep above). The
	// provider is gone for good — a canonical name it held can be re-claimed
	// by a different origin, which must not inherit this admin's approval.
	if _, err := tx.Exec(`DELETE FROM fed_price_accepted WHERE name IN
		(SELECT name FROM models WHERE backend_id=?)`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM models WHERE backend_id=?`, id); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM backends WHERE id=?`, id)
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
	return tx.Commit()
}

// SyntheticStaleForRole reports whether any synthetic backend in the DB was
// materialized by a DIFFERENT role than the one given. A role change made
// while the relay was down leaves the outgoing role's rows with no frame left
// to prune them (#155), so the first start after such a change must detect
// and purge them. The scheme table (the URL builders above) is the ground
// truth: a hub materializes ONLY peer://<peer> and peer://p<link>; a spoke
// materializes ONLY hub://c<conn>, peer://c<conn>.<peer> and
// peer://c<conn>.p<link>; standalone materializes nothing. So a hub holding a
// hub:// or peer://c… backend, a spoke holding a bare peer://… backend, or
// any role holding synthetic rows while standalone is stale. Keep in sync
// with the builders and syntheticWhere.
func SyntheticStaleForRole(db *sql.DB, role string) (bool, error) {
	var where string
	switch role {
	case FedRoleHub:
		where = `base_url LIKE 'hub://%' OR base_url LIKE 'peer://c%'`
	case FedRoleSpoke:
		where = `base_url LIKE 'peer://%' AND base_url NOT LIKE 'peer://c%'`
	case FedRoleStandalone:
		where = syntheticWhere
	default:
		return false, nil
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM backends WHERE ` + where).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// PurgeSynthetic clears every materialized artifact (synthetic backends with
// their model rows, federated groups): the startup / role-transition sweep.
// Everything materialized is rebuilt from live catalog frames, so anything
// in the DB before a fresh start is stale by definition.
func PurgeSynthetic(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Members of federated groups get their recorded pre-join visibility back
	// (the DeleteFederatedGroupsNotIn / UpdateGroup rule), NOT a blanket
	// 'public'. A spoke's local model absorbed by a federated group was
	// flipped internal with its prior state recorded in prev_visibility; a
	// blanket 'public' here would expose a model that was originally internal
	// to keys that could never see it, unrecoverably. prev_visibility is
	// NOT NULL DEFAULT 'public', so members with no recorded prior state still
	// return to public (the old behaviour) while genuinely-internal ones do
	// not leak.
	if _, err := tx.Exec(`UPDATE models SET visibility=(
			SELECT gm.prev_visibility FROM model_group_members gm
			WHERE gm.model_id=models.id AND gm.group_id IN
				(SELECT id FROM model_groups WHERE federated=1))
		WHERE id IN (SELECT model_id FROM model_group_members WHERE group_id IN
			(SELECT id FROM model_groups WHERE federated=1))`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM model_group_members
		WHERE group_id IN (SELECT id FROM model_groups WHERE federated=1)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM model_groups WHERE federated=1`); err != nil {
		return err
	}
	mods := `SELECT id FROM models WHERE backend_id IN
		(SELECT id FROM backends WHERE ` + syntheticWhere + `)`
	// Clear memberships of the doomed rows in ANY group (not just
	// federated ones): admin groups may adopt materialized models by
	// design (a federated group is a group whose members live on other
	// relays), so this sweep must run before the model delete or the FK
	// blocks it.
	if _, err := tx.Exec(`DELETE FROM model_group_members WHERE model_id IN (` + mods + `)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM fed_allowlist WHERE model_id IN (` + mods + `)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM models WHERE backend_id IN
		(SELECT id FROM backends WHERE ` + syntheticWhere + `)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM backends WHERE ` + syntheticWhere); err != nil {
		return err
	}
	return tx.Commit()
}

// ------------------------------------------------------------- models

// FedModelInput is one advertised model's materializable fields (the catalog
// frame payload minus the wire envelope).
type FedModelInput struct {
	Name             string
	UpstreamModel    string
	PriceIn          int64
	PriceOut         int64
	PriceCacheRead   int64
	PriceCacheWrite  int64
	ContextLength    int64
	BenchTokPerS     float64
	ConcurrencyLimit int64
	BusyThresholdPct int64
	// Output-token limits (#37): written verbatim onto the materialized row
	// (the frame is the provider's word on its own engine), exactly like
	// context_length.
	MaxTokensCap     int64
	MaxTokensDefault int64
	// Alias (ticket #24) is the compat name a materialized row also answers
	// to — the frame's plain name, kept so old clients resolve the row after
	// namespacing renamed it, AND so the proxy knows the wire name its
	// upstream serves it under. The upsert matches an existing row by
	// canonical name OR alias (so a slug change moves the row rather than
	// orphaning it) and writes the frame's alias whenever no OTHER row on this
	// backend already holds it: two hubs may share a plain name, and each row
	// must remember its own hub's name; within one backend the alias index is
	// unique, so the second of two same-named frame entries carries NULL and
	// still materializes (#208/#209). The wire name always lands in
	// fed_wire_name regardless, which is what forwarding rewrites to (#52).
	// "" = no alias (hub-local rows, and spoke rows whose canonical name IS the
	// wire name — hub-built global names).
	Alias string
	// LegacyName (hub-side global naming) is the frame's plain name when it
	// differs from Name: the pre-namespacing row on this backend still
	// carries the plain name with NO alias, so the upsert must also match
	// on it to migrate that row in place (keeping its id, usage references
	// and group memberships) instead of inserting a duplicate and letting
	// the prune sweep delete it. "" = nothing extra to match.
	LegacyName string
	// Owner is the owner segment Name was built from (FederatedName's
	// middle segment, "" when ownerless). The alias-arm match consults it:
	// a row reached through the alias may only be renamed when it belongs
	// to the SAME owner (see aliasArmMayRename). "" = the frame carries no
	// owner claim (hub-side unstamped frames, which never set Alias).
	Owner string
	// Fast-pass admission meta (ticket #33): written verbatim onto the
	// materialized row so the receiving relay gates the borrowed row at the
	// provider's own limits. FastpassMode "" lands as 'off' (a frame from a
	// pre-#33 peer keeps today's behaviour).
	FastpassMode     string
	FastpassSchedule string
	FastpassLimit    int64
	FastpassSlots    int64
	// ServerOwned (ticket #47): the provider declared this model server-owned
	// (its backend has no fairness owner). Persisted onto the materialized
	// row (models.server_owned) so the spoke-side fairness pass can zero the
	// local consume charge for hub-owned rows. A frame from a pre-#47 peer
	// carries no flag → false → today's billing, unchanged.
	ServerOwned bool
	// ProviderOnline (#113): the provider's health-cache verdict for the
	// backend behind this model, stamped onto the frame when it was built.
	// Persisted to models.fed_provider_online — the consumer's effective
	// online for the row is "channel alive AND this flag". nil = the frame
	// carries no claim (pre-#113 sender) → online (today's behaviour).
	ProviderOnline *bool
	// InputModalities / OutputModalities (#147): the provider's declared
	// capability pair, written onto the materialized row so the local proxy's
	// input gate judges the borrowed row by what the provider's engine
	// actually accepts instead of the 'text' column default. Untrusted input:
	// sanitizeFedModalities filters it to the closed enum before either arm
	// writes, and a frame that carries nothing (a pre-#147 peer) lands 'text'
	// — exactly the row a pre-#147 materialization produced.
	InputModalities  []string
	OutputModalities []string
	// ModelUID (#169) is the ORIGIN's stable identity for this model,
	// carried on the frame verbatim — the receiver never mints for a
	// materialized model, it stores what the wire carries. The upsert
	// matches an existing row on it FIRST (a canonical-name change then
	// follows the identity instead of orphaning it), and writes it to
	// models.model_uid + model_identity in the same tx — verdict-aware
	// since #223: a UUID already claimed by another backend's row (#171)
	// is refused and lands in NEITHER (the row keeps no cache identity).
	// "" = the frame carries no identity (a pre-#169 sender): no UUID arm,
	// no identity row — today's name/alias/legacy matching, byte for byte.
	ModelUID string
}

// PriceGateOutcome is what one UpsertFedModel call did about #59's price
// gate, so the fed layer can log the event the audit line records.
type PriceGateOutcome int

const (
	// PriceGateNone: no gate involved (prices unchanged on an accepted row).
	PriceGateNone PriceGateOutcome = iota
	// PriceGatePending: the frame repriced an existing row; the new prices
	// are stored pending and serving is disabled until the admin acts.
	PriceGatePending
	// PriceGateCleared: the provider re-pushed the stored prices, so a
	// previous gate is lifted and serving resumed.
	PriceGateCleared
	// PriceGateBirth (#124): a first materialization — the row is born
	// gated, awaiting the admin's acceptance before it serves or is shared.
	PriceGateBirth
)

func (o PriceGateOutcome) String() string {
	switch o {
	case PriceGatePending:
		return "pending"
	case PriceGateCleared:
		return "cleared"
	case PriceGateBirth:
		return "birth"
	default:
		return "none"
	}
}

// PriceChange is one gated price proposal on a materialized row, as read by
// AcceptFedModelPrice: Old is what the row carries (the price users are
// committed to, or the proposal itself on a birth-gated row), New is the
// provider's proposal. Field order matches the price columns: in, out,
// cache_read, cache_write (micro-units).
type PriceChange struct {
	ModelID int64    `json:"model_id"`
	Name    string   `json:"name"`
	Old     [4]int64 `json:"old"`
	New     [4]int64 `json:"new"`
}

// priceChangeDetail renders one audit detail line for a price event:
// "in:100->500 out:… cache_read:… cache_write:…" (micro-units, the raw
// stored shape — the audit trail is machine-facing).
func priceChangeDetail(old, nw [4]int64) string {
	return fmt.Sprintf("in:%d->%d out:%d->%d cache_read:%d->%d cache_write:%d->%d",
		old[0], nw[0], old[1], nw[1], old[2], nw[2], old[3], nw[3])
}

// PriceSet renders one price quadruple for audit details (#124): there is
// no old→new on a first materialization — the frame's proposal is the whole
// fact ("in:100 out:200 cache_read:300 cache_write:400"). Exported so the
// accept endpoint's audit line renders a BIRTH accept with the same shape
// instead of a misleading "100->100" arrow (#124 ocr).
func PriceSet(p [4]int64) string {
	return fmt.Sprintf("in:%d out:%d cache_read:%d cache_write:%d", p[0], p[1], p[2], p[3])
}

// UpsertFedModel inserts or updates one materialized model row. With no
// alias or legacy name it is keyed by (backend_id, name): an update keeps
// the row id, so usage_log.model_id references and group memberships
// survive catalog churn (plan: model_id stability). With an alias and/or a
// legacy name it is keyed by (backend_id, name OR alias OR legacy name):
// the canonical name first, then the alias, then the legacy plain name, so
// a hub that renames (slug changes) — or a namespacing upgrade meeting a
// pre-namespacing row — moves the SAME row to the new canonical name
// instead of inserting a duplicate and orphaning the old one. The frame's
// alias is written while the row's alias is still the materializer's (equal
// to the previous wire name or empty — see the #52 guard below); an
// admin-set alias survives the frame. An alias another row on this backend
// already holds is dropped to NULL rather than losing the model (#208/#209).
// The wire name itself is always recorded in fed_wire_name: it is the row's
// wire name at its upstream, not
// a claim on the plain name globally (see the migration 0022 note).
//
// A re-push that CHANGES the prices of an existing row is gated (#59), and
// a first materialization is born gated (#124) — see UpsertFedModelGated.
func UpsertFedModel(db *sql.DB, backendID int64, in FedModelInput) error {
	_, err := UpsertFedModelGated(db, backendID, in)
	return err
}

// UpsertFedModelGated is UpsertFedModel reporting what the #59/#124 price
// gate did. The gate has two arms.
//
// CHANGE GATE (#59): when the frame refers to an EXISTING materialized row
// and any of the four prices differs from the stored one, the new prices are
// NOT applied. They move to the pending columns, price_pending=1 disables
// serving (ModelByName/ListPublicModels/group eligibility all refuse the
// row — the same 404 shape as a disabled model), and an audit line names
// the proposal, all in the same transaction. Non-price fields keep applying
// (the provider owns them). Since #116 the frame does NOT re-apply `enabled`:
// the admin's disable of a borrowed row is durable across re-pushes (the
// gate lives on price_pending, never on the admin's enable flag), and the
// UPDATE arms never touch visibility or fed_visibility either — the hub
// admin's overrides survive every provider push.
//
// BIRTH GATE (#124): a first-time materialization is born price_pending=1
// with the frame's proposal in BOTH the active and the pending columns
// (Decision 2: no half-priced limbo — ACCEPT is exactly "clear the flag",
// and the active copy is unobservable anyway because the price_pending=0
// filters refuse the row until then). Every provider price, first included,
// needs the local admin's acceptance before the row serves or is shared;
// a re-push with DIFFERENT prices while gated refreshes the pending columns
// and stays gated. The audit line names the arrival awaiting acceptance.
//
// CLEAR RULE (#124): a re-push whose prices equal the STORED (active)
// columns clears the gate in the same statement (pending NULL,
// price_pending=0) and serving resumes — for a CHANGE-gated row that means
// the provider restored the agreed (old) prices (re-pushing the proposal
// keeps the row gated), and for a legacy pre-#124 rejected row (gated with
// no proposal) it is the provider-compliance recovery path. A BIRTH-gated
// row is the exception: its stored columns ARE the proposal, so an equal
// re-push is the provider's routine post-connect catalog, NOT a clear —
// clearing there would lift the gate on the next reconnect without the
// admin ever deciding. Only ACCEPT clears a birth gate.
//
// IDENTITY (#169): when the frame carries a ModelUID, the resolve query
// matches it FIRST — a canonical-name change (slug/owner/uniquify) then
// follows the identity instead of orphaning the row, and the row's
// model_uid cache column plus the durable model_identity table are written
// in the same tx (the identity re-links after a row death). A frame with
// no UUID (pre-#169 sender) never matches the UUID arm and writes no
// identity: today's name/alias/legacy matching, byte for byte. The UUID
// arm is also exempt from the alias-arm rename-hijack guard — a row
// reached by its own UUID belongs to the frame by construction.
//
// Both identity writes are VERDICT-AWARE (#223): a UUID already claimed by
// a row on another backend (#171) is refused silently, and the refusal
// strips the cache column too — the insert arms below are born
// model_uid NULL, the update arms keep whatever identity the row already
// carries. proxy.record stamps the cache column onto every usage row, so
// a refused claim cached there would resolve the claiming peer's traffic
// through the victim's identity in every identity-keyed fold; stripped,
// the frame degrades to a pre-#169 frame end to end.
//
// The gate is receiver-side and role-agnostic: it lands on every materialized
// row, on a hub (peer://) and on a spoke (hub://) alike — the local admin of
// whichever box borrows the row decides whether to carry it. Pre-existing
// rows materialized before the #124 upgrade keep serving: there is NO
// retroactive gating (Decision 1 — an upgrade must never silently darken a
// working hub).
func UpsertFedModelGated(db *sql.DB, backendID int64, in FedModelInput) (PriceGateOutcome, error) {
	tx, err := db.Begin()
	if err != nil {
		return PriceGateNone, err
	}
	defer tx.Rollback()
	// Resolve the row this frame refers to: the UUID FIRST when the frame
	// carries one (#169 — a canonical-name change then follows the identity
	// instead of orphaning the row), then the canonical name (the stable
	// case), then the alias (a slug change renamed the row last time), then
	// the legacy plain name (a pre-namespacing row awaiting migration on
	// this backend). Each extra clause only applies when the frame carries
	// that value; a pre-#169 frame carries no UUID and the name/alias/legacy
	// arms stand byte-for-byte as they were.
	var rowID int64
	var curUID string
	var curAlias sql.NullString
	var curWire string
	var rowName string
	var curPrice [4]int64
	var curPending int
	var curPendingPrice [4]sql.NullInt64
	var curPruned int
	q := `SELECT id, COALESCE(model_uid,''), alias, name, fed_wire_name, price_in, price_out, price_cache_read,
		price_cache_write, price_pending, pending_price_in, pending_price_out,
		pending_price_cache_read, pending_price_cache_write, fed_pruned FROM models WHERE backend_id=? AND (`
	args := []any{backendID}
	if in.ModelUID != "" {
		q += `model_uid=? OR `
		args = append(args, in.ModelUID)
	}
	q += `name=?`
	args = append(args, in.Name)
	if in.Alias != "" {
		q += ` OR alias=?`
		args = append(args, in.Alias)
	}
	if in.LegacyName != "" && in.LegacyName != in.Name {
		q += ` OR name=?`
		args = append(args, in.LegacyName)
	}
	// Precedence: UUID (when carried) > canonical name > alias > legacy.
	caseExpr := `CASE WHEN name=? THEN 0 WHEN alias=? THEN 1 ELSE 2 END`
	if in.ModelUID != "" {
		caseExpr = `CASE WHEN model_uid=? THEN 0 WHEN name=? THEN 1 WHEN alias=? THEN 2 ELSE 3 END`
		args = append(args, in.ModelUID)
	}
	q += `) ORDER BY ` + caseExpr + ` LIMIT 1`
	args = append(args, in.Name, in.Alias)
	err = tx.QueryRow(q, args...).Scan(&rowID, &curUID, &curAlias, &rowName, &curWire,
		&curPrice[0], &curPrice[1], &curPrice[2], &curPrice[3], &curPending,
		&curPendingPrice[0], &curPendingPrice[1], &curPendingPrice[2], &curPendingPrice[3],
		&curPruned)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PriceGateNone, err
	}
	// #169: a UUID match is PROOF of identity — the rename-hijack guard
	// below exists for the ALIAS arm (two frame entries sharing one alias,
	// where renaming the wrong row would steal it), and a row reached by
	// its own UUID belongs to this frame by construction. The guard stands
	// unchanged for every non-UUID match.
	uuidMatch := in.ModelUID != "" && curUID == in.ModelUID
	if err == nil && !uuidMatch && rowName != in.Name && rowName != in.LegacyName &&
		!aliasArmMayRename(rowName, in.Name, in.Owner, in.Alias) {
		// The match came through the ALIAS arm and the row is not this entry's:
		// two frame entries share this alias and this one is another entry's row
		// — renaming it would be a rename-hijack (the other entry's model
		// silently loses its row, and #208: the uniquified name the caller just
		// walked to gets undone, so one row survives carrying a mixture of the
		// two entries). Refuse the match; the insert below materializes THIS
		// entry as its own row, giving up the alias (#209) rather than stealing
		// or colliding with the row that holds it.
		// Refusing the match means the row is not this entry's: forget the id and
		// the alias it carries, so neither the update arm nor the alias-claim
		// check below can act on a row this frame does not own.
		err = sql.ErrNoRows
		rowID = 0
		curAlias = sql.NullString{}
	}
	// The alias is the row's hub-side WIRE name (the frame's plain name) and
	// is written whenever the frame carries one (spoke side; the hub side
	// passes ""). A row keeps it across re-pushes even when a row on ANOTHER
	// backend answers to the same name: two hubs may each share a model called
	// "gamma", and every materialized row must remember the name its hub serves
	// it under, or the spoke cannot forward requests there. Ambiguity across
	// backends is handled at resolution instead — ModelByName picks
	// deterministically (exact canonical name first, then public, then lowest
	// id), so the plain name keeps one stable winner and every row stays
	// reachable by its namespaced canonical name. Within ONE backend the index
	// is unique, so two entries of one frame sharing the frame's plain name
	// cannot both hold it: the loser carries NULL (#208/#209, below) and keeps
	// its row.
	//
	// #52 alias ownership: an alias equal to the row's previous wire name
	// (or empty) is the materializer's own — rewrite it freely, that is how
	// a hub-side rename follows into the alias. An alias that differs was
	// set by an admin (or owner) through the PATCH path and must survive
	// the re-push; the wire name itself moves to fed_wire_name, so serving
	// does not care what the alias says.
	wantAlias := in.Alias
	wire := in.Alias
	if wire == "" {
		// No separate wire name (spoke-side verbatim GlobalName frames,
		// hub-side unstamped): the canonical name IS what the upstream
		// serves the row under.
		wire = in.Name
	}
	if curAlias.Valid && curAlias.String != "" && curAlias.String != curWire {
		wantAlias = curAlias.String
	}
	// #208/#209: the alias is a convenience, not a claim. Two entries of one
	// frame may carry the same plain name (a spoke serving two same-named models
	// off two of its own backends, a hub whose own backends have two owners
	// sharing a name), and models_alias_uq is unique PER BACKEND, so only one of
	// them can hold it. Before this, the loser was dropped: the second insert
	// died on the index (#209, logged) or the alias-arm match above renamed the
	// first entry's row (#208). Here the loser keeps NULL and still gets its row
	// — the name it answers to is its canonical name, and the forwarding name it
	// would have put in the alias is in fed_wire_name, which is what #52 made
	// authoritative. Resolution keeps one deterministic winner for the plain name
	// (ModelByName: exact canonical name first, then public, then lowest id) and
	// every row stays reachable by its own canonical name.
	if wantAlias != "" {
		held, aerr := aliasHeldOnBackend(tx, backendID, wantAlias, rowID)
		if aerr != nil {
			return PriceGateNone, aerr
		}
		if held {
			wantAlias = ""
		}
	}
	fpMode, fpSchedule, fpLimit, fpSlots := sanitizeFedFastpass(
		in.FastpassMode, in.FastpassSchedule, in.FastpassLimit, in.FastpassSlots,
		in.ConcurrencyLimit)
	// Output limits (#37) sanitize before either arm writes: a frame must
	// never land a negative in the columns (migration 0025 has no CHECK,
	// and every other ingest path clamps — parseEngineMetaNum, both PATCH
	// handlers). Same helper style as sanitizeFedFastpass.
	capV, defV := sanitizeFedOutLimits(in.MaxTokensCap, in.MaxTokensDefault)
	// Catalog numerics (#244, third column #282) quarantine at the same seam
	// — and deliberately AFTER the fast-pass read above, which must keep
	// seeing the RAW concurrency claim: sanitizeFedFastpass fails closed on
	// a nonsensical gate (a negative conc drops the whole fast-pass, the #33
	// rule), so it tattles on what the peer actually said. From here down,
	// every write site — the three UPDATE arms and both INSERT arms through
	// insertMaterializedModel — reads only the quarantined triple, so no arm
	// can forget it and a future fifth arm inherits the quarantine.
	in.ContextLength, in.ConcurrencyLimit, in.BusyThresholdPct =
		sanitizeFedCatalogNumerics(in.ContextLength, in.ConcurrencyLimit, in.BusyThresholdPct)
	// #113 provider-health stamp: absent (nil) = the frame carries no claim
	// (pre-#113 sender) = online, so old frames keep the row's optimistic
	// default; an explicit false lands 0 and the badge folds it with the
	// channel verdict.
	provOnline := 1
	if in.ProviderOnline != nil && !*in.ProviderOnline {
		provOnline = 0
	}
	// #147 declared modalities: sanitized like the fast-pass and output-limit
	// claims above, because a frame is a peer's claim and the columns are what
	// the local input gate enforces.
	inMods, outMods := sanitizeFedModalities(in.InputModalities, in.OutputModalities)
	if err == nil { // existing row: update in place, keep its id
		// #169: the frame's UUID is the row's identity. Refresh the durable
		// table's hint to this row — the re-link after a row death (the
		// identity outlived the row; this is the row it points back to) —
		// and the UPDATE arms below write the cache column. A frame with no
		// UUID (pre-#169 sender) writes neither: today's behaviour.
		//
		// #223: verdict-aware. A REFUSED claim (the UUID belongs to a row
		// on another backend, #171) must not touch the cache column either:
		// cacheUID stays NULL below, COALESCE keeps whatever identity the
		// row legitimately carries, and the frame degrades to a pre-#169
		// frame EVERYWHERE — durable table and cache alike. Caching a
		// refused claim would let proxy.record stamp it onto every usage
		// row, and every identity-keyed fold would then resolve the
		// claiming peer's traffic through the identity it targets.
		recorded, uerr := upsertFedModelIdentity(tx, in.ModelUID, rowID, backendID)
		if uerr != nil {
			return PriceGateNone, uerr
		}
		cacheUID := any(nullable(in.ModelUID))
		if !recorded {
			cacheUID = nil
		}
		// #168: a row the per-backend prune disabled because the provider
		// stopped advertising it is RE-ENABLED here — the provider is
		// advertising it again, so the disable is lifted and the flag
		// cleared. The flag is what makes this safe against #116: an
		// ADMIN disable carries fed_pruned=0 and is never touched, so a
		// re-push can never resurrect a row the local admin pulled back.
		// The re-enable is independent of the price gate below: a pruned
		// row that is also gated stays gated (price_pending=1 keeps it
		// unservable until the admin accepts), and a pruned row that the
		// admin re-enabled by hand (fed_pruned still 1) is simply
		// re-confirmed here.
		if curPruned == 1 {
			if _, err := tx.Exec(`UPDATE models SET enabled=1, fed_pruned=0 WHERE id=?`, rowID); err != nil {
				return PriceGateNone, err
			}
		}
		newPrice := [4]int64{in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite}
		if newPrice != curPrice {
			// #59 gate: the provider is repricing a row this box's users are
			// already committed to. The new prices are NOT applied — they
			// wait in the pending columns and price_pending disables serving
			// until the admin accepts (or the provider restores the stored
			// prices, which auto-clears). Every non-price field still applies
			// (the provider owns those) — including the #147 modality pair:
			// the declaration belongs to the provider's engine, so a re-push
			// that changes it is the provider correcting its own catalog and
			// must land (see sanitizeFedModalities for why refreshing is also
			// the only repair path). #116: the admin-owned trio (enabled,
			// visibility, fed_visibility) is NOT written here — a re-push must
			// never resurrect a disabled row or undo a share override. The
			// audit line is part of this transaction: a gated row with no
			// trail is the silent change the gate exists to prevent.
			if _, err := tx.Exec(`UPDATE models SET name=?, upstream_model=?,
				context_length=?, bench_tok_per_s=?,
				concurrency_limit=?, busy_threshold_pct=?, max_tokens_cap=?, max_tokens_default=?,
				alias=?, fed_wire_name=?,
				fastpass_mode=?, fastpass_schedule=?, fastpass_limit=?, fastpass_slots=?,
				server_owned=?, fed_provider_online=?, input_modalities=?, output_modalities=?,
				model_uid=COALESCE(?, model_uid),
				price_pending=1,
				pending_price_in=?, pending_price_out=?, pending_price_cache_read=?,
				pending_price_cache_write=? WHERE id=?`,
				in.Name, in.UpstreamModel,
				in.ContextLength, in.BenchTokPerS, in.ConcurrencyLimit, in.BusyThresholdPct,
				capV, defV,
				nullable(wantAlias), wire, fpMode, fpSchedule, fpLimit, fpSlots,
				b2i(in.ServerOwned), provOnline, inMods, outMods, cacheUID,
				in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite, rowID); err != nil {
				return PriceGatePending, err
			}
			if err := insertAuditTx(tx, AuditSystem, "model.price_pending", in.Name,
				priceChangeDetail(curPrice, newPrice)); err != nil {
				return PriceGatePending, err
			}
			// #136: this arm renames the row too (the UPDATE above writes
			// name=?), so the durable acceptance must move with it. The
			// clear arm's rekey cannot catch it later — by then the row
			// already carries the new name — and a record left behind under
			// the stale name both loses the admin's decision (a restart
			// re-pushes under the new name, finds no record, and re-gates a
			// price the admin accepted) and can wrongly auto-accept a
			// stranger that later claims the freed name.
			if rowName != in.Name {
				if err := moveAcceptedPriceHistory(tx, rowName, in.Name); err != nil {
					return PriceGatePending, err
				}
			}
			if err := commitAuditTx(tx); err != nil { // #136/#257: commit + memo re-invalidation — the bump rides EVERY commit attempt, an errored one included
				return PriceGatePending, err
			}
			return PriceGatePending, nil
		}
		// Prices match the stored row: apply everything as before, and clear
		// any gate this row carries — the provider restoring the agreed
		// prices resumes serving with no admin round-trip. #124 BIRTH-GATE
		// EXCEPTION: on a birth-gated row the stored columns ARE the
		// proposal (Decision 2), so an equal re-push is just the provider's
		// routine post-connect catalog push — clearing here would silently
		// lift the gate on the next reconnect (hub restart, network blip)
		// without the admin ever accepting, which is exactly what the gate
		// exists to prevent. Only ACCEPT clears a birth gate. The gated
		// states are distinguishable in the row: BIRTH = pending columns
		// equal the active ones; CHANGE-GATED = pending differs (its
		// restore-clear keeps clearing — the provider walking back is what
		// un-sticks it); LEGACY pre-#124 reject = gated with NO proposal
		// (pending NULL) — also keeps clearing, the provider complying is
		// its recovery path. The clear columns ride the same UPDATE so
		// "prices back" and "gate lifted" are one atomic fact. #116:
		// enabled/visibility/fed_visibility are NOT in this SET list — the
		// admin's flags on a borrowed row are durable across re-pushes.
		birthGated := curPending == 1 && curPendingPrice == [4]sql.NullInt64{
			{Int64: curPrice[0], Valid: true}, {Int64: curPrice[1], Valid: true},
			{Int64: curPrice[2], Valid: true}, {Int64: curPrice[3], Valid: true},
		}
		if birthGated {
			// Routine re-push of a birth-gated row: the non-price fields
			// still apply (the provider owns those), the gate and the
			// proposal stay exactly as they are. No audit line: the arrival
			// was audited at birth, and reconnects are routine — auditing
			// each one would bury the log.
			if _, err := tx.Exec(`UPDATE models SET name=?, upstream_model=?,
				context_length=?, bench_tok_per_s=?,
				concurrency_limit=?, busy_threshold_pct=?, max_tokens_cap=?, max_tokens_default=?,
				alias=?, fed_wire_name=?,
				fastpass_mode=?, fastpass_schedule=?, fastpass_limit=?, fastpass_slots=?,
				server_owned=?, fed_provider_online=?, input_modalities=?, output_modalities=?,
				model_uid=COALESCE(?, model_uid)
				WHERE id=?`,
				in.Name, in.UpstreamModel,
				in.ContextLength, in.BenchTokPerS, in.ConcurrencyLimit, in.BusyThresholdPct,
				capV, defV,
				nullable(wantAlias), wire, fpMode, fpSchedule, fpLimit, fpSlots,
				b2i(in.ServerOwned), provOnline, inMods, outMods, cacheUID, rowID); err != nil {
				return PriceGatePending, err
			}
			return PriceGatePending, tx.Commit()
		}
		if _, err := tx.Exec(`UPDATE models SET name=?, upstream_model=?, price_in=?, price_out=?,
			price_cache_read=?, price_cache_write=?, context_length=?, bench_tok_per_s=?,
			concurrency_limit=?, busy_threshold_pct=?, max_tokens_cap=?, max_tokens_default=?,
			alias=?, fed_wire_name=?,
			fastpass_mode=?, fastpass_schedule=?, fastpass_limit=?, fastpass_slots=?,
			server_owned=?, fed_provider_online=?, input_modalities=?, output_modalities=?,
			model_uid=COALESCE(?, model_uid),
			price_pending=0, pending_price_in=NULL, pending_price_out=NULL,
			pending_price_cache_read=NULL, pending_price_cache_write=NULL WHERE id=?`,
			in.Name, in.UpstreamModel, in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite,
			in.ContextLength, in.BenchTokPerS, in.ConcurrencyLimit, in.BusyThresholdPct,
			capV, defV,
			nullable(wantAlias), wire, fpMode, fpSchedule, fpLimit, fpSlots,
			b2i(in.ServerOwned), provOnline, inMods, outMods, cacheUID, rowID); err != nil {
			return PriceGateNone, err
		}
		// #128 rename-after-accept: this arm renames the row when the frame
		// matched through the alias or legacy-name arm (a hub slug change, a
		// pre-namespacing migration) and leaves it UNGATED — the durable
		// acceptance must move to the new name, or the next restart's re-push
		// under that name finds no record and re-gates a price the admin
		// already accepted. The CHANGE-gate arm re-keys its own rename now
		// (#136 — deferring it to this arm was wrong: after the gate arm's
		// rename, rowName == in.Name here and the rekey would be skipped);
		// the birth gate inserts fresh rows and has no history to move.
		if rowName != in.Name {
			if err := rekeyAcceptedPrice(tx, rowName, in.Name, newPrice); err != nil {
				return PriceGateNone, err
			}
		}
		if curPending == 0 {
			return PriceGateNone, tx.Commit()
		}
		if err := insertAuditTx(tx, AuditSystem, "model.price_cleared", in.Name,
			"provider re-pushed the stored prices; serving resumed ("+priceChangeDetail(curPrice, newPrice)+")"); err != nil {
			return PriceGateCleared, err
		}
		if err := commitAuditTx(tx); err != nil { // #136/#257: commit + memo re-invalidation (bump even on an errored commit)
			return PriceGateCleared, err
		}
		return PriceGateCleared, nil
	}
	// busy_threshold_pct explicit (column default is 0, cf. AddModels).
	// fed_visibility 'all' (#116): a materialized row is born INHERIT — the
	// row exists only while the provider shares it, so re-sharing it is the
	// provider's intent by construction; the hub admin's door (and migration
	// 0034 for pre-#116 rows) makes 'all' the default, not 'off'.
	//
	// #128 durable acceptance: a restart purges every synthetic row and the
	// provider's re-push lands HERE, as a fresh INSERT — so the birth gate
	// must consult the durable acceptance record before deciding. If the
	// admin already accepted this exact price for this canonical name
	// (fed_price_accepted, written by AcceptFedModelPrice), the row is
	// re-materialized, not born: insert UNGATED (price_pending=0, no pending
	// proposal — the active columns ARE the accepted price) and audit the
	// auto-accept. No record, or a different price → the #124 birth gate
	// below stands exactly as before: a never-accepted model still gates,
	// and a price the admin never agreed to still gates.
	birth := [4]int64{in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite}
	if has, err := matchAcceptedPrice(tx, in.Name, birth); err != nil {
		return PriceGateNone, err
	} else if has {
		if err := insertMaterializedModel(tx, backendID, in, wantAlias, wire,
			fpMode, fpSchedule, fpLimit, fpSlots, capV, defV, provOnline,
			inMods, outMods, false); err != nil {
			return PriceGateNone, err
		}
		if err := insertAuditTx(tx, AuditSystem, "model.price_autoaccepted", in.Name,
			"re-materialized at previously accepted prices ("+PriceSet(birth)+")"); err != nil {
			return PriceGateNone, err
		}
		if err := commitAuditTx(tx); err != nil { // #136/#257: commit + memo re-invalidation (bump even on an errored commit)
			return PriceGateNone, err
		}
		return PriceGateNone, nil
	}
	// #124 birth gate: the row is born price_pending=1 with the proposal in
	// BOTH the active and the pending columns (Decision 2). The active copy
	// is unobservable while gated (every serving/listing filter requires
	// price_pending=0), but it means ACCEPT is one flag-clear with no
	// half-priced limbo, and an equal-price re-push clears through the same
	// auto-clear the change gate has always had. The audit line is part of
	// this transaction: a new borrowed row awaiting acceptance with no trail
	// is the silent arrival the gate exists to make loud.
	if err := insertMaterializedModel(tx, backendID, in, wantAlias, wire,
		fpMode, fpSchedule, fpLimit, fpSlots, capV, defV, provOnline,
		inMods, outMods, true); err != nil {
		// No row was created: no gate was set either, so the outcome is
		// None — a caller must never switch on Birth for a failed upsert
		// (#124 ocr: Birth+error would log/keep a row that does not exist).
		return PriceGateNone, err
	}
	if err := insertAuditTx(tx, AuditSystem, "model.price_pending", in.Name,
		"first materialization awaits price acceptance ("+PriceSet(birth)+")"); err != nil {
		return PriceGateNone, err
	}
	if err := commitAuditTx(tx); err != nil { // #136/#257: commit + memo re-invalidation (bump even on an errored commit)
		return PriceGateNone, err
	}
	return PriceGateBirth, nil
}

// insertMaterializedModelCols is the shared column list of the two INSERT
// arms of UpsertFedModelGated (#128 ocr): the birth gate and the #128
// auto-accept must land the same 32 columns in the same order — hoisting the
// list means a future models column cannot silently arrive in one arm only.
const insertMaterializedModelCols = `INSERT INTO models(backend_id, upstream_model, name, visibility,
		enabled, price_in, price_out, price_cache_read, price_cache_write, context_length,
		bench_tok_per_s, concurrency_limit, busy_threshold_pct, max_tokens_cap, max_tokens_default,
		alias, fed_wire_name, fastpass_mode, fastpass_schedule, fastpass_limit, fastpass_slots, server_owned,
		fed_provider_online, input_modalities, output_modalities, model_uid, fed_visibility, price_pending,
		pending_price_in, pending_price_out, pending_price_cache_read, pending_price_cache_write)
		VALUES(?,?,?,'public',1,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'all',`

// insertMaterializedModel writes one materialized row on the INSERT side of
// UpsertFedModelGated, where the frame refers to no existing row. The two
// arms differ only in the gate tail: gated=true is the #124 birth gate —
// price_pending=1 with the frame's proposal parked in the pending columns;
// gated=false is the #128 auto-accept — price_pending=0 with the pending
// columns NULL (the active columns ARE the accepted price). The column list
// and the common argument order live here once so the two arms cannot
// silently diverge when models grows a column (#128 ocr).
//
// #169: the row is born with the frame's identity — the cache column
// (models.model_uid) and the durable table (model_identity, refreshed to
// this row's id) in the SAME tx. A frame with no UUID (pre-#169 sender)
// writes neither: the row's model_uid stays NULL, exactly as before.
//
// #223: both writes are verdict-aware. A UUID already claimed by a row on
// ANOTHER backend (#171) is REFUSED, and the refusal now strips the cache
// column too: the verdict is read before the INSERT (the cache column
// rides the INSERT itself) and a refused claim is recorded NOWHERE — the
// row is born model_uid NULL, exactly like a pre-#169 frame. Caching the
// claimed UUID would let proxy.record stamp it onto every usage row, and
// every identity-keyed fold would resolve the claiming peer's traffic
// through the identity it targets.
func insertMaterializedModel(tx *sql.Tx, backendID int64, in FedModelInput,
	wantAlias, wire string, fpMode, fpSchedule string, fpLimit, fpSlots, capV, defV int64,
	provOnline int, inMods, outMods string, gated bool) error {
	// #223: the claim verdict, read up front because the cache column is
	// one of the INSERT's own values. A refused claim records nothing:
	// recordUID "" flows to the cache column as NULL and to the identity
	// upsert below as its no-op empty-uid case.
	recordUID := in.ModelUID
	if in.ModelUID != "" {
		foreign, ferr := modelIdentityForeign(tx, in.ModelUID, backendID)
		if ferr != nil {
			return ferr
		}
		if foreign {
			recordUID = ""
		}
	}
	args := []any{backendID, in.UpstreamModel, in.Name, in.PriceIn, in.PriceOut, in.PriceCacheRead,
		in.PriceCacheWrite, in.ContextLength, in.BenchTokPerS, in.ConcurrencyLimit,
		orDefault(in.BusyThresholdPct, 80), capV, defV,
		nullable(wantAlias), wire,
		fpMode, fpSchedule, fpLimit, fpSlots, b2i(in.ServerOwned), provOnline, inMods, outMods,
		nullable(recordUID)}
	q := insertMaterializedModelCols
	if gated {
		q += `1,?,?,?,?)`
		args = append(args, in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite)
	} else {
		q += `0,NULL,NULL,NULL,NULL)`
	}
	res, err := tx.Exec(q, args...)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	// recordUID "" = nothing to record: a pre-#169 frame (no claim) or a
	// refused one (#223). An accepted claim re-runs the #171 guard inside
	// the same tx — a redundant-but-safe SELECT; the verdict cannot change
	// mid-transaction.
	_, err = upsertFedModelIdentity(tx, recordUID, id, backendID)
	return err
}

// readPriceProposal loads one row's gate state for Accept: the stored
// prices, whether the gate is on, and the pending proposal (any pending
// column NULL = no proposal — the legacy state a pre-#124 reject left behind).
// rowQuerier is the shared DB/Tx QueryRow shape (hubconns.go).
func readPriceProposal(q rowQuerier, id int64) (*PriceChange, bool, error) {
	var pc PriceChange
	var pending int
	var p [4]sql.NullInt64
	err := q.QueryRow(`SELECT name, price_in, price_out, price_cache_read, price_cache_write,
		price_pending, pending_price_in, pending_price_out, pending_price_cache_read,
		pending_price_cache_write FROM models WHERE id=?`, id).
		Scan(&pc.Name, &pc.Old[0], &pc.Old[1], &pc.Old[2], &pc.Old[3],
			&pending, &p[0], &p[1], &p[2], &p[3])
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, ErrNotFound
	}
	if err != nil {
		return nil, false, err
	}
	pc.ModelID = id
	if pending == 0 {
		return &pc, false, nil
	}
	for i, v := range p {
		if !v.Valid {
			return &pc, false, nil
		}
		pc.New[i] = v.Int64
	}
	return &pc, true, nil
}

// recordAcceptedPrice records one durable acceptance for one canonical
// model name (#128). The admin's decision used to live only as
// price_pending=0 on the materialized row — but a restart purges every
// synthetic row (PurgeSynthetic) and the provider's re-push is a fresh
// INSERT, born gated again: every accepted model went back to "awaiting
// price acceptance" on every restart (#128). The record lives in
// fed_price_accepted (migration 0037), which PurgeSynthetic never touches,
// keyed on (models.name, price) — the federation's globally-unique id for a
// provider-model plus the agreed price, stable across reconnects (a
// synthetic backend's base_url is not: hub://c<conn> changes when the
// channel reconnects). A name keeps EVERY price it was ever accepted at:
// accept P, later accept Q, and both stay agreed — if the provider walks
// back to P across a restart, that price was demonstrably accepted and
// must not re-gate (a single-slot record that overwrote P with Q would
// re-gate the walk-back). Re-accepting the same quadruple dedupes on the
// composite key. Runs on the caller's executor so the decision and its
// record commit as one fact.
func recordAcceptedPrice(q dbExec, name string, p [4]int64) error {
	_, err := q.Exec(`INSERT INTO fed_price_accepted(name, price_in, price_out,
		price_cache_read, price_cache_write) VALUES(?,?,?,?,?)
		ON CONFLICT DO NOTHING`,
		name, p[0], p[1], p[2], p[3])
	return err
}

// matchAcceptedPrice reports whether the admin ever accepted this exact
// price for this canonical name (#128): true iff fed_price_accepted holds
// a row matching the name AND all four prices. The birth-gate INSERT arm
// of UpsertFedModelGated consults it so a row re-materialized after a
// restart at a price the admin already accepted is born UNGATED — the
// decision survives the row it was made on.
func matchAcceptedPrice(q rowQuerier, name string, p [4]int64) (bool, error) {
	var ok int
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM fed_price_accepted WHERE name=? AND
		price_in=? AND price_out=? AND price_cache_read=? AND price_cache_write=?)`,
		name, p[0], p[1], p[2], p[3]).Scan(&ok)
	if err != nil {
		return false, err
	}
	return ok == 1, nil
}

// moveAcceptedPriceHistory copies the whole durable acceptance history from
// one canonical name to another and frees the old key (#128, #136). The
// history is the admin's decision set for the ROW, not for one price: a
// name keeps EVERY price it was ever accepted at (composite PK), so a move
// must carry all of it — collapsing it to the current quadruple would
// re-gate an older accepted price the provider later walks back to across a
// restart. ON CONFLICT DO NOTHING dedupes against records the new name
// already holds; the DELETE runs only after the copy so a failure leaves
// the history intact under the old key.
func moveAcceptedPriceHistory(q dbExec, oldName, newName string) error {
	if _, err := q.Exec(`INSERT INTO fed_price_accepted(name, price_in, price_out,
			price_cache_read, price_cache_write)
		SELECT ?, price_in, price_out, price_cache_read, price_cache_write
		FROM fed_price_accepted WHERE name=?
		ON CONFLICT DO NOTHING`, newName, oldName); err != nil {
		return err
	}
	_, err := q.Exec(`DELETE FROM fed_price_accepted WHERE name=?`, oldName)
	return err
}

// rekeyAcceptedPrice moves the durable acceptance records from one canonical
// name to another (#128): the UPDATE arm of UpsertFedModelGated renames a
// row matched through the alias or legacy-name arm (a hub slug change, a
// pre-namespacing migration), and the acceptance must follow the row — if
// it stayed under the stale name the next restart's re-push under the new
// name would find no record and re-gate a price the admin already accepted.
// Only an UNGATED row's rename reaches here (its record exists by
// construction: accept writes it, and the 0037 backfill wrote it for every
// pre-#128 serving row), so the move is unconditional: copy the old name's
// FULL history to the new name (#136 — a single-row collapse contradicted
// the documented keep-every-price rule: accept P, accept Q, rename dropped P
// and a walk-back to P re-gated), then record the row's current prices too
// (the 0037 backfill or a legacy row may hold no record for them yet).
func rekeyAcceptedPrice(q dbExec, oldName, newName string, p [4]int64) error {
	if err := moveAcceptedPriceHistory(q, oldName, newName); err != nil {
		return err
	}
	return recordAcceptedPrice(q, newName, p)
}

// AcceptFedModelPrice applies a gated row's pending prices and restores
// serving: the proposal moves into the price columns, the gate and the
// pending columns clear, all in one transaction. The returned PriceChange
// carries old→new so the caller can audit (and announce) exactly what was
// accepted. On a birth-gated row (#124) old == new — the proposal was already
// in the active columns, so accepting is just lifting the flag. ErrNotFound
// for a missing row; ErrInvalid when the row carries no proposal (never
// gated, already accepted, or a legacy pre-#124 rejected row — there is
// nothing to apply then).
func AcceptFedModelPrice(db *sql.DB, id int64) (*PriceChange, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	pc, hasProposal, err := readPriceProposal(tx, id)
	if err != nil {
		return nil, err
	}
	if !hasProposal {
		return nil, fmt.Errorf("%w: no pending price change on model %q", ErrInvalid, pc.Name)
	}
	if _, err := tx.Exec(`UPDATE models SET price_in=?, price_out=?, price_cache_read=?,
		price_cache_write=?, price_pending=0, pending_price_in=NULL, pending_price_out=NULL,
		pending_price_cache_read=NULL, pending_price_cache_write=NULL WHERE id=?`,
		pc.New[0], pc.New[1], pc.New[2], pc.New[3], id); err != nil {
		return nil, err
	}
	// #128: the decision must outlive the row it was made on — a restart
	// purges the materialized row and the provider's re-push is born gated
	// again unless a durable record matches. Record the ACCEPTED prices
	// (pc.New): a birth accept records the arrival price, a change accept
	// the new one, so a later restart at that price auto-clears without the
	// admin. Same tx: the gate clear and its durable record commit together.
	if err := recordAcceptedPrice(tx, pc.Name, pc.New); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return pc, nil
}

// sanitizeFedOutLimits clamps a peer frame's output-token limits before
// they touch the models columns (#37 review): a negative cap/default is
// garbage, not a claim — it reads as unset (0), exactly like
// parseEngineMetaNum treats garbage on the probe path. No pair rule here:
// the spoke publish fold drops an over-cap default at the SENDER, and the
// local PATCH refuses the pair on this box's own rows.
func sanitizeFedOutLimits(cap, def int64) (int64, int64) {
	if cap < 0 {
		cap = 0
	}
	if def < 0 {
		def = 0
	}
	return cap, def
}

// sanitizeFedCatalogNumerics quarantines the catalog numerics a peer frame
// writes onto the materialized row (#244; #282 added the third column,
// context_length): the same rule as the output limits above — a frame is a
// peer's CLAIM, and a claim the local doors would refuse never lands in a
// column. Both admin PATCH doors refuse a negative concurrency_limit or
// context_length ("values cannot be negative") and bound busy_threshold_pct
// to 0-10000 ("0 = default 80"), so the wire door enforces the same bounds.
// A negative cap reads as UNSET (0): the schema default (migration 0003),
// and the state every consumer already treats as "no declared limit" —
// admission's gates are `> 0` and its Spec documents "0 = no permanent
// gate", the utilization pool fold marks a 0 member unknown — while a
// NEGATIVE corrupts both: the pool sum subtracts it without setting the
// unknown flag, and no `> 0` check ever fires on it. The threshold clamps
// into the admin's range, and 0 keeps its meaning at both ends: the INSERT
// arms' orDefault(v, 80) fires on exactly v == 0, and every deriveStatus
// reader coerces thr <= 0 to the same 80.0 proxy default. No ceiling on the
// cap: neither door states one.
//
// context_length (#282) carries the same floor for the same reason, and its
// sentinel differs from the threshold's: 0 there is the legitimate
// NEVER-STATED value — the spoke-publish fold documents "0 = context never
// stated" and adopts only ctx > 0, and the benchmark prefill shrink skips
// m.ContextLength <= 0 — so < 0 -> 0 is identity-preserving for the
// undeclared case. Unlike the threshold there is no orDefault behind it:
// every write arm stores the quarantined value verbatim, so a negative lands
// 0 on all four arms and nothing rewrites the 0 downstream. The harm a
// negative did is display + propagation, not admission (no routing, pricing
// or gating consumer reads the column): nonsense on every listing, relayed
// verbatim in outbound frames (fed/catalog.go copies r.ContextLength), so a
// RECEIVING hub re-materialized the garbage raw — and a single-member group
// seed is unconditional (spokepublish.go's minContext: ctx), which even the
// min-fold's ctx > 0 adoption rule could not shake off. No ceiling here
// either: both doors state only the negative floor, and any upper bound
// would be new policy (#282 shipped door-parity-without-invention).
func sanitizeFedCatalogNumerics(ctxLen, conc, busy int64) (int64, int64, int64) {
	if ctxLen < 0 {
		ctxLen = 0
	}
	if conc < 0 {
		conc = 0
	}
	if busy < 0 {
		busy = 0
	}
	if busy > 10000 {
		busy = 10000
	}
	return ctxLen, conc, busy
}

// sanitizeFedModalities turns a frame's declared capability pair (#147) into
// the stored CSV form before either arm of the upsert writes it. A frame is a
// peer's claim, so the same rule as every other federated field applies: a
// value the local PATCH doors would refuse never lands in a column. Per
// direction: tokens outside the closed enum are dropped (the proxy's input
// gate and /v1/models read the enum), duplicates collapse, and a direction
// that ends up empty lands the text default — which is what the column
// default gave every borrowed row before the field existed, so a pre-#147
// sender's frame materializes exactly the row it does today.
func sanitizeFedModalities(in, out []string) (string, string) {
	return modalityCSV(in), modalityCSV(out)
}

// modalityCSV canonicalizes one declared list (sorted, deduped, enum-only,
// text floor) and serializes it for storage. MergeModalities already returns
// enum-valid tokens, so ModalitiesCSV cannot fail here.
func modalityCSV(vals []string) string {
	csv, err := ModalitiesCSV(MergeModalities([]string{strings.Join(vals, ",")}))
	if err != nil {
		// Unreachable by construction (MergeModalities emits the enum only),
		// and the safe answer if that ever stops being true: say "text".
		return ModalityText
	}
	return csv
}

// sanitizeFedFastpass normalizes a peer frame's fast-pass claim before it
// touches the models columns (ticket #33 reviewer round, finding 8): a
// frame must never put a materialized row into a state the local admin
// PATCH would refuse. Per field: the mode goes through the shared admission
// normalizer (unknown values fail closed to off — one enum, one
// normalizer), an unparseable schedule is blanked, negative numbers clamp
// to 0. Then the cross-field invariants: mode off zeroes the inert
// satellites (the master-switch rule), and a claim that still violates the
// gate rules (no gate at all, limit above the permanent gate, slots above
// the gate) is dropped whole — the row materializes with NO fast-pass
// rather than a combination this relay's own validation would refuse.
// There is no partial adoption: a peer that disagrees with itself about its
// gate is not trusted about any of it.
func sanitizeFedFastpass(mode, schedule string, limit, slots, conc int64) (string, string, int64, int64) {
	mode = admission.NormalizeMode(mode)
	if schedule != "" {
		if _, _, err := admission.ParseSchedule(schedule); err != nil {
			schedule = ""
		}
	}
	if limit < 0 {
		limit = 0
	}
	if slots < 0 {
		slots = 0
	}
	if mode == admission.ModeOff {
		return admission.ModeOff, "", 0, 0
	}
	gate := conc
	if gate == 0 {
		gate = limit
	}
	if gate <= 0 ||
		(limit > 0 && conc > 0 && limit > conc) ||
		(slots > 0 && gate > 0 && slots > gate) {
		return admission.ModeOff, "", 0, 0
	}
	return mode, schedule, limit, slots
}

// aliasArmMayRename reports whether the alias-arm match may be renamed to
// this entry's canonical name. A legitimate previous name of the row was
// built by FederatedName(<slug>, owner, <model part>): it ends with
// "/<owner>/<alias>" (or "/<alias>" when ownerless), with exactly one slug
// segment in front — the alias is the frame's plain name, the model part of
// every name this arm can legitimately hit (a uniquified row keeps its
// canonical name and matches through the name arm instead). A row whose
// name carries a different owner — or an extra segment where the slug
// should be — is another entry's canonical row: renaming it would steal it.
//
// The second arm (#208) is the SIBLING case: the frame's canonical name is the
// matched row's own name with one uniquifier suffix (<rowName>-N). The caller
// walked past that name on purpose — the intra-frame `handed` set in stampGlobal
// and builtName hands the plain candidate to the entry that arrived first and
// gives this one the suffix — so the row it left behind belongs to that other
// entry. Shape alone cannot see this: same slug, same owner, same alias tail, so
// the owner test passes and the rename undoes the suffix, leaving one row whose
// upstream and prices come from whichever entry the frame happened to list
// first. Refusing the match costs nothing now: the insert materializes this entry
// as its own row and gives up the alias (#209).
func aliasArmMayRename(rowName, canonical, owner, alias string) bool {
	if alias == "" {
		return false
	}
	if isUniquifiedVariant(canonical, rowName) {
		return false
	}
	tail := "/" + alias
	if owner != "" {
		tail = "/" + owner + tail
	}
	if !strings.HasSuffix(rowName, tail) {
		return false
	}
	slug := strings.TrimSuffix(rowName, tail)
	return slug != "" && !strings.Contains(slug, "/")
}

// isUniquifiedVariant reports whether canonical is rowName with exactly one
// uniquifier suffix appended: <rowName>-<digits>. This is the -2/-3 form both
// name builders produce (store.FederatedName's caller in fed.stampGlobal and
// builtName), mirrored here so the store can see the sibling case without
// importing the fed layer.
func isUniquifiedVariant(canonical, rowName string) bool {
	rest, ok := strings.CutPrefix(canonical, rowName+"-")
	if !ok || rest == "" {
		return false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// aliasHeldOnBackend reports whether a row OTHER than exceptID on this backend
// already carries this alias (models_alias_uq is per backend, so that is the
// whole conflict set). exceptID is 0 for the insert path, where no row of this
// frame's exists yet. #208/#209: the caller drops the alias rather than losing
// the model to the index.
func aliasHeldOnBackend(q rowQuerier, backendID int64, alias string, exceptID int64) (bool, error) {
	var n int
	if err := q.QueryRow(`SELECT COUNT(*) FROM models WHERE backend_id=? AND alias=? AND id != ?`,
		backendID, alias, exceptID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// FedModelCollision reports why an advertised name may NOT be materialized:
// a non-empty LOCAL group owns the name, or a local (non-synthetic) public
// model already serves it. Two peers advertising the same name is fine —
// distinct synthetic backends — so only local (non-synthetic) rows collide.
// The group arm deliberately means LOCAL groups (federated=0): a namespaced
// federated group row is itself a materialized row, and materialized-vs-
// materialized name sharing is normal federation traffic resolved by the
// upserts, not a reason to skip. A non-nil err is a DB failure, NOT a
// collision: the caller must keep the previous row (treating it as a
// collision would drop the name from the prune-keep set and let a transient
// SQLITE_BUSY delete a live row).
func FedModelCollision(db *sql.DB, name string) (reason string, bad bool, err error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM model_groups g WHERE g.name=? AND g.federated=0 AND
		EXISTS (SELECT 1 FROM model_group_members gm WHERE gm.group_id=g.id)`, name).Scan(&n); err != nil {
		return "", false, err
	}
	if n > 0 {
		return "a local group owns the name", true, nil
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.name=? AND m.visibility='public' AND NOT (`+syntheticWhereB+`)`, name).Scan(&n); err != nil {
		return "", false, err
	}
	if n > 0 {
		return "a local public model owns the name", true, nil
	}
	return "", false, nil
}

// FederatedName builds the federation name a row carries away from its
// origin box: <slug>/<owner>/<name>, or <slug>/<name> when the owner is
// empty (two-segment fallback). The single builder for both sides of the
// wire — the hub's canonical-name uniquifier and the spoke's local fallback
// must produce byte-identical strings, so neither may keep its own copy.
func FederatedName(slug, owner, name string) string {
	if slug == "" {
		return name
	}
	if owner == "" {
		return slug + "/" + name
	}
	return slug + "/" + owner + "/" + name
}

// FedNameTaken reports whether a federation-built name is already claimed:
// by any model row's name or alias (excluding excludeID, 0 = none) or by a
// non-empty LOCAL group (federated=0 — a federated group row is itself a
// materialized row and reserves nothing). The hub's canonical-name
// uniquifier walks -2, -3 … past taken candidates (same idiom as
// uniqueSlug).
func FedNameTaken(db *sql.DB, name string, excludeID int64) (bool, error) {
	var n int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM models WHERE (name=? OR alias=?) AND id != ?) +
		(SELECT COUNT(*) FROM model_groups g WHERE g.name=? AND g.federated=0 AND
			EXISTS (SELECT 1 FROM model_group_members gm WHERE gm.group_id=g.id))`,
		name, name, excludeID, name).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// LocalFederatedNames builds the federation names this box's own shareable
// rows will carry on a spoke: FederatedName(slug, backend-owner, name) for
// every enabled model on an enabled local backend with fed_visibility !=
// 'off'. The hub's uniquifier consults this set so a spoke-origin row never
// builds the name one of the hub's OWN shared rows already claims on the
// spoke side (spoke-share vs hub-local, same owner+name). Rows fed off
// never travel, so they never namespace and reserve nothing.
func LocalFederatedNames(db *sql.DB, slug string) (map[string]bool, error) {
	rows, err := db.Query(`SELECT m.name, COALESCE(o.username,'') FROM models m
		JOIN backends b ON b.id=m.backend_id
		LEFT JOIN users o ON o.id=b.owner_user_id
		WHERE m.enabled=1 AND b.enabled=1 AND NOT (` + syntheticWhereB + `) AND m.fed_visibility != 'off'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name, owner string
		if err := rows.Scan(&name, &owner); err != nil {
			return nil, err
		}
		out[FederatedName(slug, owner, name)] = true
	}
	return out, rows.Err()
}

// PeerModelRowByName finds the row one spoke-frame entry refers to on the
// hub side: the canonical candidate first (already migrated/uniquified),
// then the plain frame name (a pre-namespacing row awaiting migration on
// this backend), then the plain name as the row's WIRE name — fed_wire_name
// since #52, alias before that: an admin may have re-claimed the alias
// (the headline #52 case), and without this arm the hub would treat the
// frame as a NEW row and hand out a fresh uniquified name beside the
// existing one. found=false means the frame entry is new.
func PeerModelRowByName(db *sql.DB, backendID int64, canonical, plain string) (id int64, name string, found bool, err error) {
	err = db.QueryRow(`SELECT id, name FROM models WHERE backend_id=? AND (name=? OR name=? OR alias=? OR fed_wire_name=?)
		ORDER BY CASE WHEN name=? THEN 0 ELSE 1 END LIMIT 1`,
		backendID, canonical, plain, plain, plain, canonical).Scan(&id, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	return id, name, true, nil
}

// PeerGlobalNames maps one peer's wire names to the hub's canonical names
// for its materialized backend: wire name → name, where the wire name is
// fed_wire_name since #52 (alias/name on pre-#52 rows — the alias may have
// been re-claimed by an admin, and stamping from it would leak the
// nickname into every spoke). The hub's relay stamps GlobalName from this
// map, so every spoke materializes the hub's exact string — uniquify
// suffixes included — instead of rebuilding (and possibly diverging from) it.
func PeerGlobalNames(db *sql.DB, peerID int64) (map[string]string, error) {
	rows, err := db.Query(`SELECT COALESCE(NULLIF(m.fed_wire_name,''), m.alias, m.name), m.name FROM models m
		JOIN backends b ON b.id=m.backend_id WHERE b.base_url=?`, PeerBackendURL(peerID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var wire, canonical string
		if err := rows.Scan(&wire, &canonical); err != nil {
			return nil, err
		}
		out[wire] = canonical
	}
	return out, rows.Err()
}

// PeerGlobalNamesByUID is the IDENTITY-keyed sibling of PeerGlobalNames
// (#215): the same origin-row → hub-canonical-name mapping, keyed by each
// row's origin model identity (models.model_uid, #169) instead of its wire
// name. The relay needs the second key because the wire key COLLIDES on
// exactly the shape #208 made legal: two rows of one origin sharing the
// frame's plain name carry the SAME fed_wire_name, so a wire-keyed stamp
// hands both relayed entries the surviving row's canonical name and the
// destination upserts them onto ONE row — one model where the origin
// advertised two. The identity does not collide (every origin row mints its
// own UUID), so an entry carrying one resolves to its OWN row's name.
// Rows with no identity (a pre-#169 sender, or a merged group entry, which
// has no single origin row to publish one from) stay out of this map: the
// wire map still covers them, with its documented last-writer-wins
// residual for same-wire pairs.
func PeerGlobalNamesByUID(db *sql.DB, peerID int64) (map[string]string, error) {
	rows, err := db.Query(`SELECT COALESCE(m.model_uid,''), m.name FROM models m
		JOIN backends b ON b.id=m.backend_id
		WHERE b.base_url=? AND COALESCE(m.model_uid,'') <> ''`, PeerBackendURL(peerID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var uid, canonical string
		if err := rows.Scan(&uid, &canonical); err != nil {
			return nil, err
		}
		out[uid] = canonical
	}
	return out, rows.Err()
}

// LinkGlobalNamesByUID is the peering mirror of PeerGlobalNamesByUID (#215),
// reading one link's materialized backend (the peer://p<link> rows the
// partner's share frame produced). Same rule: the identity key is what
// survives a same-wire pair the wire key cannot tell apart — and the peering
// share path (PeerLinkShareModels) is the LIVE producer of that pair, since
// unlike the spoke publish set it does not dedupe names. Both readers live
// here, beside PeerGlobalNames rather than beside their wire-name twins, so
// one push's two naming reads sit together.
func LinkGlobalNamesByUID(db *sql.DB, linkID int64) (map[string]string, error) {
	rows, err := db.Query(`SELECT COALESCE(model_uid,''), name FROM models
		WHERE backend_id=(SELECT id FROM backends WHERE base_url=?)
		  AND COALESCE(model_uid,'') <> ''`, PeerBackendURLLink(linkID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var uid, canonical string
		if err := rows.Scan(&uid, &canonical); err != nil {
			return nil, err
		}
		out[uid] = canonical
	}
	return out, rows.Err()
}

func orDefault(v, def int64) int64 {
	if v == 0 {
		return def
	}
	return v
}

// DisableFedModelsNotIn prunes a synthetic backend's model rows that the
// latest catalog no longer advertises by DISABLING them (#168), not deleting
// them. A deleted row takes its models.id with it: every usage_log.model_id
// pointing at it is orphaned — billed by SummarizeUsage (which reads
// usage_log alone) but invisible to every join-based fairness pass (which
// INNER JOIN models/backends on row existence). #155 fixed that for the
// restart path by reconciling instead of purging; this is the same fix for
// the narrower catalog-churn route: a model the hub drops and later
// re-advertises reuses its row and its id, so the usage refs stay attributed
// across the gap.
//
// The disable is marked fed_pruned=1 so the upsert can tell it from an ADMIN
// disable (#116, durable): a re-advertised pruned row is re-enabled by
// UpsertFedModelGated, a re-pushed admin-disabled row is not.
//
// The mark is stamped ONLY on rows this call is actually taking offline
// (enabled=1). A row that is already enabled=0 is by construction either an
// admin disable (fed_pruned=0, written by UpdateFedBorrowedPatch, which
// deliberately clears the flag) or a previous prune (fed_pruned=1 already) —
// and stamping the first would convert the admin's veto into a prune mark,
// which the re-advertise re-enable arm would then lift, resurrecting a row the
// local admin pulled back. That is the exact #116 inversion the flag exists to
// prevent, so the guard is part of the invariant, not an optimisation.
//
// Memberships, allowlist entries and price acceptances are KEPT: the row
// still holds its canonical name, so the name is NOT freed and #136's "a
// freed name must not keep an acceptance" does not apply — FedNameTaken still
// reserves it, so a stranger cannot claim it and inherit the approval. The
// permanent teardowns (DeleteConnSynthetic / DeleteLinkSynthetic /
// DeleteBackendCascade), which DO delete the rows and free the names, still
// sweep all three. An empty keep set disables the whole backend.
func DisableFedModelsNotIn(db *sql.DB, backendID int64, keep []string) error {
	ph := strings.TrimSuffix(strings.Repeat("?,", len(keep)), ",")
	var args []any
	for _, k := range keep {
		args = append(args, k)
	}
	clause := ""
	if len(keep) > 0 {
		clause = ` AND name NOT IN (` + ph + `)`
	}
	_, err := db.Exec(`UPDATE models SET enabled=0, fed_pruned=1 WHERE backend_id=? AND enabled=1`+clause,
		append([]any{backendID}, args...)...)
	return err
}

// ------------------------------------------------------------- groups

// FedGroupMember is one advertised group member: the model NAME plus its
// weight (names, not ids — ids are local to the advertising relay). The
// ModelID / BaseURL / FedVisibility fields carry the row's sharing
// identity so the hub can evaluate per-peer visibility in memory instead
// of one query per member per peer per push.
type FedGroupMember struct {
	ModelName     string
	Weight        float64
	ModelID       int64
	BaseURL       string
	FedVisibility string
	// BackendOwner is the member's backend fairness owner (ticket #12),
	// nil when unowned — the 'owner' sharing mode compares it against the
	// peer's owner (ticket #21).
	BackendOwner *int64
	// OwnerName (ticket #24) is that owner's username ("" when unowned): the
	// hub forwards it on the group frame so a spoke maps the member to its
	// namespaced row.
	OwnerName string
}

// ResolveFedMember maps a group member name to a model row id: local
// (non-synthetic) rows win over materialized ones (the spoke's local-first
// rule — a spoke with its own copy of a model serves it itself), public
// visibility first, then lowest id. Rows already in a group are skipped
// (one group per model) EXCEPT membership in the federated group named
// groupName: re-applying that group's own frame must still resolve its
// current members, or the second hub frame would degrade the group to
// nothing. A synthetic row an ADMIN group has adopted is skipped here too
// — the admin claim wins: federated-group materialization passes over that
// name (correct precedence, and UpsertFedModel never touches visibility,
// so the group's internal flip survives re-pushes). ok=false only when no
// row can serve the name; a non-nil err is
// a real DB failure the caller must NOT treat as "not resolvable" (a
// transient SQLITE_BUSY must not permanently drop a member).
//
// alt (ticket #24) is the namespaced form of the same member
// (<slug>/<owner>/<name>): a spoke materializes hub rows under the
// namespaced name, so a group member named by the hub's plain local name
// resolves to the spoke's local copy first (plain name) and to the
// materialized row second (alt). Pass "" for alt to match only the plain
// name (hub side, where rows keep plain names).
func ResolveFedMember(db *sql.DB, name, alt, groupName string) (int64, bool, error) {
	var id int64
	args := []any{name, groupName}
	nameClause := `m.name=?`
	if alt != "" && alt != name {
		nameClause = `(m.name=? OR m.name=?)`
		args = []any{name, alt, groupName}
	}
	err := db.QueryRow(`SELECT m.id FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE `+nameClause+` AND NOT EXISTS (SELECT 1 FROM model_group_members gm
			JOIN model_groups g ON g.id=gm.group_id
			WHERE gm.model_id=m.id AND NOT (g.federated=1 AND g.name=?))
		ORDER BY CASE WHEN (`+syntheticWhereB+`) THEN 1 ELSE 0 END,
			CASE WHEN m.visibility='public' THEN 0 ELSE 1 END, m.id
		LIMIT 1`, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// UpsertFederatedGroup creates or replaces one materialized group: the row
// is marked federated=1, born enabled (the caller only sends groups with at
// least one resolvable member), and its membership is wholesale replaced
// with the resolved ids in frame order. A local (federated=0) group already
// owns the name → ErrConflict: the caller skips the frame group and logs.
// A public model owning the name → ErrExists (same rule CreateGroup enforces
// for admin groups). A model's ALIAS owning the name → ErrConflict too: the
// row is born enabled WITH members — a SERVING transition that never runs
// UpdateGroup's post-condition — so without this gate a frame group could
// silently kill a local alias, the exact invariant UpdateGroup enforces.
func UpsertFederatedGroup(db *sql.DB, name string, memberIDs []int64, weights []float64) error {
	if len(memberIDs) == 0 {
		return fmt.Errorf("%w: federated group %q has no resolvable member", ErrInvalid, name)
	}
	if len(weights) != len(memberIDs) {
		return fmt.Errorf("%w: federated group %q has %d members but %d weights",
			ErrInvalid, name, len(memberIDs), len(weights))
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var fed int
	err = tx.QueryRow(`SELECT federated FROM model_groups WHERE name=?`, name).Scan(&fed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if n, err := countPublicNamed(tx, name); err != nil {
			return err
		} else if n > 0 {
			return fmt.Errorf("%w: a public model owns the name %q", ErrExists, name)
		}
		// Born enabled + members = SERVING on arrival, bypassing the
		// UpdateGroup transition gate: the alias claim must run here too
		// (see the doc comment), or a frame group silently kills a local
		// model's alias.
		if err := assertNoModelAlias(tx, name, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO model_groups(name, enabled, federated) VALUES(?,1,1)`,
			name); err != nil {
			return err
		}
	case err != nil:
		return err
	case fed == 0:
		return fmt.Errorf("%w: local group owns the name %q", ErrConflict, name)
	}
	// Carry each current member's recorded pre-join visibility across the
	// wholesale replace: re-applying the same frame must not degrade the
	// record to the 'internal' the previous flip stamped.
	carried := map[int64]string{}
	rows, err := tx.Query(`SELECT gm.model_id, gm.prev_visibility FROM model_group_members gm
		JOIN model_groups g ON g.id=gm.group_id WHERE g.name=?`, name)
	if err != nil {
		return err
	}
	for rows.Next() {
		var mid int64
		var prev string
		if err := rows.Scan(&mid, &prev); err != nil {
			rows.Close()
			return err
		}
		carried[mid] = prev
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Departing members get their recorded pre-join visibility back (the
	// UpdateGroup rule: the group owns the name while they are members).
	if _, err := tx.Exec(`UPDATE models SET visibility=(
			SELECT gm.prev_visibility FROM model_group_members gm
			WHERE gm.model_id=models.id AND gm.group_id=(SELECT id FROM model_groups WHERE name=?))
		WHERE id IN (SELECT model_id FROM model_group_members WHERE group_id=
			(SELECT id FROM model_groups WHERE name=?))`, name, name); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM model_group_members WHERE group_id=
		(SELECT id FROM model_groups WHERE name=?)`, name); err != nil {
		return err
	}
	gid, err := groupIDByName(tx, name)
	if err != nil {
		return err
	}
	for i, mid := range memberIDs {
		w := weights[i]
		if w <= 0 {
			w = 1
		}
		prev, ok := carried[mid]
		if !ok {
			if err := tx.QueryRow(`SELECT visibility FROM models WHERE id=?`, mid).Scan(&prev); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO model_group_members(group_id, model_id, weight, position, prev_visibility)
			VALUES(?,?,?,?,?)`, gid, mid, w, i, prev); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE models SET visibility='internal' WHERE id IN
		(SELECT model_id FROM model_group_members WHERE group_id=?)`, gid); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteFederatedGroupsNotIn prunes the federated groups ONE hub connection
// no longer advertises; their member models return to public (the members
// themselves are pruned by the per-backend model sweep). The sweep is
// SCOPED to that connection's namespace (groups named `<slug>/…`, the same
// identity the model prune gets from its backend id): a spoke dials any
// number of hubs, and each hub's frame only knows its own groups — an
// unscoped sweep let one hub's re-push delete every OTHER hub's federated
// groups. An empty slug means "no namespace to scope to" (a half-initialised
// connection): sweeping everything would be the cross-hub bug again, so the
// prune is skipped and the next framed push corrects. An empty keep set
// drops EVERY group in the namespace — the connection-deleted teardown uses
// exactly that (connRemoved): the connection sends no more frames, so the
// frame-time prune would never clean its groups.
func DeleteFederatedGroupsNotIn(db *sql.DB, keep []string, slug string) error {
	if slug == "" {
		return nil
	}
	prefix := slug + "/"
	clause := ` AND substr(name, 1, ?) = ?`
	args := []any{len(prefix), prefix}
	if len(keep) > 0 {
		clause += ` AND name NOT IN (` + strings.TrimSuffix(strings.Repeat("?,", len(keep)), ",") + `)`
		for _, k := range keep {
			args = append(args, k)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sel := `SELECT id FROM model_groups WHERE federated=1` + clause
	// Members get their recorded pre-join visibility back (the UpdateGroup
	// rule), not a blanket 'public'. The statement references `sel` twice,
	// so the scope + keep-list args ride twice too.
	if _, err := tx.Exec(`UPDATE models SET visibility=(
			SELECT gm.prev_visibility FROM model_group_members gm
			WHERE gm.model_id=models.id AND gm.group_id IN (`+sel+`))
		WHERE id IN (SELECT model_id FROM model_group_members WHERE group_id IN (`+sel+`))`,
		append(append([]any{}, args...), args...)...); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM model_group_members WHERE group_id IN (`+sel+`)`,
		args...); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM model_groups WHERE federated=1`+clause, args...); err != nil {
		return err
	}
	return tx.Commit()
}

func countPublicNamed(q txLike, name string) (int, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM models WHERE name=? AND visibility='public'`,
		name).Scan(&n)
	return n, err
}

func groupIDByName(q txLike, name string) (int64, error) {
	var id int64
	err := q.QueryRow(`SELECT id FROM model_groups WHERE name=?`, name).Scan(&id)
	return id, err
}

// ------------------------------------------------------------- catalog

// CatalogShareableModel is one shareable model row (the catalog frame's
// source). The frame carries exactly these fields.
type CatalogShareableModel struct {
	Name             string  `json:"name"`
	UpstreamModel    string  `json:"upstream_model"`
	PriceIn          int64   `json:"price_in"`
	PriceOut         int64   `json:"price_out"`
	PriceCacheRead   int64   `json:"price_cache_read"`
	PriceCacheWrite  int64   `json:"price_cache_write"`
	ContextLength    int64   `json:"context_length"`
	BenchTokPerS     float64 `json:"bench_tok_per_s"`
	ConcurrencyLimit int64   `json:"concurrency_limit"`
	BusyThresholdPct int64   `json:"busy_threshold_pct"`
	// Output-token limits (#37) travel with the catalog like the other
	// numeric meta: a borrowed row carries the provider engine's own output
	// ceiling/default so consumers behind the receiver size max_tokens the
	// same way they would at the provider.
	MaxTokensCap     int64 `json:"max_tokens_cap"`
	MaxTokensDefault int64 `json:"max_tokens_default"`
	BackendID        int64 `json:"backend_id"`
	// Fast-pass admission meta (ticket #33): travels with the catalog like
	// the other meta; the allowlist side (fastpass_user_ids) is local-only
	// (ids never cross the wire).
	FastpassMode     string `json:"fastpass_mode"`
	FastpassSchedule string `json:"fastpass_schedule"`
	FastpassLimit    int64  `json:"fastpass_limit"`
	FastpassSlots    int64  `json:"fastpass_slots"`
	// Owner is the provider username behind the model (ticket #24): the
	// backend's fairness owner, empty when the backend is unowned. The hub
	// forwards it on the catalog frame so a spoke can build the namespaced
	// <slug>/<owner>/<model> name; an ownerless model sends nothing and the
	// spoke falls back to the two-segment name.
	Owner string `json:"owner"`
	// ServerOwned (ticket #47) marks a model the PROVIDER's relay itself
	// owns — its backend has no fairness owner (owner_user_id IS NULL). Such
	// a model is free within the provider's own federation family: a spoke
	// zeroes its local fairness charge for hub-owned rows carrying the flag
	// (the hub-side mirror of the hub skipping the consume stamp on peer
	// traffic). Derived from the backend row, never stored on local rows —
	// it only persists on materialized rows (models.server_owned).
	ServerOwned bool `json:"server_owned"`
	// InputModalities / OutputModalities (ticket #147): the provider's
	// declared capability pair, read off its own row and published as a
	// validated list (unknown tokens dropped, empty folded to text). Without
	// it a borrowed row is text/text at the receiver and the proxy's input
	// gate refuses traffic the provider would serve.
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
	// ModelUID (#169) is this box's stable identity for the row — the UUID
	// minted at creation/sync or carried in by a materialization frame —
	// published so a receiver's materialized row ties back to the origin's
	// identity. "" = no identity (a pre-#169 row): the frame simply omits
	// it and the receiver falls back to name/alias/legacy matching.
	ModelUID string `json:"model_uid"`
}

const catalogModelCols = `m.name, m.upstream_model, m.price_in, m.price_out,
	m.price_cache_read, m.price_cache_write, m.context_length, m.bench_tok_per_s,
	m.concurrency_limit, m.busy_threshold_pct, m.max_tokens_cap, m.max_tokens_default,
	m.backend_id, COALESCE(o.username,''),
	m.fastpass_mode, m.fastpass_schedule, m.fastpass_limit, m.fastpass_slots,
	(b.owner_user_id IS NULL), m.input_modalities, m.output_modalities,
	COALESCE(m.model_uid,'')`

func scanCatalogModel(row interface{ Scan(...any) error }) (CatalogShareableModel, error) {
	var c CatalogShareableModel
	var serverOwned int
	var inCSV, outCSV string
	err := row.Scan(&c.Name, &c.UpstreamModel, &c.PriceIn, &c.PriceOut, &c.PriceCacheRead,
		&c.PriceCacheWrite, &c.ContextLength, &c.BenchTokPerS, &c.ConcurrencyLimit,
		&c.BusyThresholdPct, &c.MaxTokensCap, &c.MaxTokensDefault, &c.BackendID, &c.Owner,
		&c.FastpassMode, &c.FastpassSchedule, &c.FastpassLimit, &c.FastpassSlots,
		&serverOwned, &inCSV, &outCSV, &c.ModelUID)
	c.ServerOwned = serverOwned != 0
	// Canonicalized at the boundary (#147): the wire carries the closed enum,
	// so a corrupt stored token never leaves the box, and a row that declares
	// nothing publishes ["text"] — the same statement the column default
	// makes locally. The receiver re-validates anyway (a frame is untrusted).
	c.InputModalities = MergeModalities([]string{inCSV})
	c.OutputModalities = MergeModalities([]string{outCSV})
	return c, err
}

// ListSpokeShareable lists what a spoke shares with the hub: fed_visibility
// 'all' only. 'allowlist' deliberately shares nobody on a spoke: the
// allowlist references THIS instance's peers table, and a spoke has no peer
// rows (peers are the hub's registry) — an allowlist model on a spoke is a
// mis-set switch, not a hidden share.
//
// Ticket #30: members of an ENABLED local group are not listed — the group
// publishes them as one merged entry (SpokePublishReport), and sharing them
// individually too would leak the members a group exists to hide. A
// disabled group publishes nothing, so its members stay shareable by their
// own fed_visibility; members of a FEDERATED (hub-origin) group are the
// spoke's own rows wearing the hub's group — they keep publishing
// individually (isolation point 1 is about borrowed synthetic rows, which
// the NOT(synthetic) arm already drops).
func ListSpokeShareable(q dbExec) ([]CatalogShareableModel, error) {
	// #298: m.id secondary — same-name rows across backends keep a total
	// push order instead of whatever the plan's scan delivers.
	rows, err := q.Query(`SELECT ` + catalogModelCols + ` FROM models m
		JOIN backends b ON b.id=m.backend_id
		LEFT JOIN users o ON o.id=b.owner_user_id
		WHERE m.fed_visibility='all' AND m.enabled=1 AND b.enabled=1
			AND NOT (` + syntheticWhereB + `)
			AND NOT EXISTS (SELECT 1 FROM model_group_members gm
				JOIN model_groups g ON g.id=gm.group_id
				WHERE gm.model_id=m.id AND g.enabled=1 AND g.federated=0)
		ORDER BY m.name, m.id`)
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
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListHubShareable lists the hub's own models visible to one peer: 'all',
// plus the peer's allowlist rows (the peer passes the list through its
// OWNER user — ticket #21), plus 'owner' rows whose backend is owned by
// the peer's owner. Internal (group-member) rows count: the group carries
// them to the spoke, and the spoke maps members by name.
// Synthetic backends are excluded — the hub relays spoke catalogs from
// memory, never re-materializes them into its own push.
func ListHubShareable(db *sql.DB, peerID int64) ([]CatalogShareableModel, error) {
	// #298: m.id secondary — the hub push must not reshuffle same-name
	// rows between builds; the contract lives in the query text.
	rows, err := db.Query(`SELECT `+catalogModelCols+` FROM models m
		JOIN backends b ON b.id=m.backend_id
		LEFT JOIN users o ON o.id=b.owner_user_id
		WHERE m.enabled=1 AND b.enabled=1 AND NOT (`+syntheticWhereB+`) AND (
			m.fed_visibility='all'
			OR (m.fed_visibility='allowlist' AND EXISTS (
				SELECT 1 FROM fed_allowlist fa JOIN peers p ON p.owner_user_id=fa.user_id
				WHERE fa.model_id=m.id AND p.id=?))
			OR (m.fed_visibility='owner' AND EXISTS (
				SELECT 1 FROM peers p WHERE p.id=? AND p.owner_user_id IS NOT NULL
					AND p.owner_user_id=b.owner_user_id)))
		ORDER BY m.name, m.id`, peerID, peerID)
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
		out = append(out, c)
	}
	return out, rows.Err()
}

// PricePendingCount (#124) counts the materialized rows awaiting price
// acceptance — the global banner's number, riding the admin live poll.
// "Materialized" = rows on synthetic (peer:// or hub://) backends: the gate
// only ever lands there, but the join keeps the count honest about what it
// counts (local rows must never carry price_pending). The pending-proposal
// filter keeps the banner's promise true — every counted row is ACCEPTABLE:
// a legacy pre-#124 rejected row is gated with NO proposal, accept answers
// 409 for it, and counting it would show the admin a warning they cannot
// act on (the provider's equal re-push is that row's recovery path).
func PricePendingCount(db *sql.DB) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.price_pending=1 AND m.pending_price_in IS NOT NULL AND (` + syntheticWhereB + `)`).Scan(&n)
	return n, err
}

// CatalogGroup is one enabled group with its members as model NAMES (the
// hub's federated-group push; the spoke maps names to its own rows).
type CatalogGroup struct {
	Name    string
	Members []FedGroupMember
}

// ListHubGroups lists enabled groups with eligible members, members joined
// with their backend and fed_visibility so the caller can filter by peer
// visibility in memory (local rows need SharedWithPeer semantics;
// materialized rows are visible to everyone but their origin). Federated
// groups are excluded: this instance is a hub, any federated rows are
// stale leftovers. #124: price-gated members are excluded — a borrowed row
// awaiting price acceptance must not be named in a group frame to any peer
// (local rows never carry price_pending, so the filter only ever trims
// gated borrowed members).
func ListHubGroups(db *sql.DB) ([]CatalogGroup, error) {
	rows, err := db.Query(`SELECT g.name, m.name, gm.weight, m.id, b.base_url, m.fed_visibility, b.owner_user_id, COALESCE(o.username,'')
		FROM model_groups g
		JOIN model_group_members gm ON gm.group_id=g.id
		JOIN models m ON m.id=gm.model_id
		JOIN backends b ON b.id=m.backend_id
		LEFT JOIN users o ON o.id=b.owner_user_id
		WHERE g.enabled=1 AND m.enabled=1 AND b.enabled=1 AND m.price_pending=0 AND g.federated=0
		ORDER BY g.name, gm.position, gm.model_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CatalogGroup{}
	idx := map[string]int{}
	for rows.Next() {
		var gname, mname, burl, vis, ownerName string
		var w float64
		var modelID int64
		var owner sql.NullInt64
		if err := rows.Scan(&gname, &mname, &w, &modelID, &burl, &vis, &owner, &ownerName); err != nil {
			return nil, err
		}
		i, ok := idx[gname]
		if !ok {
			idx[gname] = len(out)
			out = append(out, CatalogGroup{Name: gname})
			i = idx[gname]
		}
		var ownerPtr *int64
		if owner.Valid {
			ownerPtr = &owner.Int64
		}
		out[i].Members = append(out[i].Members, FedGroupMember{
			ModelName: mname, Weight: w, ModelID: modelID,
			BaseURL: burl, FedVisibility: vis, BackendOwner: ownerPtr,
			OwnerName: ownerName,
		})
	}
	return out, rows.Err()
}

// PeerSharedModelIDs lists, in one query, the model ids a peer may use
// beyond the unconditional 'all' set: allowlist rows matching the peer's
// OWNER user plus 'owner' rows whose backend owner is the peer's owner
// (ticket #21). This is the in-memory group-visibility filter's only DB
// need besides ListHubGroups. A peer id with no peers row (the spoke-side
// LocalOnly check uses 0) matches nothing.
//
// #116 adds the borrowed-row arm: rows on this peer's fed_peer_allowlist.
// The user-based arm can never match a materialized row (the door only ever
// writes the peer list there), so the two arms partition cleanly: local rows
// resolve through users, borrowed rows through peers — and the group-member
// filter (memberVisible) gets both from this one preload.
func PeerSharedModelIDs(db *sql.DB, peerID int64) (map[int64]bool, error) {
	rows, err := db.Query(`
		SELECT m.id FROM models m
		JOIN peers p ON p.id=?
		JOIN fed_allowlist fa ON fa.user_id = p.owner_user_id AND fa.model_id = m.id
		WHERE m.fed_visibility='allowlist'
		UNION
		SELECT m.id FROM models m
		JOIN backends b ON b.id=m.backend_id
		JOIN peers p ON p.id=?
		WHERE m.fed_visibility='owner' AND b.owner_user_id IS NOT NULL
			AND b.owner_user_id = p.owner_user_id
		UNION
		SELECT fpa.model_id FROM fed_peer_allowlist fpa
		JOIN models m ON m.id = fpa.model_id
		WHERE fpa.peer_id=? AND m.fed_visibility='allowlist'`, peerID, peerID, peerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// ModelIsFederated reports whether a model row lives on a synthetic backend
// (the proxy's serving gates key on the backend scheme; this is the
// row-level check, kept for the API layer's sharing views).
func ModelIsFederated(db *sql.DB, modelID int64) (bool, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.id=? AND (`+syntheticWhereB+`)`, modelID).Scan(&n)
	return n > 0, err
}
