// Usage recording and aggregation queries.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"
)

// UsageEvent is one row of the usage_log.
type UsageEvent struct {
	TS     string
	UserID int64
	KeyID  int64
	// KeyName is the key's display name, snapshotted onto the row at record
	// time (migration 0041, #152/#153) so the ledger's identity does not depend
	// on the api_keys row surviving: an account delete or a key purge can no
	// longer blank the name in past rows. Every writer that has a real key in
	// hand MUST fill it; the federation writers (KeyID 0, the synthetic
	// federation key) must leave it EMPTY — that is what keeps those rows under
	// the "federation" marker instead of a borrowed key name. Empty stores as
	// NULL: "(deleted key)" is reserved for a row with a local key id and no
	// name, which after 0041 means a row whose key was already gone when it was
	// written.
	KeyName   string
	ClientIP  string
	SessionID string
	Endpoint  string
	ModelID   int64
	// ModelUID (#169, migration 0045) is the resolved model's stable
	// identity — the UUID minted at the origin, cached on models.model_uid.
	// Stamped at write time so a usage row re-attributes to its model after
	// a row death: the fairness passes join
	// model_identity ON uid = u.model_uid and resolve
	// COALESCE(mi.model_id, u.model_id), so a re-materialized model (same
	// UUID, fresh row) picks the old rows up instead of dropping them.
	// "" = no identity was resolvable (a refused request with no model, or
	// a pre-#169 row): stores NULL, and the COALESCE falls back to the
	// row's own model_id — exactly today's behaviour. The federation mirror
	// (mir := *ev) inherits it for free.
	ModelUID string
	// ServedOwner (#173, migration 0046) is the fairness-credit OWNER of the
	// backend that served this request, snapshotted at write time so the
	// ledger's served side does not depend on the models/backends rows
	// surviving: passes 2 and 3 read COALESCE(b.owner_user_id, this) and a
	// hard-deleted model row can no longer charge one leg of the double entry
	// while crediting nobody.
	//
	// nil = the stamp claims nothing, which is the honest answer in three
	// shapes: the serving backend had no owner (server-owned capacity, #47),
	// it was a SYNTHETIC peer:///hub:// backend (whose owner must never be
	// credited with local serving, #136), or no backend was resolved at all
	// (a refused request). Writers leave it nil rather than guessing.
	ServedOwner   *int64
	ModelRequ     string
	ModelUpstream string
	Prompt        int64
	Completion    int64
	Cached        int64
	CacheWrite    int64
	// Images (#118, migration 0035): how many images an image-generation
	// reply delivered (response data length, request n as fallback). 0 on
	// every token row. CostImages is the money line they cost.
	Images     int64
	CostImages int64
	CostIn     int64
	CostOut    int64
	CostCache  int64
	CostWrite  int64
	CostTotal  int64
	Streamed   bool
	Estimated  bool
	Status     int
	LatencyMS  int64
	Error      string
	// Federation attribution (migration 0013): "" = plain local traffic;
	// "served"/"consumed" from this relay's point of view. FedPeerID is the
	// counterparty peer (nil = none: a spoke's served row has no local peer
	// row for the hub). FedUser is the hub-stamped hub-side identity name a
	// serving spoke records (spoke-local usernames never leave the spoke).
	FedDirection string
	FedPeerID    *int64
	FedUser      string
	// FedLinkID (ticket #46, migration 0029) is the peering link a stamped
	// row belongs to: the partner org's consumption charged to its virtual
	// account keys the ledger fold and the org red limit on this column.
	// NULL for every non-peering row.
	FedLinkID *int64
	// FedConnID (ticket #24, migration 0022) is the spoke's hub-connection
	// row a spoke-side federation row belongs to — the per-federation bucket
	// the fairness ledger groups by. nil on a hub row and on pre-#24 rows.
	FedConnID *int64
	// FedCredit (ticket #165, migration 0043) marks this row as the CREDIT leg
	// of a federation double entry: the ledger half that says "this account
	// served this request", written beside the primary leg for the SAME request
	// that this box also holds. The busy/utilization math counts only legs with
	// FedCredit == false, so one physical occupation contributes one busy
	// window instead of two — a hub used to read exactly 2× what the serving
	// spoke read. Set it ONLY on a row whose primary leg is written by the same
	// writer on this box (proxy.fedMirrorRow, fed.meterTransit,
	// fed.meterTransitLink); a served row that stands alone on this box — a spoke
	// serving a hub request, a box that only routes — is not a credit leg and
	// keeps counting. Stamping changes nothing else: the mirror's ts, model_id
	// and latency_ms stay byte-identical to the primary (#146 reconciliation).
	FedCredit bool
}

// maxRowCostMicro bounds one stored cost column (#40). pricing.mulDiv
// saturates each line item at MaxInt64/8 so Costs.Total cannot overflow
// within one row — but a single crafted row (hostile upstream reporting
// near-int64-max token counts, or an absurd admin price) can still carry
// a cost_total near MaxInt64, and ONE such row poisons every
// SUM(cost_total) aggregate and budget view downstream (the fairness
// ledger, usage summaries). The aggregate queries are many and scattered;
// the insert point is one, so the bound lives here: no stored cost exceeds
// 1e12 micro-units (1M EUR — orders of magnitude above the most extreme
// conceivable single request, so honest rows never touch it). Overflowing
// a SUM then needs ~9 million max-clamped rows, each one a full proxied
// request through a hostile engine: bounded in practice, and every such
// row is visible on the Usage page. Negative costs (corruption — prices
// are never negative) clamp to 0 for the same reason.
const maxRowCostMicro int64 = 1_000_000_000_000

// maxRowTokens bounds one stored token column (#40 ocr round). The token
// columns feed the same SUM aggregates as the cost columns (usage
// summaries, fedstats, budget views) and were originally stored raw: a
// hostile or compromised engine — including a user-registered remote
// backend — can report near-int64-max token counts in one row and poison
// every token SUM with it. Same choke point, same reasoning as
// maxRowCostMicro: 1e9 tokens per row sits two-plus orders of magnitude
// above the largest conceivable single honest request (a million-token
// context with generous completion), so honest rows never touch it, and
// overflowing a SUM then needs ~9 billion max-clamped rows — each one a
// full proxied request through a hostile engine. Negative token counts
// (corruption) floor to 0.
const maxRowTokens int64 = 1_000_000_000

func clampCost(v int64) int64 {
	switch {
	case v < 0:
		return 0
	case v > maxRowCostMicro:
		return maxRowCostMicro
	default:
		return v
	}
}

func clampTokens(v int64) int64 {
	switch {
	case v < 0:
		return 0
	case v > maxRowTokens:
		return maxRowTokens
	default:
		return v
	}
}

// ServedOwnerOf is the #173 write-time stamp for one usage row: the fairness
// owner of the backend that served the request, or nil when the stamp must
// claim nothing. The two nil cases are not oversights — they are the ledger's
// existing rules, applied at write time instead of at read time:
//
//   - no owner (server-owned capacity, #47): nobody is credited;
//   - a SYNTHETIC peer:///hub:// backend (#136): its owner column may be set,
//     but the hardware is REMOTE, and crediting a local account with served
//     for it inflates their Net on capacity the partner provided.
//
// Writers hand this the backend they actually dialed (the resolved candidate,
// not the name the client asked for) and store the result verbatim.
func ServedOwnerOf(b *Backend) *int64 {
	if b == nil || b.OwnerUserID == nil {
		return nil
	}
	if _, ok := ParseSynthetic(b.BaseURL); ok {
		return nil
	}
	o := *b.OwnerUserID
	return &o
}

