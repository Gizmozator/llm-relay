# Plan: Spoke group publish — price source + visible hold reasons

- **Status:** active
- **Owner:** maintainer
- **Started:** 2026-12-05
- **Issue:** #145
- **Supersedes / superseded by:** —

## Goal

A spoke operator pooling mixed-price models into a group can publish the group to
their hub by selecting which member's price the published entry carries, and can
see each group's publish state and hold reason on the Model catalog page instead
of guessing. Family books stay balanced: hub consumed rows and spoke served rows
for tunneled group traffic bill at the published price. Wire and hub are
unchanged; the change alone is patch-grade, but the owner bundles it — no
release is cut for it alone (owner, 2026-12-05).

## Non-goals

- No wire/protocol change: groups keep riding the catalog frame as plain model
  entries (#30 transparency ruling unchanged; no group flag crosses the wire).
- No hub-side change of any kind (old hubs work; no version pairing).
- No free-form group price quadruple (a price equal to no member's) — possible
  future issue if the need appears.
- No change to the hub→spoke (`ListHubGroups`) or peering group price paths.
- No weakening of the member `fed_visibility='all'` serve gate (security
  boundary, `proxy.go` fed-serve section).
- No change to the merged-entry folds (context/bench/concurrency/busy/caps/
  fastpass/server_owned keep their conservative rules).

## Current state

Verified by reading the code 2026-12-05 (spokepublish.go in full; anchors from
the rest):

- Publish path: `internal/store/spokepublish.go` — `SpokePublishSet` (l.56)
  builds the outbound catalog in one snapshot tx (#136); group entries are
  built at l.88-105 (name = group name, upstream = same, price = the uniform
  member price). Uniformity gate at l.82-87 holds a mixed-price group with the
  problem line "members have different prices — align them to share".
  `spokeShareableGroups` (l.215-227) restricts members to
  `fed_visibility='all'` + model/backend enabled + local non-synthetic backend;
  a group with zero shareable members is simply absent (l.209-213: "nothing was
  opted in — not a problem line").
- Members of an ENABLED group never publish individually (`ListSpokeShareable`,
  `fedmaterialize.go:1800-1809`) — a held group therefore withholds its
  members' only shared face too.
- `model_groups` has no price columns (migrations 0010/0012/0023); the `Group`
  struct (`groups.go:50-56`) carries no price; `GroupRanges` (`groups.go:991+`)
  is a display-only min–max over healthy members.
- Serve-side share gate: `internal/proxy/proxy.go:559-594` — tunneled group
  requests filter every member through `fedShareVisible` (spoke: LocalOnly
  semantics, 'all' → true, everything else → false); zero visible → 403.
  Security rationale at l.549-558.
- Billing: one call site, `proxy.go:1157-1163` (`pricing.Compute(model, tok)`,
  model = the serving member). Hub transit double-entry computes once from the
  materialized row (`fed/serve.go:958`) — consumed and served always equal
  there. Uniformity is what keeps spoke-served == hub-consumed prices today.
- Group admin API: `internal/api/admin.go` — `AdminUpdateGroup` (l.2233) PATCH
  accepts `{name?, enabled?, expose_members?, members?}` (l.2239-2248); views
  via `groupViewOf` (Ranges, l.2082-2086); `AdminCreateGroup` calls
  `catalogChanged()` (l.2210 — re-push trigger; verify the update path does
  too). Federation spoke view computes `publish_names` + `publish_problems`
  live from `SpokePublishSet` (`api/federation.go:490-520`).
- UI: `web/src/pages/AdminModels.tsx` GroupDrawer (l.1867-1961) — no
  federation affordance, no price fields; `AdminFederation.tsx` renders the
  publish badge (l.1394-1420), problem lines verbatim (l.958-967) and the
  shared-names list (l.1432-1474). `web/src/api.ts` `ModelGroup`/`GroupPatch`
  (l.438-476) — group rows carry no flat price fields.
- Latest migration: 0039 → new one is 0040.

## Approach

- **Migration 0040**: `ALTER TABLE model_groups ADD COLUMN price_model_id
  INTEGER REFERENCES models(id) ON DELETE SET NULL` (NULL = not set → current
  rules).
- **Store** (`groups.go`): price-source field on `Group` + CRUD plumbing;
  validation — the source must be a member of the group (ErrConflict → the API
  maps it); a membership replacement that drops the source NULLs it in the same
  tx (the FK cannot see a membership removal), model-row deletion NULLs it via
  ON DELETE SET NULL → publish falls back to the uniformity rule and the (now
  visible) problem line explains the hold.
- **Publish** (`spokepublish.go`): when a price source is set and the group has
  ≥1 shareable eligible member, the merged entry carries the source member's
  price and the uniformity check is skipped. New problem line for groups with
  zero shareable members ("no member set to Share=all — the group cannot
  publish"); the uniformity line is reworded to point at the price source.
  One structured per-group publish report (state: published | held(reason))
  becomes the single source of truth for both the entries/problems and the API
  views — the catalog page and the Federation page can never disagree.
- **Billing** (`proxy.go` record path): when a fed-served request resolved via
  a group whose published price differs from the serving member's, the served
  row bills at the published price (keeps served == consumed). Local direct
  requests keep billing the serving member — unchanged.
- **API**: group PATCH accepts `price_model_id` (null clears → uniformity
  rule); group views (list + single) carry the publish state when role=spoke.
  Member-price edits of the source flow through the existing re-push debounce
  and the hub's change-gate (#59) — no new gate logic.
- **UI**: GroupDrawer — "Hub price" member picker + publish-state line;
  AdminModels group rows carry a published/held badge when role=spoke;
  Federation page keeps the global problem list (gains the new line for free —
  it renders problem strings verbatim).
- **Docs**: federation.md (publish rules + the amended uniformity ruling),
  model-groups.md (schema + admin), userguide (catalog page section), one
  CHANGELOG line. Release: BUNDLED by owner decision (2026-12-05) — no release for this change
  alone; it is patch-grade on its own (no wire or hub change), and the bundle's
  version follows AGENTS.md (a federation-protocol change elsewhere in the
  bundle would lift it to a minor).

## Tasks

| # | task | blocked by | done |
|---|---|---|---|
| 1 | Migration 0040 + Group struct/CRUD + member validation + store tests | — | ☑ |
| 2 | SpokePublishReport: price-source bypass, structured publish report, new/reworded problem lines + tests | 1 | ☑ |
| 3 | API: PATCH `price_model_id`, group views carry publish state + tests | 1, 2 | ☑ |
| 4 | Served-row billing override at the published price + tests | 1 | ☑ |
| 5 | Web UI: GroupDrawer picker + state surfacing, api.ts types, source pins | 3 | ☑ |
| 6 | Docs: federation.md, model-groups.md, userguide, CHANGELOG | 1–5 | ☑ |

## Verification

- [x] `make ci` green
- [x] Publish-set tests: price source lifts uniformity; source deleted →
      fallback (held with problem line when mixed); zero-shareable problem
      line; uniform groups unchanged; entry price == source member price
- [x] Billing tests: served row at the published price when it differs from
      the serving member's; local (non-fed) billing unchanged; hub transit
      pair unchanged (different code path — the override fires on
      FedServed only; pinned by the test's local-control leg)
- [x] API tests: PATCH validation (non-member source rejected, null clears),
      views carry state on spoke / omit on hub+standalone
- [x] Web: build green, new source pins where the convention applies
- [ ] Live on the local spoke (post-deploy, maintainer): two models Share=all,
      grouped, price source picked → group appears in publish_names and the
      drawer state; hub-side arrival checked on the hub admin (additive frame,
      v0.4.1 hub works unchanged)

## Decisions

| # | decision | why | alternatives considered |
|---|---|---|---|
| 1 | Price source = select a member's price (owner proposal 2026-12-05) | No new price data; the published price is always a real member price (#30 honesty rationale survives); member-price edits ride the existing re-push + hub change-gate | Free-form group price quadruple (blended-rate freedom, but 4 columns + all-or-nothing validation + 4 inputs; revisit as its own issue if needed) |
| 2 | Amend the #30 uniform-price ruling; keep the transparency ruling | Owner direction; the wire and the hub stay untouched → patch release | A spoke→hub group frame type (protocol change → minor bump + hub work + version pairing) |
| 3 | Member `fed_visibility='all'` requirement stays | `proxy.go:549-594` serve gate is a security boundary (a compromised hub must not get an 'off' model served); group-level controls must not weaken it | Price source implying member sharing (a second authorization path, more surface, more tests) |
| 4 | Served-row billing override at the published price | Uniformity implicitly kept consumed == served prices; a price source breaks that invariant — family books must balance by design, not by coincidence | Accept the divergence (fairness-ledger noise, dishonest provider credit) |
| 5 | Source cleared both ways: FK `ON DELETE SET NULL` on model-row deletion AND an in-tx NULL when a membership replacement drops it → uniformity-rule fallback | Honest degradation: the hold becomes visible again via the problem line; no magic price change. The FK alone cannot see a membership removal — UpdateGroup covers that path | Auto-pick min/first member on clear (silent price change on the hub → change-gate storm) |
| 6 | Per-group publish state computed once in the store and annotated onto group views | Single source of truth with the publish set; the catalog page needs no cross-page fetch and cannot disagree with the Federation page | Client-side join against the federation view (drift risk, extra fetch on every catalog load) |
| 7 | The price source may be any member (shareable or not); publish still requires ≥1 shareable member | Shareability governs who may SERVE; the price is the operator's label and the override bills it to every tunneled request — a non-shareable source stays coherent | Restricting the source to shareable members (extra hold state when a toggle changes; no honesty gain given decision 4) |
| 8 | No release for this feature alone — bundle until the owner cuts one (owner, 2026-12-05) | Patch-grade but small alone; bundling with later federation work makes the next release worth the upgrade hop | Cutting 0.4.4 on completion |

## Open questions

- Merged-entry online stamp (#113): verify current behavior for group entries
  during implementation; if absent today, document it — do not regress.
- Models page group rows: keep the member price range, or show the published
  price when a source is set? Leaning: keep the range locally, show the
  published price in the drawer + publish-state surfacing.

## Changelog

- 2026-12-06 — ocr round (single pass, 13 files, 5 low findings, all
  adopted): `servedBillingModel` builds the override from the SERVED row and
  assigns only the four wire fields (the contract made literal — a future
  price-shaped field on store.Model cannot silently bill the wrong member);
  the source resolves through new `store.GroupPriceSourceModel`, which
  applies the publish fold's membership join, so a dangling source can never
  bill a price the group no longer publishes (`TestGroupPriceSourceModel`
  pins happy/no-source/dangling); `Group.federated` surfaced (additive JSON)
  and the Hub price picker hides on borrowed groups — the fold ignores them,
  so the control silently no-oped there (ocr's real catch); strict `??` in
  the picker; migration trailing newline.

- 2026-12-06 — task 6 done: docs updated in the same change —
  api-contract.md (GET/PATCH groups carry `price_model_id` + spoke `publish`;
  tri-state, 409/400 taxonomy, FK/membership-removal NULLs; spoke-publish
  paragraph: source lifts uniformity, served-row billing mirror, the three
  problem lines incl. the new zero-shareable one), workflows/federation.md
  (sharing rules: group fold + price source + SpokePublishReport + billing
  mirror), workflows/model-groups.md (schema column, Admin PATCH/view, hub
  price operator note), userguide/federation.md + userguide/model-groups.md
  (publish state + hub price on the Models page, plain language), CHANGELOG
  line under Unreleased (#145).

- 2026-12-06 — task 5 done: api.ts carries `price_model_id` (tri-state
  patch field), `GroupPublishState` + `ModelGroup.publish`; GroupDrawer
  gained the Publish verdict row (server-gated — unknown never renders) and
  the spoke-only Hub price picker (uniform default → clear, member option →
  set, via the single patchGroup path); the member list marks the source
  inline; the group table rides the HELD badge with the problem as tooltip.
  groupPatchToast got its own honest wording (source pins extended: new
  #145 pin block + toast tests). Build + 510 web tests green.

- 2026-12-06 — task 4 done: `servedBillingModel` (fedserving.go) — the
  spoke's fed_direction='served' row for a group with a price source bills
  the SOURCE member's four wire fields (the published price the hub charges
  from), read fresh via ModelByID because the walk's member list at record
  time is the share-filtered keep list and the publish fold deliberately
  does not filter the source's own state. PriceImage stays with the served
  member (image prices never cross the federation wire — pre-existing gap,
  not widened). Local traffic, plain models, hub consumed rows and peering
  unchanged. Test: three legs (published price with failover, local control
  bills the server, unshared source still labels the price).

- 2026-12-05 — plan created (issue #145; owner direction: price-source member,
  catalog-page visibility, billing override, patch release).
- 2026-12-05 — implementation refinements: membership removal cannot ride the
  FK (UpdateGroup NULLs a dropped source in-tx; the FK covers model-row
  deletion only); release deferred per owner — bundle, no release for this
  feature alone (decision 8). Store task done: migration 0040,
  Group.PriceModelID, WithPriceSource, UpdateGroup validation + dangling
  source NULL, TestGroupPriceSource green.
- 2026-12-06 — task 2 done: `SpokePublishSet` → `SpokePublishReport`
  returning a `PublishReport` (Models + Problems + per-group `Groups`
  verdicts, one snapshot). Price-source bypass via a membership-checked
  source query — the source's own state is deliberately NOT filtered
  (decision 7). New silent-wall line "Group X has no member set to
  Share=all" fires only for groups with eligible members (all-down stays
  silent — the lifecycle rule); uniformity line reworded to point at the
  hub-price pick; duplicate-name drops flip the group's report state to
  held. Callers (fed/catalog.go pushSpokeLocked + pushSpokeConn,
  api/federation.go) and all 17 test call sites updated; store/api/fed
  packages green (the fed validation-matrix pin reworded with the line).
- 2026-12-06 — task 3 done: group PATCH accepts `price_model_id`
  tri-state (RawMessage — absent/null/id; *int64 cannot tell absent from
  null). New store sentinel ErrPriceSourceNotMember (wraps ErrConflict,
  the ErrNoEligibleMember pattern) → 409 with a fixed client string; the
  audit line records the change; the update path already re-pushes via
  catalogChanged. Group views (list/get/update) carry `publish` — the
  SAME SpokePublishReport verdict the Federation page shows — on spoke
  role only; omitted on hub/standalone, on disabled/all-down groups, and
  on a failed report (unknown ≠ empty). Tests: PATCH validation matrix
  + verdict surfacing (spoke published/held, disabled absent, hub and
  standalone none, list matches single).
- 2026-12-08 — #216 fold split (capacity vs gate) lands on this plan's
  fold: `spokeShareableGroup` grows `sumConc` — the unweighted sum over
  the ONLINE members that state a limit — and the published
  `ConcurrencyLimit` switches min→sumConc. `minConc` and the honesty pass
  (`gate := e.minConc`) stay byte-for-byte: the fast-pass gate must read
  the weakest member, never the pool's total. Legacy zeros contribute
  nothing (no migration/backfill); nobody declaring publishes 0 exactly
  as before; a zero-online group still publishes, with capacity 0.
  Fail-first pinned on the operator shape 4/4/4/8 (main published 4);
  new `TestSpokePublishSetCapacitySum` (online-only→8, all→20,
  nil-predicate→20, unweighted, legacy-zero, no-declared→0,
  zero-online→0, plus a divergence pin: an offline declarer keeps the
  min-driven fast-pass claim alive while capacity is 0); the two
  existing min-pinning tests were re-pinned, not weakened
  (`TestSpokePublishSetPlainAndMerged` conc 4→12; the fast-pass fold
  table's conc column min→sum, every fast-pass column untouched).
  Mutants (a) sum→min, (b) count offline, (c) 0-as-unlimited, (d)
  gate→sum, (f) re-fuse zero→min all killed. Deferred: decision 2
  (refuse membership writes naming a `concurrency_limit = 0` model) —
  an unconditional refusal breaks 15 `internal/fed` + ~30 store/api
  fixtures and even spoke-role scoping breaks
  `TestSpokeGroupPublishValidation`; `internal/fed` is off-limits for
  this ticket, so the validation ships deferred with a ready patch and
  fixture-fix list rather than forcing a forbidden edit. Enable
  transition deliberately NOT extended: the member-loop validation
  (when it lands) already forces new groups to declare, and legacy
  all-zero groups publish 0 identically to today — blocking enable
  would only strand operators mid-edit.