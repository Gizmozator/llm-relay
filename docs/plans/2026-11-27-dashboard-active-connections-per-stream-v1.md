# Dashboard: Active connections — one row per running stream

**Owner:** maintainer
**Date:** 2026-11-27
**Ticket:** Gitea #38
**Status:** shipped (`wt/38` → main)

## Problem

The Active connections panel grouped **every** row by
`user|key|model|endpoint|session|IP`, so concurrent streams from one
session (e.g. an agent harness with subagents — same key, model,
endpoint, `X-Session-Id` and IP) collapsed into a single row like
`1m 13s ×2 · 2 done`. The owner wants one row per **active** stream:
3 running streams render as 3 rows.

## Constraint (do not regress)

Plan `2026-11-21-backend-live-status-conn-grouping-v1.md` introduced the
grouping to fix "Active connections shows multiple entries on same
session": a busy agent session produces one HTTP request per turn, and
with the 60 s finished-memory the panel filled with 5+ identical-looking
rows. The finished-row fold must stay — it also keeps a session visible
during tool-call gaps (nothing runs between turns).

## Design (owner decisions, 2026-11-27)

Split the two row classes instead of inventing a new group key:

1. **Running streams** (`running: true`): no grouping. One row per live
   stream, each with its own elapsed timer. A stream can only be running
   once, so row count equals real concurrency — no re-spam.
2. **Finished streams** (`running: false`, 60 s memory): keep the
   2026-11-21 fold by `user|key|model|endpoint|session|IP` — one dimmed
   `done Xs ago ×N` row per session, exactly as before.
3. **Sort:** running rows first, newest start first; folded rows after,
   newest latest-activity first (a finishing row lands at the top of the
   finished block instead of jumping to the table bottom).
4. **Stream id exposed:** `proxy.Stream.ID` serializes as `json:"id"`
   (was `json:"-"`), flowing through `/api/admin/live` via
   `LiveConnection`. `started_at` is second-precision and parallel
   subagents can start in the same second — not a safe React key.
   Running-row React key = `r:<id>`, folded key = `f:<fold>`.

Backend payload stays raw per-request; grouping remains display-only
(`web/src/pages/dashboardConnections.ts`, pure + memoized on `[data]`).

## Out of scope

- Any change to the 60 s finished-memory window.
- Personal (non-admin) `/api/live` — unchanged, still omits connections.

## Verification

- Go: `TestLiveConnectionsPerStreamIds` (3 same-session streams → 3
  distinct ids; after `Leave` → 2 running + 1 finished same id),
  `TestLiveConnectionsAdminOnly` extended.
- Web: 48 tests pin running split keyed by id, fold ×N, mixed ordering,
  folded latest-end sort, fold-key component separation.
- Mutation proofs: fold applied to running rows (3 tests die), key
  fallback to `started_at` (3 tests die).

## Changelog

- 2026-11-28: shipped (`Feat: one dashboard row per running stream (#38)`).