// InsertUsage is the context-less wrapper: NO deadline, so it parks forever
// on conn acquisition or a wedged write lock — the exact failure
// InsertUsageContext below exists to avoid. Production request paths must
// call InsertUsageContext with a deadline; this wrapper is for tests and
// whole-process contexts (#136: the federation metering callers that still
// used it were migrated — do not add new production callers).
func InsertUsage(db *sql.DB, e *UsageEvent) error {
	return InsertUsageContext(context.Background(), db, e)
}

// UsageExec is the slice of database/sql one usage write needs: both *sql.DB
// (autocommit, a single leg) and *sql.Tx (the #167 pair, and the #193 batch)
// satisfy it, so the INSERT exists exactly once and a batched or paired write
// cannot drift from the single-row one.
type UsageExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertUsage(ctx context.Context, ex UsageExec, e *UsageEvent) error {
	_, err := ex.ExecContext(ctx, `INSERT INTO usage_log(ts, user_id, api_key_id, key_name, client_ip, session_id, endpoint,
			model_id, model_requested, model_upstream, model_uid, served_owner_user_id,
			prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens,
			images,
			cost_in, cost_out, cost_cache, cost_write, cost_images, cost_total,
			streamed, usage_estimated, status_code, latency_ms, error,
			fed_direction, fed_peer_id, fed_user, fed_conn_id, fed_link_id, fed_credit)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.TS, e.UserID, e.KeyID, nullable(e.KeyName), e.ClientIP, nullable(e.SessionID), e.Endpoint,
		e.ModelID, e.ModelRequ, e.ModelUpstream, nullable(e.ModelUID), e.ServedOwner,
		clampTokens(e.Prompt), clampTokens(e.Completion), clampTokens(e.Cached), clampTokens(e.CacheWrite),
		clampTokens(e.Images),
		clampCost(e.CostIn), clampCost(e.CostOut), clampCost(e.CostCache), clampCost(e.CostWrite),
		clampCost(e.CostImages), clampCost(e.CostTotal),
		b2i(e.Streamed), b2i(e.Estimated), e.Status, e.LatencyMS, nullable(e.Error),
		e.FedDirection, e.FedPeerID, e.FedUser, e.FedConnID, e.FedLinkID, b2i(e.FedCredit))
	return err
}

// InsertUsageContext is InsertUsage with a caller context (scan2 #76). The
// recorder wraps every write in a deadline: a bare Exec parks forever on
// conn acquisition or a wedged write lock, which turns the recorder's
// bounded shutdown into a hang and stalls every queued event behind the
// wedged one. With a ctx the writer gives up on one insert and moves on.
func InsertUsageContext(ctx context.Context, db *sql.DB, e *UsageEvent) error {
	return insertUsage(ctx, db, e)
}

// InsertUsageExec writes one usage row through a caller-supplied executor
// (#193). InsertUsageContext is the autocommit form; the recorder's batched
// drain hands this the *sql.Tx that carries a whole batch — and both legs of a
// #167 pair inside it — as one commit, with the INSERT still defined exactly
// once.
func InsertUsageExec(ctx context.Context, ex UsageExec, e *UsageEvent) error {
	return insertUsage(ctx, ex, e)
}

// InsertUsagePair writes a federation double entry — the primary leg and its
// credit leg (#165) — in ONE transaction (#167). The two legs are one fact
// about one request: written separately, a failed primary insert leaves the
// stamped credit leg alone, and the busy math (which counts only
// fed_credit = 0 legs) then reads the request as ZERO windows instead of one.
// In one tx a partial pair is impossible: either both legs land or neither
// does, and the spend is never lost while its credit survives.
//
// The ctx bounds the WHOLE pair, including conn acquisition, the BEGIN
// IMMEDIATE lock wait and both inserts — the same detached-deadline contract
// InsertUsageContext carries (#136): a wedged write lock fails the pair at
// the deadline and releases its one pooled connection (database/sql rolls the
// tx back when the ctx is done), never parking the metering goroutine. The
// tx holds exactly one connection for the pair — the same peak the two
// sequential inserts already reached — so the 4-conn pool is no tighter than
// before; the only new cost is that the write lock spans both legs instead of
// being released between them, which for two inserts is sub-millisecond.
func InsertUsagePair(ctx context.Context, db *sql.DB, primary, credit *UsageEvent) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// No-op once Commit landed; on any failure it rolls the pair back and
	// releases the connection.
	defer tx.Rollback()
	if err := insertUsage(ctx, tx, primary); err != nil {
		return err
	}
	if err := insertUsage(ctx, tx, credit); err != nil {
		return err
	}
	return tx.Commit()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// UsageFilter scopes an aggregation query. Zero values mean "no filter" —
// except the user scope, which must be stated: UserID == 0 alone is the
// forgotten-scope footgun, so unscoped queries must set AllUsers.
type UsageFilter struct {
	// AllUsers opts into a cross-user query. Required whenever UserID is 0;
	// the aggregation functions refuse a zero filter otherwise.
	AllUsers bool
	UserID   int64 // 0 = unscoped (requires AllUsers)
	KeyID    int64
	Model    string // model match, alias-folded (see where()); "" = any
	Session  string // exact session_id match, "" = any (History view, #27)
	From     string // YYYY-MM-DD inclusive, "" = open
	To       string // YYYY-MM-DD inclusive, "" = open
	Since    string // RFC3339 UTC inclusive, "" = open (live-window queries)
	// Until is the RFC3339 UTC EXCLUSIVE upper bound, "" = open. The
	// federation windows are RFC3339-bounded (their calendar month/week
	// presets), so a fairness figure that must mean "exactly the window the
	// ledger used" can ask for it here instead of hand-copying a predicate
	// (#146 — see store.FedUserSpend). Independent of From/To: a caller that
	// sets both gets the intersection.
	Until string
	// TZOffset shifts day bucketing and the From/To bounds to a viewer's
	// clock: minutes east of UTC (120 = UTC+2, -60 = UTC-1). 0 — the
	// default — keeps every query byte-identical to plain UTC, so callers
	// that do not set it are unaffected. A fixed offset for the whole
	// range: no DST history (callers pass the viewer's offset of *now*).
	TZOffset int
}

// scopedErr refuses a zero-value user scope: UserID == 0 without AllUsers
// means the caller forgot to scope, and silently summing every user's rows
// is exactly the mistake this guards.
func (f *UsageFilter) scopedErr() error {
	if f.UserID == 0 && !f.AllUsers {
		return errors.New("usage filter: zero UserID without AllUsers (unscoped query refused)")
	}
	return nil
}

func (f *UsageFilter) where() (string, []any) {
	conds := []string{}
	args := []any{}
	if f.Since != "" {
		// ts is stored as UTC RFC3339 text, so lexicographic >= is exact.
		conds = append(conds, `u.ts >= ?`)
		args = append(args, f.Since)
	}
	if f.Until != "" {
		// Exclusive upper bound, same lexicographic-exact comparison (ts is
		// UTC RFC3339 text) — the shape the federation windows hand back.
		conds = append(conds, `u.ts < ?`)
		args = append(args, f.Until)
	}
	if f.UserID != 0 {
		conds = append(conds, `u.user_id = ?`)
		args = append(args, f.UserID)
	}
	if f.KeyID != 0 {
		conds = append(conds, `u.api_key_id = ?`)
		args = append(args, f.KeyID)
	}
	if f.Model != "" {
		// Alias-folded match (ticket #24): a filter by a model's canonical
		// name must also return rows recorded under the plain alias (and
		// vice versa), so drill-downs from the folded summary buckets — and
		// the History view/export — never split one model across two names.
		// The raw clause keeps matching rows whose model row is gone
		// (dangling model_id: nothing left to fold through).
		conds = append(conds, `(u.model_requested = ? OR u.model_id IN
			(SELECT id FROM models WHERE name = ? OR alias = ?))`)
		args = append(args, f.Model, f.Model, f.Model)
	}
	if f.Session != "" {
		conds = append(conds, `u.session_id = ?`)
		args = append(args, f.Session)
	}
	if f.From != "" {
		conds = append(conds, `u.ts >= ?`)
		args = append(args, f.dayBound(f.From, 0))
	}
	if f.To != "" {
		// The To-day's local end (= To+1 local midnight) as a UTC instant,
		// computed in Go; the bound stays exclusive. One implementation for
		// both offsets — the same dayBound the response echoes through
		// ResolvedBounds, so the interval a panel labels is provably the
		// interval this query summed (#154). ts is UTC RFC3339 text, so the
		// lexicographic comparison is exact; the older SQL `datetime(?, '+1
		// day')` form produced the same instant for every stored ts and is
		// gone rather than kept as a second copy of the rule.
		conds = append(conds, `u.ts < ?`)
		args = append(args, f.dayBound(f.To, 1))
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + join(conds, " AND "), args
}

// dayBound returns the UTC RFC3339 instant of local midnight on the given
// YYYY-MM-DD date (plus `days` days) at the filter's TZOffset: local
// midnight = UTC midnight minus the offset. With TZOffset == 0 it is the
// plain UTC bound, byte-identical to the pre-offset form. A malformed date
// falls back to that plain bound (the API validates the format before the
// store sees it; this keeps where() total and the fallback conservative).
func (f *UsageFilter) dayBound(date string, days int) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return date + "T00:00:00Z"
	}
	return t.UTC().AddDate(0, 0, days).Add(-time.Duration(f.TZOffset) * time.Minute).Format(time.RFC3339)
}

