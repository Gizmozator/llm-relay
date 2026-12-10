// Federation metering aggregation (plan 2026-11-22-relay-federation,
// task 4; fairness scope widened per plan 2026-11-25-fairness-ledger).
// The hub's usage_log is the fairness ledger, fed from two sources:
//
//   - Cross-peer flows: every one wrote a 'consumed' row (whose account
//     spent) and a 'served' row (whose capacity went out); a consumed row
//     with fed_peer_id NULL was served by THIS relay's hardware, so the
//     serving backend's owner is credited with the serving (hub-owner
//     pass, ticket #12).
//   - Hub-local cross-user traffic: a plain row (empty fed_direction) whose
//     backend has an owner other than the consuming user — that owner's
//     hardware served that user, so owner.served and consumer.consumed
//     both grow, exactly like a cross-peer flow. This is what makes
//     "my hosted models being used by other accounts" visible in the
//     ledger no matter which transport the traffic took (local-direct or
//     via a connected server). Self-use, ownerless backends and
//     anonymous rows stay out: there is nothing to attribute between
//     accounts.
//
// Uniform convention: fed_peer_id ALWAYS names the hosting peer — the
// peer whose hardware served — and is NULL when hub hardware served or
// the row sits on a spoke with no local peer row; consumed rows identify
// the consumer by user_id. Spokes keep two local views instead: what this
// box served to whom (fed_user, hub-stamped), and what local users spent
// on federated (synthetic-backend) models — that slice is identified by
// the backend scheme, not by fed columns (spoke-local consumption rows
// are deliberately unstamped). FedLocalOnlyUsers names the accounts the
// ledger cannot show at all (usage present, nothing attributable), so the
// UI can explain the gap instead of showing a blank (ticket #13);
// FedLedger keeps that list consistent with the ledger it ships beside it.
//
// All queries take a `since` UTC RFC3339 lower bound and an optional
// exclusive `until` upper bound ("" = open-ended; the calendar-month
// presets set one) — same convention as UsageFilter.Since: ts is stored
// as UTC RFC3339 text, so lexicographic >= / < are exact.
//
// Every read here takes a caller ctx and runs its queries with it (#187),
// the same contract usage.go's reads carry: a hung-up client must release
// the pooled connection (the pool is 4, internal/db/db.go) instead of
// holding it through a 25–550 ms aggregate nobody waits for any more.
// Cancellation surfaces as an ordinary error — `context.Canceled` from the
// query — and a caller must read it as "the reader went away", never as
// lost data: a read that stopped early changes nothing in the ledger.
package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strconv"
)

// FedCounts is one aggregated bucket of token/cost totals.
type FedCounts struct {
	Requests   int64 `json:"requests"`
	Prompt     int64 `json:"prompt_tokens"`
	Completion int64 `json:"completion_tokens"`
	Cached     int64 `json:"cached_tokens"`
	CacheWrite int64 `json:"cache_write_tokens"`
	CostMicro  int64 `json:"cost_micro"`
}

const fedCountAggs = `COUNT(*), COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(completion_tokens),0),
		COALESCE(SUM(cached_tokens),0), COALESCE(SUM(cache_write_tokens),0), COALESCE(SUM(cost_total),0)`

// FedVirtualUser is the ledger identity of "the other side" — the remote
// cluster as seen from this box (plan 2026-11-25-spoke-fairness). It is a
// display identity, never a users row: no login, no key, no id collision
// (negative sentinel). Its entries make the ledger balance: every
// consumed has a served, and on a spoke the Federation row is the exact
// mirror of the spoke-owner account on the hub (what the hub served to
// this box's users == what this box's owner account is charged as
// consumed there, and vice versa — same traffic, recorded on both sides).
const (
	FedVirtualUser   = "Federation"
	FedVirtualUserID = int64(-1)
)

// FedConnVirtualID is the ledger identity of ONE federation — the remote side
// as seen through one hub connection (ticket #24: a spoke dials N hubs, and
// "the Federation" as one bucket hides which hub a debt belongs to). The id is
// negative and never collides with a users.id (AUTOINCREMENT, ≥1) or with
// FedVirtualUserID (-1): connID ≥ 1 maps to ≤ -2. Rows that predate the
// fed_conn_id column keep the plain FedVirtualUserID bucket.
func FedConnVirtualID(connID int64) int64 { return -1 - connID }

// fedConnLabelPrefix is the fixed half of FedConnVirtualUser. A constant (not
// an inline literal) so ReservedUserLabel can reserve the whole family.
const fedConnLabelPrefix = FedVirtualUser + " - "

// FedConnVirtualUser is that account's display label: "Federation - <hub>",
// where <hub> is the hub's reported federation name, else the admin's label,
// else the slug (HubConnectionNames's precedence).
func FedConnVirtualUser(name string) string { return fedConnLabelPrefix + name }

// FedConnVirtualConnID is the inverse of FedConnVirtualID: the hub-connection
// id a per-connection ledger identity was built from (the band a labeler has
// already recognised with the FedConnVirtualID shape).
func FedConnVirtualConnID(id int64) int64 { return -1 - id }

// connLabel is the <hub> half of FedConnVirtualUser for one connection: its
// display name from HubConnectionNames, with an id-shaped fallback when the
// connection is gone (a deleted hub connection's historical rows keep naming
// the bucket they were folded into). ONE fallback so the ledger and the Usage
// labels cannot drift (#150): no SQL copy of this string exists anywhere —
// every pass that names a federation or peering account does it in Go through
// these two helpers (the stamped fairness pass used to rebuild "Peer: <x>" in
// SQL and drifted; TestFedUserTotalsPeerLabelMatchesUsage pins it).
func connLabel(names map[int64]string, connID int64) string {
	if n := names[connID]; n != "" {
		return n
	}
	return "hub " + strconv.FormatInt(connID, 10)
}

// linkLabel is the <partner> half of PeerLinkVirtualUser for one peering
// link, with the same id-shaped fallback as connLabel — including for a link
// row that exists but carries no name at all (name is NOT NULL but may be
// empty, and an empty label would render as the bare "Peer: " prefix).
func linkLabel(names map[int64]string, linkID int64) string {
	if n := names[linkID]; n != "" {
		return n
	}
	return "link " + strconv.FormatInt(linkID, 10)
}

// untilBound appends the exclusive upper bound of a bounded window to a
// WHERE clause. "" leaves it open (the rolling "last N days" shape); the
// calendar-month presets pass the first instant of the next month.
func untilBound(col, until string) (string, []any) {
	if until == "" {
		return "", nil
	}
	return ` AND ` + col + ` < ?`, []any{until}
}

// servedOwnerU (#173) is the ledger's ONE expression for "whose capacity served
// this row" on the passes that derive the credit from the serving backend:
//
//	JOIN models m → JOIN backends b → b.owner_user_id
//
// is the pre-#173 read, and it is still the PREFERRED one — the join wins
// whenever the rows exist, so a re-materialized model (#169) or a backend whose
// owner was set after the fact attributes exactly as before. The write-time
// stamp (migration 0046) is the fallback for the rows the join cannot resolve:
// usage_log.model_id has no foreign key, so a hard-deleted model row drops the
// row out of the pass entirely while pass 1 — which reads usage_log alone —
// keeps charging its consumed half. One leg of the double entry surviving is
// what drove an account's Net negative for traffic that credited nobody.
//
// The stamp is NULL for exactly the rows the passes must not credit: an
// unowned backend (#47) and a SYNTHETIC peer:///hub:// one (#136), so the
// fallback can never invent a local credit for remote capacity.
const servedOwnerU = `COALESCE(b.owner_user_id, u.served_owner_user_id)`

// servedOwnerPass1 is pass 1's mirror of servedOwnerU — the SAME precedence
// (the live join names the owner when it can, the #173 stamp only when it
// cannot), written as a scalar subquery because pass 1 reads usage_log alone
// by design and must not gain a join that would fan its rows out. The
// subquery yields NULL for both shapes the join cannot name: no model row, and
// a model row on a backend with no owner — exactly the two cases COALESCE
// falls back on over a JOIN.
//
// Precedence here is not a nicety: an unconditioned `OR stamp = user_id` is the
// #173 defect wearing a different hat. A backend RE-POINTED at another account
// (SetBackendOwner) makes the join name Y while the stamp still says X, so the
// loose form dropped X's consumed half while the hub-owner pass — which reads
// COALESCE(b.owner_user_id, stamp) = Y — still credited Y: one leg of the
// double entry again, and the table stopped balancing. Pinned by
// TestFedUserTotalsRepointedBackendStillBalances.
const servedOwnerPass1 = `COALESCE((SELECT b.owner_user_id FROM models m
			JOIN backends b ON b.id = m.backend_id WHERE m.id = u.model_id),
			u.served_owner_user_id)`

