# Plan: Usage data retention — bounded usage_log with an admin setting

- **Status:** complete
- **Owner:** maintainer
- **Started:** 2026-11-25
- **Issue:** — (operator request; companion to the "keep SQLite" decision)
- **Supersedes / superseded by:** —

## Goal

`usage_log` is the only table that grows without bound. Give the operator a
retention setting on the admin Settings page — delete usage rows older than
N days — so the SQLite file stays bounded without external cron jobs or a
bigger database engine. **Default: keep forever** (no surprise data loss on
upgrade; retention is opt-in).

## Non-goals

- No archiving/export (deleted is deleted; operators who want history keep
  the forever default or back up the file).
- No VACUUM after purge: freed pages are reused by future rows; the file
  does not shrink (VACUUM is the most expensive op SQLite has and a
  write-lock stall — the exact failure mode this project just fixed).
- No per-table retention: only `usage_log` grows meaningfully.
- No timezone-local cutoffs: `ts` is UTC RFC3339 text, cutoffs are UTC.

## Current state

`settings(key,value)` table with `GetSetting`/`SetSetting` (store.go);
`GET/PUT /api/admin/settings` carries `currency` only (admin.go). No
background jobs exist in the relay process today; startup is
`cmd/llm-relay/main.go`. Nothing ever deletes usage rows.

## Approach

- **Setting**: `usage_retention_days` — `"0"` (default, keep forever) or
  `30..3650`. Served by the existing settings pair:
  `GET /api/admin/settings` → `{"currency":"EUR","retention_days":0}`,
  `PUT` accepts `retention_days` (absent = unchanged; invalid → 400).
- **Purge** (`store.PurgeOldUsage(db, cutoff)`): batched delete loop —
  `DELETE FROM usage_log WHERE id IN (SELECT id FROM usage_log WHERE ts < ?
  LIMIT 1000)` repeated until a pass removes 0 rows. Each statement is its
  own short transaction: a single big DELETE would hold the write lock for
  seconds and starve the 4-slot pool (the 504 lesson). Returns the deleted
  row count (logged).
- **Schedule**: `retentionLoop` (cmd) started at boot — purge once shortly
  after startup, then every 24 h; reads the setting fresh each run, so a
  setting change takes effect at the next daily pass. A settings PUT that
  carries `retention_days` also runs a **bounded synchronous purge**
  (20 batches): lowering the window shows its effect immediately, while a
  huge backlog is left to the daily loop instead of hanging the request.
- **UI**: Settings page gains a "Usage data retention" select: Keep
  forever (default) / 30 / 90 / 180 / 365 / 730 days, saved with the
  existing save flow.

## Tasks

- [x] `store`: `PurgeOldUsage` (batched, capped), `RetentionDays`/
  `SetRetentionDays` + validation, `RetentionCutoff`, `PurgeByRetention`.
- [x] `api`: settings pair carries `retention_days`; bounded synchronous
  purge on a PUT that sets it.
- [x] `cmd`: `retentionLoop` (startup pass + 24 h ticker), cancelled with
  the signal context.
- [x] Tests: store (setting round-trip, junk reads as forever, cutoff
  math, strict `<` boundary, batching >1000 rows + cap + backlog flag,
  forever no-op), api (settings round-trip, currency-only PUT keeps the
  window, validation bounds, purge-on-put).
- [x] Docs: README "Data retention" section, `docs/api-contract.md`
  settings pair, this plan.

## Verification

- `make ci` green.
- Store test proves rows at exactly the cutoff survive (`ts < cutoff` is
  strict) and a >batch-size backlog drains fully in one call.
- Manual: set 30 days on the test deployment, confirm log line
  `retention: purged N usage rows` and that the Usage page oldest row
  stays inside the window.

## Decisions

- **Default keep forever** (operator's call): upgrading must never delete
  history silently; retention is opt-in per instance.
- **Days, not months**: months vary; the setting is a day count, the UI
  offers friendly presets.
- **Batch size 1000**: small enough that each DELETE is milliseconds even
  on the N5195, large enough that a big backlog drains in seconds.
- **No VACUUM / auto_vacuum change**: file reuse is enough at homelab
  scale; shrinking the file is not worth a write-lock stall.

## Open questions

- Whether the Settings page should show current usage row count / DB size
  next to the control (nice-to-have, decide during UI work).

## Changelog

- 2026-11-25: plan written (queued behind the fairness-ledger ship).
- 2026-11-25: implemented (store purge + setting, settings pair, daily
  loop, Settings-page select, tests, docs). The PUT purge is a bounded
  synchronous pass (20 batches) rather than the async pass first sketched
  — deterministic for tests and gives the operator immediate feedback.
  Reviewer gate: see commit. Deployed with the next `:latest` image.
- 2026-12-08: #186 — the Goal line above calls `usage_log` "the only table
  that grows without bound". It is the only table **retention** bounds;
  `audit_log` is append-only by design and is not pruned — it is the
  tamper-evidence trail, so a delete path is precisely what must not exist,
  and the maintainer settled it in #186. Plan history is not rewritten: the
  corrected claim lives in `docs/workflows/usage-and-retention.md` and
  `docs/userguide/retention.md`, the decision in
  `docs/workflows/audit-log.md` → Growth and query cost.
