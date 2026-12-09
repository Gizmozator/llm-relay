// Materialization (plan 2026-11-22-relay-federation, task 3): a peer's
// advertised catalog becomes ordinary rows in the local catalog — models on
// a synthetic backend (peer://<id>, or hub://federation on a spoke), and,
// on a spoke, the hub's federated groups as federated-marked group rows.
// From here on the whole existing machinery (HRW affinity, health, drain,
// /v1/models, metering) treats federated models exactly like local ones.
//
// Collision policy (plan): a shared model whose name collides with a local
// group name or a local (non-peer) public model name is NOT materialized —
// skipped with a logged warning; the serving admin resolves it by renaming
// on their side. Two peers advertising the same name is fine (distinct
// synthetic backends — that is the grouping use case).
//
// Lifecycle: catalog frame → ensure backend (enabled) + upsert models +
// prune absent names; channel died → disable backends (rows stay, model ids
// survive the reconnect); peer deleted → backend + rows removed.
package fed

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"sync"

	"llm-relay/internal/store"
)

type materializer struct {
	db   *sql.DB
	logf func(string, ...any)
	// mu serializes materialization across channels. Each channel reads
	// frames on its own goroutine, and the hub's canonical-name uniquifier
	// is a read-then-write (check taken, then upsert) — two spokes pushing
	// the same owner+name in the same instant must not both claim the same
	// name (models.name is only unique per backend, so nothing else stops
	// the duplicate). One relay process, one mutex: cheap and total.
	mu sync.Mutex
}

// peerBackend applies one spoke's catalog frame on the hub. Under hub-side
// global naming every spoke-origin row is materialized under the hub's
// canonical federation name <own-slug>/<peer-owner>/<model> (uniquified),
// with the spoke's plain frame name kept as the alias — the wire name the
// hub rewrites forwarded requests to when it tunnels them back to that
// spoke. Stamping failures fall back to the plain name (today's shape) for
// that frame; the next frame migrates.
func (m *materializer) peerBackend(peerID int64, peerName string, cat *Catalog) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := store.EnsureSyntheticBackend(m.db, "federation: "+peerName,
		store.PeerBackendURL(peerID))
	if err != nil {
		m.logf("fed: materialize peer %d backend: %v", peerID, err)
		return
	}
	models, stamped := m.stampGlobal(b.ID, peerID, cat.Models)
	m.applyModels(b.ID, models, "", stamped)
	if err := store.SetBackendEnabled(m.db, b.ID, true); err != nil {
		m.logf("fed: enable peer %d backend: %v", peerID, err)
	}
}