// ResolvedBounds returns the concrete UTC RFC3339 interval the filter's day
// bounds compile to in the query predicate: [since, until) with `until`
// EXCLUSIVE and "" when the upper bound is open. where() builds its day
// predicates from these same values, so a response that echoes them states
// the interval its numbers were actually summed over — the caller never has
// to re-derive a window from the dates it sent, which is how the Usage and
// Federation pages drifted apart while both said "last 30 days" (#154).
//
// A filter that also carries the RFC3339 Since/Until bounds (the federation
// windows) gets their intersection, exactly as where() ANDs them.
func (f *UsageFilter) ResolvedBounds() (since, until string) {
	if f.From != "" {
		since = f.dayBound(f.From, 0)
	}
	if f.To != "" {
		until = f.dayBound(f.To, 1)
	}
	if f.Since != "" && (since == "" || f.Since > since) {
		since = f.Since
	}
	if f.Until != "" && (until == "" || f.Until < until) {
		until = f.Until
	}
	return since, until
}

func join(parts []string, sep string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += p
	}
	return out
}

// UsageGroup is one aggregated bucket. Key/Label are empty for the totals row.
type UsageGroup struct {
	Key        string `json:"key,omitempty"`
	Label      string `json:"label,omitempty"`
	Requests   int64  `json:"requests"`
	Prompt     int64  `json:"prompt_tokens"`
	Completion int64  `json:"completion_tokens"`
	Cached     int64  `json:"cached_tokens"`
	CacheWrite int64  `json:"cache_write_tokens"`
	// Images / CostImages (#118): summed image count and its cost line for
	// the bucket (0 for a bucket with no image rows) — the summary side of
	// the detail row's `images` field.
	Images     int64 `json:"images"`
	CostImages int64 `json:"cost_images"`
	CostMicro  int64 `json:"cost_micro"`
}

// usageAggs is the aggregate list every usage rollup selects, in one order:
// requests, prompt, completion, cached, cache-write, images, image cost,
// total cost. Shared by the totals query, the grouped query and the by-user
// query so the three cannot drift — each feeds the same UsageGroup fields.
const usageAggs = `COUNT(*), COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(completion_tokens),0),
		COALESCE(SUM(cached_tokens),0), COALESCE(SUM(cache_write_tokens),0),
		COALESCE(SUM(images),0), COALESCE(SUM(cost_images),0), COALESCE(SUM(cost_total),0)`

// groupByUser names the one dimension that is NOT a plain SQL expression: its
// label needs the non-user identity vocabulary (see UserLabeler), which lives
// in Go, so SummarizeUsage routes it to summarizeByUser. Named here so the
// router and ValidGroupBy cannot disagree about the dimension's name.
const groupByUser = "user"

// groupDim is one bucket dimension: the expression that names the bucket and
// the joins that expression needs. Nothing else decides the join set — the
// WHERE clause of every usage filter only ever references `u.` (its model
// match is a subquery, not a join), so a bucket that names no alias scans
// usage_log alone. That is not a micro-optimisation: the fairness panel polls
// group_by=user_id on a timer (#146) and never needed the peers/models
// lookups the other dimensions do (#146 OCR round).
type groupDim struct {
	expr  string
	joins string
}

const (
	// Each join carries its own leading newline, so a dimension with none still
	// reads as one clean line (`FROM usage_log u WHERE …`).
	joinPeers = "\n\t\tLEFT JOIN peers p ON p.id = u.fed_peer_id"
	// #169: the model join resolves through the identity table first — a row
	// whose models row died but whose identity survived re-attributes to the
	// re-materialized row (COALESCE falls back to u.model_id for every NULL /
	// unmatched uid, so pre-#169 rows bucket exactly as today). LEFT JOIN
	// shape kept: an unresolvable row still buckets under '(unknown)'.
	joinModels = "\n\t\tLEFT JOIN model_identity mi ON mi.uid = u.model_uid" +
		"\n\t\tLEFT JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)"
)

