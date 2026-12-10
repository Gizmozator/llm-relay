package store

// Model groups: a public name (e.g. qwen3-coder) backed by several model rows
// on different backends. The relay resolves the group name to one member per
// session (affinity lives in the proxy); members stay directly requestable.
// The group owns its public name: group names may not collide with a public
// model name or another group.

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrNoEligibleMember marks an enable request for a group whose members
// cannot serve (every member's model or backend is disabled). It wraps
// ErrConflict so callers matching the general clash sentinel still see it;
// handlers map it to 409 with its own message.
var ErrNoEligibleMember = fmt.Errorf("%w: no eligible group member", ErrConflict)

// ErrSpokeFedMember marks a spoke-role membership write that names a
// materialized (federated) model row. On a spoke, borrowed rows are served
// by the hub they came from and must never be pooled locally (ticket #24
// isolation: a spoke's groups pool the spoke's own machines). On a hub the
// same rows are legitimate members — pooling peers is the point of a
// provider pool (ticket #31) — so the guard fires for the spoke role only.
// Wraps ErrConflict like ErrNoEligibleMember; handlers map it to 409.
var ErrSpokeFedMember = fmt.Errorf("%w: federated models cannot be group members on a spoke", ErrConflict)

// ErrPriceSourceNotMember marks a group hub-price source (#145) that is not
// a member of that group: the merged entry carries the SOURCE member's
// price, so a source outside the group would publish a price no member of
// this group has. Wraps ErrConflict like ErrNoEligibleMember; handlers map
// it to 409.
var ErrPriceSourceNotMember = fmt.Errorf("%w: price source is not a group member", ErrConflict)

// ErrUnsetMemberConcurrency marks a SPOKE-role membership write (#219)
// joining a model whose concurrency_limit was never stated (0 = unset).
// A spoke group publishes ONE merged catalog entry whose capacity is the
// unweighted sum of its ONLINE members' stated limits (#216), so an
// undeclared joiner silently shrinks the number the hub admits traffic
// on — the declaration is demanded at the door, not discovered at publish.
// Role-scoped like ErrSpokeFedMember: the sum is a spoke-publish consumer;
// on hub/standalone the same column is per-row admission config, policed
// at the model door, and grouping does not own it. Fresh joins ONLY:
// members a legacy group already held are grandfathered (#216's
// no-migration decision) so editing their weight/position keeps working —
// a member that LEAVES must declare to re-enter, which is how legacy
// zeros clean themselves as members are edited. Wraps ErrConflict like
// ErrNoEligibleMember; handlers map it to 409.
var ErrUnsetMemberConcurrency = fmt.Errorf("%w: group members must declare a concurrency limit", ErrConflict)

// ErrFederatedGroupEdit marks an admin write attempted on a materialized
// (federated=1) group (ticket #237): the frames that carry the row govern
// every field the group door accepts — name, enabled, expose_members,
// membership and price source — so a local edit is provider-owned damage
// the next push overwrites (or, while the sharing relay keeps sending the
// old composition, contradicts). The groups arm of the #9/#52
// federated-model freeze (docs/workflows/federation.md, "Admin controls
// on borrowed rows"); unlike a borrowed MODEL row there is no locally
// owned knob on a group (no alias), so the refusal has no allow-set.
// Stands alone (no wrapped base): it is a 400-class refusal, while every
// sibling sentinel above wraps ErrConflict for the 409 class. A call that
// mentions NO field writes nothing and is not this error; the frame path
// (UpsertFederatedGroup) is a different function and never comes through
// here. The API door refuses the whole PATCH earlier with the same
// phrase; this sentinel is the structural invariant for every caller.
var ErrFederatedGroupEdit = errors.New("cannot edit a federated group - managed by the peer")

// nonLocalHolding is one member of a LOCAL (federated=0) group riding a
// NON-LOCAL backend — a synthetic peer://…/hub://… row host, i.e. a
// borrowed model (#217). GroupEnabled mirrors g.enabled so each caller
// picks its own population from the one list: the publish report holds
// ENABLED groups only (the frame's population — a disabled group
// publishes nothing, so its misconfiguration stays lifecycle-silent),
// while the role-switch door judges EVERY local group, because membership
// legality itself is what #24's guard polices, enabled or not.
type nonLocalHolding struct {
	GroupID      int64
	GroupName    string
	GroupEnabled bool
	ModelID      int64
	ModelName    string
}

