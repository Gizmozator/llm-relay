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
	plain, err := ListSpokeShareable(db)
	if err != nil {
		return nil, nil, err
	}
	entries := make([]spokePublishEntry, 0, len(plain))
	for _, m := range plain {
		entries = append(entries, spokePublishEntry{model: m})
	}

	groups, err := spokeShareableGroups(db)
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
}

// spokeShareableGroups lists the spoke's groups that have at least one
// shareable eligible member, merged per group. A group with no shareable
// member is simply absent (nothing was opted in — not a problem line); a
// group whose members are all disabled drops out with them (the same
// "advertised ⇔ resolvable" rule ListPublicCatalog applies locally).
func spokeShareableGroups(db *sql.DB) ([]spokeShareableGroup, error) {
	rows, err := db.Query(`SELECT g.id, g.name, m.price_in, m.price_out,
		m.price_cache_read, m.price_cache_write, m.context_length, m.bench_tok_per_s,
		m.concurrency_limit, m.busy_threshold_pct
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
		if err := rows.Scan(&id, &name, &priceIn, &priceOut, &cacheRe, &cacheWr,
			&ctx, &bench, &conc, &busy); err != nil {
			return nil, err
		}
		if busy == 0 {
			busy = 80 // column default (cf. UpsertFedModel): explicit before merging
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
			})
			continue
		}
		e := &out[g]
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
	}
	return out, rows.Err()
}
