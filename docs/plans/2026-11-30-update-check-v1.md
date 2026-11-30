# Plan: Update check — notice the dashboard when a newer release exists

- **Status:** done (shipped 2026-11-30)
- **Owner:** maintainer
- **Started:** 2026-11-30
- **Issue:** #86
- **Supersedes / superseded by:** supersedes the "No update mechanism, no
  download checks" non-goal of `2026-11-25-version-awareness-v1.md` (that plan's
  connected-instance comparison is unchanged and still stands).

## Goal

An operator running an older llm-relay learns a newer release exists: the
dashboard shows a calm "A new version is available: vX.Y.Z" banner (every user,
dismissible per release) linking to the releases page. The check is anonymous,
off by default only for dev builds, and never nags on failure.

## Non-goals

- No auto-update, no download, no image pull — a notice only; updating stays a
  deliberate operator action (`deployment.md`).
- No new endpoint and no new auth surface: the verdict rides the existing
  `GET /api/version` the topbar already loads once per session.
- No persistence of the check result — it is live telemetry, held in memory.
- No check for dev/describe/dirty builds (moving targets — "newer" is
  meaningless) or when the operator turns it off.

## Current state

`internal/version` already parses and orders build stamps (`State(mine, theirs)`
→ older/newer/same/unknown) and `GET /api/version` already carries the
connected-instance outdated verdict that drives the red banner. The topbar
loads `/api/version` once per session (`Layout.tsx`), so the update verdict can
ride the same call. The banner slot already stacks the notice stack and the red
outdated banner.

## Approach

- **`internal/updatecheck`** (new): a `Checker` holds `{latest, checkedAt}`
  behind a mutex. `Start(ctx)` is a no-op unless `version.IsRelease(stamp)`;
  otherwise it fetches after a ~30 s startup delay, then every interval. One
  anonymous `GET` to the public releases endpoint (generic `User-Agent`, no
  instance data, 10 s timeout). Any failure keeps the previous answer and logs
  at debug only. `Verdict()` reports `(newer-than-this-build?, latest-tag)`.
- **`internal/version`**: `IsRelease(stamp)` — a clean `vX.Y.Z` with no describe
  offset, no `-dirty`, and a parseable triple — reuses `describeRe`/`parse`.
- **`internal/config`**: `UPDATE_CHECK` (default true) + `UPDATE_CHECK_INTERVAL`
  (default 12h); a pairing-guard test pins the envDefaults to
  `updatecheck.DefaultEnabled`/`DefaultInterval`.
- **`internal/api`**: `Server.Update UpdateSource` (interface, nil-safe);
  `/api/version` gains `update_available` + `latest_version` (null until a fetch
  lands). `main.go` wires the checker and starts it when `UPDATE_CHECK` is on.
- **Web**: `updatecheck.ts` holds the pure banner policy (show iff
  `update_available` + a version + not dismissed-for-that-version); `Layout.tsx`
  renders the banner in the existing slot and persists dismissal to
  `localStorage` keyed `update-dismissed:<version>`.
- **Workflow**: `release.yml` creates/updates a GitHub Release per `v*` tag
  (`generate_release_notes`) so `/releases/latest` has an object to return.

## Tasks

| # | task | blocked by | done |
|---|---|---|---|
| 1 | `version.IsRelease` + tests | — | ☑ |
| 2 | `internal/updatecheck` checker + tests | 1 | ☑ |
| 3 | config knobs + pairing guard | 2 | ☑ |
| 4 | api `UpdateSource` + `/api/version` fields + main wiring | 2 | ☑ |
| 5 | web type + `updatecheck.ts` + banner + dismiss + dist | 4 | ☑ |
| 6 | `release.yml` GitHub Release step | — | ☑ |
| 7 | docs (config matrix, deployment privacy para, CHANGELOG) | 4 | ☑ |

## Verification

- [x] `make ci` green.
- [x] Go: fake releases server → newer tag sets `update_available`; equal/older
  do not; dev/describe/dirty stamp never hits the endpoint; fetch failure keeps
  the previous state and logs at debug.
- [x] Go: `/api/version` carries `update_available` + `latest_version` (null vs
  tag); config pairing guard.
- [x] JS: banner policy unit tests + Layout/api source pins.
- [ ] Prod: after a release exists on GitHub, an older relay shows the banner;
  dismissing it keeps it hidden until a newer tag appears.

## Decisions

| # | decision | why | alternatives considered |
|---|---|---|---|
| 1 | ride `/api/version`, no new endpoint | already loaded once per session; zero new auth surface | dedicated `/api/update` (extra round-trip, new surface) |
| 2 | skip dev/describe/dirty entirely | a moving target has no meaningful "newer" | compare anyway (would nag or stay silent unpredictably) |
| 3 | failure = keep last answer, debug log | a firewalled box must never nag users or error | retry-with-backoff + user-visible error (noise) |
| 4 | dismiss keyed per version in localStorage | nags once per release, re-arms on the next | global mute (hides future releases too) |
| 5 | `UpdateSource` interface on the api Server | matches `FedController`/`RemoteController`; test-injectable | concrete `*updatecheck.Checker` field (couples api to the fetcher) |

## Open questions

- (none)

## Changelog

- 2026-11-30 — plan created and shipped (#86): `internal/updatecheck`,
  `version.IsRelease`, `UPDATE_CHECK`/`UPDATE_CHECK_INTERVAL`, `/api/version`
  update fields, dashboard banner + per-version dismiss, release-workflow
  GitHub Release step, docs.