// localGroupNonLocalHoldings lists every member of every LOCAL group
// (federated=0) whose backend is NON-LOCAL — the ONE definition of
// "non-local" both #217 doors share: the publish fold's whole-or-not-at-
// all hold (spokepublish.go) and PutFederationSettings' refusal to become
// a spoke (federation.go). Because both call THIS function, they cannot
// disagree about what counts as non-local.
//
// #201's shape: the predicate reads the LIVE resolved backend row
// (models JOIN backends), never a stamp's provenance — a re-pointed
// backend is judged by where its models live NOW. The definition itself
// is the package's shared SQL fragment syntheticWhereB, and the LIKE
// pair won over Go's ParseSynthetic because the consumer that must not
// diverge is the publish fold's own per-member WHERE, which asks the
// LIKE question: a hand-made peer://garbage backend is synthetic to the
// fold, so it must be synthetic here too — otherwise the fold would
// silently drop a member this list never flags, which is exactly the
// silent-shrink defect #217 exists to kill. (The membership join
// guard's Go parse keeps its documented pre-existing disagreement on
// malformed URLs; that direction is fail-closed here, where calling
// something non-local costs a hold or a refusal, never a published lie.)
//
// Rows come ordered by group name, membership position, then model id, so
// both callers render deterministic offender lists. q accepts *sql.DB or
// an open tx (dbExec): the door judges inside its settings transaction.
func localGroupNonLocalHoldings(q dbExec) ([]nonLocalHolding, error) {
	rows, err := q.Query(`SELECT g.id, g.name, g.enabled, m.id, m.name
		FROM model_groups g
		JOIN model_group_members gm ON gm.group_id=g.id
		JOIN models m ON m.id=gm.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE g.federated=0 AND (` + syntheticWhereB + `)
		ORDER BY g.name, gm.position, m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []nonLocalHolding
	for rows.Next() {
		var h nonLocalHolding
		var en int
		if err := rows.Scan(&h.GroupID, &h.GroupName, &en, &h.ModelID, &h.ModelName); err != nil {
			return nil, err
		}
		h.GroupEnabled = en != 0
		out = append(out, h)
	}
	return out, rows.Err()
}

// GroupOption is an optional UpdateGroup input. Variadic so every existing
// call site keeps its signature.
type GroupOption func(*groupOpts)

type groupOpts struct {
	expose     *bool
	priceSet   bool
	priceModel *int64
}

// WithExposeMembers sets the expose_members flag (ticket #31, provider
// pools) in the same transaction as the rest of the edit. With it set the
// group's members stay PUBLIC — listed on /v1/models beside the pool name,
// each billed at its own price — instead of being hidden by membership.
func WithExposeMembers(v bool) GroupOption {
	return func(o *groupOpts) { o.expose = &v }
}

// WithPriceSource sets the group's federation publish price source (#145):
// the member whose price the merged catalog entry carries when the spoke
// publishes the group, lifting the #30 uniform-price requirement. A nil
// modelID clears the source (the uniformity rule governs again). Validated
// against the FINAL membership in the same tx: the source must be a member
// of this group, and a membership replacement that drops the source NULLs
// it (the FK fires on model-row deletion only, never on leaving).
func WithPriceSource(modelID *int64) GroupOption {
	return func(o *groupOpts) { o.priceSet = true; o.priceModel = modelID }
}

// ---------------------------------------------------------------- groups

type Group struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Enabled       bool   `json:"enabled"`
	ExposeMembers bool   `json:"expose_members"`
	// Federated marks a group materialized from a hub frame (#30): its
	// members and price are the hub's, so the spoke's publish fold ignores
	// it — the group views surface the flag so the UI can hide controls
	// that would silently no-op on a borrowed group.
	Federated bool `json:"federated"`
	// PriceModelID is the federation publish price source (#145): the member
	// whose price the merged catalog entry carries. nil = not set — the
	// uniform-price rule governs the publish.
	PriceModelID *int64 `json:"price_model_id"`
	MemberCount  int    `json:"member_count"`
}

// GroupMember is one member row joined with its model and backend, so callers
// can decide eligibility (model/backend enabled, backend draining) without
// extra queries. Backend.ModelCount is not filled by the join.
type GroupMember struct {
	ModelID  int64    `json:"model_id"`
	Weight   float64  `json:"weight"`
	Position int      `json:"position"`
	Model    *Model   `json:"model"`
	Backend  *Backend `json:"backend"`
}

// GroupMemberInput is the admin-supplied membership row for Create/UpdateGroup.
type GroupMemberInput struct {
	ModelID  int64
	Weight   float64
	Position int
}

const groupCols = `g.id, g.name, g.enabled, g.expose_members, g.federated, g.price_model_id,
	(SELECT COUNT(*) FROM model_group_members gm WHERE gm.group_id = g.id)`

func scanGroup(row interface{ Scan(...any) error }) (*Group, error) {
	g := &Group{}
	var en, expose, fed int
	var price sql.NullInt64
	if err := row.Scan(&g.ID, &g.Name, &en, &expose, &fed, &price, &g.MemberCount); err != nil {
		return nil, err
	}
	g.Enabled = en != 0
	g.ExposeMembers = expose != 0
	g.Federated = fed != 0
	if price.Valid {
		v := price.Int64
		g.PriceModelID = &v
	}
	return g, nil
}

// txLike lets a helper run on the DB or inside an open transaction.
type txLike interface {
	QueryRow(string, ...any) *sql.Row
}

// assertNoPublicModelName rejects a group name that shadows a public model
// name (any enabled state: the group would own the name once enabled).
// Group-vs-group collisions come from the UNIQUE constraint.
func assertNoPublicModelName(q txLike, name string) error {
	return assertNoPublicModelNameExcept(q, name, nil)
}

// assertNoPublicModelNameExcept is the same check with an exemption set: ids
// whose rows are the group's own business — current members, plus departures
// this call's restore left NON-public (#233). A row restored TO public is an
// external claim and is deliberately NOT exemptable here; callers build the
// set (UpdateGroup is the only one).
func assertNoPublicModelNameExcept(q txLike, name string, except map[int64]bool) error {
	var n int
	var err error
	if len(except) == 0 {
		err = q.QueryRow(`SELECT COUNT(*) FROM models WHERE name=? AND visibility='public'`, name).Scan(&n)
	} else {
		args := []any{name}
		ph := make([]string, 0, len(except))
		for id := range except {
			ph = append(ph, "?")
			args = append(args, id)
		}
		err = q.QueryRow(`SELECT COUNT(*) FROM models WHERE name=? AND visibility='public'
			AND id NOT IN (`+strings.Join(ph, ",")+`)`, args...).Scan(&n)
	}
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: a public model already uses the name %q", ErrExists, name)
	}
	return nil
}

// assertNoGroupName is the model-side inverse of assertNoPublicModelName: a
// name owned by a NON-EMPTY group (≥1 member) may not be taken by a model —
// the group would shadow it. Empty groups deliberately reserve nothing:
// otherwise deleting a group's last member would permanently block that
// upstream name from discovery.
func assertNoGroupName(q txLike, name string) error {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM model_groups g
		WHERE g.name=? AND EXISTS (SELECT 1 FROM model_group_members gm WHERE gm.group_id=g.id)`,
		name).Scan(&n)
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: group %q owns the name", ErrExists, name)
	}
	return nil
}