// selfUsePeer (#174) is the hub-side mirror of #151's spoke rule: a stamped row
// whose HOSTING PEER belongs to the same account the row is attributed to is
// self-use — the account consumed capacity its own spoke provided.
//
// Why it was not covered before: the hub's self-use guard is gated on
// `fed_peer_id IS NULL` (hub hardware served), because the hub's own
// self-use shape is a backend the consumer owns. A row naming a peer was never
// examined, so an account that hosts a spoke and also uses it through the hub
// was charged consumed for its own hardware — and the hub's mirror credited the
// SAME account as that peer's owner. Net cancelled (the pair is equal), but
// both gross columns moved for self-supplied traffic, and the row can never
// reach the OWN column (the hub's OWN wants a plain row on a non-synthetic
// backend, #136), so the panel showed a debt where there is none.
//
// TWO shapes, one per leg, because the pair names the consumer differently:
//
//   - the `consumed` row carries the consumer in `user_id` (the uniform
//     convention), so the test is simply "the hosting peer's owner is that
//     account";
//   - the mirror's `user_id` is the peer's OWNER (that is what a served row
//     credits), so testing it the same way would drop EVERY mirror on the box —
//     including the legitimate credits for other accounts' spending. The
//     consumer of a mirror lives in `fed_user`, the hub-stamped consumer NAME,
//     and the test is "that name is this same account's username". The joined
//     alias is `own`, never `us`: pass 1's outer query already binds `us` to
//     `u.user_id`, and a shadowed alias here would read as "the row's own
//     account" — which is always true, and would drop every mirror again.
//
// The name match is safe about PROVENANCE in a way #151's cannot be: both sides
// are HUB-side identities written by `fedMirrorRow` from local `users` rows
// (the consumer's own name, or the origin peer owner's name), never a name that
// crossed a federation boundary. It is NOT safe about STABILITY: `fed_user` is a
// frozen snapshot (#141's rule for these columns) while `users.username` moves,
// and the consumed leg matches by id, so a rename would split the pair — the
// consumed half still dropped, the mirror counted, and the ledger's nets sum
// positive. `PATCH /api/me` renames are self-service (#134), so that is not a
// remote scenario: the term therefore matches the account's NAME TRAIL —
// `username` OR `previous_username` (migration 0039: the ORIGINAL name, stamped
// once and never rewritten). That covers every row written under the original or
// the current name, which is every row a single rename can leave behind.
//
// The ORIGINAL-name arm needs a guard the current-name arm does not:
// `previous_username` is NOT unique (migration 0039 says so out loud — "al
// renames away and a fresh account later takes al"), while `users.username` is.
// And `p.owner_user_id = u.user_id` is true of EVERY mirror, so this name
// comparison is the ONLY thing separating "this mirror credits my own spending"
// from "this mirror credits a stranger's". A stranger who currently holds the
// peer owner's original name would therefore have the host's credit dropped as
// self-use while the stranger's own consumed leg stays: one leg alone, and Net
// goes NEGATIVE — the half FedRedCheck gates on, so an innocent account could be
// throttled for traffic that genuinely bought someone else's capacity. The trail
// arm is therefore trusted only while NO LIVE ACCOUNT holds that name
// (`NOT EXISTS` on `users.username`, which is UNIQUE-indexed: an index seek).
// Dropping the credit is never the safe guess; keeping an unprovable pair is.
//
// Named residual: a row written under an INTERMEDIATE name (renamed twice, the
// row stamped between the two renames) matches neither, so the mirror is counted
// while its consumed half stays dropped. The direction is a credit without a
// debt — the account's Net goes positive, nobody is debited, and the red limit
// only ever fires on a negative Net — so this is accepted rather than chased
// with a usage_log self-join on a table with no index to pair on. Pinned by
// TestFedUserTotalsOwnSpokePairSurvivesRename and …OwnSpokeIntermediateNameResidual.
//
// A mirror with an empty `fed_user` keeps today's behaviour: both legs count,
// Net still cancels.
//
// EXISTS is boolean, so neither term can go NULL the way the comparison in
// selfUse can, and a `fed_peer_id` pointing at a deleted peer matches nothing —
// an unprovable peer is not proof of self-use.
//
// Reachability dependency (same class as the one `FedLocalOnlyUsers` documents):
// the two terms stay equivalent only while every mirror carries its consumer
// name. `fedMirrorRow` always fills `fed_user` — from the hub user's own name,
// or the origin peer owner's name for a relay — and the transit shape that
// leaves `consumer` empty always carries a non-zero `originPeer`, so an
// unstamped mirror does not exist (checked on a live hub: 0 of 10,842 served
// rows). Should that change, the pair splits: the consumed half is still
// provably self-use while the mirror is not, and the served leg would stand
// alone. Fix it by making the SERVED term accept an empty `fed_user`, never by
// loosening the consumed term.
const selfUsePeer = `(
		(u.fed_direction = 'consumed' AND EXISTS (
			SELECT 1 FROM peers p WHERE p.id = u.fed_peer_id
				AND p.owner_user_id = u.user_id))
		OR (u.fed_direction = 'served' AND u.fed_user != '' AND EXISTS (
			SELECT 1 FROM peers p JOIN users own ON own.id = p.owner_user_id
			WHERE p.id = u.fed_peer_id AND p.owner_user_id = u.user_id
				AND (own.username = u.fed_user
					OR (COALESCE(own.previous_username,'') = u.fed_user
						AND NOT EXISTS (SELECT 1 FROM users live
							WHERE live.username = u.fed_user
								AND live.id != own.id))))))`

// servedBackendLocalU is the #136 synthetic exclusion rewritten for the #173
// LEFT joins: an unresolvable backend (b is NULL — the model or backend row is
// gone) is NOT proven synthetic, and the only way the pass can still claim the
// row is through a stamp that was itself refused on synthetic backends. So
// "unknown scheme" defers to the stamp instead of dropping the row again.
const servedBackendLocalU = `(b.base_url IS NULL OR NOT (` + syntheticWhereB + `))`