// stampGlobal builds the hub's canonical federation name for every row of
// one spoke frame (hub-side global naming): <own-slug>/<peer-owner>/<name>,
// two-segment when the peer has no owner. Names are STABLE: a row that
// already carries a namespaced name keeps it (re-pushes never churn), only a
// new row — or a pre-namespacing row still named plain — gets a fresh
// candidate, uniquified -2/-3 past any row name/alias, any non-empty local
// group, and any name the hub's OWN shared rows will carry on spokes
// (LocalFederatedNames: spoke-share vs hub-local same owner+name). The
// stamped slice is a copy: the in-memory relay cache keeps the raw frame.
// Transient failures leave entries unstamped (plain name this frame, next
// frame migrates) — never a half-renamed backend. The bool reports whether
// the WHOLE frame was stamped: false makes the caller treat the frame as
// degraded (applyModels keeps existing rows and skips the prune — a
// degraded frame cannot name the rows already migrated, so it must never
// prune). An entry whose name-free check itself failed is DROPPED from the
// slice: its candidate is unverified and handing it out twice (two entries
// of one frame) would let the second upsert silently overwrite the first's
// row; the next frame retries it.
func (m *materializer) stampGlobal(backendID, peerID int64, models []CatalogModel) ([]CatalogModel, bool) {
	if models == nil {
		return nil, true
	}
	ownSlug, err := store.HubOwnSlug(m.db)
	if err != nil {
		m.logf("fed: own federation slug: %v (materializing plain names this frame)", err)
		return models, false
	}
	owner := ""
	p, err := store.PeerByID(m.db, peerID)
	if err != nil {
		// A lookup ERROR is transient, not "ownerless": stamping the
		// 2-segment name here would permanently mark the wrong name
		// stable once the next frame's alias match finds it — the
		// documented contract is "transient failures leave entries
		// unstamped", so the whole frame stays plain this frame.
		m.logf("fed: peer %d lookup: %v (materializing plain names this frame)", peerID, err)
		return models, false
	}
	if p.OwnerUserID != 0 {
		u, err := store.UserByID(m.db, p.OwnerUserID)
		if err != nil {
			m.logf("fed: peer %d owner lookup: %v (materializing plain names this frame)", peerID, err)
			return models, false
		}
		owner = u.Username
	}
	localBuilt, err := store.LocalFederatedNames(m.db, ownSlug)
	if err != nil {
		// Fail the frame like every sibling transient path above (scan-3
		// #138): with the local set missing, the uniquifier cannot see the
		// names the hub's OWN shared rows already carry on spokes, so a
		// colliding canonical name could be handed out — and a frame still
		// reported as fully stamped lets applyModels run the prune as if
		// it were authoritative.
		m.logf("fed: local federated-name set: %v (materializing plain names this frame)", err)
		return models, false
	}
	out := make([]CatalogModel, 0, len(models))
	stamped := true
	// Names handed out WITHIN this frame: the DB-side uniquifier cannot see
	// a name an earlier entry of the same frame just claimed (the upserts
	// run later, in applyModels), so two entries resolving to the same
	// candidate would both get it and the second upsert would silently
	// overwrite the first entry's row. Track every name this loop hands out.
	handed := map[string]bool{}
	for i := range models {
		cm := models[i]
		// The stamped copy carries the owner segment actually used, so
		// applyModels can hand it to the store's cross-owner alias guard.
		cm.Owner = owner
		candidate := store.FederatedName(ownSlug, owner, cm.Name)
		id, cur, found, err := store.PeerModelRowByName(m.db, backendID, candidate, cm.Name)
		if err != nil {
			m.logf("fed: name lookup for spoke model %q: %v (plain name this frame)", cm.Name, err)
			stamped = false
			out = append(out, cm)
			continue
		}
		if found && cur != cm.Name && !handed[cur] {
			cm.GlobalName = cur // already migrated (or uniquified earlier): stable
			handed[cur] = true
			out = append(out, cm)
			continue
		}
		exclude := int64(0)
		if found && cur == cm.Name {
			exclude = id // the pre-namespacing row being renamed: not a collision
		}
		final := candidate
		unverified := false
		for n := 2; ; n++ {
			taken, err := store.FedNameTaken(m.db, final, exclude)
			if err != nil {
				m.logf("fed: name-free check for %q: %v (dropping this entry this frame)", final, err)
				unverified = true
				break
			}
			if !taken && !localBuilt[final] && !handed[final] {
				break
			}
			if taken && final != candidate && !handed[final] && !localBuilt[final] {
				// A suffixed name this backend already carries is THIS entry's
				// own row from an earlier frame (#208: the sibling entry holds
				// the plain candidate, so the lookup above could not see past
				// it). Keep it instead of walking on to a fresh suffix — walking
				// on re-materialized the model under a new name every frame and
				// left the old row to the prune. Same arm builtName has.
				own, err := m.rowIsThisEntryOwn(backendID, final, cm.Name, exclude)
				if err != nil {
					m.logf("fed: own-row check for %q: %v (dropping this entry this frame)", final, err)
					unverified = true
					break
				}
				if own {
					break
				}
			}
			final = candidate + "-" + strconv.Itoa(n)
		}
		if unverified {
			// The candidate never passed its name-free check: it may be a
			// name another row (or an earlier entry of this frame) already
			// holds, and the upsert would overwrite that row instead of
			// uniquifying past it. Fail the ENTRY (not the name): drop it
			// this frame; the degraded prune keeps its existing row and the
			// next frame retries.
			stamped = false
			continue
		}
		cm.GlobalName = final
		handed[final] = true
		out = append(out, cm)
	}
	return out, stamped
}

// rowIsThisEntryOwn reports whether the suffixed candidate `final` on this
// backend is a row THIS frame entry was uniquified to on an earlier frame: a row
// named exactly `final` (not one merely answering to the plain name), and not
// the pre-namespacing row the caller is already renaming (exclude). The
// candidate is unique to its owner+name, and an earlier entry of the same frame
// would already be in the caller's `handed` set, so a suffixed name the DB
// reports as taken and that this frame has not handed out can only be this
// entry's own row — the walk must keep it rather than draw a fresh suffix, which
// would re-materialize the model under a new name every frame and leave the old
// row to the prune (#170's rule, needed on the stamped path for #208 because the
// sibling entry holds the plain candidate and shadows it from the lookup).
func (m *materializer) rowIsThisEntryOwn(backendID int64, final, plain string, exclude int64) (bool, error) {
	id, cur, found, err := store.PeerModelRowByName(m.db, backendID, final, plain)
	if err != nil {
		return false, err
	}
	return found && cur == final && id != exclude, nil
}

// namespacedName builds a federated name locally (ticket #24):
// <hub-slug>/<owner>/<model>, or <hub-slug>/<model> when the provider has no
// owner (backend owner NULL). An empty slug (a connection that has not been
// slugged yet) falls back to the plain name so a half-initialised connection
// never produces a leading-slash name. This is the OLD-HUB fallback: a frame
// carrying the hub's GlobalName is used verbatim instead. Names are BUILT
// here and never parsed back: a model name may itself contain '/', so the
// full string is the opaque key and the UI splits the first two segments for
// grouping. Delegates to store.FederatedName so the hub's uniquifier and the
// spoke's fallback can never drift apart.
func namespacedName(slug, owner, model string) string {
	return store.FederatedName(slug, owner, model)
}

