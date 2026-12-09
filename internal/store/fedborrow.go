// Borrowed-row admin control (ticket #116): the hub admin's per-model switch
// over spoke-sourced (peer://) rows. A materialized row is born
// fed_visibility='all' — the row exists only while the provider shares it,
// so inheriting provider intent IS 'all' — and the admin may override:
// 'off' (this hub does not re-share the row), 'allowlist' (only the peers in
// fed_peer_allowlist), plus the local knobs enabled and visibility. The
// materializer's UPDATE arms never touch these three columns, so an override
// survives every provider re-push.
//
// The allowlist is PEER-based by decision (owner scope revision): usernames
// are never exposed between spokes and must not enter federation visibility
// semantics, so the check is always the requesting peer's receiver-derived
// id against fed_peer_allowlist — never a user.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// maxPeerListMembers bounds fed_peer_allowlist writes, mirroring
// maxUserListMembers (#73): the list is re-read on every relay push and
// scanned per withheld check, and a PATCH body is capped far above any
// sane peer count anyway. 256 is orders of magnitude past a real hub's
// spoke count.
const maxPeerListMembers = 256

// MissingPeerIDs is the batched existence check for a peer-id allowlist
// (the MissingUserIDs shape, #73): one IN-list query, missing ids deduped
// in first-appearance order, nil when every id exists.
func MissingPeerIDs(db *sql.DB, ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := db.Query(`SELECT id FROM peers WHERE id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	present := make(map[int64]bool, len(ids))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		present[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var missing []int64
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if !present[id] && !seen[id] {
			seen[id] = true
			missing = append(missing, id)
		}
	}
	return missing, nil
}

// SetFedPeerAllowlistTx replaces one model's peer allowlist wholesale inside
// the caller's tx (the setModelFedVisibilityTx shape): every id must exist
// (ErrNotFound names one), duplicates collapse. An empty list clears.
func SetFedPeerAllowlistTx(tx *sql.Tx, modelID int64, peerIDs []int64) error {
	if len(peerIDs) > maxPeerListMembers {
		return fmt.Errorf("%w: too many peers in the allowlist (max %d)", ErrInvalid, maxPeerListMembers)
	}
	if _, err := tx.Exec(`DELETE FROM fed_peer_allowlist WHERE model_id=?`, modelID); err != nil {
		return err
	}
	uniq := slices.Clone(peerIDs)
	slices.Sort(uniq)
	uniq = slices.Compact(uniq)
	for _, pid := range uniq {
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM peers WHERE id=?`, pid).Scan(&one); errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: peer %d does not exist", ErrNotFound, pid)
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO fed_peer_allowlist(model_id, peer_id) VALUES(?,?)`,
			modelID, pid); err != nil {
			return err
		}
	}
	return nil
}

// FedPeerAllowlist returns the peer ids a borrowed row is shared with (the
// allowlist side of fed_visibility; empty for 'off'/'all').
func FedPeerAllowlist(db *sql.DB, modelID int64) ([]int64, error) {
	rows, err := db.Query(`SELECT peer_id FROM fed_peer_allowlist WHERE model_id=? ORDER BY peer_id`, modelID)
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

// fedBorrowVisible folds the three admin conditions into one verdict: the
// row is servable/relayable to peerID iff it is enabled AND its
// fed_visibility admits the peer ('all' always; 'allowlist' only via
// fed_peer_allowlist; 'off' — and anything unknown — never, fail-closed).
// Shared by every gate (serve, forward, relay frame) so advertisement and
// serving can never disagree by arithmetic.
func fedBorrowVisible(enabled bool, vis string, peerListed bool) bool {
	if !enabled {
		return false
	}
	switch vis {
	case FedVisAll:
		return true
	case FedVisAllowlist:
		return peerListed
	default: // 'off', 'owner' (never set on a borrowed row), unknown: fail closed
		return false
	}
}

// peerInFedAllowlist reports whether peerID is on the model's peer allowlist.
func peerInFedAllowlist(q interface {
	QueryRow(string, ...any) *sql.Row
}, modelID, peerID int64) (bool, error) {
	var one int
	err := q.QueryRow(`SELECT 1 FROM fed_peer_allowlist WHERE model_id=? AND peer_id=?`,
		modelID, peerID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// FedBorrowVisible reports whether the hub may advertise/serve/forward one
// materialized row to the requesting peer under the admin flags (#116):
// enabled AND fed_visibility admitting the peer. A non-nil err is a DB
// failure, NOT "withheld" — callers answer 500, not 403 (the
// fedShareVisible contract).
func FedBorrowVisible(db *sql.DB, modelID, peerID int64) (bool, error) {
	var enabled int
	var vis string
	err := db.QueryRow(`SELECT enabled, fed_visibility FROM models WHERE id=?`, modelID).
		Scan(&enabled, &vis)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if vis != FedVisAllowlist {
		return fedBorrowVisible(enabled != 0, vis, false), nil
	}
	listed, err := peerInFedAllowlist(db, modelID, peerID)
	if err != nil {
		return false, err
	}
	return fedBorrowVisible(enabled != 0, vis, listed), nil
}

// FedNameWithheldForPeer resolves a requested name to a hub-side materialized
// row (canonical name, or the wire name the provider serves it under) and
// reports whether the row is WITHHELD from the requesting peer under the
// admin flags. found=false when the name names no borrowed row (a local
// model, a group, nothing) — the caller applies its own rules then. Unlike
// ResolveTarget this sees DISABLED rows on purpose: the hub's forward gate
// must refuse a row the admin disabled even though the name no longer
// resolves for serving (the transit path rewrites by name, and a disabled
// row must not ride through on its wire name).
func FedNameWithheldForPeer(db *sql.DB, name string, peerID int64) (found, withheld bool, err error) {
	// Hub-side borrowed backends only: peer://<n> and peer://p<link>. The
	// spoke-side conn form (peer://c<conn>.…) never exists on a hub, and
	// hub:// rows are never forwarded onward (a spoke never re-advertises).
	var id int64
	var enabled int
	var vis string
	err = db.QueryRow(`SELECT m.id, m.enabled, m.fed_visibility FROM models m
		JOIN backends b ON b.id=m.backend_id
		WHERE b.base_url LIKE 'peer://%' AND b.base_url NOT LIKE 'peer://c%'
			AND (m.name=? OR COALESCE(NULLIF(m.fed_wire_name,''), m.alias)=?)
		ORDER BY CASE WHEN m.name=? THEN 0 ELSE 1 END, m.id LIMIT 1`,
		name, name, name).Scan(&id, &enabled, &vis)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if vis != FedVisAllowlist {
		return true, !fedBorrowVisible(enabled != 0, vis, false), nil
	}
	listed, err := peerInFedAllowlist(db, id, peerID)
	if err != nil {
		return true, false, err
	}
	return true, !fedBorrowVisible(enabled != 0, vis, listed), nil
}

// FedRowAdmin is the hub admin's control state of one materialized row, as
// the relay filter reads it per push: the enabled flag, the fed_visibility
// override, the peer allowlist membership set (only consulted for
// 'allowlist'), and the #124 price gate — a row awaiting price acceptance
// is never re-advertised downstream, whatever the admin flags say.
type FedRowAdmin struct {
	Enabled      bool
	Vis          string
	Peers        map[int64]bool
	PricePending bool
}

// WithheldFor reports whether the row must be dropped from the relay frame
// headed to destination peer destPeer. Exported method so the fed layer
// shares the ONE verdict (fedBorrowVisible) instead of re-deriving it.
// #124: a price-gated row is withheld from EVERY destination — the gate
// means "this box has not agreed to carry these prices", and relaying the
// row onward would hand other spokes a model this admin has not accepted
// (and that does not even serve here).
func (f *FedRowAdmin) WithheldFor(destPeer int64) bool {
	if f == nil {
		return false // no materialized row (frame raced materialization): relay as today
	}
	if f.PricePending {
		return true
	}
	return !fedBorrowVisible(f.Enabled, f.Vis, f.Peers[destPeer])
}

// adminRestriction orders two rows for the FedBorrowedAdmin key-collision
// merge (#136): a price-pending row (never serves, withheld from every
// destination) is the strictest, a disabled row next, then the enabled rows
// ranked by their fed_visibility band — 'off'/owner/unknown (fail closed,
// exactly like fedBorrowVisible's default arm) is the strictest enabled
// band, then 'allowlist', then 'all' the loosest (#249: an admin veto on
// EITHER colliding row must survive the merge — ranking only
// pending/disabled/enabled left two enabled rows tied, and the tie fell to
// row order, so a looser row's id could silently override the stricter
// row's veto). Keeping the stricter entry fails toward the admin's veto —
// the worst outcome is a row that stays withheld until its own key is read,
// never one the admin pulled back that gets relayed anyway. Rows fully
// tied (same band, e.g. two allowlists with different peer sets) keep the
// scan's deterministic id-order fallback.
func adminRestriction(f *FedRowAdmin) int {
	switch {
	case f.PricePending:
		return 4
	case !f.Enabled:
		return 3
	}
	switch f.Vis {
	case FedVisAll:
		return 0
	case FedVisAllowlist:
		return 1
	default: // 'off', 'owner' (never set on a borrowed row), unknown: fail closed
		return 2
	}
}

// FedBorrowedAdmin loads the admin flags of every hub-side materialized row
// in ONE push (the relay filter's hoisted read, ticket #116): keyed by relay
// origin (positive = spoke peer id, negative = peering link id, the same
// band catalogCtl.others uses) and then by BOTH lookup keys a relayed frame
// entry can carry — the hub's canonical name and the provider's wire name
// (fed_wire_name > alias > name, the PeerGlobalNames key). Rows on spoke-side
// backends (peer://c…) are excluded: they never exist on a hub, and the
// filter must never key on them.
func FedBorrowedAdmin(db *sql.DB) (map[int64]map[string]*FedRowAdmin, error) {
	rows, err := db.Query(`SELECT m.id, b.base_url,
			COALESCE(NULLIF(m.fed_wire_name,''), m.alias, m.name), m.name,
			m.enabled, m.fed_visibility, m.price_pending
		FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE b.base_url LIKE 'peer://%' AND b.base_url NOT LIKE 'peer://c%'
		ORDER BY m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[string]*FedRowAdmin{}
	byID := map[int64]*FedRowAdmin{}
	for rows.Next() {
		var modelID int64
		var base, wire, name string
		var enabled, pending int
		var vis string
		if err := rows.Scan(&modelID, &base, &wire, &name, &enabled, &vis, &pending); err != nil {
			return nil, err
		}
		ref, ok := ParseSynthetic(base)
		if !ok || ref.Kind != FedSchemePeer || ref.ConnID != 0 {
			continue // defensive: only hub-side peer:// rows carry admin flags
		}
		origin := ref.PeerID
		if ref.LinkID != 0 {
			origin = -ref.LinkID
		}
		f := &FedRowAdmin{Enabled: enabled != 0, Vis: vis, Peers: map[int64]bool{},
			PricePending: pending != 0}
		if out[origin] == nil {
			out[origin] = map[string]*FedRowAdmin{}
		}
		// Both keys: the relay stamps GlobalName from the wire→canonical map
		// when materialization has landed, and falls back to the plain frame
		// name while a frame has raced ahead of it.
		//
		// #136: the two keys can COLLIDE across rows of one origin — `wire` is
		// provider-derived (fed_wire_name is whatever the frame called the
		// model), so row A's wire name may equal row B's canonical name. The
		// map drives a visibility decision, so a silent last-row-wins could
		// re-advertise a row the admin disabled or withheld. Keep the MORE
		// RESTRICTIVE entry on a collision (see adminRestriction — the rank
		// covers the fed_visibility band too, #249, so an off/allowlist veto
		// on EITHER row survives); the scan is id-ordered, so fully-tied rows
		// (same band) fall back to a deterministic winner — the later,
		// higher-id row — whatever SQLite returns.
		put := func(key string) {
			if cur, ok := out[origin][key]; ok && adminRestriction(cur) > adminRestriction(f) {
				return
			}
			out[origin][key] = f
		}
		put(wire)
		put(name)
		byID[modelID] = f
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// One join for every allowlist entry, attached through the byID map (the
	// table is tiny; a full read beats a per-row query).
	alRows, err := db.Query(`SELECT fa.model_id, fa.peer_id
		FROM fed_peer_allowlist fa
		JOIN models m ON m.id=fa.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE b.base_url LIKE 'peer://%' AND b.base_url NOT LIKE 'peer://c%'`)
	if err != nil {
		return nil, err
	}
	defer alRows.Close()
	for alRows.Next() {
		var modelID, peerID int64
		if err := alRows.Scan(&modelID, &peerID); err != nil {
			return nil, err
		}
		if f := byID[modelID]; f != nil {
			f.Peers[peerID] = true
		}
	}
	return out, alRows.Err()
}

// FedBorrowedPatch is the admin door's write set for one borrowed row
// (ticket #116): exactly the fields the hub admin owns on a peer-sourced
// row — the local alias (#52, unchanged semantics), enabled, visibility,
// fed_visibility and the peer allowlist that rides 'allowlist'. nil = not
// mentioned.
type FedBorrowedPatch struct {
	Alias      *string
	Enabled    *bool
	Visibility *string
	// FedVisibility: "" = not mentioned; otherwise off|all|allowlist ONLY —
	// 'owner' is user-derived and never valid on a borrowed row.
	FedVisibility string
	// FedPeerIDs replaces the peer allowlist wholesale; only meaningful
	// with FedVisibility=allowlist (the API pairs them).
	FedPeerIDs *[]int64
}

// UpdateFedBorrowedPatch writes the admin-owned fields of one borrowed row
// in ONE transaction (#116). The narrow field set is the point: the door's
// promise ("exactly fed_visibility, visibility, enabled, alias") is enforced
// by the columns this function can write, so no future field leaks in through
// the generic UpdateModelPatch machinery. fed_visibility transitions mirror
// the user-side semantics: switching to off/all clears the peer list on
// purpose (a stale list under a mode that ignores it is a lie the UI could
// re-apply); 'allowlist' may carry an EMPTY list (#116 ocr): "nobody yet"
// is the state the UI needs while ticking the first peer, and it is
// fail-closed — fedBorrowVisible admits no one.
func UpdateFedBorrowedPatch(db *sql.DB, id int64, p FedBorrowedPatch) (*Model, error) {
	switch p.FedVisibility {
	case "", FedVisOff, FedVisAll, FedVisAllowlist:
	default:
		return nil, fmt.Errorf("%w: fed_visibility on a borrowed model must be off, all or allowlist", ErrFedConfig)
	}
	if p.Visibility != nil && *p.Visibility != "public" && *p.Visibility != "internal" {
		return nil, fmt.Errorf("%w: visibility must be public or internal", ErrInvalid)
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// The row must exist and be borrowed-hub-side; the door checked that
	// already, but the store re-checks the fed_visibility enum INSIDE the tx
	// (defense in depth, the setModelFedVisibilityTx rule) via the same
	// guard as above — a future caller cannot store a value the gates have
	// no case for.
	if p.Alias != nil {
		if err := updateModelAliasTx(tx, id, *p.Alias); err != nil {
			return nil, err
		}
	}
	if p.Enabled != nil {
		if err := updateModelTx(tx, id, nil, p.Enabled, [4]*int64{}); err != nil {
			return nil, err
		}
		// #168 follow-up: an explicit admin action on `enabled` moves the row
		// out of prune-controlled state. Without this clear, a pruned row the
		// admin re-enables (enabled=1, fed_pruned still 1) and then disables
		// again (enabled=0, fed_pruned still 1) would be re-enabled by the
		// next catalog frame's upsert — its re-enable arm fires on
		// fed_pruned=1 — undoing the admin's #116 veto. Clearing here makes
		// the admin's last word on the flag durable.
		if _, err := tx.Exec(`UPDATE models SET fed_pruned=0 WHERE id=?`, id); err != nil {
			return nil, err
		}
	}
	if p.Visibility != nil {
		if err := updateModelVisibilityTx(tx, id, *p.Visibility); err != nil {
			return nil, err
		}
	}
	if p.FedVisibility != "" {
		var ids []int64
		if p.FedPeerIDs != nil {
			ids = *p.FedPeerIDs
		}
		if _, err := tx.Exec(`UPDATE models SET fed_visibility=? WHERE id=?`, p.FedVisibility, id); err != nil {
			return nil, err
		}
		if err := SetFedPeerAllowlistTx(tx, id, ids); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ModelByID(db, id)
}

// ModelSyntheticRef resolves a model row's synthetic backend identity: ok=
// false for a local (http(s)/remote) row. The API door uses it to tell a
// hub-side borrowed row (Kind=peer, ConnID=0) from a spoke-side one.
func ModelSyntheticRef(db *sql.DB, modelID int64) (SyntheticRef, bool, error) {
	var base string
	err := db.QueryRow(`SELECT b.base_url FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.id=?`, modelID).Scan(&base)
	if errors.Is(err, sql.ErrNoRows) {
		return SyntheticRef{}, false, ErrNotFound
	}
	if err != nil {
		return SyntheticRef{}, false, err
	}
	ref, ok := ParseSynthetic(base)
	return ref, ok, nil
}