var groupDims = map[string]groupDim{
	"day": {expr: `substr(u.ts, 1, 10)`},
	// "user" is deliberately absent: see groupByUser. A plain
	// COALESCE(us.username, '(deleted user)') here is what made every
	// federation and peering identity read as a deletion (#150) — and it is
	// also why no dimension needs the users join any more: the identity
	// vocabulary lives in Go (UserLabeler), not in a joined column.
	// Per-account id bucket (#146): the fairness panel needs each account's
	// actual spend keyed by the SAME id the ledger folds on, and "user"
	// buckets by the resolved LABEL — which folds same-name accounts into one
	// bucket and cannot be mapped back to an id. Deliberately UNLABELLED:
	// store.FedUserSpend parses this key as an id and skips 0, so running the
	// identity vocabulary (UserLabeler) over it would break the parse and
	// relabel box-level traffic as an account. CAST to TEXT because a bucket
	// key is scanned as a string. This is the Usage page's ONE aggregation
	// with a different bucket expression, which is the point: the panel's
	// Total column cannot drift from the Usage page because it IS the Usage
	// page's query (no fourth hand-written predicate — #95/#106).
	// Buckets come back in `ORDER BY gk` — TEXT order, so these id buckets
	// sort "10" before "2". Harmless for a column folded by id (the panel
	// renders the ledger's own order), but a caller that rendered the raw
	// bucket order would show accounts out of numeric order: sort by the
	// parsed id, never by the key string.
	"user_id": {expr: `CAST(COALESCE(u.user_id, 0) AS TEXT)`},
	// A row with no local key (api_key_id 0/NULL — the synthetic federation
	// key) never had a key to delete: it is federation/spoke traffic and
	// buckets under the federation marker. Only a row that names a local key
	// but carries no name of its own prints "(deleted key)" — after 0041 that
	// means the key was already gone when the row was recorded. The federation
	// marker names the hosting peer ONLY in the admin all-users view
	// (keyGroupExprAdmin); a personal route must not learn another user's peer
	// name, so it uses the bare marker (keyGroupExprScoped). groupDimFor
	// picks the pair per scope.
	"key": {expr: keyGroupExprAdmin, joins: joinPeers},
	// Alias-folded (ticket #24): a client that still asks for the plain
	// name and one that asks for the canonical namespaced name resolve to
	// the SAME model row (model_id), so grouping on the raw
	// model_requested would split one model into two buckets forever.
	// The fold rewrites ONLY a request whose name is the resolved row's
	// alias — group requests keep the group name (their model_id is the
	// serving MEMBER, whose alias is not the group name), and rows whose
	// model row is gone keep the raw name. See modelFoldExpr.
	"model":    {expr: modelFoldExpr, joins: joinModels},
	"ip":       {expr: `COALESCE(u.client_ip, '(unknown)')`},
	"endpoint": {expr: `u.endpoint`},
	// #273: bucket on the FULL stored session id — exact identity, which is
	// what "group by session" should mean. The 12-char window predated #226,
	// when short ids were stored verbatim and a shared prefix accidentally
	// folded readable ids of one conversation family; since #226 client ids
	// persist as "h:"+SHA-256 digests, so the window retained only 10 hex
	// chars = 40 bits, and two distinct sessions sharing those bits merged
	// into one bucket. No index consequence (EQP-verified): the WHERE's
	// ts/user predicates pick idx_usage_ts / idx_usage_user_ts and GROUP BY
	// falls to a temp B-tree under either expression — idx_usage_session
	// never served this query. Bucket keys are materialized per query and
	// never persisted, so widening needs no migration: pre-#226 verbatim rows
	// simply get finer (more correct) buckets. NULL still reads '(none)' —
	// InsertUsage stores "" as NULL. Pinned by TestSessionBucketFullIdentity.
	"session": {expr: `COALESCE(u.session_id, '(none)')`},
}

// groupDimFor picks the bucket dimension for a scope. The by-key label names
// the hosting peer only in the admin all-users view — a personal scope must not
// learn another user's peer name (mirrors the detail route zeroing fed_peer),
// so it gets the bare marker, and that marker names no table: its join set is
// empty too. The pair moves through this one function so an expression can
// never be swapped without its joins (#146 OCR: the scoped by-key view is the
// hot path and was paying for the peers lookup it could not read).
func groupDimFor(groupBy string, allUsers bool) (groupDim, bool) {
	dim, ok := groupDims[groupBy]
	if !ok {
		return groupDim{}, false
	}
	if groupBy == "key" && !allUsers {
		return groupDim{expr: keyGroupExprScoped}, true
	}
	return dim, true
}

// modelFoldExpr buckets a usage row by its model's CANONICAL name: when the
// requested name is the resolved row's alias (models m joined through the
// identity table — see joinModels), the bucket is m.name; otherwise the raw
// requested name stands. Requires the joinModels join set
// (`LEFT JOIN model_identity mi … LEFT JOIN models m ON m.id = COALESCE(…)`).
const modelFoldExpr = `COALESCE(CASE WHEN m.alias IS NOT NULL AND u.model_requested = m.alias
			THEN m.name ELSE u.model_requested END, '(unknown)')`

// The by-key label has two shapes. Both keep a real key's name and reserve
// "(deleted key)" for a row that carries a local key id but no name of its own;
// they differ only in the federation marker. The admin view names the hosting
// peer (it is operator data); a personal scope must not, because a transit row's
// fed_peer_id names a peer the caller may not own — the same leak the detail
// route closes by zeroing fed_peer.
//
// The name comes from the row itself (usage_log.key_name, 0041), NOT from a join
// on api_keys: a purged key's rows keep their name (#152) and so does every row
// of a deleted account (#153).
//
// The federation marker is decided FIRST, before the snapshot: a synthetic row
// (api_key_id 0/NULL) is federation traffic whatever its name column says, so a
// stray name can never beat "federation · <peer>". This is also the faithful
// port of the pre-0041 shape, where the join could not produce a name for key id
// 0 and the marker therefore already won. Only then does the row's own snapshot
// win, and "(deleted key)" is the remainder: a local key id with no name.
//
// Both forms appear on purpose and must move together: NULLIF decides *whether*
// the row has a name at all (an empty string counts as none), while the THEN arm
// returns it raw because the guard already proved it non-empty. Editing one arm
// and not the other would silently change which label a row gets.
const (
	keyNameCol = `NULLIF(u.key_name, '')`

	keyGroupExprAdmin = `CASE WHEN u.api_key_id IS NULL OR u.api_key_id = 0
			THEN COALESCE('federation · ' || p.name, 'federation')
		WHEN ` + keyNameCol + ` IS NOT NULL THEN u.key_name
		ELSE '(deleted key)' END`
	keyGroupExprScoped = `CASE WHEN u.api_key_id IS NULL OR u.api_key_id = 0
			THEN 'federation'
		WHEN ` + keyNameCol + ` IS NOT NULL THEN u.key_name
		ELSE '(deleted key)' END`
)

// ValidGroupBy reports whether groupBy is a supported bucket dimension.
// Handlers validate with it so a bad value is a 400, not a store error.
func ValidGroupBy(groupBy string) bool {
	if groupBy == groupByUser {
		return true
	}
	_, ok := groupDims[groupBy]
	return ok
}

// usageGroupCap bounds the materialized bucket list of SummarizeUsage
// (scan2 #74) — see the function comment. Above every honest dimension's
// natural ceiling (day ≤ retention's 3650; user/key/model/endpoint are
// admin-sized), a hard bound on the client-mintable ones (session/ip).
// A var so tests can shrink the bound.
var usageGroupCap = 10_000

// SummarizeUsage returns totals plus one bucket per group_by dimension.
// ctx bounds both queries (scan2 #75): a hung-up client must release the
// pooled connection (the pool is 4) instead of holding it through a
// full-scan aggregate — the same rationale StreamUsageRequests documents.
//
// The bucket list is capped (scan2 #74): group_by=session/ip buckets on
// client-influenced values (ids supplied via X-Session-Id collapse at the
// proxy seam — since #226 to a fixed-width h:<sha256> digest; rows written
// before #226 stayed verbatim under the old cap, and server-derived ids
// are fixed-shape chat:/derive forms — so every key is small while their
// NUMBER is whatever the client mints), so a caller can mint unbounded
// distinct buckets over a wide range — one UsageGroup per bucket, all
// materialized and JSON-encoded. The cap bounds the materialized set;
// `truncated` says the honest truth when it bit (totals stay exact — they
// are a separate aggregate). Day buckets cannot exceed the retention bound
// (≤3650), so the cap only ever bites the unbounded dimensions.
//
// group_by=user is answered by summarizeByUser: its labels are resolved in
// Go, because a usage row's user is not always a users row (#150).
func SummarizeUsage(ctx context.Context, db *sql.DB, f *UsageFilter, groupBy string) (UsageGroup, []UsageGroup, bool, error) {
	if err := f.scopedErr(); err != nil {
		return UsageGroup{}, nil, false, err
	}
	if !ValidGroupBy(groupBy) {
		return UsageGroup{}, nil, false, fmt.Errorf("bad group_by %q", groupBy)
	}
	totals, err := usageTotals(ctx, db, f)
	if err != nil {
		return totals, nil, false, err
	}
	groups, truncated, err := usageGroups(ctx, db, f, groupBy)
	if err != nil {
		return totals, groups, truncated, err
	}
	return totals, groups, truncated, nil
}