// builtName resolves the canonical name for one spoke-side LOCAL build — the
// frameNames default branch: a frame that carries no GlobalName (an old hub,
// or a hub whose stamping never ran). Every other name construction in the
// tree consults store.FedNameTaken and walks -2/-3 past a taken candidate;
// this one used to hand the plain candidate out blind, so a collision was
// resolved by chance instead of by the convention:
//
//   - two entries of ONE frame building the same name shared one row: the
//     second entry's upsert matched the first's row by name and rewrote it in
//     place, so the first model's row silently took the second model's
//     upstream and prices (models.name is unique per backend, and the upsert
//     matches on name first, so nothing raised);
//   - a name already held by a row on ANOTHER synthetic backend materialized
//     as a second row under the same string, and name resolution can only
//     ever find one of them.
//
// The walk mirrors stampGlobal's convention exactly — same builder, same -2
// suffix, same "a row this entry already owns is not a collision" arms — so a
// name is chosen the same way on either side of the wire:
//
//   - a row this entry already owns on this backend KEEPS its name: the
//     candidate itself (already migrated) or a <candidate>-N this entry was
//     uniquified to on an earlier frame, found through the alias/wire name the
//     frame gives it. That is what makes a suffixed name STABLE across frames
//     instead of re-drawn on every push (a re-drawn name would leave the old
//     row to the prune and churn the model id);
//   - a candidate a LOCAL group or local public model owns is NOT suffixed
//     past: the documented collision policy is to skip and let the admin
//     rename, so localOwned reports it and the caller's FedModelCollision
//     check logs the usual warning;
//   - a DB failure is an error, never a guess: the caller keeps the previous
//     row and degrades the frame, so no prune runs on an unverified name.
//
// handed is the set of names this frame already handed out (the upserts run
// entry by entry, so a name the frame just claimed is invisible to the DB-side
// check until the next entry) — the same guard stampGlobal keeps.
func (m *materializer) builtName(backendID int64, slug string, cm CatalogModel,
	handed map[string]bool) (name string, localOwned bool, err error) {
	candidate := namespacedName(slug, cm.Owner, cm.Name)
	id, cur, found, err := store.PeerModelRowByName(m.db, backendID, candidate, cm.Name)
	if err != nil {
		return "", false, err
	}
	// The row this entry already owns: named exactly the candidate (already
	// migrated) or a <candidate>-N this entry was uniquified to. The variant
	// test is what keeps a sibling entry's row out of reach: two entries of one
	// frame may share the frame's plain name (so the alias arm below matches
	// whichever row landed first) while their candidates differ by owner.
	if found && cur != cm.Name && !handed[cur] && isBuiltVariant(cur, candidate) {
		handed[cur] = true
		return cur, false, nil
	}
	exclude := int64(0)
	if found && cur == cm.Name {
		exclude = id // the pre-namespacing row being renamed: not a collision
	}
	final := candidate
	for n := 2; ; n++ {
		taken, err := store.FedNameTaken(m.db, final, exclude)
		if err != nil {
			return "", false, err
		}
		if !taken && !handed[final] {
			break
		}
		if taken && final != candidate && !handed[final] {
			// A suffixed name this backend already carries is THIS entry's own
			// row from an earlier frame (the candidate is unique to its
			// owner+name, and an earlier entry of this frame would be in
			// handed) — keep it instead of walking on to a fresh suffix.
			own, err := m.rowIsThisEntryOwn(backendID, final, cm.Name, exclude)
			if err != nil {
				return "", false, err
			}
			if own {
				break
			}
		}
		if final == candidate {
			// The plain candidate is claimed. If a local group or local public
			// model owns it the answer is the documented skip, not a suffix:
			// hand the candidate back and let the caller's collision check say
			// why (and log it) exactly as before.
			if _, bad, cerr := store.FedModelCollision(m.db, final); cerr != nil {
				return "", false, cerr
			} else if bad {
				return final, true, nil
			}
		}
		final = candidate + "-" + strconv.Itoa(n)
	}
	handed[final] = true
	return final, false, nil
}