// spokeSelfUseWhereU drops from the spoke's fairness folds a served row whose
// hub-side consumer is the SAME account that owns this spoke's connection
// (#151) — the owner consuming their own hardware through the hub.
//
// Why the spoke needs this: the flow is user → hub → the spoke's own backend.
// The hub charges its own account for it (that box has the consumer's real
// identity), while the spoke sees only a served row with no local user and a
// hub-stamped fed_user. Without the rule the spoke books its owner as a net
// contributor and the per-connection Federation account as a net consumer for
// traffic that was one person serving themselves, so the spoke's fairness
// figures cannot reconcile with the hub's stats for the same traffic. This is
// the spoke-side mirror of the hub's own self-use rule (the selfUse guard in
// pass 1 and pass 3's `u.user_id != b.owner_user_id`): self-use is invisible
// on BOTH sides of the double entry, so neither gross column moves and Net
// stays 0.
//
// The match is by hub-side USERNAME, the only identity allowed to cross a
// federation boundary (ids never do — each box has its own id space). That is
// a deliberate limitation: an owner whose hub account and spoke account are
// named differently is not detected and the row counts exactly as today.
//
// Both EXISTS terms are load-bearing:
//   - the name term never matches a NULL hub_owner_name (an old hub, or a
//     connection that never handshaked since #151), so those rows keep
//     today's behaviour byte for byte;
//   - the owner term pins the row to the shape the hub-owner pass actually
//     credits. Dropping a row from the incoming pass that the hub-owner pass
//     never credited (an UNOWNED serving backend) would move one gross column
//     without its partner and shift the ledger's balance gap — the exact
//     failure mode this rule exists to avoid.
//
// The owner term resolves the serving model through the #169 identity table,
// exactly as the hub-owner pass's FROM clause does (LEFT JOIN model_identity +
// COALESCE(mi.model_id, u.model_id)). Resolving it on the raw u.model_id
// instead would let the two disagree on precisely the rows #169 re-attributes:
// a row whose models row died but whose identity re-linked to a live owned row
// is CREDITED by the owner pass (it resolves through the identity) while the
// raw predicate finds no m_self and calls it unowned — so the exclusion never
// fires and the #151 rule silently stops applying. The LEFT JOIN shape is what
// keeps every pre-#169 NULL model_uid row falling back to u.model_id. (That is
// agreement about RESOLUTION; #195 below is the shape where nothing is left to
// resolve, and resolution cannot save it.)
//
// #173 widens the same term to the write-time stamp — the backend lookup stays
// a LEFT join in MEANING (`COALESCE(b_self.owner_user_id, u.served_owner_user_id)`)
// — because the owner pass now credits through it: a row whose model row was
// hard-deleted is CREDITED from the stamp, so calling it "unowned" here would
// drop the incoming half alone and move one gross column without its partner —
// the failure mode this rule exists to avoid, arriving from the other side.
//
// #195: the pass asks for a VALUE, this term asked for a ROW, and one shape
// separates them. A served row whose `models` row was hard-deleted and whose
// identity re-linked to nothing has no `m_self` row to find, so EXISTS is false
// however strong the stamp is — while the owner pass credits exactly that row,
// because `COALESCE(b.owner_user_id, stamp) IS NOT NULL` is true on zero joined
// rows. The pair moved apart and #151 silently stopped applying: the spoke booked
// its owner as a net contributor and the connection account as a net consumer for
// traffic that was one person serving themselves. So the term ORs in the stamp:
//
//	stamp IS NOT NULL OR EXISTS (… COALESCE(backend owner, stamp) IS NOT NULL)
//
// which is the owner pass's `servedOwnerU IS NOT NULL` read a second way, not a
// loosening: a stamped row is credited by that pass whether or not any row
// survives to be joined, and an unstamped row is credited only when the join
// reaches an owned backend, which is what the EXISTS still asks for. Together
// the two operands are exactly the set pass 2's OWNER PREDICATE admits — which is
// not the same as all of pass 2: that pass has further conjuncts this term does
// not mirror, and they are the residuals at the end of this block. The stamp is
// sound evidence that SOME owned local backend served the row because every
// writer refuses to write one otherwise — store.ServedOwnerOf returns nil for an
// unowned (#47) or synthetic (#136) backend, the federation metering never stamps
// at all, the #165 mirror clears it, and migration 0046's back-fill repeats the
// same two refusals in SQL. "Synthetic" is not quite ONE definition across that
// pair: Go asks ParseSynthetic, which returns false for a malformed
// `peer://garbage`, while the SQL side asks `base_url LIKE 'peer://%'`, which
// calls that same URL synthetic — and CreateBackend does no scheme validation, so
// a hand-made owned backend at such a URL would be stamped by Go and denied by
// SQL. Pre-existing, and since #201 it cannot make this term fire on a row the
// pass refuses to credit: the locality gate below reads the LIVE backend row
// with the SQL definition, so a stamp written under the Go rule no longer
// drags a synthetic row into the fire-set. The mismatch still decides what the
// stamp fallback credits when the model row is DEAD and no live row can be read
// — a question this term does not arbitrate either way. The stamp is NOT evidence of WHOSE self-use the row is (a re-pointed
// backend makes the live join win, as it must): this term only asks whether the
// pass credits the row at all, and the name term above is what decides whose
// self-use it is. A stamped row consumed by a DIFFERENT hub account therefore
// still books both halves — pinned by
// TestFedUserTotalsSpokeSelfUseDeadModelOtherConsumerCounts.
//
// The stamp test is written FIRST. That is not a truth-table question (both
// operands are non-NULL booleans) and it is not what saves the subquery: on the
// 100k-row / 5 000-model fixture (best-of-5, same box, same binary) the two
// operand orders measure the same — all-stamped 68 ms vs 63 ms, half-stamped 108
// vs 104, none stamped 143 vs 138. The all-stamped row is the discriminator: an
// `OR` that really evaluated strictly left to right would pay the subquery 100
// 000 times and land at the 137 ms the pre-fix query costs, and it lands near
// 65 ms either way. So it is the OR that lets a stamped row skip the lookup, not
// the order it is written in; this order is kept because it is equivalent and no
// slower, not because SQLite is obliged to honour it. Unstamped rows pay about
// what they paid before — 137 → 143 ms on the incoming pass and 121 → 123 ms on
// the hub-owner pass (~4 %) — and they keep the PK seek (#178).
//
// Residuals — pass 2 conjuncts this term does not mirror. The one that used to
// sit here, `servedBackendLocalU`, is #201 and is now mirrored (below); what
// remains is a theoretical approximation rather than a gap:
//
//  1. `fed_peer_id IS NULL` is not mirrored, but no writer ever puts
//     fed_conn_id and fed_peer_id on the same served row (proxy.go sets
//     peerID only on a FedConsumed row; fed/serve.go's served legs set one
//     or the other, never both), so a spoke-relay row cannot reach this term.
//
// #201: the guard's fire-set is now pass 2's WHOLE predicate, not just its
// owner predicate. Pass 2 credits a row only when the serving backend is
// LOCAL as well as owned (`servedBackendLocalU`, #136), and a materialized
// model on a synthetic `peer://` backend can carry an owner — SetBackendOwner
// allows exactly that — so the pre-#201 guard fired on those rows while pass 2
// refused to credit them: the incoming pass dropped the debt with no credit
// standing behind it, under-reporting the spoke's net consumption for traffic
// that genuinely went out. The mirror is a `NOT EXISTS` on the resolved
// backend's OWN row, and where it sits is the design:
//
//   - it gates the ENTIRE owner term, stamp arm included. Gating only the
//     EXISTS arm would leave the stamp able to fire the guard on a live
//     synthetic backend, which is the #201 shape wearing the #173 stamp;
//   - it reads the LIVE backends row through the same identity→model→backend
//     chain the owner term resolves, never the stamp's provenance. That is
//     what makes the guard correct under BOTH definitions of "synthetic" the
//     codebase carries: Go's ParseSynthetic (ServedOwnerOf's write-time rule)
//     and the SQL LIKE pair (syntheticWhereB, migration 0046's back-fill)
//     disagree on a hand-made `peer://garbage` — Go stamps it, SQL denies it.
//     The guard asks the SQL question of the live row, so a stamp written
//     under the Go rule can no longer pull a synthetic row into the fire-set
//     (matrix shape S4 pins it). The write-side disagreement itself is
//     pre-existing and untouched: it still decides what pass 2's stamp
//     fallback credits when the model row is DEAD and no live row can be
//     read — a question the guard no longer has to arbitrate;
//   - the LIKE definition is the one mirrored because the guard exists to
//     predict what pass 2 credits, and pass 2 asks the LIKE question. Mirroring
//     Go's parser instead would rebuild the defect on the malformed-URL shape.
//
// The lookup obeys #178's performance law: scalar subqueries only, no joins,
// every seek on a primary key (the plan pin names `mm` and `bb` alongside
// `m_self`). Cost: candidate rows (served + name-matched + connection-learned)
// pay one extra PK-seek chain per row; rows that fail any earlier conjunct pay
// nothing, and the owner term is still evaluated first so an unowned row skips
// it. Stamped rows now pay the chain too — the #195 skip-the-lookup OR still
// holds for the OWNER term, but the locality gate is correctness, not cost,
// and a stamped row on a live synthetic backend must not fire.
//
// #178: the identity and backend lookups are SCALAR SUBQUERIES (the same idiom
// `servedOwnerPass1` uses), not joins, and that is a performance law rather than
// a style preference. Written as
//
//	FROM models m_self LEFT JOIN model_identity mi_self ON mi_self.uid = u.model_uid
//	LEFT JOIN backends b_self ON b_self.id = m_self.backend_id
//	WHERE m_self.id = COALESCE(mi_self.model_id, u.model_id)
//
// the value being sought is derived from a LEFT-JOINed table, so the planner
// cannot seek `models`' primary key: the plan becomes `SCAN m_self USING
// COVERING INDEX` — a full walk of the catalog ONCE PER OUTER usage row.
// Measured on a scratch hub (100k usage rows in the window, 100k rows scanned
// per query): 0.40 s at 100 models → 19.7 s at 5 000 models, linear in catalog
// size, so a hub that materializes many peer models degrades toward the shape
// that once made `FedLocalOnlyUsers` time out the dashboard while holding a
// pooled connection. The scalar form seeks the PK (`SEARCH m_self USING INTEGER
// PRIMARY KEY`) and measured 0.09 s / 0.12 s for byte-identical answers — 4× at
// 100 models, 164× at 5 000. Pinned by TestSpokeSelfUsePlanSeeksModelsPK.
//
// Do NOT "tidy" this back into joins. The two forms answer identically — a
// scalar subquery yields NULL for exactly the rows a LEFT join leaves the table
// unjoined (no identity row, no backend row), so COALESCE falls back on the
// stamp in the same two cases — and only one of them scales.
//
// Shared by BOTH folds of the pair (the hub-owner pass and the incoming pass)
// so they cannot drift; pinned by TestFedUserTotalsSpokeSelfUsePair.
const spokeSelfUseWhereU = `NOT (u.fed_direction = 'served' AND u.fed_user != ''
		AND EXISTS (SELECT 1 FROM hub_connections hc
			WHERE hc.id = u.fed_conn_id
				AND COALESCE(hc.hub_owner_name,'') != ''
				AND hc.hub_owner_name = u.fed_user)
		AND (u.served_owner_user_id IS NOT NULL
			OR EXISTS (SELECT 1 FROM models m_self
				WHERE m_self.id = COALESCE((SELECT mi_self.model_id FROM model_identity mi_self
						WHERE mi_self.uid = u.model_uid), u.model_id)
					AND COALESCE((SELECT b_self.owner_user_id FROM backends b_self
						WHERE b_self.id = m_self.backend_id), u.served_owner_user_id) IS NOT NULL))
		AND NOT EXISTS (SELECT 1 FROM backends bb
			WHERE bb.id = (SELECT mm.backend_id FROM models mm
				WHERE mm.id = COALESCE((SELECT mi_gate.model_id FROM model_identity mi_gate
						WHERE mi_gate.uid = u.model_uid), u.model_id))
				AND (bb.base_url LIKE 'peer://%' OR bb.base_url LIKE 'hub://%')))`