// usageTotals is SummarizeUsage's ungrouped aggregate: one pass over the
// filtered set, no bucket list. Split out of SummarizeUsage (not copied) so a
// caller that only wants buckets — store.FedUserSpend, which every fairness
// page polls on a timer — never pays for an aggregate it throws away.
func usageTotals(ctx context.Context, db *sql.DB, f *UsageFilter) (UsageGroup, error) {
	// Checked here as well as in SummarizeUsage: a direct caller must not be
	// able to skip the scope guard and aggregate the whole ledger.
	if err := f.scopedErr(); err != nil {
		return UsageGroup{}, err
	}
	where, args := f.where()
	totals := UsageGroup{}
	err := db.QueryRowContext(ctx, `SELECT `+usageAggs+`
		FROM usage_log u`+where, args...).
		Scan(&totals.Requests, &totals.Prompt, &totals.Completion, &totals.Cached, &totals.CacheWrite,
			&totals.Images, &totals.CostImages, &totals.CostMicro)
	if err != nil {
		return totals, err
	}
	return totals, nil
}

// usageGroups is SummarizeUsage's bucketed aggregate: the group_by expression,
// the cap and the honest `truncated` flag. It repeats the precondition checks
// so a direct caller cannot bypass them, and returns the same values
// SummarizeUsage does for them.
func usageGroups(ctx context.Context, db *sql.DB, f *UsageFilter, groupBy string) ([]UsageGroup, bool, error) {
	if err := f.scopedErr(); err != nil {
		return nil, false, err
	}
	// group_by=user is not a SQL expression — its labels come from Go (#150) —
	// so it is routed here rather than rejected by the guard below. Every
	// caller of the bucketed aggregate (SummarizeUsage, and store.FedUserSpend
	// through it) therefore sees exactly the dimensions ValidGroupBy admits.
	if groupBy == groupByUser {
		return summarizeByUser(ctx, db, f)
	}
	dim, ok := groupDimFor(groupBy, f.AllUsers)
	if !ok {
		return nil, false, fmt.Errorf("bad group_by %q", groupBy)
	}
	expr, joins := dim.expr, dim.joins
	where, args := f.where()

	// Day buckets split at the viewer's local midnight when an offset is
	// set: shift each ts by the offset before taking the date, with the
	// modifier as a bound parameter (never interpolated into the SQL). The
	// SELECT-expr arg is prepended before the where() args to match the
	// placeholder order.
	exprArgs := []any{}
	if groupBy == "day" && f.TZOffset != 0 {
		// #136: strftime returns NULL for a ts it cannot interpret (a
		// malformed row — the shape busyBuckets explicitly tolerates), and a
		// NULL bucket key scanned into a string fails the ENTIRE grouped
		// query ("converting NULL to string"), 500ing the Usage page for
		// every viewer whose browser sends a tz offset. COALESCE to the raw
		// date prefix: the same text the offset-less path yields, never NULL.
		expr = `COALESCE(strftime('%Y-%m-%d', u.ts, ?), substr(u.ts,1,10))`
		exprArgs = append(exprArgs, fmt.Sprintf("%+d minutes", f.TZOffset))
	}

	rows, err := db.QueryContext(ctx, `SELECT `+expr+` AS gk, `+usageAggs+`
		FROM usage_log u`+joins+where+
		` GROUP BY gk ORDER BY gk LIMIT ?`, append(append(exprArgs, args...), usageGroupCap+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	groups := []UsageGroup{}
	truncated := false
	for rows.Next() {
		if len(groups) == usageGroupCap {
			// The probe row exists: at least one more bucket sits beyond
			// the cap. Stop materializing, say so honestly.
			truncated = true
			break
		}
		var g UsageGroup
		if err := rows.Scan(&g.Key, &g.Requests, &g.Prompt, &g.Completion, &g.Cached, &g.CacheWrite,
			&g.Images, &g.CostImages, &g.CostMicro); err != nil {
			return groups, truncated, err
		}
		g.Label = g.Key
		groups = append(groups, g)
	}
	return groups, truncated, rows.Err()
}

// summarizeByUser is the group_by=user dimension (#150). It groups by the raw
// user_id and labels in Go, because a usage row's user is not always a users
// row: the spoke's federation identity (0) and every negative ledger band
// (-1, one per hub connection, one per peering partner) have no row to join,
// and the old `COALESCE(us.username,'(deleted user)')` called all of them a
// deletion. The names come from UserLabeler — the same helpers and the same
// fallbacks the fairness ledger folds with — so the Usage page and the
// Federation page cannot disagree about who did it.
//
// Buckets are keyed by the resolved label: several deleted accounts (or two
// links sharing a partner name) fold into one row exactly as the old
// name-keyed GROUP BY did, and "(deleted user)" survives as the marker for a
// user_id ≥ 1 whose row is gone. Ordering matches the other dimensions
// (sorted by bucket key).
//
// The cap bounds DISTINCT IDS, not the label buckets this loop materializes:
// a fold that straddles the cut is only partly materialized (say "(deleted
// user)" covering the first three of ten deleted accounts) where the generic
// path would have dropped whole label buckets. That is the honest trade for
// bounding the fold's memory: totals stay exact either way and `truncated`
// says the list is short (docs/api-contract.md, group_by=user).
func summarizeByUser(ctx context.Context, db *sql.DB, f *UsageFilter) ([]UsageGroup, bool, error) {
	// Re-checked here, not only in SummarizeUsage: a direct caller must not be
	// able to bypass the scope guard (the same reason the fairness split
	// helpers repeat their preconditions).
	if err := f.scopedErr(); err != nil {
		return nil, false, err
	}
	where, args := f.where()
	// GROUP BY the id only: users.id is the primary key, so the LEFT JOIN
	// gives every row of one id the same username (or none), and the bare
	// column is constant inside the group. COALESCE keeps the key non-NULL —
	// a NULL bucket key scanned into a string fails the whole query (#136).
	// Warmed BEFORE the cursor opens — this loop labels while the cursor is
	// open, and a lazy name load would query the same *sql.DB (NewCursorLabeler).
	labels := NewCursorLabeler(ctx, db)
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(u.user_id,0) AS uid, COALESCE(us.username,''), `+usageAggs+`
		FROM usage_log u
		LEFT JOIN users us ON us.id = u.user_id`+where+`
		GROUP BY uid ORDER BY 2, 1 LIMIT ?`, append(args, usageGroupCap+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	byLabel := map[string]*UsageGroup{}
	order := []string{}
	truncated := false
	seen := 0
	for rows.Next() {
		seen++
		if seen > usageGroupCap {
			// The probe row exists: more distinct user ids than the cap.
			// Honest bound on memory — on the ID key, so the last label
			// bucket before the cut may hold only part of its ids (see the
			// function comment); totals stay exact either way.
			truncated = true
			break
		}
		var uid int64
		var username string
		var g UsageGroup
		if err := rows.Scan(&uid, &username, &g.Requests, &g.Prompt, &g.Completion,
			&g.Cached, &g.CacheWrite, &g.Images, &g.CostImages, &g.CostMicro); err != nil {
			return nil, truncated, err
		}
		key := labels.Label(uid, username)
		e, ok := byLabel[key]
		if !ok {
			e = &UsageGroup{Key: key, Label: key}
			byLabel[key] = e
			order = append(order, key)
		}
		addUsageCounts(e, &g)
	}
	if err := rows.Err(); err != nil {
		return nil, truncated, err
	}
	out := make([]UsageGroup, 0, len(order))
	for _, k := range order {
		out = append(out, *byLabel[k])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, truncated, nil
}

// addUsageCounts folds one scanned bucket into a label-keyed one: the by-user
// dimension can map several ids onto one label, so buckets must sum instead of
// overwrite.
func addUsageCounts(dst, src *UsageGroup) {
	dst.Requests += src.Requests
	dst.Prompt += src.Prompt
	dst.Completion += src.Completion
	dst.Cached += src.Cached
	dst.CacheWrite += src.CacheWrite
	dst.Images += src.Images
	dst.CostImages += src.CostImages
	dst.CostMicro += src.CostMicro
}

// LiveBucket is one minute of the live dashboard window. Cost is
// deliberately absent: the dashboard answers "is the server busy", not
// "who spent what" (owner decision — per-user cost lives on the Usage page).
type LiveBucket struct {
	Minute     string `json:"minute"`
	Requests   int64  `json:"requests"`
	Prompt     int64  `json:"prompt_tokens"`
	Completion int64  `json:"completion_tokens"`
	Cached     int64  `json:"cached_tokens"`
	CacheWrite int64  `json:"cache_write_tokens"`
}

// LiveBuckets aggregates the last `minutes` minutes into one bucket per
// minute, zero-filled so the series is continuous (the chart never has to
// guess gaps). `now` anchors the window; rows are bucketed by the minute
// prefix of their UTC RFC3339 ts.
func LiveBuckets(ctx context.Context, db *sql.DB, f *UsageFilter, now time.Time, minutes int) ([]LiveBucket, error) {
	if err := f.scopedErr(); err != nil {
		return nil, err
	}
	start := now.UTC().Truncate(time.Minute).Add(time.Duration(-minutes+1) * time.Minute)
	// Local copy: stamping Since on the caller's filter would leak this
	// query's window into a filter the caller reuses for other queries.
	f2 := *f
	f2.Since = start.Format(time.RFC3339)
	where, args := f2.where()

	rows, err := db.QueryContext(ctx, `SELECT substr(u.ts,1,16) AS minute, COUNT(*),
			COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(completion_tokens),0),
			COALESCE(SUM(cached_tokens),0), COALESCE(SUM(cache_write_tokens),0)
		FROM usage_log u`+where+` GROUP BY minute ORDER BY minute`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byMinute := map[string]LiveBucket{}
	for rows.Next() {
		var b LiveBucket
		if err := rows.Scan(&b.Minute, &b.Requests, &b.Prompt, &b.Completion,
			&b.Cached, &b.CacheWrite); err != nil {
			return nil, err
		}
		byMinute[b.Minute] = b
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]LiveBucket, 0, minutes)
	for i := 0; i < minutes; i++ {
		label := start.Add(time.Duration(i) * time.Minute).Format("2006-01-02T15:04")
		if b, ok := byMinute[label]; ok {
			out = append(out, b)
		} else {
			out = append(out, LiveBucket{Minute: label})
		}
	}
	return out, nil
}

// ModelBusy is one model's per-minute busy time over the live window.
type ModelBusy struct {
	Model  string  `json:"model"`
	Values []int64 `json:"values"` // busy ms per minute, aligned with LiveBuckets
}

// BusyByModel distributes each request's wall-clock duration
// [ts − latency_ms, ts] across the minute series (clipped at both window
// ends) and aggregates busy milliseconds per model. A row can only overlap
// the window if it completed inside it, so the Since bound is sufficient.
// Values align with the same window as LiveBuckets.
func BusyByModel(ctx context.Context, db *sql.DB, f *UsageFilter, now time.Time, minutes int) ([]ModelBusy, error) {
	byModel, _, err := busyBuckets(ctx, db, f, now, minutes)
	if err != nil {
		return nil, err
	}
	return modelBusySeries(byModel), nil
}

// modelBusySeries turns the name-keyed buckets into the sorted []ModelBusy
// view (zero-busy models dropped, aligned by name).
func modelBusySeries(byModel map[string][]int64) []ModelBusy {
	out := []ModelBusy{}
	for model, vals := range byModel {
		var total int64
		for _, v := range vals {
			total += v
		}
		if total == 0 {
			continue
		}
		out = append(out, ModelBusy{Model: model, Values: vals})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
	return out
}

// BusyWindows computes BOTH busy views of the window in ONE pass over
// usage_log: the name-keyed []ModelBusy (dashboard live view) and the
// row-keyed per-minute map (the per-row verdict, #40). A caller that needs
// both MUST use this instead of calling BusyByModel and BusyByModelRows
// back-to-back — each of those runs the full window query, and the
// utilization poll (every few seconds, the most expensive aggregate on the
// hot path) was paying the scan twice (#40 ocr round). No production caller
// needs both today (the utilization poll reads only the row view via
// BusyByModelRows, ocr round); this stays as the both-views contract and
// the store-level test surface for the pair.
func BusyWindows(ctx context.Context, db *sql.DB, f *UsageFilter, now time.Time, minutes int) ([]ModelBusy, map[int64][]int64, error) {
	byModel, byRow, err := busyBuckets(ctx, db, f, now, minutes)
	if err != nil {
		return nil, nil, err
	}
	return modelBusySeries(byModel), byRow, nil
}

// BusyByModelRows is the per-serving-row view of the same window: busy ms
// per minute keyed by usage_log.model_id (the physical row that served)
// instead of the folded requested name (#40). The per-row utilization
// verdict must not read a name-keyed bucket: same-name rows would each
// show the combined busy of every row sharing the name — a false busy on
// the idle twin. Rows with no model_id (or a deleted one) are absent: they
// belong to no live row.
func BusyByModelRows(ctx context.Context, db *sql.DB, f *UsageFilter, now time.Time, minutes int) (map[int64][]int64, error) {
	_, byRow, err := busyBuckets(ctx, db, f, now, minutes)
	return byRow, err
}

// busyLegCond is the busy reconstruction's one-window-per-occupation filter
// (#165): skip the credit leg of a federation double entry, whose primary leg
// already contributed the window. Used ONLY by busyBuckets. FedPerf must NOT
// apply it: that reconstruction deliberately reads the served leg alone
// (fed_direction = 'served' AND fed_peer_id > 0) as its one row per request,
// so the filter would empty its dataset instead of fixing a double count.
const busyLegCond = "u.fed_credit = 0"

// busyBuckets runs the one window query and folds each row's busy span
// into minute series twice: keyed by the folded requested name (the
// dashboard/pool view) and keyed by the serving model row id (the per-row
// verdict). Shared so both views come from one pass over usage_log.
//
// One busy window per physical occupation (#165): the query skips rows stamped
// fed_credit — the credit leg of a federation double entry, which the hub
// writes as a literal copy of the primary event (same ts, model_id and
// latency_ms), so summing both legs counted one remote stream twice and a hub
// read exactly 2× what the serving spoke read. The filter is the stamp, NOT a
// fed_direction term: a box that only routes, or a spoke that served the
// request itself, holds ONLY a served row for that traffic, and dropping every
// served row would lose a real busy window in the other direction. See
// migration 0043 for which writers stamp and which must not.
func busyBuckets(ctx context.Context, db *sql.DB, f *UsageFilter, now time.Time, minutes int) (map[string][]int64, map[int64][]int64, error) {
	if err := f.scopedErr(); err != nil {
		return nil, nil, err
	}
	start := now.UTC().Truncate(time.Minute).Add(time.Duration(-minutes+1) * time.Minute)
	// Local copy (see LiveBuckets): the caller's filter keeps its fields.
	f2 := *f
	f2.Since = start.Format(time.RFC3339)
	where, args := f2.where()
	// Appended here rather than in UsageFilter.where(): that predicate is
	// shared by every usage aggregate (cost, tokens, request counts), and a
	// credit leg is real spend — only the busy reconstruction must not see it
	// twice. where() may answer "" (an unscoped filter), so the join is built
	// here rather than assumed.
	if where == "" {
		where = " WHERE " + busyLegCond
	} else {
		where += " AND " + busyLegCond
	}

	// The join set is the shared joinModels constant, not a second copy: this
	// query and the model bucket encode the SAME non-obvious rule (identity
	// first, then models on COALESCE(mi.model_id, u.model_id)) that migration
	// 0045 documents as the single re-attribution path. Two copies could drift
	// and the dashboard would fold rows under one model name while the per-row
	// verdict attributed them to another. groupDims["model"] already pins the
	// constant with a test; this is the other consumer of it.
	rows, err := db.QueryContext(ctx, `SELECT u.ts, u.latency_ms, `+modelFoldExpr+`, u.model_id
		FROM usage_log u`+joinModels+where, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	byModel := map[string][]int64{}
	byRow := map[int64][]int64{}
	for rows.Next() {
		var tsStr, model string
		var modelID sql.NullInt64
		var latency int64
		if err := rows.Scan(&tsStr, &latency, &model, &modelID); err != nil {
			return nil, nil, err
		}
		if latency <= 0 {
			continue
		}
		end, perr := time.Parse(time.RFC3339, tsStr)
		if perr != nil {
			continue // malformed row: nothing sensible to place
		}
		end = end.UTC()
		begin := end.Add(-time.Duration(latency) * time.Millisecond)
		// Minute indices the request overlaps, clipped to the window.
		i0 := int(begin.Sub(start) / time.Minute)
		if i0 < 0 {
			i0 = 0
		}
		i1 := int(end.Sub(start) / time.Minute)
		if i1 > minutes-1 {
			i1 = minutes - 1
		}
		if i0 > i1 {
			continue
		}
		vals, ok := byModel[model]
		if !ok {
			vals = make([]int64, minutes)
			byModel[model] = vals
		}
		var rowVals []int64
		if modelID.Valid && modelID.Int64 > 0 {
			rowVals, ok = byRow[modelID.Int64]
			if !ok {
				rowVals = make([]int64, minutes)
				byRow[modelID.Int64] = rowVals
			}
		}
		for i := i0; i <= i1; i++ {
			mStart := start.Add(time.Duration(i) * time.Minute)
			mEnd := mStart.Add(time.Minute)
			ovStart, ovEnd := begin, end
			if ovStart.Before(mStart) {
				ovStart = mStart
			}
			if ovEnd.After(mEnd) {
				ovEnd = mEnd
			}
			if d := ovEnd.Sub(ovStart); d > 0 {
				vals[i] += d.Milliseconds()
				if rowVals != nil {
					rowVals[i] += d.Milliseconds()
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return byModel, byRow, nil
}

// UsageRow is one detailed usage record for the detail table.
type UsageRow struct {
	ID int64  `json:"id"`
	TS string `json:"ts"`
	// UserID is the row's raw usage_log.user_id (NULL reads as 0) — the fact
	// Username is derived from, so a view can tell a local account (≥ 1) from
	// a non-user ledger identity (≤ 0) without parsing the label. It is also
	// the seam #151 builds on: the hub-side identity a spoke cannot resolve
	// locally will ride beside it, not inside it.
	UserID int64 `json:"user_id"`
	// Username is the resolved label: a local account's name, the
	// "(deleted user)" marker for a user_id ≥ 1 whose row is gone, or the
	// federation/peering identity the fairness ledger uses (#150). Never
	// empty, so no view has to guess what a blank meant.
	Username string `json:"username"`
	// KeyName is the key's name as recorded on the row (usage_log.key_name,
	// migration 0041): it survives the key row being deleted, so a purged key's
	// rows and a deleted account's rows still name the key that served them
	// (#152, #153). Empty means the row carries no name — see KeyLocal.
	KeyName string `json:"key_name"`
	// KeyLocal reports whether the row ever referenced a LOCAL api key
	// (api_key_id non-zero). With an empty KeyName it separates the two
	// "no key name" cases: true = the name was never recorded and the key row
	// is gone (a genuinely deleted key — a row that predates 0041); false = the
	// row never had a local key — it arrived through the federation and carries
	// the synthetic federation key (api_key_id 0).
	KeyLocal bool `json:"key_local"`
	// FedPeer names the hosting peer of a federation row (nil for plain
	// local traffic): the marker label's "where it came from". Personal
	// routes zero it (peer names are wiring), like ModelUpstream.
	FedPeer   *string `json:"fed_peer"`
	ClientIP  *string `json:"client_ip"`
	SessionID *string `json:"session_id"`
	Endpoint  string  `json:"endpoint"`
	ModelRequ *string `json:"model_requested"`
	// ModelUpstream is the upstream model id the chosen member actually
	// served: for a group it names the member's engine model, telling
	// members apart when their upstream ids differ (the requested name is
	// the group's for every member).
	ModelUpstream *string `json:"model_upstream"`
	Prompt        int64   `json:"prompt_tokens"`
	Completion    int64   `json:"completion_tokens"`
	Cached        int64   `json:"cached_tokens"`
	CacheWrite    int64   `json:"cache_write_tokens"`
	// Images (#118): image count on an image-generation row (0 on token
	// rows) — the count the image cost line was billed at.
	Images    int64   `json:"images"`
	CostMicro int64   `json:"cost_micro"`
	Streamed  bool    `json:"streamed"`
	Estimated bool    `json:"usage_estimated"`
	Status    int     `json:"status_code"`
	LatencyMS int64   `json:"latency_ms"`
	Error     *string `json:"error"`
}

// usageRowSelect is the shared per-request row SELECT: the detail table and
// the History view/export read exactly these columns. Callers append their
// own WHERE / ORDER BY / LIMIT clauses (the joins are named so where()
// conditions resolve). The raw user_id rides next to the joined username:
// scanUsageRow turns the pair into one label (UserLabeler, #150).
//
// The key name is the row's own snapshot (usage_log.key_name, 0041) — there is
// no join on api_keys here, so a purged key's rows and a deleted account's rows
// still name the key they were metered under (#152, #153). An empty name plus
// key_local is what separates "(deleted key)" from the federation marker; see
// UsageRow.KeyName.
//
// A synthetic row (api_key_id 0/NULL) reports no name whatever its column holds,
// mirroring the by-key bucket (keyGroupExprAdmin): the row list and the rollup
// must never disagree about whether a row is federation traffic or a named key.
const usageRowSelect = `SELECT u.id, u.ts, COALESCE(u.user_id,0), COALESCE(us.username,''),
		CASE WHEN u.api_key_id IS NULL OR u.api_key_id = 0 THEN ''
			ELSE COALESCE(u.key_name,'') END,
		(u.api_key_id IS NOT NULL AND u.api_key_id != 0), p.name,
		u.client_ip, u.session_id, u.endpoint, u.model_requested, u.model_upstream,
		u.prompt_tokens, u.completion_tokens, u.cached_tokens, u.cache_write_tokens,
		u.images,
		u.cost_total, u.streamed, u.usage_estimated, u.status_code, u.latency_ms, u.error
	FROM usage_log u
	LEFT JOIN users us ON us.id = u.user_id
	LEFT JOIN peers p ON p.id = u.fed_peer_id`

// scanUsageRow reads one usageRowSelect row into r, resolving the user label
// through labels (one labeler per query — see UserLabeler).
func scanUsageRow(rows *sql.Rows, r *UsageRow, labels *UserLabeler) error {
	var streamed, est, keyLocal int
	var username string
	if err := rows.Scan(&r.ID, &r.TS, &r.UserID, &username, &r.KeyName, &keyLocal, &r.FedPeer, &r.ClientIP, &r.SessionID, &r.Endpoint,
		&r.ModelRequ, &r.ModelUpstream, &r.Prompt, &r.Completion, &r.Cached, &r.CacheWrite,
		&r.Images, &r.CostMicro, &streamed, &est, &r.Status, &r.LatencyMS, &r.Error); err != nil {
		return err
	}
	r.Username = labels.Label(r.UserID, username)
	r.Streamed = streamed != 0
	r.Estimated = est != 0
	r.KeyLocal = keyLocal != 0
	return nil
}

// UsageDetail returns one page of per-request rows, newest first.
func UsageDetail(ctx context.Context, db *sql.DB, f *UsageFilter, page, pageSize int) (int64, []UsageRow, error) {
	if err := f.scopedErr(); err != nil {
		return 0, nil, err
	}
	where, args := f.where()
	var total int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_log u`+where, args...).Scan(&total); err != nil {
		return 0, nil, err
	}
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 500 {
		pageSize = 50
	}
	// Warmed before the cursor opens: scanUsageRow labels inside the loop
	// below, and a lazy name load would query the same *sql.DB while this
	// cursor holds a connection (NewCursorLabeler).
	labels := NewCursorLabeler(ctx, db)
	rows, err := db.QueryContext(ctx, usageRowSelect+where+
		` ORDER BY u.id DESC LIMIT ? OFFSET ?`, append(args, pageSize, (page-1)*pageSize)...)
	if err != nil {
		return total, nil, err
	}
	defer rows.Close()
	out := []UsageRow{}
	for rows.Next() {
		var r UsageRow
		if err := scanUsageRow(rows, &r, labels); err != nil {
			return total, out, err
		}
		out = append(out, r)
	}
	return total, out, rows.Err()
}