// assertAliasFree is the ticket #24 guard on the alias column: an alias is a
// globally unique second name, so it may not step onto any OTHER row's
// canonical name or alias (and a rename may not step onto an alias). Ambiguity
// here would silently split or hijack resolution between two rows, so the
// caller gets ErrConflict (409) and the admin resolves it by renaming.
//
// Group names count too (orchestrator steer): a group owns its public name —
// ResolveTarget resolves the group before any model name or alias — so an
// alias landing on a NON-EMPTY group's name would be a dead alias at best
// and a resolution hijack at worst. Same 409, same family as assertNoGroupName
// (which is the model-name inverse of this rule).
func assertAliasFree(q txLike, excludeID int64, name string, isAlias bool) error {
	var n int
	var err error
	if isAlias {
		err = q.QueryRow(`SELECT (SELECT COUNT(*) FROM models WHERE id != ? AND (name=? OR alias=?)) +
			(SELECT COUNT(*) FROM model_groups g WHERE g.name=? AND
				EXISTS (SELECT 1 FROM model_group_members gm WHERE gm.group_id=g.id))`,
			excludeID, name, name, name).Scan(&n)
	} else {
		err = q.QueryRow(`SELECT COUNT(*) FROM models WHERE id != ? AND alias=?`,
			excludeID, name).Scan(&n)
	}
	if err != nil {
		return err
	}
	if n > 0 {
		if isAlias {
			return fmt.Errorf("%w: the name %q is already a model name, alias, or group name", ErrConflict, name)
		}
		return fmt.Errorf("%w: another model's alias owns the name %q", ErrConflict, name)
	}
	return nil
}

// assertNoModelAlias is the group-side completion of the #24 alias guard
// (the assertNoGroupName family): a group name landing on a model's ALIAS
// silently kills that alias — ResolveTarget resolves the group before any
// model name or alias. `except` carries the rename path's member exemption
// (a member row is the group's own business, not an external claim); nil
// means no exemptions (create). Reports ErrConflict, same as assertAliasFree.
func assertNoModelAlias(q txLike, name string, except map[int64]bool) error {
	args := []any{name}
	clause := ""
	if len(except) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(except)), ",")
		clause = ` AND id NOT IN (` + ph + `)`
		for id := range except {
			args = append(args, id)
		}
	}
	var n int
	if err := q.QueryRow(`SELECT COUNT(*) FROM models WHERE alias=?`+clause, args...).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: a model's alias owns the name %q", ErrConflict, name)
	}
	return nil
}

// (no reservedGroupNames helper by design: AddModels must NOT skip group
// names — a new replica's same-name row is the future member; see AddModels.)

func validGroupName(name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("%w: group name required", ErrInvalid)
	}
	return nil
}

// CreateGroup creates an empty group, born DISABLED: a group enables only
// once it has members (UpdateGroup enforces the rule), so a half-configured
// group is never advertised. The name must not collide with a public model
// name or another group; both report ErrExists.
func CreateGroup(db *sql.DB, name string) (*Group, error) {
	if err := validGroupName(name); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	// Guard and insert in one tx: as two autocommit statements a concurrent
	// CreateModel/AddModels could claim the same name between check and
	// write (group-vs-group collisions ride the UNIQUE constraint; the
	// group-vs-model race would not). Txs begin immediate (DSN
	// _txlock=immediate), so the write lock is held from Begin and
	// busy_timeout waits out contention instead of failing on a stale read
	// snapshot — a true conflict surfaces as a busy error only after 5s.
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := assertNoPublicModelName(tx, name); err != nil {
		return nil, err
	}
	if err := assertNoModelAlias(tx, name, nil); err != nil {
		return nil, err
	}
	res, err := tx.Exec(`INSERT INTO model_groups(name, enabled) VALUES(?,0)`, name)
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrExists
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return GroupByID(db, id)
}

