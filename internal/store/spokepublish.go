// Spoke publish set (ticket #30): the exact list a spoke sends its hubs,
// built in one place so the catalog push, the Federation page and the
// admin group views can never disagree about what is shared.
//
// Three rules shape it:
//
//   - A spoke group publishes as ONE entry under the group name — the hub
//     materializes a plain federated model row and never learns that a
//     group stands behind the name (owner decision 1/3: transparency is
//     absolute, no group flag ever crosses the wire). The entry carries
//     merged conservative metadata: context = min over the shareable
//     members (a request that fits the merged number fits every member),
//     bench/threshold likewise conservative (min; 0 means
//     "unset/default" and never wins over a stated value), and
//     concurrency the ONE exception (#216): the published capacity is the
//     unweighted sum over the ONLINE members that declare a limit — what
//     the pool can serve right now — while the fast-pass gate still folds
//     the min (what every member honors), and the price:
//     either UNIFORM across the merged members, or the price of the member
//     the group picked as its hub price source (#145) — always a real
//     member price, because billing the hub's consumer at a price no
//     member actually has would be a lie. A group whose shareable members
//     carry different prices AND has no price source picks is NOT
//     published, with an actionable problem line instead (checked here, at
//     the federation boundary — spoke-local groups may mix prices freely).
//
//   - A group holding ANY non-local (borrowed, synthetic peer://…/
//     hub://…) member is NOT SHAREABLE at all — whole or not at all
//     (#217). It publishes NOTHING and reports one actionable line naming
//     the group and the offending member(s), through the same
//     problems/GroupPublishState mechanism as every other hold. Before
//     #217 the fold's per-member WHERE simply dropped the borrowed member
//     row-by-row and the group published as a silent PARTIAL merge of
//     its remaining locals — advertising capacity and modalities the
//     group does not have, with no word to the operator. The hold is
//     checked BEFORE the fold, on the same predicate the fold's WHERE
//     asks (store.localGroupNonLocalHoldings — one definition shared
//     with the role-switch door), so no member the fold could drop
//     escapes the report.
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
	"strings"
)

// spokePublishEntry is one candidate entry with the provenance the
// duplicate-name problem line needs (models get the "create a group"
// advice, anything else gets a rename instruction) and, for merged group
// entries, the group id so the duplicate-name pass can flip that group's
// report state to held (#145).
type spokePublishEntry struct {
	model     CatalogShareableModel
	groupName string // non-empty = merged group entry
	groupID   int64  // non-zero for merged group entries
}

// GroupPublishState is one group's verdict in the publish report (#145):
// published (its merged entry is in Models) or held, with Problem carrying
// the actionable line — the same string the Problems list shows, so the
// catalog page and the Federation page can never tell different stories
// about the same group.
type GroupPublishState struct {
	Published bool   `json:"published"`
	Problem   string `json:"problem,omitempty"`
}

// PublishReport is the full verdict of the spoke publish validation, read
// in ONE snapshot (#136): the entries that go out (Models), one actionable
// line per exclusion (Problems), and the per-group verdicts (Groups, keyed
// by group id). The catalog push, the Federation page and the admin group
// views all read this one report, so they can never disagree.
type PublishReport struct {
	Models   []CatalogShareableModel
	Problems []string
	// Groups covers every enabled local group with at least one eligible
	// member (enabled model, enabled local backend, non-synthetic):
	// published, or held with its line. It also covers every enabled local
	// group holding a NON-LOCAL member (#217) — held whole, its line
	// naming the group and the offending member(s), whether or not any
	// member was shareable. A group with no eligible member (empty, or all
	// members down) is ABSENT — a transient serving state, not a hold (the
	// lifecycle rule keeps that silence); a DISABLED group is absent too,
	// even holding a borrowed member — it publishes nothing, so there is
	// nothing to report.
	Groups map[int64]GroupPublishState
}

