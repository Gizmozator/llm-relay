// Spoke publish set (ticket #30): the exact list a spoke sends its hubs,
// built in one place so the catalog push and the Federation page can never
// disagree about what is shared.
//
// Two rules shape it:
//
//   - A spoke group publishes as ONE entry under the group name — the hub
//     materializes a plain federated model row and never learns that a
//     group stands behind the name (owner decision 1/3: transparency is
//     absolute, no group flag ever crosses the wire). The entry carries
//     merged conservative metadata: context = min over the shareable
//     members (a request that fits the merged number fits every member),
//     bench/concurrency/threshold likewise conservative (min; 0 means
//     "unset/default" and never wins over a stated value), and the price —
//     which must be UNIFORM across the merged members, because one
//     catalog entry carries one price and billing the hub's consumer at a
//     price no member actually has would be a lie. A group whose shareable
//     members carry different prices is NOT published, with an actionable
//     problem line instead (checked here, at the federation boundary —
//     spoke-local groups may mix prices freely).
//
//   - Names must be unique in the shareable set. models.name is only
//     UNIQUE(backend_id, name), so two rows on different backends may
//     legitimately share a name — but the federation addresses by NAME,
//     so a duplicate cannot be published: both entries are dropped and the
//     admin is told to group them (the group is exactly the tool that
//     turns a same-name pool into one shareable name).
//
// Members of an ENABLED local group never publish individually (see
// ListSpokeShareable): the group entry is their shared face. A disabled
// group publishes nothing and its members stay individually shareable by
// their own fed_visibility — disabling a pool must not silently unshare
// the models inside it.
package store

import (
	"database/sql"
	"fmt"
	"llm-relay/internal/admission"
	"sort"
)

// spokePublishEntry is one candidate entry with the provenance the
// duplicate-name problem line needs (models get the "create a group"
// advice, anything else gets a rename instruction).
type spokePublishEntry struct {
	model     CatalogShareableModel
	groupName string // non-empty = merged group entry
}

// SpokePublishSet builds the spoke's outbound catalog: plain shareable
// models plus one merged entry per shareable local group, minus everything
// the publish validation rejects. problems carries one actionable line per
// exclusion (empty when the set is clean); it is a notice list, not an
// error — a non-nil err is the only failure.
func SpokePublishSet(db *sql.DB) (models []CatalogShareableModel, problems []string, err error) {
	// #136: both halves are read in ONE tx (deferred Rollback — this is a
	// read-only snapshot). As two autocommit reads, a group-membership commit
	// landing between them makes the set match neither the pre- nor the
	// post-edit state: a model removed from group G after the first read is
	// excluded from plain AND absent from G's merged entry, so it silently
	// vanishes from the frame; one added in the gap is published twice. The
	// advertised set must be one snapshot — advertised ⇔ resolvable.
	tx, err := db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	plain, err := ListSpokeShareable(tx)
	if err != nil {
		return nil, nil, err
	}
	entries := make([]spokePublishEntry, 0, len(plain))
	for _, m := range plain {
		entries = append(entries, spokePublishEntry{model: m})
	}

	groups, err := spokeShareableGroups(tx)
	if err != nil {
		return nil, nil, err
	}
	for _, g := range groups {
		if !g.priceUniform {
			problems = append(problems, fmt.Sprintf(
				"Group %s members have different prices — align them to share", g.name))
			continue
		}
		entries = append(entries, spokePublishEntry{
			groupName: g.name,
			model: CatalogShareableModel{
				Name: g.name, UpstreamModel: g.name,
				PriceIn: g.priceIn, PriceOut: g.priceOut,
				PriceCacheRead: g.priceCacheRe, PriceCacheWrite: g.priceCacheWr,
				ContextLength: g.minContext, BenchTokPerS: g.minBench,
				ConcurrencyLimit: g.minConc, BusyThresholdPct: g.minBusy,
				MaxTokensCap: g.minCap, MaxTokensDefault: g.minDefault,
				FastpassMode: g.mode, FastpassSchedule: g.schedule,
				FastpassLimit: g.minLimit, FastpassSlots: g.minSlots,
				// Server-owned fold (#47): the merged entry may only claim
				// the whole pool is the relay's own if EVERY shareable
				// member is — one owned member would bill the hub's
				// consumer for capacity whose owner earns nothing.
				ServerOwned: g.serverOwned,
			},
		})
	}

	// Duplicate names cannot be shared: the federation addresses rows by
	// name, so publishing both would make one name mean two things at the
	// hub. Drop every entry carrying the name and tell the admin what to
	// do — for the plain-model case the fix is exactly a model group.
	count := map[string]int{}
	for _, e := range entries {
		count[e.model.Name]++
	}
	if len(count) < len(entries) {
		dupCount := map[string]int{}
		dupGroup := map[string]bool{}
		for _, e := range entries {
			if count[e.model.Name] > 1 {
				dupCount[e.model.Name]++
				if e.groupName != "" {
					dupGroup[e.model.Name] = true
				}
			}
		}
		for name, n := range dupCount {
			if dupGroup[name] {
				problems = append(problems, fmt.Sprintf(
					"%d shared entries share the name %s — rename so each shared name is unique", n, name))
			} else {
				problems = append(problems, fmt.Sprintf(
					"%d models share the name %s — create a model group to share them as one", n, name))
			}
		}
		kept := entries[:0]
		for _, e := range entries {
			if count[e.model.Name] == 1 {
				kept = append(kept, e)
			}
		}
		entries = kept
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].model.Name < entries[j].model.Name })
	out := make([]CatalogShareableModel, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.model)
	}
	sort.Strings(problems)
	return out, problems, nil
}