// Request-history paging bounds (ticket #27): the History page default, the
// explicit cap one page may ask for, and the hard row cap on the CSV export
// (owner decision: 50 000 rows, honest note when it truncates).
const (
	RequestsDefaultPageSize = 100
	RequestsMaxPageSize     = 500
	RequestsExportCap       = 50_000
)

// CountUsageRequests reports how many per-request rows match f — the
// History total and the export's truncation source of truth. ctx cancels
// the count (the export runs it on the request context: a client that has
// already hung up must not keep the pool busy).
func CountUsageRequests(ctx context.Context, db *sql.DB, f *UsageFilter) (int64, error) {
	if err := f.scopedErr(); err != nil {
		return 0, err
	}
	where, args := f.where()
	var total int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_log u`+where, args...).Scan(&total); err != nil {
		return 0, err
	}
	return total, nil
}

// UsageRequests returns one page of per-request rows for the History view,
// newest first, plus the total matching count. Paging: page < 1 reads as 1;
// pageSize defaults to RequestsDefaultPageSize and is clamped to
// RequestsMaxPageSize. User scoping is the filter's job (see UsageFilter) —
// the API sets it, the store never guesses.
func UsageRequests(ctx context.Context, db *sql.DB, f *UsageFilter, page, pageSize int) (int64, []UsageRow, error) {
	total, err := CountUsageRequests(ctx, db, f)
	if err != nil {
		return 0, nil, err
	}
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = RequestsDefaultPageSize
	}
	if pageSize > RequestsMaxPageSize {
		pageSize = RequestsMaxPageSize
	}
	where, args := f.where()
	// Warmed before the cursor opens — see UsageDetail.
	labels := NewCursorLabeler(ctx, db)
	rows, err := db.QueryContext(ctx, usageRowSelect+where+
		` ORDER BY u.id DESC LIMIT ? OFFSET ?`, append(args, pageSize, (page-1)*pageSize)...)
	if err != nil {
		return total, nil, err
	}
	defer rows.Close()
	out := []UsageRow{}
	for rows.Next() {
		var r UsageRow
		if err := scanUsageRow(rows, &r, labels); err != nil {
			return total, out, err
		}
		out = append(out, r)
	}
	return total, out, rows.Err()
}

// StreamUsageRequests streams every row matching f, newest first, to fn, at
// most limit rows (limit <= 0 = no cap), on ctx. It returns how many rows
// were streamed; the caller compares that against CountUsageRequests to
// know whether the stream truncated. Cancelling ctx aborts the query and
// the row loop: the export runs this on the request context so a client
// that hangs up mid-download releases the pooled connection instead of
// making the relay scan 50 000 rows into a dead socket (pool is 4). fn runs
// while the row cursor is open: it must not query the same DB handle (the
// cursor holds the read snapshot — the export writes straight to the
// response writer). The row labeler is warmed BEFORE the cursor opens for
// exactly this reason: its lazy name load would be a second query on the same
// handle from inside the loop (NewCursorLabeler).
func StreamUsageRequests(ctx context.Context, db *sql.DB, f *UsageFilter, limit int, fn func(*UsageRow) error) (int, error) {
	if err := f.scopedErr(); err != nil {
		return 0, err
	}
	where, args := f.where()
	query := usageRowSelect + where + ` ORDER BY u.id DESC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	// Warmed before the cursor opens — see UsageDetail.
	labels := NewCursorLabeler(ctx, db)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	streamed := 0
	for rows.Next() {
		if ctx.Err() != nil {
			// Client gone: stop pulling rows; the deferred Close frees
			// the connection. (database/sql also kills the cursor on
			// cancel — this makes the abort explicit and immediate.)
			return streamed, ctx.Err()
		}
		var r UsageRow
		if err := scanUsageRow(rows, &r, labels); err != nil {
			return streamed, err
		}
		if err := fn(&r); err != nil {
			return streamed, err
		}
		streamed++
	}
	return streamed, rows.Err()
}