func GroupByID(db *sql.DB, id int64) (*Group, error) {
	g, err := scanGroup(db.QueryRow(`SELECT `+groupCols+` FROM model_groups g WHERE g.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return g, err
}

// GroupByName resolves an enabled group by its public name.
func GroupByName(db *sql.DB, name string) (*Group, error) {
	g, err := scanGroup(db.QueryRow(`SELECT `+groupCols+` FROM model_groups g WHERE g.name=? AND g.enabled=1`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return g, err
}

func ListGroups(db *sql.DB) ([]Group, error) {
	rows, err := db.Query(`SELECT ` + groupCols + ` FROM model_groups g ORDER BY g.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Group{}
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// GroupPriceSourceModel returns the group's hub-price source model (#145)
// with its CURRENT prices, or (nil, nil) when the group carries no source or
// the source is no longer a member. The membership check mirrors the publish
// fold's groupPriceSources join (belt-and-braces against a dangling source):
// the served row must never bill a price the group no longer publishes.
func GroupPriceSourceModel(db *sql.DB, groupID int64) (*Model, error) {
	m, err := scanModel(db.QueryRow(`SELECT `+modelCols+` FROM models m
		JOIN backends b ON b.id=m.backend_id
		WHERE m.id = (SELECT price_model_id FROM model_groups WHERE id=?)
		  AND EXISTS (SELECT 1 FROM model_group_members gm
		              WHERE gm.group_id=? AND gm.model_id=m.id)`, groupID, groupID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

// groupMembers returns the group's members ordered by position, then model id.
func groupMembers(db *sql.DB, groupID int64) ([]GroupMember, error) {
	rows, err := db.Query(`SELECT gm.model_id, gm.weight, gm.position, `+modelCols+`, `+backendJoinCols+`
		FROM model_group_members gm
		JOIN models m ON m.id=gm.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE gm.group_id=?
		ORDER BY gm.position, gm.model_id`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// No hand-maintained width guard: scanGroupMember derives its targets
	// from modelBackendScanTargets, so query and scan move together with
	// modelCols/backendJoinCols, and row.Scan itself fails loudly on any
	// real mismatch.
	out := []GroupMember{}
	for rows.Next() {
		gm, err := scanGroupMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, gm)
	}
	return out, rows.Err()
}

// GroupMembersByIDs resolves the members of several groups in ONE query
// (ticket #31 review: the public catalog listing must not do N+1 — one
// members query for the whole listing instead of one per group). Groups
// with no resolvable members are absent from the map.
func GroupMembersByIDs(db *sql.DB, ids []int64) (map[int64][]GroupMember, error) {
	out := map[int64][]GroupMember{}
	if len(ids) == 0 {
		return out, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := db.Query(`SELECT gm.group_id, gm.model_id, gm.weight, gm.position, `+modelCols+`, `+backendJoinCols+`
		FROM model_group_members gm
		JOIN models m ON m.id=gm.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE gm.group_id IN (`+ph+`)
		ORDER BY gm.group_id, gm.position, gm.model_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var gid int64
		gm, err := scanGroupMemberLead([]any{&gid}, rows)
		if err != nil {
			return nil, err
		}
		out[gid] = append(out[gid], gm)
	}
	return out, rows.Err()
}

func scanGroupMember(row interface{ Scan(...any) error }) (GroupMember, error) {
	gm, err := scanGroupMemberLead(nil, row)
	return gm, err
}

// scanGroupMemberLead scans one member row; lead holds scan targets for
// extra SELECT columns placed before the membership columns (the batched
// lookup prefixes gm.group_id).
func scanGroupMemberLead(lead []any, row interface{ Scan(...any) error }) (GroupMember, error) {
	var gm GroupMember
	m := &Model{}
	b := &Backend{}
	// Membership targets first, then the shared model+backend projection.
	targets, finalize := modelBackendScanTargets(m, b)
	targets = append(lead, append([]any{&gm.ModelID, &gm.Weight, &gm.Position}, targets...)...)
	if err := row.Scan(targets...); err != nil {
		return GroupMember{}, err
	}
	finalize()
	gm.Model = m
	gm.Backend = b
	return gm, nil
}

// GetGroup returns the group together with its members (models and backends
// joined in, including enabled/draining flags so callers can filter).
func GetGroup(db *sql.DB, id int64) (*Group, []GroupMember, error) {
	g, err := GroupByID(db, id)
	if err != nil {
		return nil, nil, err
	}
	members, err := groupMembers(db, id)
	if err != nil {
		return nil, nil, err
	}
	return g, members, nil
}

// UpdateGroup applies admin edits; nil fields stay unchanged. members is a
// full replacement when non-nil (an empty non-nil slice clears the group).
// Renames re-run the collision rules; unknown group or member model ids
// report ErrNotFound, a name clash or a model already in a group ErrExists/
// ErrConflict. Options (GroupOption) carry the expose_members flag; see
// WithExposeMembers. On a federated=1 (materialized) row every one of
// those writes is provider-owned and refused whole with
// ErrFederatedGroupEdit (#237) — a call mentioning no field writes nothing
// and stays legal.
func UpdateGroup(db *sql.DB, id int64, name *string, enabled *bool, members []GroupMemberInput, opts ...GroupOption) (*Group, error) {
	var o groupOpts
	for _, opt := range opts {
		opt(&o)
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM model_groups WHERE id=?`, id).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, ErrNotFound
	}
	// Pre-call state, for the shadow-transition rule in the post-condition:
	// a name-ownership check only guards calls that MOVE the group into a
	// shadowing state (enabling, or gaining its first eligible member).
	// Steady-state edits on an already-serving group must pass even when a
	// replica import left a public same-name row (AddModels deliberately
	// imports group names): that row is already shadowed by the serving
	// group, and blocking unrelated edits over it would protect nothing.
	prevEnabled := 0
	prevName := ""
	prevExpose := 0
	prevFederated := 0
	if err := tx.QueryRow(`SELECT enabled, name, expose_members, federated FROM model_groups WHERE id=?`,
		id).Scan(&prevEnabled, &prevName, &prevExpose, &prevFederated); err != nil {
		return nil, err
	}
	// Ticket #237: a federated (materialized) group is governed by the
	// frames that carry it, so every field this door writes is
	// provider-owned — the groups arm of the #9/#52 model freeze. A local
	// edit "succeeds" and the next push either overwrites it or (while the
	// sharing relay keeps sending the old composition) leaves the row
	// contradicting hub intent. Refuse the whole edit before a single
	// column is written; the API door refuses earlier with the same 400,
	// this is the structural invariant for every caller. A call that
	// mentions NO field writes nothing and stays legal (no policy window
	// opens); the frame path (UpsertFederatedGroup) is a different
	// function and never comes through here.
	if prevFederated == 1 && (name != nil || enabled != nil || members != nil ||
		o.expose != nil || o.priceSet) {
		return nil, ErrFederatedGroupEdit
	}
	prevEligible := 0
	if err := tx.QueryRow(`SELECT COUNT(*) FROM model_groups g WHERE g.id=? AND `+
		eligibleMemberSQL, id).Scan(&prevEligible); err != nil {
		return nil, err
	}
	if name != nil {
		if err := validGroupName(*name); err != nil {
			return nil, err
		}
		nm := strings.TrimSpace(*name)
		if _, err := tx.Exec(`UPDATE model_groups SET name=? WHERE id=?`, nm, id); err != nil {
			if isUniqueErr(err) {
				return nil, ErrExists
			}
			return nil, err
		}
	}
	// The expose_members flag (ticket #31) is written before the membership
	// block so the visibility rule below sees the FINAL value: a call that
	// sets the flag AND replaces members must apply the new contract to the
	// new member set in one pass.
	finalExpose := prevExpose
	if o.expose != nil {
		v := 0
		if *o.expose {
			v = 1
		}
		if _, err := tx.Exec(`UPDATE model_groups SET expose_members=? WHERE id=?`, v, id); err != nil {
			return nil, err
		}
		finalExpose = v
	}
	// Departed members (populated only when this call replaces membership):
	// exempt from the post-condition name check below. Values are the
	// pre-join visibility each row carried, so a departure restores it.
	was := map[int64]string{}
	if members != nil {
		// Membership determines visibility: a member row is hidden from
		// /v1/models (the group owns the public name) but stays directly
		// requestable; leaving a group restores the visibility the row had
		// when it joined (recorded on the membership row), so a model an
		// admin had hidden by hand stays hidden. The admin API also has a
		// manual editor (UpdateModelVisibility), so "internal and
		// memberless" can now also mean "admin hid it by hand"; either way
		// the next membership write re-asserts the rule above.
		rows, err := tx.Query(`SELECT model_id, prev_visibility FROM model_group_members WHERE group_id=?`, id)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var mid int64
			var prev string
			if err := rows.Scan(&mid, &prev); err != nil {
				rows.Close()
				return nil, err
			}
			was[mid] = prev
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		seen := map[int64]bool{}
		// Spoke isolation guard (ticket #24, enforced as of #31): a spoke's
		// groups pool the spoke's OWN machines — materialized rows are the
		// hub's copies, serving them locally is impossible (the spoke's
		// LocalOnly filter already refuses them at request time). A hub has
		// no such limit: a provider pool over its peers' rows is the whole
		// point. Read the role from settings (same tx; absent key = the
		// standalone default, which never has synthetic rows anyway).
		spokeGuard := false
		var role string
		if err := tx.QueryRow(`SELECT value FROM settings WHERE key=?`, SettingFedRole).Scan(&role); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		spokeGuard = role == FedRoleSpoke
		if _, err := tx.Exec(`DELETE FROM model_group_members WHERE group_id=?`, id); err != nil {
			return nil, err
		}
		for _, mem := range members {
			if seen[mem.ModelID] {
				return nil, fmt.Errorf("%w: model %d listed twice", ErrConflict, mem.ModelID)
			}
			seen[mem.ModelID] = true
			var vis, baseURL string
			var conc int64
			err := tx.QueryRow(`SELECT m.visibility, b.base_url, m.concurrency_limit FROM models m
				JOIN backends b ON b.id=m.backend_id WHERE m.id=?`, mem.ModelID).Scan(&vis, &baseURL, &conc)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("%w: model %d", ErrNotFound, mem.ModelID)
			}
			if err != nil {
				return nil, err
			}
			// Pre-call membership: carried = this model was ALREADY a member
			// of this group before the wholesale replace below ran. The
			// capacity guard judges FRESH joins by it alone (see below);
			// the visibility rule uses it to carry a stored record across.
			prev, carried := was[mem.ModelID]
			if spokeGuard {
				if _, _, syn := SyntheticBaseURL(baseURL); syn {
					return nil, fmt.Errorf("%w: model %d", ErrSpokeFedMember, mem.ModelID)
				}
				// Capacity declaration (#219), role-scoped like the guard
				// above: a spoke group publishes its capacity as the sum of
				// its members' stated limits (#216), so a FRESH joiner that
				// never declared one (0 = unset) would silently shrink the
				// published number. Members the group already held are
				// grandfathered — #216's no-migration decision — so legacy
				// groups stay editable; a departure ends the grandfathering.
				if !carried && conc <= 0 {
					return nil, fmt.Errorf("%w: model %d", ErrUnsetMemberConcurrency, mem.ModelID)
				}
			}
			// Pre-join visibility: a model that was already a member of
			// THIS group carries its stored record across the wholesale
			// replace (its current 'internal' is the previous flip, not a
			// pre-join state); a fresh join records what it is right now.
			if !carried {
				prev = vis
			}
			// Omitted (Go zero value) or non-positive weight normalizes to
			// the default 1: a 0 weight would silently remove the member
			// from the rendezvous-hash rotation.
			w := mem.Weight
			if w <= 0 {
				w = 1
			}
			if _, err := tx.Exec(`INSERT INTO model_group_members(group_id, model_id, weight, position, prev_visibility)
				VALUES(?,?,?,?,?)`, id, mem.ModelID, w, mem.Position, prev); err != nil {
				if isUniqueErr(err) {
					return nil, fmt.Errorf("%w: model %d already belongs to a group", ErrConflict, mem.ModelID)
				}
				return nil, err
			}
		}
		// Visibility rule, flag-aware (ticket #31): a plain group hides its
		// members (the group owns the public name); an expose_members pool
		// keeps them public — pool name and member names are listed side by
		// side on /v1/models and each bills at its own price. Departing
		// members get their recorded pre-join visibility back, EXCEPT when
		// the pool was ALREADY exposing them (#136), where leaving must not
		// hide the member the pool exposed: it stays public (an admin who
		// wants it hidden hides it by hand). A flag flipped ON by this same
		// call never exposed the departing members, so they get the record
		// back — even when that record is 'internal'.
		if finalExpose == 1 {
			if _, err := tx.Exec(`UPDATE models SET visibility='public'
				WHERE id IN (SELECT model_id FROM model_group_members WHERE group_id=?)`, id); err != nil {
				return nil, err
			}
			for mid, prev := range was {
				if !seen[mid] {
					// #136: "leaving must not hide the member the pool
					// exposed" only holds when the pool WAS exposing them
					// (prevExpose == 1). When THIS call flips the flag on,
					// the departing members were hidden by the plain group,
					// never exposed by a pool — and their recorded
					// prev_visibility is the admin's pre-join state, which
					// may legitimately be 'internal' (hidden by hand).
					// Forcing public here published a model the admin had
					// deliberately hidden; restore the record instead.
					vis := prev
					if prevExpose == 1 {
						vis = "public"
					}
					if _, err := tx.Exec(`UPDATE models SET visibility=? WHERE id=?`, vis, mid); err != nil {
						return nil, err
					}
				}
			}
		} else {
			if _, err := tx.Exec(`UPDATE models SET visibility='internal'
				WHERE id IN (SELECT model_id FROM model_group_members WHERE group_id=?)`, id); err != nil {
				return nil, err
			}
			for mid, prev := range was {
				if !seen[mid] {
					if _, err := tx.Exec(`UPDATE models SET visibility=? WHERE id=?`, prev, mid); err != nil {
						return nil, err
					}
				}
			}
		}
	} else if o.expose != nil && prevExpose != finalExpose {
		// A flag flip without a membership edit re-applies the visibility
		// rule to the CURRENT members: turning expose_members on exposes
		// them, turning it off hides them. The recorded pre-join visibility
		// is not consulted — membership owns the rule while the row is a
		// member (same contract as a membership write).
		vis := "internal"
		if finalExpose == 1 {
			vis = "public"
		}
		if _, err := tx.Exec(`UPDATE models SET visibility=?
			WHERE id IN (SELECT model_id FROM model_group_members WHERE group_id=?)`, vis, id); err != nil {
			return nil, err
		}
	}
	// Price source (#145): the member whose price the merged federation
	// entry carries. An explicit set validates against the FINAL membership
	// (this call's replacement list when present, else the stored rows — the
	// members block above already wrote it): a source that is not a member
	// is refused. A membership replacement WITHOUT an explicit source NULLs
	// a source that just left the group — the FK fires on model-row deletion
	// only, so without this the row would keep a dangling pointer and the
	// publish would fall back on an id no longer in the group.
	if o.priceSet {
		if o.priceModel == nil {
			if _, err := tx.Exec(`UPDATE model_groups SET price_model_id=NULL WHERE id=?`, id); err != nil {
				return nil, err
			}
		} else {
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM model_group_members WHERE group_id=? AND model_id=?`,
				id, *o.priceModel).Scan(&n); err != nil {
				return nil, err
			}
			if n == 0 {
				return nil, ErrPriceSourceNotMember
			}
			if _, err := tx.Exec(`UPDATE model_groups SET price_model_id=? WHERE id=?`, *o.priceModel, id); err != nil {
				return nil, err
			}
		}
	} else if members != nil {
		if _, err := tx.Exec(`UPDATE model_groups SET price_model_id=NULL
			WHERE id=? AND price_model_id IS NOT NULL
				AND price_model_id NOT IN (SELECT model_id FROM model_group_members WHERE group_id=?)`,
			id, id); err != nil {
			return nil, err
		}
	}
	// Exemption set for both ownership checks below: current members PLUS
	// departed members whose FINAL visibility this call left non-public.
	// A current member's row belongs to the group — membership keeps it
	// internal, but the admin visibility editor may re-expose it (the plan's
	// "admin may re-expose"); that row is not an external claim on the
	// group's name, and counting it would wedge the enable path over the
	// group's own member (409 "group name taken" for a row the group
	// legitimately owns). A DEPARTED member is exempt only while the restore
	// left it hidden (#233): the old law exempted every departed id from the
	// raw `was` key set, so one call renaming the group onto a departing
	// member's name slipped past both checks and committed a serving group
	// shadowing a public same-name row — the very state "External public
	// same-name rows ... still block" documents as refused, and the two-call
	// flow (drop first, rename second) already refused. Final visibility,
	// read from the row, is the law — not the recorded pre-join value: a
	// #136 departure from an exposed pool goes public despite an internal
	// record and must block like any other public claim. External public
	// same-name rows — e.g. an AddModels import — still block.
	except := map[int64]bool{}
	// #280: currentNow is the FINAL membership when this call replaced it —
	// the members block above already wrote it. A still-current member needs
	// no visibility read here: the mrows loop below exempts every current
	// member unconditionally, so whatever the was-loop wrote for them was
	// overwritten bit-for-bit (and the members block's JOIN had already
	// proved the row exists in this tx — the read's error path was dead for
	// them). Only DEPARTED ids need the final-visibility read: #233's law
	// exempts a departure only while the restore left it non-public, and
	// that read must stay AFTER all restoration writes.
	currentNow := map[int64]bool{}
	if members != nil {
		for _, mem := range members {
			currentNow[mem.ModelID] = true
		}
	}
	for mid := range was {
		if currentNow[mid] {
			continue
		}
		var vis string
		if err := tx.QueryRow(`SELECT visibility FROM models WHERE id=?`, mid).Scan(&vis); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue // member row gone: cannot shadow a name, exemption moot
			}
			return nil, err
		}
		if vis != "public" {
			except[mid] = true
		}
	}
	mrows, err := tx.Query(`SELECT model_id FROM model_group_members WHERE group_id=?`, id)
	if err != nil {
		return nil, err
	}
	for mrows.Next() {
		var mid int64
		if err := mrows.Scan(&mid); err != nil {
			mrows.Close()
			return nil, err
		}
		except[mid] = true
	}
	if err := mrows.Err(); err != nil {
		mrows.Close()
		return nil, err
	}
	mrows.Close()
	// The rename ownership check runs after the membership flip: a call
	// that renames onto a public model's name AND claims that model as a
	// member in the same call must pass (the member is internal by then);
	// a rename that would shadow a still-public model fails here, not only
	// at enable time. A departure is exempt only while its restore leaves it
	// non-public (#233): a member restored TO public is an external claim on
	// the new name again — "this call's own flip" produced that publicity,
	// but the guard exists to refuse exactly the resulting shadow. A no-op
	// rename (UI PUT echoing the current name) is not a transition and must
	// pass even when the group already shadows a public same-name import row.
	if name != nil && strings.TrimSpace(*name) != prevName {
		if err := assertNoPublicModelNameExcept(tx, strings.TrimSpace(*name), except); err != nil {
			return nil, err
		}
		// No except exemption on the alias arm (same rule as the SERVING
		// post-condition below): an alias is an independent public name,
		// not the group's own business — renaming a SERVING group onto a
		// member's own alias would silently shadow that alias (the group
		// resolves first), exactly what the member exemption used to let
		// through.
		if err := assertNoModelAlias(tx, strings.TrimSpace(*name), nil); err != nil {
			return nil, err
		}
	}
	if enabled != nil {
		v := 0
		if *enabled {
			v = 1
		}
		if v == 1 {
			// Enabling must not advertise a group that cannot serve:
			// require at least one ELIGIBLE member (model and backend both
			// enabled) — a group of disabled rows serves nothing, yet the
			// catalog would advertise the name and every request to it
			// would fail. (The post-condition below re-checks name
			// ownership on every enabling.)
			var eligible int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM model_groups g WHERE g.id=? AND `+
				eligibleMemberSQL, id).Scan(&eligible); err != nil {
				return nil, err
			}
			if eligible == 0 {
				return nil, fmt.Errorf("%w: cannot enable a group with no eligible members", ErrNoEligibleMember)
			}
		}
		if _, err := tx.Exec(`UPDATE model_groups SET enabled=? WHERE id=?`, v, id); err != nil {
			return nil, err
		}
	}
	// Post-condition (transition-only, see prevEnabled/prevEligible): the
	// ownership check fires exactly when this call moves the group into
	// SERVING — an enable transition, or gaining the first ELIGIBLE member.
	// Only then does a public same-name model go from resolvable to
	// silently shadowed; a group that stays unable to serve shadows
	// nothing (ResolveTarget's fall-through keeps the model resolvable),
	// so edits on it must pass. Current members and departures restored to
	// hidden (except, #233) are exempt: those rows are the group's own, and
	// the fall-through handles the resulting shadow deterministically (group
	// wins while it has an eligible member, the model while it does not).
	var finalName string
	var finalEnabled int
	if err := tx.QueryRow(`SELECT name, enabled FROM model_groups WHERE id=?`, id).Scan(&finalName, &finalEnabled); err != nil {
		return nil, err
	}
	finalEligible := 0
	if err := tx.QueryRow(`SELECT COUNT(*) FROM model_groups g WHERE g.id=? AND `+
		eligibleMemberSQL, id).Scan(&finalEligible); err != nil {
		return nil, err
	}
	if finalEnabled == 1 && (prevEnabled == 0 || (prevEligible == 0 && finalEligible > 0)) {
		if err := assertNoPublicModelNameExcept(tx, finalName, except); err != nil {
			return nil, err
		}
		// Same invariant as the rename path above: a group name landing on
		// a model's ALIAS silently kills that alias (ResolveTarget resolves
		// the group first). An EMPTY group may take an aliased name —
		// assertAliasFree only guards non-empty groups — so the alias
		// claim must be re-checked on the transition that makes the group
		// SERVING (enable, or the first eligible member), or the first
		// member silently shadows the alias. NO except exemption here:
		// an alias is an independent public name, not "the group's own
		// business" — a member holding a colliding alias (legal while the
		// group was empty) must fail the transition until the alias is
		// cleared, or the member's own alias arm is what the group kills.
		if err := assertNoModelAlias(tx, finalName, nil); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return GroupByID(db, id)
}

// DeleteGroup removes the group and its membership rows; the member models
// stay in the catalog and become public again (they were hidden only by
// membership).
func DeleteGroup(db *sql.DB, id int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Member models keep their row and get back the visibility recorded at
	// join time (they were hidden by membership; a model the admin had
	// hidden by hand before joining stays hidden). An expose_members pool
	// (ticket #31) instead leaves its members public: the pool exposed them,
	// deleting the pool must not hide them.
	if _, err := tx.Exec(`UPDATE models SET visibility=(
			SELECT CASE WHEN g.expose_members=1 THEN 'public' ELSE gm.prev_visibility END
			FROM model_group_members gm JOIN model_groups g ON g.id=gm.group_id
			WHERE gm.model_id=models.id AND gm.group_id=?)
		WHERE id IN (SELECT model_id FROM model_group_members WHERE group_id=?)`, id, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM model_group_members WHERE group_id=?`, id); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM model_groups WHERE id=?`, id)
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

// ---------------------------------------------------------------- resolution

// TargetKind tells the caller what a resolved public name points at.
type TargetKind int

const (
	// TargetModel: a single catalog model; Model and Backend are set.
	TargetModel TargetKind = iota
	// TargetGroup: a model group; Group and Members are set. Picking (and
	// skipping excluded members) is the caller's job.
	TargetGroup
)

// Target is the typed result of resolving a requested model name.
type Target struct {
	Kind    TargetKind
	Name    string // the requested name (group name or model name)
	Model   *Model
	Backend *Backend
	Group   *Group
	// Members are the group's members with model+backend joined in, ordered
	// by position. All members are returned — including disabled or draining
	// ones — so the caller applies its own exclusion and ranking rules.
	Members []GroupMember
}

// ResolveTarget resolves a requested model name for public traffic:
// an enabled group by that name wins, otherwise an enabled model on an
// enabled backend (public visibility preferred, tie → lowest id).
// ErrNotFound when neither exists.
func ResolveTarget(db *sql.DB, name string) (*Target, error) {
	g, err := GroupByName(db, name)
	if err == nil {
		members, err := groupMembers(db, g.ID)
		if err != nil {
			return nil, err
		}
		if hasEligibleMember(members) {
			return &Target{Kind: TargetGroup, Name: name, Group: g, Members: members}, nil
		}
		// The group cannot serve anything (no members, or every member's
		// model or backend is disabled): fall through to the model lookup
		// instead of dead-ending the request. Draining members still count
		// as eligible here — draining is the proxy's exclusion, not this gate.
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	m, b, err := ModelByName(db, name)
	if err != nil {
		return nil, err
	}
	return &Target{Kind: TargetModel, Name: name, Model: m, Backend: b}, nil
}

// MemberEligible is the canonical Go predicate for one member's
// (model, backend) pair: member model enabled AND its backend enabled AND
// not price-gated (#59). Exported so every caller shares ONE rule —
// ResolveTarget's fold (hasEligibleMember), the chat pin list/validation
// (api) and the proxy pin backstop all route through it; a future
// eligibility condition belongs here and in eligibleMemberSQL, nowhere
// else. The nil guards are part of the rule: a pair whose model or backend
// row cannot be joined is not eligible.
//
// SQL twin: eligibleMemberSQL below. The two copies live in different
// languages and the compiler cannot compare them —
// TestMemberEligibilitySQLGoDrift (eligibility_drift_internal_test.go)
// evaluates both over the full backend × model × price-pending matrix and
// fails on any divergence.
func MemberEligible(model *Model, backend *Backend) bool {
	return model != nil && backend != nil && model.Enabled &&
		!model.PricePending && backend.Enabled
}

// hasEligibleMember reports whether any member could serve a request right
// now — MemberEligible folded over a membership list (ResolveTarget serves
// exactly what ListPublicCatalog advertises).
func hasEligibleMember(members []GroupMember) bool {
	for _, mem := range members {
		if MemberEligible(mem.Model, mem.Backend) {
			return true
		}
	}
	return false
}

// eligibleMemberSQL is the single SQL definition of member eligibility —
// member model enabled AND its backend enabled AND not price-gated (#59) —
// as a correlated EXISTS over a model_groups row aliased g. Shared by
// UpdateGroup's prevEligible and ListPublicCatalog's advertising filter so
// "advertised" ⇔ "resolvable" cannot drift apart. Go twin: MemberEligible
// above (the callers' form); the drift guard
// TestMemberEligibilitySQLGoDrift (eligibility_drift_internal_test.go)
// pins both copies to identical verdicts over the full flag matrix — edit
// one without the other and the guard goes red.
const eligibleMemberSQL = `EXISTS (
	SELECT 1 FROM model_group_members gm
	JOIN models m ON m.id=gm.model_id
	JOIN backends b ON b.id=m.backend_id
	WHERE gm.group_id=g.id AND m.enabled=1 AND b.enabled=1 AND m.price_pending=0)`

// ---------------------------------------------------------------- public listing

// PublicEntry is one row of the group-aware public catalog: either an enabled
// group (Model nil) or an enabled public model.
type PublicEntry struct {
	Kind  TargetKind `json:"kind"`
	Name  string     `json:"name"`
	Model *Model     `json:"model,omitempty"`
	// GroupID is set for group entries (0 for models): callers that need the
	// group's members (price-range rendering) resolve them by id instead of
	// re-running the name lookup.
	GroupID int64 `json:"group_id,omitempty"`
}

// ListPublicCatalog lists what /v1/models should show: enabled groups that
// have at least one ELIGIBLE member (member model enabled and its backend
// enabled — a group whose members are all disabled cannot serve, so it is
// not advertised, mirroring the model branch's enabled gates) plus enabled
// public models, ordered by name. Model entries are deduped by name keeping
// the lowest id (same tie-break as ModelByName). A group shadows a same-name
// model — the group wins, matching ResolveTarget.
func ListPublicCatalog(db *sql.DB) ([]PublicEntry, error) {
	rows, err := db.Query(`SELECT g.id, g.name FROM model_groups g
		WHERE g.enabled=1 AND ` + eligibleMemberSQL + `
		ORDER BY g.name`)
	if err != nil {
		return nil, err
	}
	out := []PublicEntry{}
	groupNames := map[string]bool{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return nil, err
		}
		groupNames[name] = true
		out = append(out, PublicEntry{Kind: TargetGroup, Name: name, GroupID: id})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	models, err := ListPublicModels(db)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i := range models {
		if groupNames[models[i].Name] || seen[models[i].Name] {
			continue
		}
		seen[models[i].Name] = true
		m := models[i]
		out = append(out, PublicEntry{Kind: TargetModel, Name: m.Name, Model: &m})
	}
	slices.SortFunc(out, func(a, b PublicEntry) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// NameInPublicCatalog reports whether ONE name is present in the public
// catalog — the targeted form of ListPublicCatalog's rule, so a per-request
// "is this name visible?" check costs one bounded probe instead of
// materializing (and sorting) the whole catalog (#135). The arms mirror the
// list's merge exactly: an enabled group with an eligible member owns the
// name; otherwise an enabled public, non-price-pending model on an enabled
// backend does; and a model under a group name that is NOT advertised stays
// visible on its own merits (the list only skips names of advertised
// groups).
func NameInPublicCatalog(db *sql.DB, name string) (bool, error) {
	var one int
	err := db.QueryRow(`SELECT 1 FROM model_groups g
		WHERE g.name=? AND g.enabled=1 AND `+eligibleMemberSQL, name).Scan(&one)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
	default:
		return false, err
	}
	err = db.QueryRow(`SELECT 1 FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.name=? AND m.enabled=1 AND b.enabled=1 AND m.visibility='public' AND m.price_pending=0
		LIMIT 1`, name).Scan(&one)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	default:
		return false, err
	}
}

// ---------------------------------------------------------------- ranges

// MemberRange is one column's min–max span across a set of members.
type MemberRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

// GroupRanges is a group's per-column price/speed span, computed
// server-side so a client never fetches every member to render a pool row
// (ticket #31). The Models page renders min–max (one number when they
// agree) where a group row used to dash. Count is how many members were
// folded in: 0 means NOTHING was counted (a memberless group) and the
// client must dash — without it the zero ranges of "nothing counted" are
// indistinguishable from a genuinely FREE pool (all prices 0), which must
// render 0.00 (ticket #31 review).
type GroupRanges struct {
	Count           int         `json:"count"`
	PriceIn         MemberRange `json:"price_in"`
	PriceOut        MemberRange `json:"price_out"`
	PriceCacheRead  MemberRange `json:"price_cache_read"`
	PriceCacheWrite MemberRange `json:"price_cache_write"`
	BenchTokPerS    MemberRange `json:"bench_tok_per_s"`
	BenchPPTokPerS  MemberRange `json:"bench_pp_tok_per_s"`
}

// ComputeGroupRanges folds members into per-column min/max. The healthy
// predicate decides which members count: callers pass the same exclusions
// routing applies (member model and backend enabled, backend not draining,
// backend health-online) so the displayed range matches the prices a
// request can actually be billed at right now. When NO member passes —
// everything draining or offline this minute — the range falls back to ALL
// members: the pool is still advertised and still bills at these prices
// when it recovers, so showing them beats hiding the information the
// moment capacity gets sick. A group with no members yields all-zero
// ranges (advertised groups always have ≥1 member; defensive only).
func ComputeGroupRanges(members []GroupMember, healthy func(GroupMember) bool) GroupRanges {
	set := members
	if healthy != nil {
		filtered := make([]GroupMember, 0, len(members))
		for _, mem := range members {
			if healthy(mem) {
				filtered = append(filtered, mem)
			}
		}
		if len(filtered) > 0 {
			set = filtered
		}
	}
	var r GroupRanges
	cols := []*MemberRange{&r.PriceIn, &r.PriceOut, &r.PriceCacheRead,
		&r.PriceCacheWrite, &r.BenchTokPerS, &r.BenchPPTokPerS}
	first := true
	for _, mem := range set {
		m := mem.Model
		if m == nil {
			continue
		}
		r.Count++
		vals := [6]float64{float64(m.PriceIn), float64(m.PriceOut), float64(m.PriceCacheRead),
			float64(m.PriceCacheWrite), m.BenchTokPerS, m.BenchPPTokPerS}
		for i, c := range cols {
			if first {
				c.Min, c.Max = vals[i], vals[i]
			} else {
				if vals[i] < c.Min {
					c.Min = vals[i]
				}
				if vals[i] > c.Max {
					c.Max = vals[i]
				}
			}
		}
		first = false
	}
	return r
}