// SpokePublishReport builds the spoke's outbound catalog: plain shareable
// models plus one merged entry per shareable local group, minus everything
// the publish validation rejects. Problems carries one actionable line per
// exclusion (empty when the set is clean); it is a notice list, not an
// error — a non-nil err is the only failure.
//
// `online` is the provider-health predicate (#172): the merged group entry's
// modality union is folded over the members whose engine is currently
// reachable, so the hub never advertises a capability that only an offline
// member has, and — since #216 — the published capacity is summed over the
// online members that declare a limit, so the hub sees what the pool can
// serve right now instead of the weakest sibling's limit. nil means no
// health cache is wired and every member counts — the pre-#113 optimism,
// and what every non-fed caller and test wants. It affects the MODALITY
// fold and the capacity sum only: price, context and the other merged
// numbers describe what the pool IS, not what is up right now, a member
// that is merely offline has not changed its price, and the fast-pass gate
// keeps folding over every member (#216 decision 1).
func SpokePublishReport(db *sql.DB, online func(backendID int64) bool) (*PublishReport, error) {
	// #136: both halves are read in ONE tx (deferred Rollback — this is a
	// read-only snapshot). As two autocommit reads, a group-membership commit
	// landing between them makes the set match neither the pre- nor the
	// post-edit state: a model removed from group G after the first read is
	// excluded from plain AND absent from G's merged entry, so it silently
	// vanishes from the frame; one added in the gap is published twice. The
	// advertised set must be one snapshot — advertised ⇔ resolvable.
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	plain, err := ListSpokeShareable(tx)
	if err != nil {
		return nil, err
	}
	entries := make([]spokePublishEntry, 0, len(plain))
	for _, m := range plain {
		entries = append(entries, spokePublishEntry{model: m})
	}

	groups, err := spokeShareableGroups(tx, online)
	if err != nil {
		return nil, err
	}
	sources, err := groupPriceSources(tx)
	if err != nil {
		return nil, err
	}
	folded := make(map[int64]bool, len(groups))
	var problems []string
	state := make(map[int64]GroupPublishState, len(groups))

	// #217: whole or not at all. A group holding ANY non-local member is
	// not shareable — report it (group and offenders named) and publish
	// NOTHING for it. The hold runs BEFORE the fold, on the same predicate
	// the fold's per-member WHERE asks (one definition:
	// localGroupNonLocalHoldings — shared with the role-switch door), so
	// no member the fold could drop escapes the report: the silent partial
	// merge is gone by construction, not by patching the fold. Disabled
	// local groups are skipped (they publish nothing — lifecycle silence);
	// the fold loop below skips the held groups too, and marking them
	// folded keeps #145's opt-in-wall line from double-reporting a group
	// whose real defect is already named.
	holds, err := localGroupNonLocalHoldings(tx)
	if err != nil {
		return nil, err
	}
	heldOrder := []int64{}
	heldNames := map[int64]string{}
	heldMembers := map[int64][]string{}
	for _, h := range holds {
		if !h.GroupEnabled {
			continue
		}
		if _, ok := heldMembers[h.GroupID]; !ok {
			heldOrder = append(heldOrder, h.GroupID)
			heldNames[h.GroupID] = h.GroupName
		}
		heldMembers[h.GroupID] = append(heldMembers[h.GroupID], h.ModelName)
	}
	for _, gid := range heldOrder {
		line := fmt.Sprintf(
			"Group %s is not shareable: non-local member(s) %s — remove them or re-point their backends to local engines",
			heldNames[gid], strings.Join(heldMembers[gid], ", "))
		problems = append(problems, line)
		state[gid] = GroupPublishState{Problem: line}
		folded[gid] = true
	}

	for _, g := range groups {
		if _, held := heldMembers[g.id]; held {
			continue // #217: held whole above — publishes nothing
		}
		folded[g.id] = true
		priceIn, priceOut, cacheRe, cacheWr := g.priceIn, g.priceOut, g.priceCacheRe, g.priceCacheWr
		if src, ok := sources[g.id]; ok {
			// #145: the group picked a hub price — the entry carries that
			// member's price and the uniformity requirement lifts. The
			// source need not be shareable and need not be enabled: the
			// price is the operator's label (decision 7), always a real
			// member price; membership is what the source query enforces.
			priceIn, priceOut, cacheRe, cacheWr = src.in, src.out, src.cacheRead, src.cacheWrite
		} else if !g.priceUniform {
			line := fmt.Sprintf(
				"Group %s members have different prices — align them or pick one member as the hub price", g.name)
			problems = append(problems, line)
			state[g.id] = GroupPublishState{Problem: line}
			continue
		}
		entries = append(entries, spokePublishEntry{
			groupName: g.name,
			groupID:   g.id,
			model: CatalogShareableModel{
				Name: g.name, UpstreamModel: g.name,
				PriceIn: priceIn, PriceOut: priceOut,
				PriceCacheRead: cacheRe, PriceCacheWrite: cacheWr,
				ContextLength: g.minContext, BenchTokPerS: g.minBench,
				// Capacity publishes the SUM over the online members that
				// declared a limit, not the conservative min (#216): the hub
				// sees what the pool can serve right now instead of the
				// weakest sibling's limit. Every other merged number on this
				// entry stays a min fold, and the fast-pass gate keeps
				// reading minConc.
				ConcurrencyLimit: g.sumConc, BusyThresholdPct: g.minBusy,
				MaxTokensCap: g.minCap, MaxTokensDefault: g.minDefault,
				FastpassMode: g.mode, FastpassSchedule: g.schedule,
				FastpassLimit: g.minLimit, FastpassSlots: g.minSlots,
				// Server-owned fold (#47): the merged entry may only claim
				// the whole pool is the relay's own if EVERY shareable
				// member is — one owned member would bill the hub's
				// consumer for capacity whose owner earns nothing.
				ServerOwned: g.serverOwned,
				// Modality fold (#147): the union over the shareable
				// members, so the hub's input gate admits what this box's
				// own gate would — a pool with one image-capable member
				// publishes image input instead of text.
				InputModalities: g.inMods, OutputModalities: g.outMods,
			},
		})
		state[g.id] = GroupPublishState{Published: true}
	}

	// #145: the silent wall made visible — an enabled group whose eligible
	// members are none of them Share=all used to vanish from the frame
	// without a word. It gets an actionable line here (and a held state in
	// the report), so the operator sees exactly why the group is missing.
	// Members that are merely DOWN never reach this query (they are not
	// eligible) and the group stays silent — a transient serving state,
	// not a misconfiguration.
	unshared, err := spokeUnsharedGroups(tx)
	if err != nil {
		return nil, err
	}
	for _, ug := range unshared {
		if folded[ug.id] {
			continue // publishes from its shareable members — the unshared
			// ones simply do not join the merged entry
		}
		line := fmt.Sprintf(
			"Group %s has no member set to Share=all — share a member to publish the group", ug.name)
		problems = append(problems, line)
		state[ug.id] = GroupPublishState{Problem: line}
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
				line := fmt.Sprintf(
					"%d shared entries share the name %s — rename so each shared name is unique", n, name)
				problems = append(problems, line)
				// #145: a GROUP entry dropped for a duplicate name is
				// held, not published — flip its report state to the
				// same line (a plain model's drop carries no group state).
				for _, e := range entries {
					if e.groupID != 0 && e.model.Name == name {
						state[e.groupID] = GroupPublishState{Problem: line}
					}
				}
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
	return &PublishReport{Models: out, Problems: problems, Groups: state}, nil
}

// spokeShareableGroup is one enabled local group flattened over its
// SHAREABLE eligible members (fed_visibility='all', model and backend
// enabled, local backend): exactly the members a hub request may reach,
// so exactly the set the merged entry must describe. id is the group's
// row id — the publish report keys its per-group verdicts by it (#145).
type spokeShareableGroup struct {
	id           int64
	name         string
	priceUniform bool
	priceIn      int64
	priceOut     int64
	priceCacheRe int64
	priceCacheWr int64
	minContext   int64
	minBench     float64
	// minConc is the conservative concurrency fold: the min over the stated
	// limits of ALL shareable members (offline included). The fast-pass
	// honesty pass gates on it (#216 decision 1 — a fast-pass claim must be
	// one EVERY member honors), and it stays the merged concurrency for
	// every purpose except the published capacity field.
	minConc int64
	// sumConc (#216) is the PUBLISHED capacity: the unweighted sum of the
	// limits stated by the members whose backend is ONLINE (`online`
	// predicate; nil = every member counts). The two aggregates answer
	// different questions and are meant to diverge: minConc asks "what can
	// every member guarantee?" (the fast-pass gate), sumConc asks "how much
	// can the pool serve right now?" (the published ConcurrencyLimit). An
	// offline member drops out of the sum — its capacity is not on offer
	// right now, #172's modality rule applied to the capacity number — and a
	// member that never stated a limit (legacy 0) contributes nothing
	// either; when nobody states one the sum stays 0, exactly like minConc.
	// Weights are deliberately ignored: a weight skews request distribution,
	// not capacity.
	sumConc int64
	minBusy int64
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
	// modality fold (#147): the UNION over the shareable members' declared
	// pairs, published as the merged entry's declaration. Union (not the
	// conservative min/AND the numbers use) is deliberate: it is the same
	// fold this box's own catalog and input gate already apply to the group
	// (store.UnionModalities over eligible members), so the hub and the spoke
	// agree about what the pooled name IS. The raw
	// stored CSVs accumulate in inCSVs/outCSVs and fold once at the end.
	//
	// #172: only members whose engine passed the `online` gate are collected.
	// A capability that lives only on an offline member is not on offer, so it
	// must not widen the published name — the hub would advertise it, admit
	// the traffic, and the spoke would have nowhere to send it. This is the
	// ONE place the published copy and the local fold diverge for MODALITIES;
	// #216 adds a second, deliberate divergence for the concurrency NUMBER
	// (the published capacity is the sum over online members that declare a
	// limit, while the local fold and the fast-pass gate still read the min).
	// The local gate reads stored rows and still admits the modality (the
	// member walk then refuses 503), while the hub's narrowed copy refuses
	// 400 at its gate.
	inCSVs  []string
	outCSVs []string
	inMods  []string
	outMods []string
}

// spokeShareableGroups lists the spoke's groups that have at least one
// shareable eligible member, merged per group. A group with no shareable
// member is absent here — spokeUnsharedGroups tells the caller whether
// that absence is the opt-in wall (#145's problem line) or members that
// are merely down (silence, by design). A group whose members are all
// disabled drops out with them (the same "advertised ⇔ resolvable" rule
// ListPublicCatalog applies locally). Takes dbExec so SpokePublishReport
// can read it on its snapshot tx (#136).
//
// The per-member `NOT (syntheticWhereB)` exclusion is no longer a silent
// shrink (#217): SpokePublishReport runs the whole-or-not-at-all hold
// BEFORE this fold, on the same predicate over the same live rows
// (localGroupNonLocalHoldings), so every group whose members this WHERE
// would drop is already held and reported. The filter stays as the
// isolation belt-and-braces — a merged entry can never carry a borrowed
// member's capacity even if the hold pass were ever edited away.
//
// `online` (#172) gates which members contribute to the modality union; nil
// counts every member. Since #216 it also gates the published capacity sum
// (an offline member's capacity is not on offer right now); it changes
// nothing else — see SpokePublishReport.
func spokeShareableGroups(q dbExec, online func(backendID int64) bool) ([]spokeShareableGroup, error) {
	rows, err := q.Query(`SELECT g.id, g.name, m.backend_id, m.price_in, m.price_out,
		m.price_cache_read, m.price_cache_write, m.context_length, m.bench_tok_per_s,
		m.concurrency_limit, m.busy_threshold_pct, m.max_tokens_cap, m.max_tokens_default,
		m.fastpass_mode, m.fastpass_schedule, m.fastpass_limit, m.fastpass_slots,
		(b.owner_user_id IS NULL), m.input_modalities, m.output_modalities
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
		var backendID int64
		var priceIn, priceOut, cacheRe, cacheWr, ctx, conc, busy int64
		var bench float64
		var capV, defV int64
		var fpMode, fpSchedule string
		var fpLimit, fpSlots int64
		var serverOwned int
		var inCSV, outCSV string
		if err := rows.Scan(&id, &name, &backendID, &priceIn, &priceOut, &cacheRe, &cacheWr,
			&ctx, &bench, &conc, &busy, &capV, &defV,
			&fpMode, &fpSchedule, &fpLimit, &fpSlots, &serverOwned, &inCSV, &outCSV); err != nil {
			return nil, err
		}
		// #172: an offline member is still a member — it keeps the group's
		// price/context/etc. fold exactly as before — but its declared
		// capabilities are not on offer right now, so they stay out of the
		// union, and out of the published capacity sum (#216: capacity
		// answers "what can the pool serve right now?"). A nil predicate
		// means no health cache is wired.
		live := online == nil || online(backendID)
		// #216: the capacity sum counts an online member only when it STATES
		// a limit — a legacy 0 (never stated) is not on offer, and the sum
		// is unweighted (a weight skews distribution, not capacity).
		concSum := int64(0)
		if live && conc > 0 {
			concSum = conc
		}
		var inCSVs, outCSVs []string
		if live {
			inCSVs, outCSVs = []string{inCSV}, []string{outCSV}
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
				id: id, name: name, priceUniform: true,
				priceIn: priceIn, priceOut: priceOut,
				priceCacheRe: cacheRe, priceCacheWr: cacheWr,
				minContext: ctx, minBench: bench,
				minConc: conc, sumConc: concSum, minBusy: busy,
				minCap: capV, minDefault: defV,
				mode: representableMode(fpMode), schedule: fpSchedule,
				scheduleOK: true,
				minLimit:   fpLimit, minSlots: fpSlots,
				serverOwned: serverOwned != 0,
				inCSVs:      inCSVs, outCSVs: outCSVs,
			})
			continue
		}
		e := &out[g]
		if serverOwned == 0 {
			e.serverOwned = false // AND-fold: one owned member kills the claim
		}
		// Modality fold (#147): union, so a member that gained a modality
		// widens the pooled name — the same direction the local group view
		// takes. Collected raw and folded once after the loop. #172: an
		// offline member contributes nothing (inCSVs is empty for it).
		e.inCSVs = append(e.inCSVs, inCSVs...)
		e.outCSVs = append(e.outCSVs, outCSVs...)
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
		// #216: capacity accumulates over the ONLINE members that stated a
		// limit; the min fold above stays the fast-pass gate's aggregate.
		e.sumConc += concSum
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
		// Modality fold (#147): the union over the shareable members becomes
		// the merged entry's declared pair (empty fold = text, the same floor
		// the local group view applies).
		e.inMods, e.outMods = MergeModalities(e.inCSVs), MergeModalities(e.outCSVs)
		if e.minCap > 0 && e.minDefault > e.minCap {
			e.minDefault = 0
		}
		// The gate reads the MIN fold, never the published capacity sum
		// (#216 decision 1): a fast-pass claim may only advertise what EVERY
		// shareable member honors, and reported capacity and gate are meant
		// to diverge — summing the gate would admit more fast-pass traffic
		// than the weakest member can serve.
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

// groupPriceSources returns each enabled local group's hub-price source
// price (#145), keyed by group id. The membership join is the liveness
// check: a source that is no longer a member of its group has no row, and
// the group falls back to the uniform-price rule (UpdateGroup NULLs a
// dropped source in-tx and the FK clears a deleted model's row, so this
// join is belt-and-braces). The source's OWN state is deliberately not
// filtered: the price is the operator's label (decision 7) — a real member
// price even while its member is down or unshared.
func groupPriceSources(q dbExec) (map[int64]spokeSourcePrice, error) {
	rows, err := q.Query(`SELECT g.id, m.price_in, m.price_out,
		m.price_cache_read, m.price_cache_write
		FROM model_groups g
		JOIN model_group_members gm ON gm.group_id=g.id AND gm.model_id=g.price_model_id
		JOIN models m ON m.id=gm.model_id
		WHERE g.enabled=1 AND g.federated=0 AND g.price_model_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]spokeSourcePrice{}
	for rows.Next() {
		var p spokeSourcePrice
		var id int64
		if err := rows.Scan(&id, &p.in, &p.out, &p.cacheRead, &p.cacheWrite); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}

// spokeSourcePrice is a group's hub-price source member's price quadruple
// (micro-units), as groupPriceSources reads it (#145).
type spokeSourcePrice struct{ in, out, cacheRead, cacheWrite int64 }

// spokeUnsharedGroups lists the enabled local groups that have at least
// one eligible member (enabled model, enabled local backend, non-
// synthetic) NOT set to Share=all (#145's silent wall). The caller pairs
// this with the fold result: a group here that ALSO folded publishes from
// its shareable members (no line); a group here that did NOT fold gets the
// actionable "no member set to Share=all" line. A group whose members are
// all down has no eligible members and stays absent — silence, by design
// (the lifecycle rule: a group that cannot serve is not advertised, and
// its state is transient, not a misconfiguration). fed_visibility is NOT
// NULL (0011), so the <> 'all' test is null-safe.
func spokeUnsharedGroups(q dbExec) ([]spokeUnsharedGroup, error) {
	rows, err := q.Query(`SELECT DISTINCT g.id, g.name
		FROM model_groups g
		JOIN model_group_members gm ON gm.group_id=g.id
		JOIN models m ON m.id=gm.model_id
		JOIN backends b ON b.id=m.backend_id
		WHERE g.enabled=1 AND g.federated=0 AND m.enabled=1 AND b.enabled=1
			AND NOT (` + syntheticWhereB + `) AND m.fed_visibility <> 'all'
		ORDER BY g.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []spokeUnsharedGroup
	for rows.Next() {
		var g spokeUnsharedGroup
		if err := rows.Scan(&g.id, &g.name); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// spokeUnsharedGroup is one enabled local group with at least one eligible
// member that is not Share=all (see spokeUnsharedGroups).
type spokeUnsharedGroup struct {
	id   int64
	name string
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