// spokeShareableGroup is one enabled local group flattened over its
// SHAREABLE eligible members (fed_visibility='all', model and backend
// enabled, local backend): exactly the members a hub request may reach,
// so exactly the set the merged entry must describe.
type spokeShareableGroup struct {
	name         string
	priceUniform bool
	priceIn      int64
	priceOut     int64
	priceCacheRe int64
	priceCacheWr int64
	minContext   int64
	minBench     float64
	minConc      int64
	minBusy      int64
	// Output-token limits (#37) fold with the same conservative rule as
	// context: min over the shareable members, 0 = unset never wins over a
	// stated value — a request sized to the merged cap fits every member.
	minCap     int64
	minDefault int64
	// Fast-pass fold (ticket #33, reviewer round 1): the merged entry may
	// only advertise what EVERY shareable member actually honors — any
	// disagreement drops the fast-pass claim entirely (post-fold zeroing:
	// mode off + zeroed satellites), because every "compromise" would be
	// MORE permissive than some member:
	//   - mode: only a uniform "owner" survives (allowlist ids never cross
	//     the wire, so an allowlist member's claim cannot be honored);
	//   - schedule: "" means armed ALL DAY, so intersecting different
	//     windows to "" would claim more than any member offers — ANY
	//     difference (including "" vs a window) drops the claim
	//     (scheduleOK=false);
	//   - fastpass_limit: 0 = "never squeeze" — a member with 0 cannot
	//     honor a squeeze claim, so a single 0 folds the merged limit to 0
	//     (off is the conservative claim); otherwise min over stated;
	//   - fastpass_slots: 0 = unlimited = imposes NO cap, so it cannot
	//     invalidate a stated cap: the receiver gates the merged row at the
	//     stated P before routing, and every member honors any P ≥ its own
	//     stated cap — min over stated, 0 only when nobody states a cap.
	//   - after folding, the published combination must satisfy the local
	//     PATCH invariants (limit ≤ conc, slots ≤ gate): independent
	//     minima can violate them (A conc=10 limit=8 + B conc=4 limit=6 →
	//     conc 4, limit 6), and a violating combination is dropped rather
	//     than published (the receiver's own validation would refuse it).
	mode       string
	schedule   string
	scheduleOK bool // every member stated the same schedule
	minLimit   int64
	minSlots   int64
	// serverOwned folds AND over the shareable members (#47): the merged
	// entry claims "the relay itself owns this pool" only when every member
	// lives on an unowned backend — a single owned member would make the
	// free claim a lie for the traffic that member serves.
	serverOwned bool
}

