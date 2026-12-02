# Plan: Price acceptance — gate from birth, global warning, accept-only

- **Status:** active
- **Owner:** maintainer
- **Started:** 2026-12-02
- **Issue:** #124
- **Supersedes / superseded by:** extends #59 (price-change gate)

## Goal

The provider decides prices; the hub admin decides whether to carry the
model. Every provider price — FIRST materialization included — requires hub
acceptance before the row serves or is shared; the admin can ACCEPT (apply
+ enable + optional notice) or leave it gated, and nothing else (reject is
deciding someone else's costs). And the pending-prices warning must reach
the admin on EVERY page, not only the catalog.

## Non-goals

- No wire-format change (frames unchanged; the gate is receiver-side).
- No retroactive gating (Decision 1).
- Spoke-side serving of its OWN models is untouched (the gate is hub-side on
  materialized rows).
- #116 durability untouched: the gate lives on price_pending, never on the
  admin's enabled flag; visibility overrides survive pushes as today.

## Current state (#59)

- `UpsertFedModelGated` (fedmaterialize.go ~655): price CHANGE on an
  existing row → pending columns + price_pending=1 (not resolvable via
  ModelByName SQL, not listed, group-ineligible, utilization-excluded);
  equal-price re-push clears the gate; INSERT (first materialization) is
  NEVER gated ("nothing is committed to yet") — a new borrowed row serves
  immediately at the spoke's price.
- Doors (api/pricegate.go): POST /api/admin/models/{id}/price/accept
  (applies + restores + optional #51 notice) and .../reject (keeps old
  price + gate). Catalog-page-only banner (AdminModels.tsx pendingPriceCount).
- Audit lines name the old→new decision.

## Approach

- **Gate from birth:** the INSERT arm of UpsertFedModelGated is born
  price_pending=1 with the proposal in BOTH the active and pending columns
  (accept then just clears the flag + resumes — no half-priced limbo; the
  row is invisible until then anyway). A provider re-push while gated
  updates the pending columns (proposal refresh), stays gated. Equal-price
  re-push vs the PENDING (proposed) values clears — the provider
  confirming its own proposal is what acceptance-on-arrival would mean;
  pin the exact clear rule the builder lands on and document it.
- **No retro-gate (Decision 1):** NO migration touching existing rows.
  Rows materialized before this upgrade keep serving (retro-gating would
  silently darken every existing hub on upgrade — the #119 backfill trap
  pointed the other way). Document at the userguide.
- **Accept-only:** delete the reject endpoint + route + UI button + docs.
  "Leave it gated" IS the no. Accept keeps its notice + audit behavior;
  audit for the gate event on birth-gate (a new row arrived awaiting
  acceptance) rides the existing audit idiom.
- **Global warning:** the Layout banner slot (same pattern/slot as
  VersionBanner) shows "N materialized models await price acceptance →"
  linking to the catalog page, on every admin page, whenever N > 0.
  Carrier: the dashboard already polls something admin-scoped (builder
  picks: e.g. a count field on an existing polled admin endpoint — NO new
  poll loop); the count is `SELECT COUNT(*) WHERE price_pending=1` over
  materialized rows.
- **Re-advertisement audit:** a gated row must not be re-advertised
  downstream — audit the hub-side share/catalog sources (peering pushPeerLink
  sources, hub re-share queries) for a price_pending filter; add + pin
  wherever missing. (Serving/listing/groups/utilization already refuse.)

## Tasks

| # | task | blocked by | done |
|---|---|---|---|
| 1 | materializer: INSERT born gated; refresh/clear rules; audit on birth | — | ☑ |
| 2 | accept-only: reject door + UI + docs removed; accept unchanged | — | ☑ |
| 3 | global banner (Layout slot, count carrier, link to catalog) | — | ☑ |
| 4 | re-advertisement audit + filters + pins | 1 | ☑ |
| 5 | tests: birth-gate matrix (new row not resolvable/listed/group-eligible/re-advertised; accept enables; refresh stays gated; clear rule), reject 404, banner pin (JS), existing #59 gate tests updated to the new semantics | all | ☑ |
| 6 | docs: userguide pricing section rewrite (accept-only, gate-from-birth, no-retro-gate), api-contract (reject removed), CHANGELOG, plan ticks | all | ☑ |

## Verification

- `make ci` green; leak scan empty; dist rebuilt (web changed).
- Store matrix per Approach; every removed reject path answers 404 with no
  state change; banner appears/hides with the count.
- Existing #59 pins: updated where semantics changed, UNTOUCHED where not
  (diff review).

## Decisions

| # | decision | why | alternatives considered |
|---|---|---|---|
| 1 | no retroactive gating of pre-upgrade rows | an upgrade must never silently darken a working hub; pre-existing rows were implicitly accepted under #59's contract | retro-gate all (rejected: mass outage) |
| 2 | birth-gated rows carry the proposal in active AND pending columns; accept = clear flag | no half-priced limbo; accept stays a one-line transition; the row is invisible until accepted so the active value is unobservable anyway | zero active until accept (rejected: a row that would bill 0 if a code path ever leaked it) |
| 3 | reject removed, not hidden | the owner's rule: the hub admin does not decide provider costs; a hidden reject is a dead door | keep reject for "mistake" cases (rejected: the gate already IS the no) |
| 4 | banner rides an existing poll (no new endpoint/poll) | the dashboard already polls admin state; a dedicated poll is a new failure surface for a count | dedicated endpoint + poll (rejected: cost for nothing) |

## Open questions

- Exact clear-rule vs pending values. **RESOLVED in the gate round** (the
  builder's original pin — equal re-push clears, Decision 2 making a
  birth-gated row's active columns equal the proposal — was the B1 flaw:
  the spoke dialer re-pushes its unchanged catalog on EVERY post-connect,
  so an equal re-push clearing a birth gate means the next reconnect
  un-gates the row without the admin ever accepting). The rule now: an
  equal-price re-push clears a CHANGE gate and a legacy rejected row, but
  NEVER a birth gate — only ACCEPT clears a birth gate. Pinned by
  `TestPriceGateBirthSurvivesRepush` (incl. a reconnect-storm walk).

## Changelog

- 2026-12-02 — plan created (owner report is the scope law: gate from birth,
  global warning, accept-only).
- 2026-12-02 — shipped: birth gate in the `UpsertFedModelGated` INSERT arm
  (+ `PriceGateBirth` outcome, birth audit line); reject deleted (store fn,
  handler, route, API client, drawer button); global banner via
  `price_pending_count` on `/api/admin/live` + `PriceGateProvider`/
  `PriceGateBanner` in the Layout banner slot; re-advertisement filters
  (`ListHubGroups` member filter, `FedRowAdmin.WithheldFor` gate, relay
  SELECT carries `price_pending`); no-retro-gate pinned (behavioral +
  migration-scan test); fed e2e harness accepts birth gates
  (`acceptAllPrices`, `federationUp`, `waitMaterialized`); docs rewritten.
- 2026-12-02 — gate fix round (reviewer REQUEST_CHANGES): B1 clear-rule flaw
  fixed (equal re-push never clears a birth gate — birth detected via
  pending==active, gate + proposal stay, non-price fields apply, no audit
  spam; `TestPriceGateBirthConfirmClear` → `TestPriceGateBirthSurvivesRepush`);
  B2 fed-harness `ErrInvalid` tolerance reverted (it masked B1); ocr triage:
  banner count excludes proposal-less legacy rows, accept audit renders the
  birth form (`store.PriceSet` exported), `PriceGateBirth` no longer
  returned with a failed INSERT, `ListHubShareable` high VERIFIED FALSE
  POSITIVE (synthetic-backend exclusion).