// isBuiltVariant reports whether row is a name this entry's candidate could
// legitimately have been uniquified to: the candidate itself, or the candidate
// with one -N suffix (never a deeper path or another owner's name).
func isBuiltVariant(row, candidate string) bool {
	if row == candidate {
		return true
	}
	rest, ok := strings.CutPrefix(row, candidate+"-")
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

// frameNames resolves the canonical name, compat alias and legacy plain
// name for one frame entry on THIS box:
//
//   - GlobalName present (hub-built canonical, relayed spoke-origin rows):
//     use it VERBATIM — that is what makes the string identical on the hub
//     and on every spoke, uniquify suffixes included. On a spoke the alias
//     stays empty: the hub serves the row under exactly this name, so the
//     canonical name IS the wire name. On the hub the alias is the frame's
//     plain name — the name the ORIGIN spoke serves it under, which the hub
//     rewrites forwarded requests back to.
//   - spoke side, no GlobalName (hub-local rows, or an old hub): build
//     <slug>/<owner>/<model> locally; the alias is the frame's plain name,
//     the name the hub serves it under. frameNames itself is a pure string
//     builder — the caller resolves a collision on this name through
//     builtName (#170).
//   - hub side, no GlobalName (stamping failed this frame): plain name, no
//     alias — today's shape, the next frame migrates.
//
// The legacy name (the frame's plain name, when it differs from the
// canonical) lets the upsert migrate a pre-namespacing row in place.
func frameNames(slug string, cm CatalogModel) (canonical, alias, legacy string) {
	switch {
	case slug == "" && cm.GlobalName != "": // hub side, hub-built
		return cm.GlobalName, cm.Name, cm.Name
	case slug == "": // hub side, unstamped frame
		return cm.Name, "", ""
	case cm.GlobalName != "": // spoke side, verbatim
		return cm.GlobalName, "", cm.Name
	default: // spoke side, local build
		return namespacedName(slug, cm.Owner, cm.Name), cm.Name, cm.Name
	}
}

// hubFrame applies one frame of one hub's merged catalog on a spoke, keyed to
// the hub connection it arrived on (ticket #24): Origin 0 lands on that
// connection's hub://c<conn> backend (and carries the groups), Origin A
// (another spoke's relayed entries) lands on peer://c<conn>.<A>. Relayed
// entries carry the hub's global name and are materialized under it
// VERBATIM; hub-local entries are namespaced <slug>/<owner>/<model> with the
// frame's plain name kept as the alias, so two hubs sharing a name never
// collide and old clients still resolve the plain name.
func (m *materializer) hubFrame(connID int64, slug string, cat *Catalog) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b *store.Backend
	var err error
	if cat.Origin == 0 {
		b, err = store.EnsureSyntheticBackend(m.db, "federation: hub "+strconv.FormatInt(connID, 10),
			store.HubBackendURL(connID))
	} else if cat.Origin < 0 {
		// Ticket #46: a NEGATIVE origin is one of the hub's PEERING links
		// (-linkID) whose catalog the hub relays to its own spokes. The
		// rows land on peer://c<conn>.p<link> under the hub's canonical
		// names (GlobalName verbatim — the partner slug is already in
		// them); requests ride the hub connection and transit onward.
		b, err = store.EnsureSyntheticBackend(m.db,
			"peering: link "+strconv.FormatInt(-cat.Origin, 10),
			store.PeerBackendURLViaLink(connID, -cat.Origin))
	} else {
		// The frame carries no name for a relayed peer; the id is all the
		// spoke has to label it.
		b, err = store.EnsureSyntheticBackend(m.db,
			"federation: peer #"+strconv.FormatInt(cat.Origin, 10),
			store.PeerBackendURLVia(connID, cat.Origin))
	}
	if err != nil {
		m.logf("fed: materialize conn %d origin %d backend: %v", connID, cat.Origin, err)
		return
	}
	m.applyModels(b.ID, cat.Models, slug, true)
	if err := store.SetBackendEnabled(m.db, b.ID, true); err != nil {
		m.logf("fed: enable conn %d origin %d backend: %v", connID, cat.Origin, err)
	}
	if cat.Origin == 0 && cat.Groups != nil {
		// nil Groups = "this frame carries no group data" (partial or
		// malformed frame): skip entirely, never prune. An explicit []
		// (non-nil, empty) is a legitimate "no groups" and does prune.
		m.applyGroups(cat.Groups, slug)
	}
}