// spokeShareableGroups lists the spoke's groups that have at least one
// shareable eligible member, merged per group. A group with no shareable
// member is simply absent (nothing was opted in — not a problem line); a
// group whose members are all disabled drops out with them (the same
// "advertised ⇔ resolvable" rule ListPublicCatalog applies locally). Takes
// dbExec so SpokePublishSet can read it on its snapshot tx (#136).
func spokeShareableGroups(q dbExec) ([]spokeShareableGroup, error) {
	rows, err := q.Query(`SELECT g.id, g.name, m.price_in, m.price_out,
		m.price_cache_read, m.price_cache_write, m.context_length, m.bench_tok_per_s,
		m.concurrency_limit, m.busy_threshold_pct, m.max_tokens_cap, m.max_tokens_default,
		m.fastpass_mode, m.fastpass_schedule, m.fastpass_limit, m.fastpass_slots,
		(b.owner_user_id IS NULL)
		FROM model_groups g
		JOIN model_group_members gm ON gm.group_id=g.id
		JOIN models m ON m.id=gm.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE g.enabled=1 AND g.federated=0 AND m.enabled=1 AND b.enabled=1
			AND m.fed_visibility='all' AND NOT (` + syntheticWhereB + `)
		ORDER BY g.name, gm.position, m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []spokeShareableGroup
	index := map[int64]int{}
	for rows.Next() {
		var id int64
		var name string
		var priceIn, priceOut, cacheRe, cacheWr, ctx, conc, busy int64
		var bench float64
		var capV, defV int64
		var fpMode, fpSchedule string
		var fpLimit, fpSlots int64
		var serverOwned int
		if err := rows.Scan(&id, &name, &priceIn, &priceOut, &cacheRe, &cacheWr,
			&ctx, &bench, &conc, &busy, &capV, &defV,
			&fpMode, &fpSchedule, &fpLimit, &fpSlots, &serverOwned); err != nil {
			return nil, err
		}
		if busy == 0 {
			// #136: 80 is the PROXY's fallback constant (busyPctThreshold,
			// internal/proxy/utilization.go) — the column default is 0
			// (see UpsertFedModel). Normalize before merging so a member
			// that never set the threshold folds as what the proxy will
			// actually apply; if that constant ever moves, this is the
			// second place to update.
			busy = 80
		}
		g, ok := index[id]
		if !ok {
			g = len(out)
			index[id] = g
			out = append(out, spokeShareableGroup{
				name: name, priceUniform: true,
				priceIn: priceIn, priceOut: priceOut,
				priceCacheRe: cacheRe, priceCacheWr: cacheWr,
				minContext: ctx, minBench: bench,
				minConc: conc, minBusy: busy,
				minCap: capV, minDefault: defV,
				mode: representableMode(fpMode), schedule: fpSchedule,
				scheduleOK: true,
				minLimit:   fpLimit, minSlots: fpSlots,
				serverOwned: serverOwned != 0,
			})
			continue
		}
		e := &out[g]
		if serverOwned == 0 {
			e.serverOwned = false // AND-fold: one owned member kills the claim
		}
		if priceIn != e.priceIn || priceOut != e.priceOut ||
			cacheRe != e.priceCacheRe || cacheWr != e.priceCacheWr {
			e.priceUniform = false
		}
		// 0 = unset (bench never run, concurrency unlimited, context never
		// stated, threshold = default 80): a stated value is always the
		// more conservative claim, so 0 only survives when nothing else
		// states a number — the same rule for all four merged numbers.
		if ctx > 0 && (e.minContext == 0 || ctx < e.minContext) {
			e.minContext = ctx
		}
		if conc > 0 && (e.minConc == 0 || conc < e.minConc) {
			e.minConc = conc
		}
		if bench > 0 && (e.minBench == 0 || bench < e.minBench) {
			e.minBench = bench
		}
		if busy < e.minBusy {
			e.minBusy = busy
		}
		// Output limits (#37): same conservative fold as context — a stated
		// value is the more conservative claim, 0 only survives when nothing
		// else states a number.
		if capV > 0 && (e.minCap == 0 || capV < e.minCap) {
			e.minCap = capV
		}
		if defV > 0 && (e.minDefault == 0 || defV < e.minDefault) {
			e.minDefault = defV
		}
		// Fast-pass fold: a mixed claim collapses to nothing (the merged
		// entry may only advertise what every member actually honors —
		// see the field docs on spokeShareableGroup).
		if representableMode(fpMode) != e.mode {
			e.mode = admission.ModeOff
		}
		if fpSchedule != e.schedule {
			e.scheduleOK = false // intersecting windows would over-claim
		}
		// limit: 0 (dynamic off) is the conservative claim and wins.
		if fpLimit == 0 || e.minLimit == 0 {
			e.minLimit = 0
		} else if fpLimit < e.minLimit {
			e.minLimit = fpLimit
		}
		// slots: 0 = unlimited imposes no cap; min over STATED caps is the
		// tightest claim every member honors (0 never wins).
		if fpSlots > 0 && (e.minSlots == 0 || fpSlots < e.minSlots) {
			e.minSlots = fpSlots
		}
	}
	// Post-fold honesty pass: drop the fast-pass claim (mode off + zeroed
	// satellites) when the members disagreed or the folded combination
	// violates the local PATCH invariants — never publish a claim a member
	// cannot honor or a combination the receiver would refuse. The output
	// pair gets the same treatment: cap and default fold INDEPENDENTLY, so
	// the merged entry can pair a cap stated by one member with a larger
	// default stated by another — a default above the merged cap is a claim
	// no member honors (whichever member enforces the cap truncates or
	// rejects it). The cap is the ceiling every member was folded to, so the
	// DEFAULT is the violating half: it drops to unset, the cap stands.
	// (A default with no stated cap at all is fine — 0 never wins, there is
	// no ceiling to contradict.)
	for i := range out {
		e := &out[i]
		if e.minCap > 0 && e.minDefault > e.minCap {
			e.minDefault = 0
		}
		gate := e.minConc
		if gate == 0 {
			gate = e.minLimit
		}
		switch {
		case e.mode != admission.ModeOwner, !e.scheduleOK,
			gate <= 0, // fast-pass with no gate in any state: unsendable
			e.minLimit > 0 && e.minConc > 0 && e.minLimit > e.minConc,
			e.minSlots > 0 && gate > 0 && e.minSlots > gate:
			e.mode, e.schedule, e.minLimit, e.minSlots = admission.ModeOff, "", 0, 0
		}
	}
	return out, rows.Err()
}

// representableMode is the fast-pass fold's honesty filter: only "owner"
// survives the wire meaningfully (the allowlist side is local ids that never
// cross, so an allowlist member's claim cannot be honored by the receiver
// and the merged entry claims nothing). Unknown values fail closed via the
// shared admission normalizer.
func representableMode(mode string) string {
	if admission.NormalizeMode(mode) == admission.ModeOwner {
		return admission.ModeOwner
	}
	return admission.ModeOff
}
