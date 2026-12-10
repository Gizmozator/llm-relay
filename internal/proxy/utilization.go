// Agent-facing utilization: "is this model free right now?" Built from the
// same pieces the dashboard uses — in-flight counts, the health cache and
// busy-time buckets — but always unscoped: whether the server is free is
// global truth, not per-user state (plan decision: no per-user scoping
// here). Served as REST (/v1/utilization) and as one MCP tool.
package proxy

import (
	"context"
	"database/sql"
	"log"
	"math"
	"net/http"
	"sort"
	"time"

	"llm-relay/internal/store"
)

// utilWindowMinutes is the averaging window for utilization_pct: long enough
// to not be twitchy, short enough to answer "free now" (plan decision 4).
const utilWindowMinutes = 5

// busyPctThreshold is the default mean-busy percentage at or above which a
// model counts as busy even when the concurrency limit is unset or not
// reached; a model's busy_threshold_pct (0 = unset) overrides it.
const busyPctThreshold = 80.0

// ModelStatus is one model's delegation-readiness snapshot. ID keys the
// row: group members share a name by design, so two same-name rows can
// legitimately report different status (different backends) and the
// consumer needs the physical row id to tell them apart.
type ModelStatus struct {
	ID               int64   `json:"id"`
	Name             string  `json:"name"`
	Online           bool    `json:"online"`
	Draining         bool    `json:"draining"`
	Active           int     `json:"active"`
	ConcurrencyLimit int64   `json:"concurrency_limit"`
	UtilizationPct   float64 `json:"utilization_pct"`
	// MaxTokensCap is the row's per-request output ceiling (#37), omitted
	// when unset so the payload shape stays stable for consumers that
	// predate it. An agent sizes max_tokens against it; a pool row carries
	// the MIN over its accepting members (0 = unset never wins over a
	// stated cap — the merged number is one every accepting member honors).
	MaxTokensCap int64 `json:"max_tokens_cap,omitempty"`
	// Queued is how many requests wait for a slot on this row's admission
	// gate right now (ticket #33; 0 when no gate or nothing waiting). Active
	// counts requests in the system — running AND queued — so the honest
	// running count is active − queued.
	Queued int `json:"queued"`
	// FastpassArmed marks the priority window open on this row (a priority
	// stream running or one ending within the idle window): while armed the
	// effective limit is fastpass_limit (when set). Omitted when false to
	// keep the payload shape stable for consumers that predate #33.
	FastpassArmed bool `json:"fastpass_armed,omitempty"`
	// Status is the derived verdict: "offline" (backend unreachable),
	// "draining" (admin is shutting the backend down: finish existing
	// sessions, start none), "busy" (all slots in use or mean busy at or
	// above the model's threshold, default 80 %), else "free". For a pool
	// row "busy" means EVERY servable member sits at or above its own
	// threshold (one free member can still take the session), and
	// UtilizationPct is the MAX per-member load — each member's ROW-keyed
	// busy (the physical row that served, group-name sessions included) —
	// not a pool-wide sum.
	Status string `json:"status"`
	// Group names the ENABLED model group this row is a member of (#158),
	// so a consumer can read a member row as a child of its pool instead of
	// an independent consumer: the group row's UtilizationPct is the MAX
	// per-member load, never a sum of the members, so a member's figure is
	// one reading of the same pool, not a second one. Additive — the member
	// row is NOT removed or merged away (the payload is public: agents and
	// the MCP check_utilization tool read it, and a member a provider pool
	// exposes stays reachable by its own name). Omitted on pool rows (they
	// ARE the group), on rows in no enabled group, and — on the non-admin
	// view — on a member whose group this viewer cannot reach (a disabled
	// group advertises no pool row, so naming it would point at a name the
	// catalog does not serve).
	Group string `json:"group,omitempty"`
}