// applyModels upserts every advertised model that passes the collision
// policy, then prunes rows the frame no longer advertises. A nil list is
// "no data in this frame" (see the Catalog wire comment) and must never
// prune; [] legitimately means "shares nothing". Names follow frameNames:
// hub-built global names verbatim, local namespacing as the fallback, the
// frame's plain name kept as the alias wherever the upstream serves the row
// under it.
//
// A hub-side frame whose stamping degraded (transient store failures leave
// entries with no GlobalName — see stampGlobal) is NOT authoritative for
// the prune: its plain names cannot name the rows already migrated to
// their canonical names, so pruning on it would delete the migrated row
// (breaking the usage refs its id carries) or, when the plain name collides
// with a local model, delete it outright. Such entries instead keep their
// existing row (found through the alias the migration left behind, never
// duplicated by a plain insert) and the prune is skipped for the backend
// this frame — the next frame migrates, as the stamping contract promises.
// authoritative=false (stampGlobal reported a degraded frame) degrades the
// whole backend the same way, even for the entries it did stamp.
func (m *materializer) applyModels(backendID int64, models []CatalogModel, slug string, authoritative bool) {
	if models == nil {
		return
	}
	degraded := !authoritative
	keep := make([]string, 0, len(models))
	// Names this frame has already handed out to a locally built name (see
	// builtName): the upserts run entry by entry, so the DB-side name-free
	// check cannot see a name an earlier entry of this frame just claimed.
	handed := map[string]bool{}
	for _, cm := range models {
		canonical, alias, legacy := frameNames(slug, cm)
		if slug != "" && cm.GlobalName == "" {
			// Spoke side, local build (#170): the one name construction in the
			// tree that used to skip the name-free check. Resolve it the way
			// every other path does so a collision materializes under a stable
			// suffix instead of sharing (and rewriting) another row.
			final, localOwned, err := m.builtName(backendID, slug, cm, handed)
			switch {
			case err != nil:
				// Transient: the candidate is unverified, so the entry neither
				// upserts nor claims a name. Keep the previous row and degrade
				// the frame — a prune on names this frame could not verify would
				// disable rows the provider is still advertising.
				m.logf("fed: name-free check for locally built %q: %v (keeping previous row)", canonical, err)
				degraded = true
				keep = append(keep, canonical)
				continue
			case localOwned:
				// A local group or local public model owns the plain name: the
				// collision check below logs the documented skip.
			default:
				canonical = final
			}
		}
		if slug == "" && cm.GlobalName == "" {
			// Hub side, unstamped entry: the plain name is a placeholder,
			// not a claim. A row already migrated to its namespaced name
			// carries this frame name as its alias — keep that row as-is
			// (re-upserting the plain name would insert a duplicate the
			// next frame's prune then churns) and mark the frame degraded
			// so the sweep below leaves every other row alone too.
			degraded = true
			_, cur, found, err := store.PeerModelRowByName(m.db, backendID, cm.Name, cm.Name)
			if err != nil {
				m.logf("fed: degraded-frame row lookup for %q: %v (keeping previous row)", cm.Name, err)
				keep = append(keep, canonical)
				continue
			}
			if found && cur != cm.Name {
				keep = append(keep, cur)
				continue
			}
		}
		reason, bad, cerr := store.FedModelCollision(m.db, canonical)
		if cerr != nil {
			// Transient failure: keep the existing row (add to keep) — a
			// collision verdict here is unknown, and leaving the name out
			// would let one SQLITE_BUSY delete a live materialized model.
			m.logf("fed: collision check for shared model %q: %v (keeping previous row)", canonical, cerr)
			keep = append(keep, canonical)
			continue
		}
		if bad {
			m.logf("fed: skipping shared model %q: %s", canonical, reason)
			continue
		}
		// Bound the peer-supplied benchmark at the wire boundary (#166): the
		// same ceiling the admin doors enforce (store.MaxMemberWeight), because
		// this column is what a blank member weight seeds from — an absurd
		// speed stored here would recreate the #163 uneditable-weight symptom
		// one step later, from the other side of the connection. The policy is
		// to quarantine the VALUE, not the model: a bench is an attribute, so
		// refusing the whole model would let one absurd number take a model
		// down (the DoS the ticket rules out). 0 is the schema's honest
		// "unmeasured" sentinel (every fold treats 0 as unset), not a
		// plausible-but-wrong value like a clamp — and the quarantine is
		// logged, never silent.
		//
		// A NEGATIVE bench is refused here as well, unlike on the admin doors:
		// MemberWeightInBounds admits negatives because a negative member
		// WEIGHT is meaningful there ("seed from the model's benchmark"), but
		// bench_tok_per_s is a MEASURED SPEED — a negative one carries no such
		// meaning, it is garbage of exactly the class the ceiling exists to
		// quarantine. Without this arm a peer could still store -1e300.
		bench := cm.BenchTokPerS
		if bench < 0 || !store.MemberWeightInBounds(bench) {
			m.logf("fed: shared model %q bench_tok_per_s %v out of range (0 .. 1e12), "+
				"storing as unmeasured", canonical, bench)
			bench = 0
		}
		in := store.FedModelInput{
			Name: canonical, UpstreamModel: cm.UpstreamModel,
			PriceIn: cm.PriceIn, PriceOut: cm.PriceOut,
			PriceCacheRead: cm.PriceCacheRead, PriceCacheWrite: cm.PriceCacheWrite,
			ContextLength: cm.ContextLength, BenchTokPerS: bench,
			ConcurrencyLimit: cm.ConcurrencyLimit, BusyThresholdPct: cm.BusyThresholdPct,
			MaxTokensCap: cm.MaxTokensCap, MaxTokensDefault: cm.MaxTokensDefault,
			Alias: alias, LegacyName: legacy, Owner: cm.Owner,
			FastpassMode: cm.FastpassMode, FastpassSchedule: cm.FastpassSchedule,
			FastpassLimit: cm.FastpassLimit, FastpassSlots: cm.FastpassSlots,
			// The provider's server-owned claim persists on the row (#47):
			// the spoke-side fairness pass reads models.server_owned to zero
			// the local charge for hub-owned rows; the hub keeps it on
			// peer:// rows for the relay path and display.
			ServerOwned: cm.ServerOwned,
			// The provider's health verdict persists on the row (#113):
			// nil (pre-#113 sender, or a merged group entry) = no claim =
			// online — the row keeps today's optimistic badge; false lands
			// 0 and the badge shows the row offline while the tunnel stays
			// up (the terom case: 502s behind a live channel).
			ProviderOnline: cm.Online,
			// The provider's declared capabilities persist on the row
			// (#147): absent (a pre-#147 sender) lands the 'text' column
			// default, so the input gate behaves exactly as it did before
			// the field existed.
			InputModalities:  cm.InputModalities,
			OutputModalities: cm.OutputModalities,
			// The origin's stable identity persists on the row and in the
			// durable model_identity table (#169): the upsert matches an
			// existing row on it FIRST, so a canonical rename follows the
			// identity instead of orphaning it. Empty (a pre-#169 sender)
			// = no UUID arm, no identity row — today's matching, unchanged.
			ModelUID: cm.ModelUID,
		}
		gate, err := store.UpsertFedModelGated(m.db, backendID, in)
		if err != nil {
			// Transient failure: keep the existing row (add to keep) —
			// leaving it out would let one SQLITE_BUSY disable a live
			// materialized model the provider IS still advertising,
			// taking it offline until the next successful frame.
			m.logf("fed: upsert shared model %q: %v (keeping previous row)", canonical, err)
			keep = append(keep, canonical)
			continue
		}
		switch gate {
		case store.PriceGatePending:
			// #59: the provider repriced this row; the new prices wait for
			// the admin (Models page) and the row does not serve meanwhile.
			m.logf("fed: price change on shared model %q held for admin approval — serving disabled until accepted", canonical)
		case store.PriceGateCleared:
			m.logf("fed: price gate on shared model %q cleared — provider re-pushed the stored prices, serving resumed", canonical)
		case store.PriceGateBirth:
			// #124: a first materialization is born gated — the row neither
			// serves nor is re-advertised until the local admin accepts its
			// prices (or the provider re-push confirms them, which auto-clears).
			m.logf("fed: shared model %q materialized awaiting price acceptance — serving disabled until accepted", canonical)
		case store.PriceGateNone:
		}
		keep = append(keep, canonical)
	}
	if degraded {
		m.logf("fed: backend %d frame carried unstamped entries — skipping the prune this frame", backendID)
		return
	}
	if err := store.DisableFedModelsNotIn(m.db, backendID, keep); err != nil {
		m.logf("fed: prune backend %d models: %v", backendID, err)
	}
}

