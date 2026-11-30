# Usage recording & retention

Two coupled loops: buffered write path (`internal/usage/recorder.go`) and retention purge (`internal/store/retention.go`). `usage_log` is the only unbounded table.

## Recorder

Handlers `Submit(*store.UsageEvent)` → buffered chan (1024) → single writer goroutine: `store.InsertUsageContext` + `store.TouchKeyContext` (`last_used_at`, skipped for key 0 = synthetic federation key) — each write runs under its own deadline (#49), so one wedged insert fails loud instead of parking the queue behind it. Contract:
- `Submit` never blocks: full buffer → event dropped, logged throttled (1st + every 100th: `usage recorder full, dropped N events`). A sustained drop rate = SQLite write path slower than traffic.
- `Submit` after `Close` drops instead of panicking (streams finishing past the shutdown deadline), logged throttled like the full-buffer case (1st + every 100th).
- `Close(timeout)` drains; on timeout abandons the queue (logged count) and waits a further bounded grace for the writer to exit its in-flight iteration — the writer checks the abandon signal first (loop top and between the two writes of one event), so at most the write already in flight lands, bounded by `insertTimeout` (10 s), and the grace is derived as 2×`insertTimeout` (#64 — not busy_timeout, the earlier bound was wrong). If even that grace expires (wedged driver) Close logs loudly and returns anyway: guaranteed return over unbounded hang (#39). Shutdown calls `Close(5s)`.
- Insert failure = logged `usage insert failed`, event lost; request unaffected.

Row content (highlights): ts UTC RFC3339, user/key, client_ip, session_id, endpoint, model id/requested/upstream, token buckets (prompt incl. cached/cache-write, completion), cost micro-units, price snapshot, plus fed stamps `fed_direction`/`fed_peer_id`/`fed_user`/`fed_conn_id` → [federation.md](federation.md). The same table IS the fairness ledger (query, not structure) → [fairness.md](fairness.md). Client `X-Session-Id` is bounded at the proxy boundary before recording (#72): ids ≤128 B are stored verbatim, longer ones collapse to the sessions tracker's stable `h:<sha256>` digest, so oversized headers can never bloat rows.

## Retention

Setting `usage_retention_days` (settings table): `0`=forever (default — upgrading must never delete history), else 30..3650 (`retentionMinDays/MaxDays`; junk/unparseable reads as forever). Rows with `ts < now−days` (strict) are purged; comparison is lexicographic on RFC3339 UTC.

Purge = batches of 1000 rows, each DELETE its own short transaction (`purgeBatch`) — one big DELETE would hold the SQLite write lock and starve the pool (the 504 lesson). Enforcement points, all via `store.PurgeByRetention`:
1. startup pass + every 24 h (`retentionLoop`, capped at `store.RetentionPassBatches` batches per pass — 1 M rows — and cancellable on shutdown; a leftover logs `backlog remains, the daily pass will continue` and rides the next pass);
2. immediately on `PUT /api/admin/settings` lowering the window (capped 20 batches; leftover logged `backlog remains, the daily pass will continue`).

Raising retention does nothing (deleted is deleted). Logs: `retention: purged N usage rows`.

## Settings API

`GET/PUT /api/admin/settings` → `{currency, retention_days, version_warn}`; PUT requires `currency` (2–5 letters, uppercased), `retention_days`/`version_warn` optional (absent = unchanged); audited `settings.update`. Usage reads: `GET /api/usage/{summary,detail,requests,requests/export}` (own) and `/api/admin/usage/*` (all) → surfaced on dashboard Usage pages.

## Operator notes

- Disk only shrinks via retention (no auto-vacuum documented); forever = plan your own rotation.
- `retention_days` < red-limit window starves fairness history — red `all` window reads the retained ledger; keep retention ≥ your audit needs.
- Recorder drops are lossy by design (never stall a live request); occasional single drops on bursts are tolerated, floods are not.
