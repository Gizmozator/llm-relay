# Plan: Model catalog — online/offline status + Backend column with owner

- **Status:** done
- **Owner:** maintainer
- **Started:** 2026-12-05
- **Issue:** #144
- **Supersedes / superseded by:** —

## Goal

The admin **Model catalog** page shows a per-model online/offline status — the
same verdict the user-facing Models page carries (#112) — and its misleading
"Owner" column becomes an honest **Backend** column that also surfaces the user
who actually owns the backend. One glance at the catalog tells an admin which
engines are up and whose machine each model runs on.

## Non-goals

- The **groups table** gets no status column (a pool has no single status; its
  member health tags already exist there) — model rows only.
- No server-side owner resolution and no `models.owner_user_id` column —
  ownership rides the backend, and the join is client-side from data the page
  already loads.
- No health-probe changes (StatusCached semantics stay; the background prober
  keeps the cache warm).
- No change to the user-facing Models page wire shape (#112 stays pinned) and
  no drawer redesign.

## Current state

- `AdminListModels` (internal/api/admin.go:884) returns raw `store.Model`
  rows — no health fields. The public `PublicModels` (internal/api/api.go:610)
  builds its `pubModel` with `Online`/`Draining` pointers, stamped from ONE
  `ListBackends` + `StatusCached` + the `effectiveOnline` fold
  (api.go:698-710, 748; draining map 703-706). `effectiveOnline`
  (internal/api/live.go:141) folds backend health AND the provider stamp
  (#113 `fed_provider_online`). The admin path has no equivalent — the fold
  recipe exists exactly once, in the public handler.
- `web/src/pages/AdminModels.tsx`: models table `<thead>` at 461-476; the
  "Owner" header is inline at 464-466 (class `.col-owner` — the ≤720px
  hide-triple is pinned by web/src/adminModels.test.ts:367, so the CLASS stays,
  the visible text changes); the cell (531-533) renders `backend_name` (or
  `peer: X`). The page already loads `api.backends()` (the admin backend view
  carries the effective `owner_user_id`, `online`, `draining`) and
  `api.users()`. There is no polling today.
- The user page (`Models.tsx`) renders `ModelStatusBadges`/`PoolStatusCell`
  (components/ModelCells.tsx:294-321), treats `m.online === undefined` as
  "must not claim offline" (version skew, Models.tsx:167-173), and polls
  `models.reload()` every 10 s (Models.tsx:50-53) to keep badges fresh.
- `Backends.tsx` `ownerCellLabel` (57-60): username ?? `user #id`; unowned →
  "Server" (#47 wording); the page joins owner client-side via `api.users()`
  (107-112).
- `store.Model` carries a stamped API field precedent (`FedProviderOnline`,
  stamped by `ListModels`, store.go:1052-1073) — but `store.Model` is marshaled
  on several wire paths, so a handler-local wrapper is safer than new struct
  fields.

## Approach

- **Server:** extract the health-stamp recipe from `PublicModels` into one
  helper (ListBackends → StatusCached → online map + draining map).
  `PublicModels` keeps its `pubModel` shape (behaviour pinned by the #112
  test). `AdminListModels` wraps each row in
  `{ store.Model; Online *bool `+"`json:\"online,omitempty\"`"+`; Draining *bool `+"`json:\"draining,omitempty\"`"+" }`
  stamped via `effectiveOnline(online[m.BackendID], m.FedProviderOnline)`.
  Additive wire fields; `omitempty` = absent on version skew. The wrapper (not
  `store.Model` fields) keeps fed frames and every other `store.Model`
  serialization untouched.
- **Web (status):** `CatalogModel` gains `online?`/`draining?`; a Status
  `<th>`/`<td>` renders `ModelStatusBadges` when `m.online !== undefined`, a
  dash otherwise; the column is NOT added to the ≤720px hide block (status is
  the operational column — it stays visible). A 10 s `models.reload()` poll
  mirrors `Models.tsx` (the admin table has no inline text inputs — edits live
  in the drawer, keyed by model id — so a refetch cannot clobber a draft).
- **Web (owner column):** header text "Owner" → "Backend" (class + title stay,
  title extended to mention the owner); cell = backend name (primary, `peer: X`
  rows unchanged) + the owner user as secondary dim text, joined client-side:
  `m.backend_id` → backend `owner_user_id` → users map → username; deleted
  account → `user #id`; unowned (e.g. `hub://` rows) → "Server". Extract
  `ownerCellLabel` from `Backends.tsx` into a shared module so both pages
  render owners identically (one implementation — the #95/#106 precedent).
- **Docs:** `userguide/models.md` Status section covers the admin catalog +
  the Backend/owner cell; `api-contract.md` `GET /api/admin/models` example row
  gains `online`/`draining`; one CHANGELOG line (#144).

## Tasks

| # | task | blocked by | done |
|---|---|---|---|
| 1 | Server: shared health-stamp helper; `AdminListModels` wrapper + stamp; Go test pinning admin stamping, the #113 fold, and disabled rows; public path byte-identical | — | ☑ |
| 2 | Web: `CatalogModel` fields, Status column + badges + undefined-dash, 10 s poll | 1 | ☑ |
| 3 | Web: "Backend" header + owner secondary cell via shared `ownerCellLabel`; JS source pins | — | ☑ |
| 4 | Docs (`userguide/models.md`, `api-contract.md`) + CHANGELOG; this plan's Changelog | 1–3 | ☑ |
| 5 | `make ci` green → reviewer vs plan → ocr gate → commit `Feat: … (#144)` → ticket comment + close | 4 | ☑ |

## Verification

- [x] `make ci` green (Go + JS suites).
- [x] Go test: `GET /api/admin/models` rows carry `online`/`draining` matching
      backend health + draining; a borrowed row with `fed_provider_online=false`
      reads offline; DISABLED model rows are still stamped (the live view skips
      them — the catalog must not).
- [x] The #112 public test stays green (`pubModel` wire shape unchanged).
- [x] Web pins: Status column present; `ModelStatusBadges` used; undefined →
      dash; header reads "Backend"; owner join semantics (username / `user #id`
      / "Server"); `.col-owner` class kept (CSS pin passes).
- [ ] Manual: hub dashboard → Model catalog shows the gufo model online and the
      halogen model offline (halogen is parked right now — a real-world check);
      owner cell shows the right user or "Server"; badges refresh within ~10 s.

## Decisions

| # | decision | why | alternatives considered |
|---|---|---|---|
| 1 | Server-side stamp via a shared helper | one fold implementation (repo unification precedent #95/#106); stamps disabled rows too; identical freshness to the public path | client-join on `api.backends()` (forks the fold into TS); `/api/admin/live` join (skips disabled models, heavy payload) |
| 2 | Wrapper view struct, not `store.Model` fields | zero leak risk into fed frames and other `store.Model` serializations; `omitempty` keeps old clients whole | new `store.Model` fields (the `FedProviderOnline` precedent) — rejected: grows the wire surface everywhere Model is marshaled |
| 3 | Keep the `.col-owner` class, change the visible text | the ≤720px hide-triple pin (adminModels.test.ts:367) and column shedding stay intact; the class name is internal | rename the class + update the pin — churn for no user value |
| 4 | Owner as secondary text in the Backend cell | the owner must be visible at a glance; a 6th column crowds the table; the data is client-resolvable today | a separate Owner column (defensible, but crowded); drawer-only (hides it from the glance) |
| 5 | 10 s poll of the models list only | mirrors the user-page precedent; drawer drafts are component state keyed by id and survive the refetch | no poll (badges freeze); poll the whole page (heavier, clobber-prone) |

## Open questions

- (none blocking)

## Changelog

- 2026-12-05 — plan created (#144).
- 2026-12-05 — implemented (tasks 1–4). Two refinements found during
  implementation, recorded here rather than rewritten into the approach:
  (a) the page's single-row PATCH merge now spreads onto the existing row
  (`{ ...m, ...updated }`) — the PATCH answer is the raw store row with no
  health stamp, so a whole-row replace would drop the badge until the next
  poll; (b) `ownerCellLabel`'s parameter `name` became `ownerName` — the
  MyServers guard scans ModelCells.tsx for patch-key-shaped literals and the
  signature's `name:` read as one; the #47 pin in `serverowned.test.ts` now
  tracks the label at its single home (ModelCells.tsx).
- 2026-12-05 — committed as `1db01ef` (rides `## Unreleased` into the next
  release; no release cut); ticket #144 commented + closed on Gitea. Gate:
  `make ci` green, reviewer APPROVE (round 2 — after restoring the #141
  `min-height: 100dvh` local patch in `web/src/base.css` that a `make css`
  rebuild had dropped; bundle rebuilt via `npm run build`, never `make web`),
  complete ocr scan clean (7/7 files, 0 findings). Manual hub-dashboard check
  left to the maintainer.
- 2026-12-05 — ocr review of #144 (3 rounds) found a poll/PATCH race: a
  health-poll list fetch racing a field PATCH landed a pre-edit snapshot and
  silently reverted the row. Fixed by holding confirmed PATCHes and
  reconciling them over fresh lists (web/src/pendingPatches.ts — only the
  patched fields re-applied; retired on reflect/delete/expiry; released when
  a server-side action rewrites the field). Rides v0.4.3 (fix 9d9fa72,
  release b828b8c). Gate: make ci + make ci-full-race green.