// applyGroups materializes the hub's federated groups on a spoke. Under the
// #24 namespace rule every hub-origin row carries the hub slug prefix, so
// the group lands as <hub-slug>/<group-name> — the two-segment form (hub
// groups are admin-created pools, the frame carries no owner). A `/` in a
// name therefore always means "federated", uniformly for models and groups.
//
// Member names map to local rows first, materialized rows second (local-first
// resolution falls out of the group membership itself — a spoke with its own
// copy hashes to it). A namespaced name owned by a spoke-local group (or a
// public model) that happens to collide is skipped with a log; unresolvable
// members are dropped.
//
// Transient errors never degrade a group: a member whose resolution FAILS
// (DB error, not "no row") aborts re-applying THAT group — its current
// composition stays until the next frame — and the group is kept in the
// prune-keep set so the sweep leaves it alone. Same for a failed upsert
// (except the ownership conflicts, where the federated row legitimately
// must not exist under that name).
func (m *materializer) applyGroups(groups []CatalogGroup, slug string) {
	keep := make([]string, 0, len(groups))
	for _, g := range groups {
		// The spoke-side group name: <slug>/<group> (slug "" on the hub
		// side keeps the plain name — applyGroups only runs on spokes,
		// but the fallback keeps the rule uniform).
		canonical := namespacedName(slug, "", g.Name)
		var ids []int64
		var weights []float64
		broken := false
		for _, mem := range g.Members {
			// Bound the peer-supplied weight at the wire boundary (#166): the
			// same ceiling the admin doors enforce (store.MaxMemberWeight), so
			// a malicious, buggy or pre-#163 peer cannot store an unspellable
			// weight and make the materialized group uneditable — the #163
			// symptom, reachable from the other side of the connection. The
			// policy is to DROP THE OFFENDING MEMBER, not the group: refusing
			// the whole group would let one absurd weight take a group down
			// (the DoS the ticket rules out), and clamping would store a
			// plausible-but-wrong routing share that looks legitimate (the
			// #160 lesson). The member is quarantined, the group keeps serving
			// from its remaining members, and the drop is logged — never
			// silent. ≤0 weights are NOT out of range: they keep their meaning
			// of "default" and the store normalises them to 1.
			if !store.MemberWeightInBounds(mem.Weight) {
				m.logf("fed: group %q: member %q weight %v out of range (max 1e12), dropping",
					canonical, mem.ModelName, mem.Weight)
				continue
			}
			// On a spoke the member's materialized row is namespaced, so
			// resolve the plain name (local-first) and the namespaced form
			// (the materialized row). On the hub (slug "") alt is empty and
			// only the plain name matches.
			alt := namespacedName(slug, mem.Owner, mem.ModelName)
			id, ok, err := store.ResolveFedMember(m.db, mem.ModelName, alt, canonical)
			if err != nil {
				m.logf("fed: group %q: member %q resolve failed: %v (keeping current group)",
					canonical, mem.ModelName, err)
				broken = true
				break
			}
			if !ok {
				m.logf("fed: group %q: member %q not resolvable, dropping", canonical, mem.ModelName)
				continue
			}
			ids = append(ids, id)
			weights = append(weights, mem.Weight)
		}
		if broken {
			keep = append(keep, canonical) // preserve the current composition
			continue
		}
		if len(ids) == 0 {
			m.logf("fed: group %q: no resolvable members, skipping", canonical)
			continue
		}
		if err := store.UpsertFederatedGroup(m.db, canonical, ids, weights); err != nil {
			if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrExists) {
				m.logf("fed: group %q skipped: %v", canonical, err)
			} else {
				m.logf("fed: group %q: %v (keeping current group)", canonical, err)
				keep = append(keep, canonical) // transient: preserve the row
			}
			continue
		}
		keep = append(keep, canonical)
	}
	if err := store.DeleteFederatedGroupsNotIn(m.db, keep, slug); err != nil {
		m.logf("fed: prune federated groups (conn slug %q): %v", slug, err)
	}
}