// deriveStatus is the verdict switch for PHYSICAL rows — the admin's
// per-backend listing and the public standalone rows — judging ONE row's
// own readings: offline (backend unreachable) beats draining (nothing
// accepting new sessions) beats busy-by-slots, busy-by-mean-busy, else
// free. Pool rows do NOT come through here: a pool's busy case folds
// group-wide semantics inline (every slot across the pool in use, or
// EVERY member at or above its own threshold), which is not a single
// row's pct/thr verdict.
func deriveStatus(online, draining bool, active int, limit int64, pct, thr float64) string {
	switch {
	case !online:
		return "offline"
	case draining:
		return "draining"
	case limit > 0 && int64(active) >= limit:
		return "busy"
	case pct >= thr:
		return "busy"
	default:
		return "free"
	}
}

// groupMembershipByModel maps each member model id to the name of the group
// it belongs to, for the given groups (#158). ONE members query for every
// group — ticket #40's N+1 guard: a group deleted between the group read and
// this one simply has no member rows. A member whose model row no longer
// resolves is skipped. The singular name is sound because model_group_members
// has model_id UNIQUE (one group per model, no nesting — see
// docs/workflows/model-groups.md), so a row belongs to at most one group.
func groupMembershipByModel(db *sql.DB, groups []store.Group) (map[int64]string, error) {
	out := map[int64]string{}
	if len(groups) == 0 {
		return out, nil
	}
	ids := make([]int64, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, g.ID)
	}
	membersByGroup, err := store.GroupMembersByIDs(db, ids)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		for _, mem := range membersByGroup[g.ID] {
			if mem.Model != nil {
				out[mem.Model.ID] = g.Name
			}
		}
	}
	return out, nil
}