// addFedCounts folds one aggregated bucket into another. The rollups
// accumulate per key so a key seen in several rows (or re-touched across
// the served/consumed passes) never loses an earlier bucket to
// assignment.
func addFedCounts(dst *FedCounts, c FedCounts) {
	dst.Requests += c.Requests
	dst.Prompt += c.Prompt
	dst.Completion += c.Completion
	dst.Cached += c.Cached
	dst.CacheWrite += c.CacheWrite
	dst.CostMicro += c.CostMicro
}

// FedUserTotal is one user's served/consumed rollup (hub fairness view).
type FedUserTotal struct {
	UserID   int64     `json:"user_id"`
	User     string    `json:"user"`
	Served   FedCounts `json:"served"`
	Consumed FedCounts `json:"consumed"`
}

// FedUserTotals is the served/consumed fairness rollup, role-agnostic:
// it runs on a hub DB and a spoke DB alike (plan 2026-11-25-spoke-fairness).
// Five passes feed the per-user map, each double-entering (a served and a
// consumed fold), so the table balances whenever every serving backend has
// a fairness owner:
//
//   - cross-peer flows (stamped rows; hub-side traffic)
//   - hub/spoke hardware serving credited through the backend owner (#12)
//   - local cross-user traffic (plain rows on an owned backend)
//   - federation consumption (unstamped rows on synthetic backends —
//     the spoke's users on hub-hosted models; the Federation virtual
//     account carries the remote served side)
//   - incoming federation (spoke served rows with no local user — the
//     Federation account is charged consumed)
//
// userID 0 = every user; otherwise only that user's entry is returned
// (the Federation virtual account is box-level and never appears scoped).
// UserID is the aggregation key: deleted users share the '(deleted user)'
// label but stay distinct entries (consumers disambiguate by id).
//
// ctx bounds all five passes (#187): the fairness page polls this and each
// pass is a range scan over the window, so a reader who navigates away
// must release the pooled connection instead of finishing an aggregate for
// a page that no longer exists.
func FedUserTotals(ctx context.Context, db *sql.DB, since, until string, userID int64) ([]FedUserTotal, error) {
	// Rows with no local user (user_id 0/NULL) are the spoke's incoming
	// served rows — box-level traffic handled by the incoming pass below,
	// not a user's. Folding them here would mint a "(deleted user)" entry
	// out of a user id that never existed.
	//
	// SELF-USE is invisible on BOTH sides of the double entry, exactly as
	// the local pass below does: a fed consumed row whose serving backend
	// (fed_peer_id NULL — hub hardware served) is owned by the consuming
	// user is dropped here AND from the hub-owner pass, so it moves neither
	// gross column. Dropping it only from the served side would fold the
	// consumed half alone and drive Net negative — FedRedCheck computes the
	// cutoff from that Net, so the account that owns both the peer and the
	// hub backend could be cut off /v1 purely for serving itself.
	//
	// #173: the guard must recognize self-use through the SAME owner the
	// hub-owner pass now credits with, at the SAME precedence: the live join
	// names the owner when it can, the stamp only when it cannot. A self-use
	// row whose model row was hard-deleted used to be invisible to both sides
	// (the EXISTS found no backend, so the consumed half stayed charged — and
	// the owner pass could not credit it either, so they cancelled by
	// accident). Once the stamp resurrects the served half, an EXISTS-only
	// guard would charge the consumed half of a self-use row whose owner the
	// stamp still names, and the account would be punished for serving itself
	// again.
	//
	// The COALESCE around the comparison is load-bearing, not style:
	// `NULL = u.user_id` is NULL, and `NOT (TRUE AND NULL)` is NULL — a WHERE
	// treats that as false, so an unguarded comparison would silently drop
	// EVERY unstamped row with fed_peer_id NULL (every hub-hardware consumed
	// row) from the ledger.
	//
	// #174 adds the second shape: self-supplied capacity reached through the
	// account's OWN peer (see selfUsePeer). Both shapes drop a pair, so neither
	// gross column moves.
	selfUse := `NOT ((u.fed_peer_id IS NULL AND COALESCE(` + servedOwnerPass1 + ` = u.user_id, 0))
		OR ` + selfUsePeer + `)`
	// Peering virtual accounts (ticket #46): a stamped row whose user_id is
	// negative AND whose fed_link_id names a peering link is the PARTNER
	// ORG consuming this box's capacity. The band is disjoint from every
	// real user (users.id ≥ 1) and from the spoke-side Federation buckets
	// (those rows are unstamped or conn-keyed, never fed_link_id), so the
	// extension cannot pull anything else in. The label names the partner
	// org — real usernames never cross a link, the org IS the principal —
	// and it comes from UserLabeler below, NOT from a SQL rebuild of it:
	// rebuilding "Peer: <partner>" here from the joined link row was a
	// second vocabulary three lines from the one this file claims to be
	// (OCR #150 round), and it drifted for exactly the rows where the link
	// is gone or unnamed.
	where := `u.fed_direction != '' AND u.user_id IS NOT NULL AND (u.user_id > 0 OR u.fed_link_id IS NOT NULL) AND u.ts >= ?
		AND ` + selfUse
	args := []any{since}
	uClause, uArgs := untilBound("u.ts", until)
	where += uClause
	args = append(args, uArgs...)
	if userID != 0 {
		where += ` AND u.user_id = ?`
		args = append(args, userID)
	}
	// Keyed by user_id, never by the display name: several deleted users
	// share the '(deleted user)' label and must not collapse into one
	// entry (their totals would overwrite each other).
	//
	// The label is resolved in Go (#150): the id is the label's only input,
	// so grouping by (user_id, username, direction) gives exactly the
	// buckets the old `GROUP BY user_id, <label expr>, direction` gave —
	// foldFedUser keys by id anyway — and the string is built in ONE place,
	// the same resolver the Usage pages use. A dangling fed_link_id now
	// reads "Peer: link 7" here as it does there, not "Peer: partner".
	byUser := map[int64]*FedUserTotal{}
	// Warmed before the cursor opens: the fold below labels while the cursor
	// is open, and a lazy name load would query the same *sql.DB
	// (NewCursorLabeler).
	labels := NewCursorLabeler(ctx, db)
	rows, err := db.QueryContext(ctx, `SELECT u.user_id, COALESCE(us.username,''), u.fed_direction, `+fedCountAggs+`
		FROM usage_log u
		LEFT JOIN users us ON us.id = u.user_id
		WHERE `+where+`
		GROUP BY u.user_id, us.username, u.fed_direction`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var username, dir string
		var c FedCounts
		if err := rows.Scan(&id, &username, &dir, &c.Requests, &c.Prompt, &c.Completion,
			&c.Cached, &c.CacheWrite, &c.CostMicro); err != nil {
			return nil, err
		}
		foldFedUser(byUser, id, labels.Label(id, username), dir, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Hub-hardware serving credit (ticket #12). A federated row whose
	// fed_peer_id is NULL was served by THIS relay's own hardware — the
	// uniform convention is that fed_peer_id names the hosting peer and is
	// NULL exactly when hub hardware served (a spoke→hub-local serve leaves
	// the consumed row with no peer to credit). When the model that served
	// lives on a backend with an owner, that owner is credited with the
	// serving: the hub mirror of the peer-owner served credit, so hub
	// capacity finally appears in the per-user fairness table.
	//
	// Query-time join first, write-time stamp as the fallback (#173): the join
	// still does all the work while the rows exist, so it leaves the metering
	// path's answer untouched and attributes historical rows the instant an
	// owner is set, with no backfill. Backends without an owner contribute
	// nothing (the COALESCE is NULL for them too — the stamp refuses to
	// invent one), so their ledger is byte-identical to before; peer-hosted
	// rows carry fed_peer_id NOT NULL
	// and are never seen here, so spoke crediting is unchanged. SELF-USE is
	// excluded exactly as the local pass does: a row whose serving backend
	// is owned by the consuming user (same account owns the peer AND the
	// hub backend) is dropped from BOTH sides — pass 1 skips it via the
	// same-shape guard, so neither gross column moves and Net stays 0.
	// Folding only the served half here (or only the consumed half in
	// pass 1) would push the self-hosting account's Net negative and let
	// FedRedCheck punish serving yourself. The guard stays NULL-safe:
	// spoke incoming rows carry no local consumer and must still credit the
	// owner. #136: SYNTHETIC serving backends are excluded exactly as the
	// local pass does — a materialized row wearing an owner (SetBackendOwner
	// allows it) is REMOTE capacity, and crediting the local owner with
	// served for it inflates their Net on capacity the partner provided.
	// #151: spoke self-use is dropped here too (spokeSelfUseWhereU) — the
	// hub-side consumer of this served row IS this connection's own owner, so
	// the credit and the incoming pass's debt vanish together and Net stays 0.
	ownerWhere := `u.fed_direction != '' AND u.fed_peer_id IS NULL AND ` + servedOwnerU + ` IS NOT NULL AND u.ts >= ?
			AND (u.user_id IS NULL OR u.user_id != ` + servedOwnerU + `)
			AND ` + servedBackendLocalU + `
			AND ` + spokeSelfUseWhereU
	ownerArgs := []any{since}
	ouClause, ouArgs := untilBound("u.ts", until)
	ownerWhere += ouClause
	ownerArgs = append(ownerArgs, ouArgs...)
	if userID != 0 {
		ownerWhere += ` AND ` + servedOwnerU + ` = ?`
		ownerArgs = append(ownerArgs, userID)
	}
	own, err := db.QueryContext(ctx, `SELECT `+servedOwnerU+`, COALESCE(us.username,'(deleted user)'), `+fedCountAggs+`
		FROM usage_log u
		LEFT JOIN model_identity mi ON mi.uid = u.model_uid
		LEFT JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
		LEFT JOIN backends b ON b.id = m.backend_id
		LEFT JOIN users us ON us.id = `+servedOwnerU+`
		WHERE `+ownerWhere+`
		GROUP BY `+servedOwnerU+`, us.username`, ownerArgs...)
	if err != nil {
		return nil, err
	}
	defer own.Close()
	for own.Next() {
		var id int64
		var user string
		var c FedCounts
		if err := own.Scan(&id, &user, &c.Requests, &c.Prompt, &c.Completion,
			&c.Cached, &c.CacheWrite, &c.CostMicro); err != nil {
			return nil, err
		}
		foldFedUser(byUser, id, user, "served", c)
	}
	if err := own.Err(); err != nil {
		return nil, err
	}

	// Local cross-user credit (plan 2026-11-25-fairness-ledger): a
	// hub-local row (fed_direction '') whose backend has an owner other
	// than the consuming user is a fairness event — the owner's hardware
	// served that account. Same double-entry as a cross-peer flow: the
	// owner is credited served, the spender consumed. Rows that cannot be
	// paired stay out: ownerless backends (nobody hosts them), anonymous
	// rows (user_id 0/NULL — nobody spent), and self-use (owner ==
	// consumer: serving yourself is neither contribution nor consumption,
	// and it would cancel on the Net column anyway).
	//
	// Disjoint from the fed passes by construction (they require
	// fed_direction != ''), so no row is ever counted twice. Synthetic
	// (federation) backends are excluded even when they carry an owner:
	// their owner's hardware never served the traffic — the remote side
	// did — so pass 4's Federation fold is the only correct credit, and
	// excluding them here keeps passes 3 and 4 disjoint by construction
	// however ownership is set. One range scan + join + GROUP BY — the
	// same shape as the hub-owner pass, no per-row subquery (see the
	// FedLocalOnlyUsers comment for why).
	//
	// #173: the same stamp fallback as the hub-owner pass. This pass folds
	// BOTH halves of the pair from one row, so a dead model row never broke
	// the balance here — it silently deleted a fairness event: the host lost
	// the contribution and the spender the matching debt, and the ledger's
	// Total column shrank with them. The stamp restores the pairing.
	localWhere := `u.fed_direction = '' AND u.ts >= ? AND ` + servedOwnerU + ` IS NOT NULL
			AND u.user_id IS NOT NULL AND u.user_id > 0 AND u.user_id != ` + servedOwnerU + `
			AND ` + servedBackendLocalU
	localArgs := []any{since}
	luClause, luArgs := untilBound("u.ts", until)
	localWhere += luClause
	localArgs = append(localArgs, luArgs...)
	if userID != 0 {
		// Scoped: the user may appear on either side — hosting for others
		// or spending on someone else's hardware. Only their own entry is
		// folded out (the counterparty stays unlisted, as in the fed passes).
		localWhere += ` AND (` + servedOwnerU + ` = ? OR u.user_id = ?)`
		localArgs = append(localArgs, userID, userID)
	}
	loc, err := db.QueryContext(ctx, `SELECT `+servedOwnerU+`, COALESCE(us.username,'(deleted user)'),
			u.user_id, COALESCE(uc.username,'(deleted user)'), `+fedCountAggs+`
		FROM usage_log u
		LEFT JOIN model_identity mi ON mi.uid = u.model_uid
		LEFT JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
		LEFT JOIN backends b ON b.id = m.backend_id
		LEFT JOIN users us ON us.id = `+servedOwnerU+`
		LEFT JOIN users uc ON uc.id = u.user_id
		WHERE `+localWhere+`
		GROUP BY `+servedOwnerU+`, us.username, u.user_id, uc.username`, localArgs...)
	if err != nil {
		return nil, err
	}
	defer loc.Close()
	for loc.Next() {
		var hostID, consID int64
		var host, cons string
		var c FedCounts
		if err := loc.Scan(&hostID, &host, &consID, &cons, &c.Requests, &c.Prompt,
			&c.Completion, &c.Cached, &c.CacheWrite, &c.CostMicro); err != nil {
			return nil, err
		}
		if userID == 0 || hostID == userID {
			foldFedUser(byUser, hostID, host, "served", c)
		}
		if userID == 0 || consID == userID {
			foldFedUser(byUser, consID, cons, "consumed", c)
		}
	}
	if err := loc.Err(); err != nil {
		return nil, err
	}

	// Federation consumption (plan 2026-11-25-spoke-fairness): an unstamped
	// row whose model lives on a synthetic backend (peer://… or hub://…) is
	// this box spending the remote cluster's capacity — on a spoke that is
	// a local user on a hub-hosted model (spoke consumption rows are
	// deliberately unstamped); on a hub it would be a local user on a
	// spoke-hosted model, but the hub stamps those rows, so this pass is a
	// no-op there. Double-entry: the spender is charged consumed, the
	// Federation virtual account carries the served side (the remote side
	// has no local identity here — on the hub the counterpart is a real
	// peer-owner row instead, credited by the fed pass). Scoped: only the
	// caller's consumed side is folded; the virtual account is box-level
	// and never appears in a personal view.
	//
	// Server-owned exemption (ticket #47): a hub:// row whose frame carried
	// the server-owned flag is the hub's OWN capacity — free for every
	// member of the hub's federation family, this spoke included — so it
	// moves neither side of the double entry (the hub skipped its consume
	// stamp for the same traffic; nobody pays, nobody earns). The predicate
	// is the canonical serverOwnedFreeWhereB, shared with FedConsumedSlice
	// so the ledger net and its consumed view cannot drift.
	//
	// #173 deliberately does NOT reach this pass: its served side is a VIRTUAL
	// account keyed on the backend's scheme (peer://<id>, hub://c<conn>), which
	// only the live backends row can name — the owner stamp is NULL on exactly
	// these rows, because crediting a local user with remote capacity is #136's
	// forbidden move. That costs nothing in balance: this pass folds both halves
	// from the SAME row, so a dead model row drops the debt and the virtual
	// credit together (the pass-1 asymmetry needed one pass reading usage_log
	// alone). The row is still visible on the Usage page; it is only the
	// ledger's virtual bucket that misses it.
	fedWhere := `u.fed_direction = '' AND u.ts >= ? AND u.user_id IS NOT NULL AND u.user_id > 0
			AND (` + syntheticWhereB + `)
			AND ` + serverOwnedFreeWhereB
	fedArgs := []any{since}
	fuClause, fuArgs := untilBound("u.ts", until)
	fedWhere += fuClause
	fedArgs = append(fedArgs, fuArgs...)
	if userID != 0 {
		fedWhere += ` AND u.user_id = ?`
		fedArgs = append(fedArgs, userID)
	}
	// Per-federation identity (ticket #24): the synthetic backend a consumed
	// row rode names the hub connection that model arrived on, so the served
	// half of the double entry lands on THAT federation's account instead of
	// one lump "Federation" bucket that hides which hub a debt belongs to.
	// A row whose URL carries no connection (pre-#24 `hub://federation`,
	// `peer://<id>`) keeps the plain FedVirtualUserID bucket. #136: both
	// identity maps feed ONLY box-level folds (fedIdent runs inside the
	// userID == 0 guard below, as does the incoming pass that reads
	// connNames), so a personal-scope query skips both table scans.
	var connNames, linkNames map[int64]string
	if userID == 0 {
		connNames, err = HubConnectionNames(ctx, db)
		if err != nil {
			return nil, err
		}
		// Peering links (ticket #46): a consumed row that rode a link's
		// synthetic backend (peer://p<link>, or the relayed peer://c<conn>.p<link>)
		// spent the PARTNER ORG's capacity — the served half of the double
		// entry lands on that link's virtual account, the exact mirror of the
		// stamped rows the partner's consumption writes on this box. That
		// pairing is what makes contribute-to-consume work across orgs.
		linkNames, err = PeerLinkNames(ctx, db)
		if err != nil {
			return nil, err
		}
	}
	fedIdent := func(baseURL string) (int64, string) {
		ref, ok := ParseSynthetic(baseURL)
		if !ok {
			return FedVirtualUserID, FedVirtualUser
		}
		// Hub-side link form ONLY (peer://p<link>, ConnID==0): the number is
		// a LOCAL peering_links.id. The relayed spoke form (peer://c<conn>.
		// p<link>) carries the HUB's link id in a DIFFERENT id space — two
		// hubs relaying different partners under the same link number would
		// collide into one PeerLinkVirtualID bucket (the exact hazard #24
		// removed for plain peer ids). So the c<conn>.p<link> shape keeps the
		// per-connection identity below, keyed by the hub connection it rode.
		if ref.LinkID != 0 && ref.ConnID == 0 {
			return PeerLinkVirtualID(ref.LinkID), PeerLinkVirtualUser(linkLabel(linkNames, ref.LinkID))
		}
		if ref.ConnID == 0 {
			return FedVirtualUserID, FedVirtualUser
		}
		return FedConnVirtualID(ref.ConnID), FedConnVirtualUser(connLabel(connNames, ref.ConnID))
	}
	fcn, err := db.QueryContext(ctx, `SELECT u.user_id, COALESCE(us.username,'(deleted user)'), b.base_url, `+fedCountAggs+`
		FROM usage_log u
		LEFT JOIN model_identity mi ON mi.uid = u.model_uid
		JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
		JOIN backends b ON b.id = m.backend_id
		LEFT JOIN users us ON us.id = u.user_id
		WHERE `+fedWhere+`
		GROUP BY u.user_id, us.username, b.base_url`, fedArgs...)
	if err != nil {
		return nil, err
	}
	defer fcn.Close()
	for fcn.Next() {
		var id int64
		var user, baseURL string
		var c FedCounts
		if err := fcn.Scan(&id, &user, &baseURL, &c.Requests, &c.Prompt, &c.Completion,
			&c.Cached, &c.CacheWrite, &c.CostMicro); err != nil {
			return nil, err
		}
		foldFedUser(byUser, id, user, "consumed", c)
		if userID == 0 {
			vid, vlabel := fedIdent(baseURL)
			foldFedUser(byUser, vid, vlabel, "served", c)
		}
	}
	if err := fcn.Err(); err != nil {
		return nil, err
	}

	// Incoming federation (plan 2026-11-25-spoke-fairness): a served row
	// with no local user is the remote side using THIS box's engines (the
	// spoke's mirror of the hub's peer-owner consumed rows). ONE federation
	// account is charged consumed per hub connection the request arrived on
	// (ticket #24: usage_log.fed_conn_id; a pre-#24 row with no connection
	// lands on the plain "Federation" bucket). The served side is already
	// folded by the hub-owner pass above (a spoke served row has
	// fed_peer_id NULL, so an owned serving backend credits its owner —
	// "my engine served the hub"). Unowned serving backends leave that
	// side uncredited: the ledger balances exactly when every serving
	// backend has a fairness owner. Box-level, so a scoped query skips it.
	//
	// #151: a served row whose hub-stamped consumer is this connection's own
	// hub-side owner is self-use and is dropped here AND from the hub-owner
	// pass above (one shared predicate, spokeSelfUseWhereU), so the owner's
	// contribution and the federation account's debt for the same traffic
	// cancel out of the ledger together instead of moving one gross column.
	if userID == 0 {
		inWhere := `u.fed_direction = 'served' AND (u.user_id IS NULL OR u.user_id = 0) AND u.ts >= ?
				AND ` + spokeSelfUseWhereU
		inArgs := []any{since}
		iuClause, iuArgs := untilBound("u.ts", until)
		inWhere += iuClause
		inArgs = append(inArgs, iuArgs...)
		in, err := db.QueryContext(ctx, `SELECT COALESCE(u.fed_conn_id, 0), `+fedCountAggs+`
			FROM usage_log u WHERE `+inWhere+` GROUP BY COALESCE(u.fed_conn_id, 0)`, inArgs...)
		if err != nil {
			return nil, err
		}
		defer in.Close()
		for in.Next() {
			var connID int64
			var c FedCounts
			if err := in.Scan(&connID, &c.Requests, &c.Prompt, &c.Completion,
				&c.Cached, &c.CacheWrite, &c.CostMicro); err != nil {
				return nil, err
			}
			if c.Requests == 0 {
				continue
			}
			if connID == 0 {
				foldFedUser(byUser, FedVirtualUserID, FedVirtualUser, "consumed", c)
				continue
			}
			foldFedUser(byUser, FedConnVirtualID(connID),
				FedConnVirtualUser(connLabel(connNames, connID)), "consumed", c)
		}
		if err := in.Err(); err != nil {
			return nil, err
		}
	}

	out := make([]FedUserTotal, 0, len(byUser))
	for _, e := range byUser {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].User != out[j].User {
			return out[i].User < out[j].User
		}
		return out[i].UserID < out[j].UserID
	})
	return out, nil
}

// foldFedUser adds one aggregated bucket to a user's served or consumed
// rollup, creating the entry on first sight. Shared by the per-row pass and
// the hub-owner pass so both accumulate into the same keyed entry (a user who
// both owns a serving backend and has their own fed rows keeps one combined
// entry, never two).
func foldFedUser(byUser map[int64]*FedUserTotal, id int64, user, dir string, c FedCounts) {
	e, ok := byUser[id]
	if !ok {
		e = &FedUserTotal{UserID: id, User: user}
		byUser[id] = e
	}
	if dir == "served" {
		addFedCounts(&e.Served, c)
	} else {
		addFedCounts(&e.Consumed, c)
	}
}

// FedLocalOnlyEntry is one account whose window usage is entirely
// hub-local: unstamped rows and no federation rows, so the fairness ledger
// (FedUserTotals) cannot show it. The stats endpoints carry this list so
// the UI can say "no federation activity — this account's usage is local"
// instead of leaving a blank that reads as missing data (ticket #13).
// UserID distinguishes entries whose label collapsed to '(deleted user)'.
type FedLocalOnlyEntry struct {
	UserID int64     `json:"user_id"`
	User   string    `json:"user"`
	Counts FedCounts `json:"counts"`
}

// FedLocalOnlyUsers lists the accounts with unstamped (hub-local) usage in
// the window and NO federation rows in it. Which of these are ALSO absent
// from the ledger is decided by FedLedger (a user whose local rows are
// cross-user now appears in the ledger as host or spender and is dropped
// from this list); what remains is usage that is present on the Usage page
// but attributable to nobody else — self-use or ownerless-backend usage
// only. A user with any federation row is not listed here, and neither is
// a user with no usage at all — the caller tells "no fairness activity"
// apart from "no data at all" by whether this list or the ledger has
// entries. userID 0 = every user; otherwise only that user's entry.
//
// ctx bounds the pass (#187) — see FedUserTotals for the contract.
func FedLocalOnlyUsers(ctx context.Context, db *sql.DB, since, until string, userID int64) ([]FedLocalOnlyEntry, error) {
	// One pass over the window, grouped by account, keeping accounts that
	// have local (unstamped) usage but NO federation rows. The "has local /
	// has fed" decision is made inside the GROUP BY with conditional
	// aggregation (HAVING), NOT a per-row correlated NOT EXISTS: the old
	// shape ran the subquery once per local usage row, which on a real
	// usage_log (tens of thousands of local rows) took ~30s and timed out
	// the dashboard's stats call at the reverse proxy (504), while holding a
	// connection from the 4-slot pool and stalling every other admin read.
	//
	// Grouping by COALESCE(user_id,0) keeps the NULL-safe semantics the old
	// `f.user_id IS u.user_id` gave: anonymous (NULL user_id) local rows
	// group together and are excluded together if any fed row also carries a
	// NULL user_id. Safe against collision because users.id is AUTOINCREMENT
	// (starts at 1, never 0), so the 0 bucket is exclusively the anonymous
	// group. The sums count local rows only (CASE WHEN fed_direction
	// = ''), matching the old outer WHERE fed_direction = '' filter.
	//
	// The 0 bucket is EXCLUDED (#40): this list answers "which ACCOUNTS
	// have local-only usage", and anonymous rows belong to no account —
	// FedLedger can never pair the phantom "(deleted user)" entry with a
	// ledger row (the ledger is keyed by real user ids), so it used to
	// stand forever and the UI note ("this account's usage is local") lied
	// about an account that does not exist. A deleted user's rows keep
	// their real user_id and still appear (label "(deleted user)", keyed by
	// id) — they are accounts, just gone.
	//
	// The "(deleted user)" label below is safe for the NEGATIVE ledger bands
	// (#150) only by reachability, not by predicate: `!= 0` excludes 0 and
	// NULL but lets a band id through. What keeps it from rendering a
	// federation identity as a deleted account is that every writer of a
	// band id stamps fed_direction (internal/fed/serve.go), and this view
	// counts unstamped rows only. A future writer of an unstamped band-id row
	// would mislabel here — add `u.user_id > 0` to the predicate if that ever
	// changes, rather than trusting the writers.
	where := `u.ts >= ? AND COALESCE(u.user_id,0) != 0`
	args := []any{since}
	uClause, uArgs := untilBound("u.ts", until)
	where += uClause
	args = append(args, uArgs...)
	if userID != 0 {
		where += ` AND u.user_id = ?`
		args = append(args, userID)
	}
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(u.user_id,0), COALESCE(us.username,'(deleted user)'),
			SUM(CASE WHEN u.fed_direction = '' THEN 1 ELSE 0 END),
			COALESCE(SUM(CASE WHEN u.fed_direction = '' THEN prompt_tokens END),0),
			COALESCE(SUM(CASE WHEN u.fed_direction = '' THEN completion_tokens END),0),
			COALESCE(SUM(CASE WHEN u.fed_direction = '' THEN cached_tokens END),0),
			COALESCE(SUM(CASE WHEN u.fed_direction = '' THEN cache_write_tokens END),0),
			COALESCE(SUM(CASE WHEN u.fed_direction = '' THEN cost_total END),0)
		FROM usage_log u LEFT JOIN users us ON us.id = u.user_id
		WHERE `+where+`
		GROUP BY COALESCE(u.user_id,0), us.username
		HAVING SUM(CASE WHEN u.fed_direction = '' THEN 1 ELSE 0 END) > 0
			AND SUM(CASE WHEN u.fed_direction != '' THEN 1 ELSE 0 END) = 0
		ORDER BY 2, 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FedLocalOnlyEntry{}
	for rows.Next() {
		var e FedLocalOnlyEntry
		if err := rows.Scan(&e.UserID, &e.User, &e.Counts.Requests, &e.Counts.Prompt,
			&e.Counts.Completion, &e.Counts.Cached, &e.Counts.CacheWrite,
			&e.Counts.CostMicro); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// FedLedger returns the two halves of the hub fairness payload as one
// consistent pair: the per-user ledger and the local-only list. An
// account the ledger shows (cross-peer traffic, or local traffic on
// another account's hardware) is dropped from the local-only list here —
// the UI's "not in this table" note must never name someone the table
// already has, and the raw FedLocalOnlyUsers query cannot see the
// host-side ledger membership (it groups by the consumer, not the
// backend owner).
//
// ctx bounds both halves (#187): the two reads are one page's worth of work,
// so a reader who goes away mid-page releases the connection for both.
func FedLedger(ctx context.Context, db *sql.DB, since, until string, userID int64) ([]FedUserTotal, []FedLocalOnlyEntry, error) {
	users, err := FedUserTotals(ctx, db, since, until, userID)
	if err != nil {
		return nil, nil, err
	}
	local, err := FedLocalOnlyUsers(ctx, db, since, until, userID)
	if err != nil {
		return nil, nil, err
	}
	inLedger := make(map[int64]bool, len(users))
	for _, u := range users {
		inLedger[u.UserID] = true
	}
	kept := local[:0]
	for _, e := range local {
		if !inLedger[e.UserID] {
			kept = append(kept, e)
		}
	}
	return users, kept, nil
}

// FedPeerTotals is one peer's served/consumed rollup (hub Servers page).
type FedPeerTotal struct {
	PeerID   int64     `json:"peer_id"`
	Peer     string    `json:"peer"`
	Served   FedCounts `json:"served"`
	Consumed FedCounts `json:"consumed"`
}

// FedPeerTotals is one peer's served/consumed rollup (hub Servers page),
// under the uniform fed_peer_id convention: a row's fed_peer_id always
// names the HOSTING peer (the peer whose hardware served), never the
// origin. The served bucket sums the rows crediting this peer's hardware
// (mirror and transit rows both stamp the host). The consumed bucket is
// owner-level: every consumed row whose user is this peer's owner — what
// that account spent, wherever it spent it (a consumed row on hub
// hardware carries fed_peer_id NULL and still lands here). Caveat: an
// owner running several peers carries the same consumed total under each
// of them — the ledger attributes spending to accounts, not to the
// identity a person happens to run.
//
// ctx bounds both folds (#187) — see FedUserTotals for the contract.
func FedPeerTotals(ctx context.Context, db *sql.DB, since, until string) ([]FedPeerTotal, error) {
	byPeer := map[int64]*FedPeerTotal{}
	suClause, suArgs := untilBound("u.ts", until)
	cuClause, cuArgs := untilBound("u.ts", until)
	servedArgs := append([]any{since}, suArgs...)
	consumedArgs := append([]any{since}, cuArgs...)
	served, err := db.QueryContext(ctx, `SELECT u.fed_peer_id, COALESCE(p.name,'(deleted peer)'), `+fedCountAggs+`
		FROM usage_log u LEFT JOIN peers p ON p.id = u.fed_peer_id
		WHERE u.fed_direction = 'served' AND u.fed_peer_id IS NOT NULL AND u.ts >= ?`+suClause+`
		GROUP BY u.fed_peer_id, p.name`, servedArgs...)
	if err != nil {
		return nil, err
	}
	defer served.Close()
	for served.Next() {
		var id int64
		var name string
		var c FedCounts
		if err := served.Scan(&id, &name, &c.Requests, &c.Prompt, &c.Completion,
			&c.Cached, &c.CacheWrite, &c.CostMicro); err != nil {
			return nil, err
		}
		e, ok := byPeer[id]
		if !ok {
			e = &FedPeerTotal{PeerID: id, Peer: name}
			byPeer[id] = e
		}
		addFedCounts(&e.Served, c)
	}
	if err := served.Err(); err != nil {
		return nil, err
	}
	consumed, err := db.QueryContext(ctx, `SELECT p.id, p.name, `+fedCountAggs+`
		FROM usage_log u JOIN peers p ON p.owner_user_id = u.user_id
		WHERE u.fed_direction = 'consumed' AND u.ts >= ?`+cuClause+`
		GROUP BY p.id, p.name`, consumedArgs...)
	if err != nil {
		return nil, err
	}
	defer consumed.Close()
	for consumed.Next() {
		var id int64
		var name string
		var c FedCounts
		if err := consumed.Scan(&id, &name, &c.Requests, &c.Prompt, &c.Completion,
			&c.Cached, &c.CacheWrite, &c.CostMicro); err != nil {
			return nil, err
		}
		e, ok := byPeer[id]
		if !ok {
			e = &FedPeerTotal{PeerID: id, Peer: name}
			byPeer[id] = e
		}
		addFedCounts(&e.Consumed, c)
	}
	if err := consumed.Err(); err != nil {
		return nil, err
	}
	out := make([]FedPeerTotal, 0, len(byPeer))
	for _, e := range byPeer {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PeerID < out[j].PeerID })
	return out, nil
}

// FedSourceTotals is one hub-stamped identity's share of what this spoke
// served ("my box served N tokens to User A this week").
type FedSourceTotals struct {
	FedUser string    `json:"fed_user"`
	Counts  FedCounts `json:"counts"`
}

// fedServedBySourceQuery assembles the statement FedServedBySource runs: the
// WHERE legs plus the grouping clause, and the args in placeholder order.
//
// It is split out of the read for one reason: the cap pin (#185) EXPLAINs what
// this returns and asserts the compiled program contains SQLite's row counter,
// so the pin checks the statement the read actually executes instead of matching
// source text that a rename or a well-placed comment can satisfy. The read must
// build its query here — the shape pin checks that it does, or pinning this
// builder would say nothing about the read.
func fedServedBySourceQuery(since, until, fedUser string) (string, []any) {
	where := `fed_direction = 'served' AND ts >= ?`
	args := []any{since}
	uClause, uArgs := untilBound("ts", until)
	where += uClause
	args = append(args, uArgs...)
	if fedUser != "" {
		where += ` AND fed_user = ?`
		args = append(args, fedUser)
	}
	q := `SELECT fed_user, ` + fedCountAggs + `
		FROM usage_log WHERE ` + where + ` GROUP BY fed_user ORDER BY fed_user LIMIT ?`
	return q, append(args, usageGroupCap+1)
}

// FedServedBySource is the spoke view over its served rows. fedUser "" =
// every source; otherwise only that identity's entry.
//
// The bucket list is capped (ticket #185), with `usageGroupCap` and the honest
// `truncated` flag taken from `usageGroups` (scan2 #74) rather than a parallel
// invention. `fed_user` is a HUB-SUPPLIED string, not a local id, so nothing on
// this box bounds how many distinct identities a peer can stamp onto served
// rows — this was the last grouping on a client-influenced dimension without a
// cap. The severity is honestly bounded: the bucket count is the hub's user
// count and the hub is a semi-trusted peer, so this is the convention being made
// uniform, not a live slowdown.
//
// ORDERING IS LOAD-BEARING HERE, and unlike a bare `LIMIT` added to an unordered
// read this query already had it: `ORDER BY fed_user` is the grouping key, so
// the capped list is the deterministic ALPHABETICAL PREFIX of the identities
// this box served. That is the same choice `usageGroups` makes (`GROUP BY gk
// ORDER BY gk LIMIT ?` — bucket-key order, not cost order), and it is the right
// one for a panel whose rows are identities: the set shown does not churn every
// time traffic shifts, and re-reading gives byte-identical rows. An unordered
// LIMIT would return an arbitrary subset that LOOKS stable — worse than no cap.
// Pinned by TestFedServedBySourceCapOrderIsDeterministic.
//
// WHAT THE CAP DOES NOT TOUCH: the LIMIT cuts whole buckets, never part of one,
// so every identity that IS listed carries its complete aggregate (contrast
// summarizeByUser, whose cap bounds the id key and can therefore split a
// label fold across the cut). And this payload has no grand total to go stale:
// FedSourceTotals is one row per hub identity and the panel sums nothing, so
// capping the list cannot make a displayed figure lie — it can only make the
// list incomplete, which is exactly what `truncated` says. That is why this read
// ships a PARTIAL list where store.FedUserSpend ships an EMPTY one (#146):
// FedUserSpend answers one figure per account that a missing row would
// under-report, while a missing hub identity here loses the operator a row they
// can be told about, not a digit. A scoped read (fedUser != "") is one bucket
// and can never truncate — the cap bounds the list, not who exists.
//
// Which half of the cap is pinned where, because neither half is visible to a
// fixture everywhere: the `LIMIT` is pinned by the COMPILED STATEMENT
// (TestFedServedBySourceExecutedStatementIsCapped — dropping it does not change
// a single returned row, so only SQLite's program shows it), the `ORDER BY` by
// the statement's shape (TestFedServedBySourceQueryIsOrderedAndCapped — no
// fixture can observe GROUP BY's output order, and SQL does not promise it), and
// the probe row and the loop bound by the boundary reads at exactly and just
// past the cap.
//
// ctx bounds the read (#187) — see FedUserTotals for the contract.
func FedServedBySource(ctx context.Context, db *sql.DB, since, until, fedUser string) ([]FedSourceTotals, bool, error) {
	query, args := fedServedBySourceQuery(since, until, fedUser)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []FedSourceTotals{}
	truncated := false
	for rows.Next() {
		if len(out) == usageGroupCap {
			// The probe row exists: at least one more hub identity sits beyond
			// the cap. Stop materializing, say so honestly — the caller's panel
			// must not read a short list as "everyone we served".
			truncated = true
			break
		}
		var e FedSourceTotals
		if err := rows.Scan(&e.FedUser, &e.Counts.Requests, &e.Counts.Prompt, &e.Counts.Completion,
			&e.Counts.Cached, &e.Counts.CacheWrite, &e.Counts.CostMicro); err != nil {
			return out, truncated, err
		}
		out = append(out, e)
	}
	return out, truncated, rows.Err()
}

// FedConsumedEntry is one local user's consumption of federated models.
// UserID distinguishes entries whose display label collapsed to
// '(deleted user)'.
type FedConsumedEntry struct {
	UserID int64     `json:"user_id"`
	User   string    `json:"user"`
	Counts FedCounts `json:"counts"`
}

// FedConsumedSlice is the spoke view of local users spending on models
// that live on synthetic backends (peer://… or hub://…). Those rows carry
// no fed columns by design (the spoke meters its own users normally);
// the backend scheme identifies the slice. userID 0 = every user.
//
// Server-owned hub:// rows are excluded (#47): the fairness ledger is
// silent on that consumption (free within the hub's family), and this is
// the ledger's consumed view — it composes the SAME canonical predicate as
// FedUserTotals pass 4 (serverOwnedFreeWhereB). The per-request usage rows
// still show the nominal cost as information (Usage page + CSV).
//
// #136: the empty u.fed_direction predicate pins this to the UNSTAMPED rows the doc
// above describes. A hub also has synthetic backends (its peers' and
// spokes' rows), but its own consumption of them is STAMPED — pass 4 of
// FedUserTotals filters on empty fed_direction, and this is that pass's
// consumed view: without the same predicate the ledger net and this slice
// disagree on a hub, double-counting stamped rows.
//
// The "(deleted user)" label below has no id predicate at all (#150): it is
// safe only because the unstamped predicate above cannot match a negative
// ledger band — every writer of a band id stamps fed_direction — so a row
// reaching this label has user_id >= 1 and "(deleted user)" means exactly
// what the ticket says it means. Same reachability dependency as
// FedLocalOnlyUsers: if an unstamped band-id row ever becomes possible,
// bound user_id here instead of trusting the writers.
//
// ctx bounds the read (#187) — see FedUserTotals for the contract.
func FedConsumedSlice(ctx context.Context, db *sql.DB, since, until string, userID int64) ([]FedConsumedEntry, error) {
	where := `u.fed_direction = '' AND (` + syntheticWhereB + `) AND ` + serverOwnedFreeWhereB + ` AND u.ts >= ?`
	args := []any{since}
	uClause, uArgs := untilBound("u.ts", until)
	where += uClause
	args = append(args, uArgs...)
	if userID != 0 {
		where += ` AND u.user_id = ?`
		args = append(args, userID)
	}
	rows, err := db.QueryContext(ctx, `SELECT u.user_id, COALESCE(us.username,'(deleted user)'), `+fedCountAggs+`
		FROM usage_log u
		LEFT JOIN model_identity mi ON mi.uid = u.model_uid
		JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)
		JOIN backends b ON b.id = m.backend_id
		LEFT JOIN users us ON us.id = u.user_id
		WHERE `+where+`
		GROUP BY u.user_id, us.username ORDER BY 2, 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FedConsumedEntry{}
	for rows.Next() {
		var e FedConsumedEntry
		if err := rows.Scan(&e.UserID, &e.User, &e.Counts.Requests, &e.Counts.Prompt, &e.Counts.Completion,
			&e.Counts.Cached, &e.Counts.CacheWrite, &e.Counts.CostMicro); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// FedPeerOwner resolves a peer's owner user (the identity the hub's
// mirrored served rows credit with serving).
//
// Deliberately reader-independent — an adjudicated deviation from the
// contract above, named in bareQueryExceptions (#239): its only production
// caller is the proxy's metering enrichment (fedMirrorRow), which builds
// the mirrored served row after the response is already written, when the
// request ctx is either cancelled (the client hung up mid-stream) or has
// nothing to do with the ledger. Propagating that cancellation would drop
// the mirror's credit leg exactly when a client leaves — losing ledger
// content instead of releasing a departed waiter, the opposite of what
// #187 protects. Its reads go through PeerByID/UserByID, which have no ctx
// variants; making them cancellable is a cross-package change (a
// store-layer ctx variant plus internal/proxy threading it) for its own
// ticket, not a maintainability pass.
func FedPeerOwner(db *sql.DB, peerID int64) (*User, error) {
	p, err := PeerByID(db, peerID)
	if err != nil {
		return nil, err
	}
	return UserByID(db, p.OwnerUserID)
}

// FedPeerModel resolves a name to this relay's materialized row for that
// peer (the peer://<id> backend): the hub uses it to attribute transit
// traffic to the row its own catalog carries. nil (no error) when no such
// row exists — the peer may have un-shared the model mid-flight.
//
// Reader-independent like FedPeerOwner, re-verified under #239 and named
// in bareQueryExceptions: its only production caller is the transit
// metering path (internal/fed serve.go), which runs on a goroutine
// detached from any request — the frame it meters carries no reader ctx to
// propagate, and the tunnel outlives any single request.
func FedPeerModel(db *sql.DB, peerID int64, name string) (*Model, error) {
	row := db.QueryRow(`SELECT `+modelCols+` FROM models m JOIN backends b ON b.id=m.backend_id
		WHERE m.name=? AND b.base_url=?`, name, PeerBackendURL(peerID))
	m, err := scanModel(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}