// SessionRecent reports whether a row for the session completed after
// since. Drain mode consults it as the fallback when the in-memory session
// tracker starts empty after a relay restart.
func SessionRecent(ctx context.Context, db *sql.DB, session string, since time.Time) (bool, error) {
	if session == "" {
		return false, nil
	}
	var one int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM usage_log WHERE session_id=? AND ts>? LIMIT 1`,
		session, since.UTC().Format(time.RFC3339)).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// UserLastUsed is one user's most recent completed request.
type UserLastUsed struct {
	User     string `json:"user"`
	LastUsed string `json:"last_used"`
}

// LastUsedByUser returns each user's most recent usage row after since,
// newest first (admin live panel: who used the relay recently). Covered by
// idx_usage_user_ts.
func LastUsedByUser(ctx context.Context, db *sql.DB, since time.Time) ([]UserLastUsed, error) {
	rows, err := db.QueryContext(ctx, `SELECT u.username, MAX(l.ts) FROM usage_log l
		JOIN users u ON u.id = l.user_id
		WHERE l.ts > ? AND l.user_id IS NOT NULL
		GROUP BY l.user_id, u.username ORDER BY MAX(l.ts) DESC`,
		since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserLastUsed{}
	for rows.Next() {
		var u UserLastUsed
		if err := rows.Scan(&u.User, &u.LastUsed); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