// Utilization builds the payload shared by GET /v1/utilization and the MCP
// check_utilization tool. adminView selects the row list: admins get the
// physical rows (internal wiring included); non-admin keys get the
// ADVERTISED catalog — synthetic pool rows for enabled groups (negative
// ids, same convention as the dashboard live view) plus the public rows
// /v1/models actually serves. The busy/series math is always global, so a
// public model's numbers never depend on the caller's role.
func (h *Handler) Utilization(ctx context.Context, adminView bool) (map[string]any, error) {
	backends, err := store.ListBackends(h.DB)
	if err != nil {
		return nil, err
	}
	models, err := store.ListModels(h.DB)
	if err != nil {
		return nil, err
	}
	// Mean busy % per model: total busy ms / elapsed window ms. The
	// divisor is the FIXED window length minus the still-running part of
	// the last bucket — BusyByModel's final bucket is the current minute,
	// and busy time can only have accumulated up to now, so dividing by
	// the full window would under-report by up to a minute's worth and
	// could keep a saturated model under the busy threshold. Values may
	// exceed 100 % (parallel streams stack); that is the intended
	// semantics, so no clamp. Mirrors BusyByModel's window-start math.
	now := time.Now()
	// ONE window query (#40 ocr round); only the ROW-keyed view is read —
	// and via BusyByModelRows (ocr round), so busyBuckets skips building
	// the name-keyed series entirely (the old BusyWindows call paid a
	// per-name []int64 + sort per distinct requested name, discarded on
	// return). The pool synthesis used to consume the name-keyed twin and
	// split the group-name bucket equally across members, but that
	// attribution is strictly weaker (scan2 #56): a group request's usage
	// row carries the SERVING member's model_id, so the row-keyed map
	// already attributes group traffic per member — and unlike the
	// name-keyed bucket it does not fold duplicate-name members into one
	// entry (their combined busy landed on the first twin while the rest
	// sat at share/N, so allBusy could never fire for a same-name pool —
	// a saturated pool reporting "free").
	rowBusy, err := store.BusyByModelRows(ctx, h.DB, &store.UsageFilter{AllUsers: true}, now, utilWindowMinutes)
	if err != nil {
		return nil, err
	}
	start := now.UTC().Truncate(time.Minute).Add(-time.Duration(utilWindowMinutes-1) * time.Minute)
	elapsedMS := math.Max(float64(now.Sub(start).Milliseconds()), 1)
	// Row-keyed math (#40): busy is attributed to the PHYSICAL row that
	// served (usage_log.model_id for completed work, Stream.ModelID for
	// in-flight), matching how Active is already row-keyed. Credit streams
	// still running: their usage row only exists once they complete, so
	// without this a long request reads as idle until the moment it
	// finishes (dip-then-retroactive-peak in the graph).
	rowSeries := map[int64][]int64{}
	for id, vals := range rowBusy {
		rowSeries[id] = vals
	}
	for id, since := range h.Flight.BusySinceByRow(0) {
		vals, ok := rowSeries[id]
		if !ok {
			vals = make([]int64, utilWindowMinutes)
			rowSeries[id] = vals
		}
		FoldBusyWindows(vals, start, since, now)
	}
	rowPct := map[int64]float64{}
	for id, vals := range rowSeries {
		var total int64
		for _, ms := range vals {
			total += ms
		}
		rowPct[id] = float64(total) / elapsedMS * 100
	}

	status := h.Health.Status(ctx, backends)
	draining := map[int64]bool{}
	for _, b := range backends {
		draining[b.ID] = b.Draining
	}
	// Keyed by physical row id: with same-name group members a name-keyed
	// count would show the whole pool total on every member row and the
	// per-row busy check below (Active >= ConcurrencyLimit) would fire
	// spuriously.
	active := h.Flight.SnapshotByModel(0)
	// One batch queue read for the whole poll (ticket #33 reviewer round,
	// finding 10): a single lock acquisition for every row instead of one
	// per row. Rows that never queued are simply absent from the map.
	gateIDs := make([]int64, 0, len(models))
	for _, m := range models {
		gateIDs = append(gateIDs, m.ID)
	}
	snaps := h.queueSnapshots(gateIDs, 0)

	out := []ModelStatus{}
	if adminView {
		// #158: annotate each physical row with the ENABLED group it is a
		// member of, so a consumer reads a member row as a child of its
		// pool instead of an independent consumer. ONE members query for
		// every enabled group (ticket #40's N+1 guard). A member of a
		// DISABLED group stays unannotated: the group advertises no pool
		// row, so naming it would point at a name the catalog does not
		// serve.
		groups, err := store.ListGroups(h.DB)
		if err != nil {
			return nil, err
		}
		enabled := make([]store.Group, 0, len(groups))
		for _, g := range groups {
			if g.Enabled {
				enabled = append(enabled, g)
			}
		}
		memberGroup, err := groupMembershipByModel(h.DB, enabled)
		if err != nil {
			return nil, err
		}
		// Admin: physical rows, unchanged (IDs, per-row wiring, sort).
		for _, m := range models {
			if !m.Enabled {
				continue
			}
			ms := ModelStatus{
				ID:               m.ID,
				Name:             m.Name,
				Active:           active[m.ID],
				ConcurrencyLimit: m.ConcurrencyLimit,
				MaxTokensCap:     m.MaxTokensCap,
				UtilizationPct:   math.Round(rowPct[m.ID]*10) / 10,
				Group:            memberGroup[m.ID],
			}
			ms.Queued, ms.FastpassArmed = snaps[m.ID].Queued, snaps[m.ID].Armed
			ms.Online = status[m.BackendID].Online
			ms.Draining = draining[m.BackendID]
			// Mean-busy threshold: per-model admin setting, 0 = default.
			thr := m.BusyThresholdPct
			if thr <= 0 {
				thr = int64(busyPctThreshold)
			}
			ms.Status = deriveStatus(ms.Online, ms.Draining, ms.Active,
				m.ConcurrencyLimit, ms.UtilizationPct, float64(thr))
			out = append(out, ms)
		}
	} else {
		// Non-admin keys get the ADVERTISED catalog — the names /v1/models
		// actually serves (ListPublicCatalog) — because the agent guide
		// tells agents to check_utilization before delegating to a listed
		// name, and group membership forces every member row internal:
		// filtering physical rows alone would answer zero rows for every
		// group name. Mirrors the dashboard live view's synthesis.
		backendOn := map[int64]bool{}
		for _, b := range backends {
			backendOn[b.ID] = b.Enabled
		}
		groups, err := store.ListGroups(h.DB)
		if err != nil {
			return nil, err
		}
		// ONE members query for every enabled group (ticket #40, same N+1
		// as the live poll): a group deleted between the two reads simply
		// has no member rows and renders nothing, as the old ErrNotFound
		// skip did.
		groupIDs := make([]int64, 0, len(groups))
		for _, g := range groups {
			if g.Enabled {
				groupIDs = append(groupIDs, g.ID)
			}
		}
		membersByGroup, err := store.GroupMembersByIDs(h.DB, groupIDs)
		if err != nil {
			return nil, err
		}
		// #158: model id → the group whose pool row is EMITTED for it. Built
		// inside the pool loop below and scoped to emitted pools only: a
		// member of a group this viewer cannot reach (disabled, or enabled
		// with no servable member) stays unannotated, so the public payload
		// never names a group the catalog does not serve.
		memberGroup := map[int64]string{}
		poolNames := map[string]bool{}
		for _, g := range groups {
			if !g.Enabled {
				continue // a disabled group is not advertised
			}
			members := membersByGroup[g.ID]
			var limit int64
			unknown := false
			// Pool output cap (#37): min over ACCEPTING members' stated caps,
			// 0 = unset never wins over a stated value — the merged number is
			// one every accepting member honors, so an agent sizing max_tokens
			// against it cannot overshoot whichever member serves.
			var poolCap int64
			servable := false
			online := false
			accepting := false // a servable member actually taking new sessions
			poolActive := 0
			poolQueued := 0
			poolArmed := false
			// Per-servable-member load, ROW-keyed (scan2 #56): rowPct
			// attributes busy to the physical row that served — group
			// sessions included (their usage rows carry the serving
			// member's model_id), so no group-share split is needed and
			// duplicate-name members each carry their own load instead of
			// folding into one name bucket the first twin claims.
			var memPct []float64
			var memThr []int64
			for _, mem := range members {
				if mem.Model == nil || mem.Backend == nil {
					continue
				}
				memServable := mem.Model.Enabled && !mem.Model.PricePending &&
					backendOn[mem.Backend.ID]
				if !memServable {
					continue // cannot take work: not part of the verdict
				}
				servable = true
				// Reachability of THIS member: online and not draining. The
				// busy verdict and the slot math must count only members that
				// can actually take work. An enabled-but-offline (or draining)
				// member receives no traffic, so its pct is ~share (≈0): left
				// in memPct it flips allBusy=false, so a pool whose ONLY
				// accepting member is saturated is reported "free" — the wrong
				// answer for an agent deciding where to delegate. Its
				// ConcurrencyLimit would also inflate `limit`, under-firing the
				// poolActive>=limit busy signal. online/accepting still reflect
				// every servable member (they drive the offline/draining
				// status); only the verdict inputs and slot math are restricted
				// to accepting members.
				memOnline := status[mem.Backend.ID].Online
				memAccepting := memOnline && !draining[mem.Backend.ID]
				if memOnline {
					online = true
					if memAccepting {
						accepting = true
					}
				}
				if !memAccepting {
					continue // cannot take work: not in the verdict or slot math
				}
				poolActive += active[mem.Model.ID]
				poolQueued += snaps[mem.Model.ID].Queued
				poolArmed = poolArmed || snaps[mem.Model.ID].Armed
				limit += mem.Model.ConcurrencyLimit
				if mem.Model.ConcurrencyLimit == 0 {
					unknown = true
				}
				if mem.Model.MaxTokensCap > 0 && (poolCap == 0 || mem.Model.MaxTokensCap < poolCap) {
					poolCap = mem.Model.MaxTokensCap
				}
				pct := rowPct[mem.Model.ID]
				mthr := mem.Model.BusyThresholdPct
				if mthr <= 0 {
					mthr = int64(busyPctThreshold)
				}
				memPct = append(memPct, pct)
				memThr = append(memThr, mthr)
			}
			if !servable {
				continue // nothing servable: the catalog does not advertise it either
			}
			// #158: this pool's row is emitted, so its members are reachable
			// by name — record each member's group so the standalone-row loop
			// below annotates a public member (expose_members) as a child of
			// this pool. Every member is recorded, not just the accepting
			// ones: the annotation is membership, and a member that is merely
			// offline still has its own reachable row.
			for _, mem := range members {
				if mem.Model != nil {
					memberGroup[mem.Model.ID] = g.Name
				}
			}
			if unknown {
				limit = 0 // any-unset ⇒ unknown, same rule as the live view
			}
			poolNames[g.Name] = true
			// Verdict: the pool can take work while ANY servable member is
			// below its OWN threshold (HRW routes there) — "busy" means
			// EVERY servable member sits at or above its own threshold.
			// UtilizationPct is the MAX per-member load (the most loaded
			// member), not a pool-wide sum.
			allBusy := true
			maxPct := 0.0
			for i, p := range memPct {
				if p > maxPct {
					maxPct = p
				}
				if p < float64(memThr[i]) {
					allBusy = false
				}
			}
			pct := math.Round(maxPct*10) / 10
			ms := ModelStatus{
				ID:               -g.ID, // negative = synthetic, same convention as the live view
				Name:             g.Name,
				Online:           online,
				Draining:         !accepting, // nothing servable is actually accepting
				Active:           poolActive,
				ConcurrencyLimit: limit,
				MaxTokensCap:     poolCap,
				UtilizationPct:   pct,
				Queued:           poolQueued,
				FastpassArmed:    poolArmed,
			}
			switch {
			case !ms.Online:
				ms.Status = "offline"
			case ms.Draining:
				ms.Status = "draining"
			case limit > 0 && int64(poolActive) >= limit:
				ms.Status = "busy" // every slot across the pool is in use
			case allBusy:
				ms.Status = "busy"
			default:
				ms.Status = "free"
			}
			out = append(out, ms)
		}
		// Public standalone rows, same rules as ListPublicModels: enabled
		// model on an enabled backend, public visibility, not price-gated
		// (#59), same-name dedupe
		// keeping the ResolveTarget winner (all rows here are public, so
		// lowest id wins) — minus rows whose name an emitted pool row
		// carries (the group shadows them; the standalone cannot serve it).
		best := map[string]int64{}
		for _, m := range models {
			if !m.Enabled || m.PricePending || m.Visibility != "public" || !backendOn[m.BackendID] {
				continue
			}
			if id, ok := best[m.Name]; !ok || m.ID < id {
				best[m.Name] = m.ID
			}
		}
		for _, m := range models {
			if !m.Enabled || m.PricePending || m.Visibility != "public" || !backendOn[m.BackendID] {
				continue
			}
			if poolNames[m.Name] || best[m.Name] != m.ID {
				continue
			}
			ms := ModelStatus{
				ID:               m.ID,
				Name:             m.Name,
				Active:           active[m.ID],
				ConcurrencyLimit: m.ConcurrencyLimit,
				MaxTokensCap:     m.MaxTokensCap,
				UtilizationPct:   math.Round(rowPct[m.ID]*10) / 10,
				// #158: a public member of an emitted pool (expose_members)
				// is annotated with its group; a plain standalone row is not
				// (memberGroup lookup misses → "" → omitted).
				Group: memberGroup[m.ID],
			}
			ms.Queued, ms.FastpassArmed = snaps[m.ID].Queued, snaps[m.ID].Armed
			ms.Online = status[m.BackendID].Online
			ms.Draining = draining[m.BackendID]
			thr := m.BusyThresholdPct
			if thr <= 0 {
				thr = int64(busyPctThreshold)
			}
			ms.Status = deriveStatus(ms.Online, ms.Draining, ms.Active,
				m.ConcurrencyLimit, ms.UtilizationPct, float64(thr))
			out = append(out, ms)
		}
	}
	// Name order with an id tie-break: same-name group members otherwise
	// land in an unspecified order (ListModels guarantees only ORDER BY
	// name), which would make the row list unstable across calls.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})

	return map[string]any{
		"window_minutes": utilWindowMinutes,
		"models":         out,
	}, nil
}

// UtilizationREST serves GET /v1/utilization (relay port, sk-key auth).
func (h *Handler) UtilizationREST(w http.ResponseWriter, r *http.Request) {
	_, user, err := h.authKey(r)
	if err != nil {
		authError(w, err)
		return
	}
	payload, err := h.Utilization(r.Context(), user.Role == "admin")
	if err != nil {
		log.Printf("relay: /v1/utilization failed: %v", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, payload)
}