// linkFrame applies one partner hub's share frame on a peering link
// (ticket #46): the learned catalog lands on the link's own synthetic
// backend peer://p<link>, namespaced <partner-slug>/<model> with the
// frame's plain name kept as the alias (the wire name the partner serves
// it under). The partner slug comes from the partner's federation name —
// per-org namespaces fall out of the existing canonical naming.
func (m *materializer) linkFrame(linkID int64, partnerSlug, linkName string, cat *Catalog) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := store.EnsureSyntheticBackend(m.db, "peering: "+linkName,
		store.PeerBackendURLLink(linkID))
	if err != nil {
		m.logf("fed peering: materialize link %d backend: %v", linkID, err)
		return
	}
	m.applyModels(b.ID, cat.Models, partnerSlug, true)
	if err := store.SetBackendEnabled(m.db, b.ID, true); err != nil {
		m.logf("fed peering: enable link %d backend: %v", linkID, err)
	}
	if cat.Groups != nil {
		m.applyGroups(cat.Groups, partnerSlug)
	}
}

// linkOnline/linkOffline flip one peering link's synthetic backend as its
// channel comes up / dies. Rows are kept either way (model-id stability);
// offline semantics match a dead spoke channel: disabled-kept, auto-recover
// on reconnect when the next frames re-materialize what still exists.
//
// Both take the materializer lock (scan-3 #138, mirroring setPeerOnline's
// #37 rule): the flip must not interleave with a frame applier's trailing
// SetBackendEnabled(true) — linkFrame re-enables this same backend under
// the same lock, and an unlocked disable could land after a reconnected
// channel's linkOnline and leave the link's rows disabled while it is up.
func (m *materializer) linkOnline(linkID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.SetPeerLinkBackendEnabled(m.db, linkID, true); err != nil {
		m.logf("fed peering: enable link %d backend: %v", linkID, err)
	}
}

func (m *materializer) linkOffline(linkID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.SetPeerLinkBackendEnabled(m.db, linkID, false); err != nil {
		m.logf("fed peering: disable link %d backend: %v", linkID, err)
	}
}

// linkRemoved deletes everything learned over one link (the link row was
// deleted: nothing will re-materialize it). Under the materializer mutex
// for the same orphan-window reason as removePeer.
//
// The slug is the PARTNER's namespace (PeerLinkSlug(partner fed name) —
// the same value linkFrame materialized under), passed in by the caller
// because the link row is already deleted at this point. The federated
// groups named <slug>/… ride the link too, but DeleteLinkSynthetic cannot
// see them (they are keyed by name, not backend): their ONLY prune runs
// during this link's frame materialization, and a deleted link sends no
// more frames — so the groups (and the namespace their names reserve)
// would survive forever, the exact hole connRemoved closes for hub
// connections. An empty keep set drops the whole namespace; members get
// their recorded prev_visibility back. slug "" is a deliberate no-op
// inside the store helper (no namespace to scope to).
func (m *materializer) linkRemoved(linkID int64, slug string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.DeleteLinkSynthetic(m.db, linkID); err != nil {
		m.logf("fed peering: remove link %d synthetic rows: %v", linkID, err)
	}
	if err := store.DeleteFederatedGroupsNotIn(m.db, nil, slug); err != nil {
		m.logf("fed peering: remove link %d federated groups (slug %q): %v", linkID, slug, err)
	}
}

// setPeerOnline enables/disables one peer's synthetic backend (hub side:
// channel came up / died; spoke side: a hub StatusFrame about a third
// spoke). Rows are kept either way — model ids stay stable across a
// reconnect; only visibility and routing flip.
//
// Under the materializer lock (scan-2 #37): the peer-event worker and a
// catalog frame landing on a pump must not interleave — peerBackend's
// trailing SetBackendEnabled(true) could re-enable a backend this call has
// just disabled (the persisted flag/UI is what goes transiently wrong).
func (m *materializer) setPeerOnline(peerID int64, online bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.SetPeerBackendEnabled(m.db, peerID, online); err != nil {
		m.logf("fed: set peer %d backend online=%v: %v", peerID, online, err)
	}
}

// connPeerOnline enables/disables one relayed peer's synthetic backend as it
// rides ONE hub connection (peer://c<conn>.<peer>): a spoke received a
// StatusFrame about a third spoke from THIS hub, so only this connection's
// copy of that peer goes offline (ticket #24).
//
// Under the materializer lock (#236, the #37 rule): a Status frame lands on
// a pump while a dying channel's dialer goroutine may be flipping this same
// row — an unlocked write interleaves with hubFrame's trailing
// SetBackendEnabled(true) and the persisted flag can end up lying about the
// channel's state.
func (m *materializer) connPeerOnline(connID, peerID int64, online bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.SetConnPeerBackendEnabled(m.db, connID, peerID, online); err != nil {
		m.logf("fed: set conn %d peer %d backend online=%v: %v", connID, peerID, online, err)
	}
}

// connPeerLinkOnline enables/disables one relayed partner hub's synthetic
// backend as it rides ONE hub connection (peer://c<conn>.p<link>, ticket
// #46): a spoke received a Status frame about one of its hub's peering
// links, so only this connection's copy of that partner's catalog flips.
//
// Under the materializer lock (#236): same interleave as connPeerOnline —
// linkFrame re-enables this row under the same lock at its tail.
func (m *materializer) connPeerLinkOnline(connID, linkID int64, online bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.SetConnPeerLinkBackendEnabled(m.db, connID, linkID, online); err != nil {
		m.logf("fed peering: set conn %d link %d backend online=%v: %v", connID, linkID, online, err)
	}
}

// connOffline disables the synthetic backends riding ONE hub connection
// (ticket #24: that channel died or was disabled — the other hubs stay
// reachable). Rows are kept so model ids survive the reconnect.
//
// Under the materializer lock (#236): this runs on the DIALER goroutine's
// death path while a pump may be stalled inside hubFrame/linkFrame for the
// same connection — unlocked, the disable can land before the applier's
// trailing enable and persist enabled=1 with the channel down (UI lies;
// routing selects dead tunnels). Mirrors linkOffline's #138 rule.
func (m *materializer) connOffline(connID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.SetConnSyntheticBackendsEnabled(m.db, connID, false); err != nil {
		m.logf("fed: disable conn %d synthetic backends: %v", connID, err)
	}
}

// connOnline re-enables the synthetic backends riding ONE hub connection
// (the channel came back up; the next catalog frames re-materialize what
// still exists).
//
// Under the materializer lock (#236): the mirror of connOffline — a dying
// attempt's late disable must not land after this enable and leave the rows
// offline while the new channel is up.
func (m *materializer) connOnline(connID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.SetConnSyntheticBackendsEnabled(m.db, connID, true); err != nil {
		m.logf("fed: enable conn %d synthetic backends: %v", connID, err)
	}
}

// connRemoved deletes every materialized row riding ONE hub connection (the
// connection was deleted: nothing will re-materialize it). Like removePeer it
// takes the materializer mutex: a spoke pump stalled inside hubFrame between
// EnsureSyntheticBackend(HubBackendURL(connID)) and its upserts can re-create
// the hub://c<conn> backend right after this delete — an orphan with no
// hub_connections row left to ever prune it, reserving the namespace.
//
// The slug is the connection's namespace (hub_connections.slug — the same
// value the dialer handed every hubFrame), passed in by the caller because
// the connection row is already deleted at this point. The federated groups
// named <slug>/… ride the connection too, but DeleteConnSynthetic cannot see
// them (they are keyed by name, not backend): their ONLY prune runs during
// this connection's catalog-frame materialization, and a deleted connection
// sends no more frames — so the groups (and the namespace their names
// reserve) would survive forever. An empty keep set drops the whole
// namespace; members get their recorded prev_visibility back. slug "" (a
// half-initialised connection) is a deliberate no-op inside the store
// helper: there is no namespace to scope to.
func (m *materializer) connRemoved(connID int64, slug string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.DeleteConnSynthetic(m.db, connID); err != nil {
		m.logf("fed: remove conn %d synthetic rows: %v", connID, err)
	}
	if err := store.DeleteFederatedGroupsNotIn(m.db, nil, slug); err != nil {
		m.logf("fed: remove conn %d federated groups (slug %q): %v", connID, slug, err)
	}
}

// removePeer deletes a peer's synthetic backend and its model rows for
// good (the peer row itself is gone; nothing will re-materialize it). It
// takes the materializer mutex: without it a pump stalled inside
// peerBackend between EnsureSyntheticBackend and the upserts can RE-CREATE
// the peer://<id> backend (no FK to peers) after this delete cascaded it
// away — a permanent orphan whose names keep reserving the global
// namespace with no peer row left to ever prune it.
func (m *materializer) removePeer(peerID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := store.BackendByBaseURL(m.db, store.PeerBackendURL(peerID))
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		m.logf("fed: lookup peer %d backend: %v", peerID, err)
		return
	}
	if err := store.DeleteBackendCascade(m.db, b.ID); err != nil {
		m.logf("fed: remove peer %d backend: %v", peerID, err)
	}
}
