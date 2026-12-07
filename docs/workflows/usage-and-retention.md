# Usage recording & retention

Two coupled loops: buffered write path (`internal/usage/recorder.go`) and retention purge (`internal/store/retention.go`). `usage_log` is the only unbounded table.

## Recorder

Handlers `Submit(*store.UsageEvent)` → buffered chan (1024) → single writer goroutine: `store.InsertUsageContext` + `store.TouchKeyContext` (`last_used_at`, skipped for key 0 = synthetic federation key) — each write runs under its own deadline (#49), so one wedged insert fails loud instead of parking the queue behind it. Contract:
- `Submit` never blocks: full buffer → event dropped, logged throttled (1st + every 100th: `usage recorder full, dropped N events`). A sustained drop rate = SQLite write path slower than traffic.
- `Submit` after `Close` drops instead of panicking (streams finishing past the shutdown deadline), logged throttled like the full-buffer case (1st + every 100th).
- `Close(timeout)` drains; on timeout abandons the queue (logged count) and waits a further bounded grace for the writer to exit its in-flight iteration — the writer checks the abandon signal first (loop top and between the two writes of one event), so at most the write already in flight lands, bounded by `insertTimeout` (10 s), and the grace is derived as 2×`insertTimeout` (#64 — not busy_timeout, the earlier bound was wrong). If even that grace expires (wedged driver) Close logs loudly and returns anyway: guaranteed return over unbounded hang (#39). Shutdown calls `Close(5s)`.
- Insert failure = logged `usage insert failed`, event lost; request unaffected.

Row content (highlights): ts UTC RFC3339, user/key, **the key's display name as a snapshot on the row** (`key_name`, see Key identity below), client_ip, session_id, endpoint, model id/requested/upstream/uid, token buckets (prompt incl. cached/cache-write, completion), cost micro-units, price snapshot, plus fed stamps `fed_direction`/`fed_peer_id`/`fed_user`/`fed_conn_id` → [federation.md](federation.md). The same table IS the fairness ledger (query, not structure) → [fairness.md](fairness.md). Client `X-Session-Id` is bounded at the proxy boundary before recording (#72): ids ≤128 B are stored verbatim, longer ones collapse to the sessions tracker's stable `h:<sha256>` digest, so oversized headers can never bloat rows.

## Federation credit stamp (migration 0043, #165)

`usage_log.fed_credit` (INTEGER NOT NULL DEFAULT 0) marks a row as the **credit leg** of a federation double entry: the ledger half saying "this account served this request", written beside the primary leg for the same request that this box also holds. The three writers that create a pair stamp their credit leg — `proxy.fedMirrorRow` (hub mirror crediting the hosting peer's owner), `fed.meterTransit` and `fed.meterTransitLink` (the served leg of a transit pair) — and the busy/utilization reconstruction (`store.busyBuckets`) counts only legs with `fed_credit = 0`, so one physical occupation contributes one `[ts − latency_ms, ts]` window instead of two.

**The pair is written atomically (#167).** Both legs are one fact about one request, so each writer submits them as a single unit that lands in ONE transaction (`store.InsertUsagePair`): the hub mirror goes through the recorder as one `SubmitPair` item, and both transit meters call `InsertUsagePair` directly under their detached `fedMeterTimeout`. A partial pair is therefore impossible — a failed leg rolls the whole pair back. The defect this closes: written as two separate inserts, a failed *consumed* insert left the *stamped* credit leg alone, and since `busyBuckets` counts only `fed_credit = 0` legs, that request then contributed **0** busy windows for a real occupation (it contributed 1 before #165). All-or-nothing also closes the recorder's drop seam: a full buffer now drops both legs or neither, where two separate `Submit` calls could keep the mirror and drop the primary. The connection budget is unchanged — the tx holds exactly one pooled conn for the pair (the two sequential inserts already peaked at one), and the ctx bounds conn acquisition, the `BEGIN IMMEDIATE` lock wait and both inserts, so a wedged write lock still fails the pair at the deadline and releases its conn rather than parking the metering goroutine. No migration: this is a pure write-path change.

What it is **not**: a direction filter. A spoke's own served row (naming neither a peer nor a link — its counterparty is a `hub_connection`, stamped `fed_conn_id`) and a box that only routes are the ONLY row this box holds for that traffic, and they keep counting; that is why the pair is stamped by its writer instead of the query guessing from `fed_direction`. Stamping changes nothing else about the mirror: `ts`, `model_id` and `latency_ms` stay byte-identical to the primary leg, because the fairness ledger's reconciliation is built on that copy (#146). Cost, token and request-count aggregates still see both legs — a credit leg is real ledger spend, only the busy math must not see it twice.

## Model identity stamp (migration 0045, #169)

`usage_log.model_uid` (TEXT, NULL) is the resolved model's **stable identity** — the UUID v4 minted at the origin (see [federation.md](federation.md) for the identity lifecycle). It is stamped at write time by the three writers that resolve a model to a row: `proxy.record` (local traffic), `fed.meterTransit` and `fed.meterTransitLink` (transit pairs — the pair is two struct copies of one base event, so one stamp covers both legs, and the hub mirror inherits it by the same struct copy). `insertUsage` is the single persistence point: `nullable(e.ModelUID)` — NULL when no identity was resolvable (a refused request with no model, or any pre-#169 row).

The stamp exists so a usage row **survives the death of its model row**: a rename, a role change or a hard delete takes the `models` row (and `models.model_uid`, the hot-path cache) with it, but the durable `model_identity` table outlives it. The read path joins `model_identity mi ON mi.uid = u.model_uid` and resolves `COALESCE(mi.model_id, u.model_id)` — a re-materialized model (same UUID, fresh row) picks the old rows up instead of dropping them. Every NULL falls back to the row's own `model_id`, so pre-#169 rows behave exactly as they do today. The re-attribution rule and the passes that apply it → [fairness.md](fairness.md).

## Serving-owner stamp (migration 0046, #173)

`usage_log.served_owner_user_id` (INTEGER, NULL) is the fairness-credit **owner of the backend that served the row**, snapshotted at write time. `proxy.record` stamps it from the backend it actually dialed (so a GROUP row carries the answering member's owner, not the pool's nominal first member) through `store.ServedOwnerOf`, which returns NULL for the two shapes the ledger must not credit: an **unowned** backend (#47, the relay's own capacity) and a **synthetic** `peer://`/`hub://` one (#136, a partner's hardware). The federation transit writers and the hub's fed mirror carry no stamp on purpose — those legs are credited through `fed_peer_id`/`fed_link_id`, and a local stamp beside a peer credit would be a second, contradictory credit for one request.

The stamp exists for the same reason `model_uid` does, and covers what #169 cannot: the ledger's served side is derived by joining `usage_log → models → backends`, `usage_log.model_id` has no foreign key, and the consumed side reads `usage_log` alone — so a hard-deleted model row used to delete one leg of a double entry and leave the other (the spender charged, nobody credited, `Net` negative, the red limit gating on it). `model_uid` cannot help a row that was written before the box upgraded (the UUID is minted at row creation) or whose identity row is gone too. The owner is a fact this box knows at record time, so this column records it.

The read path **prefers the join and falls back to the stamp** (`COALESCE(b.owner_user_id, u.served_owner_user_id)`), so a row whose model row still exists is attributed exactly as before. Migration 0046 backfills every existing row whose backend is still resolvable and leaves the rest NULL — an orphan is not re-attributed by guessing. The passes that read it, the self-use guards that must agree with it, and why pass 4 stays out → [fairness.md](fairness.md).

## Key identity (migration 0041, #152/#153)

Every row carries `key_name` — the key's display name **as it was when the row was recorded**. The readers (detail/requests/export rows and the `group_by=key` buckets in `internal/store/usage.go`) read that column and never join `api_keys`, so nothing that removes a key row can rewrite billing history:

- `store.DeleteUser` deletes the account's key rows with no usage guard (#153) — the names survive;
- `store.PurgeKey` refuses a key the ledger names, but recording is asynchronous, so a request in flight when the key was revoked can still insert its row *after* the purge (#152: measured 268 orphans in 300 races). That row lands carrying its own name.

`key_name` is NULL in exactly two cases, and both keep their old markers: the synthetic federation key (`api_key_id` 0/NULL → `federation` / `federation · <peer>`) and a row written before 0041 whose key row was already gone (→ `(deleted key)`; the backfill cannot invent a name it never had). Two defences keep the federation rows nameless: `proxy.record` only snapshots a name for a real key row (`k.ID != 0` — the federation identity authenticates as `APIKey{ID: 0, Name: "federation"}`), and the hub's fed mirror row clears the name it copied from the primary (the consumer's key name must not ride onto the host's credit row). The readers add the third: a synthetic row is federation traffic whatever its name column says, so the marker wins over any stray name — in the bucket and in the row list alike. The snapshot is not a reference: renaming a key does not rewrite the rows it already billed.

Retention is unaffected — rows age out on `ts`, and nothing on the purge path reads `api_keys`.

**Follow-up seam (owner decision, not part of this fix):** with the name independent of the key row, `PurgeKey`'s `NOT EXISTS (usage_log …)` guard and its revoke precondition are no longer needed to keep history readable — what they now protect is #44's by-key filter (a purged id stops being filterable) and the key list's own history. Whether a served key should become freely deletable is a product call; do not drop the guard on the strength of 0041 alone.

## Federation read indexes (migration 0047, #179)

`usage_log`'s four original indexes (0001) cover `ts`, `api_key_id`, `user_id` and `session_id` — nothing covered the federation stamps, so every read filtering on `fed_peer_id` or `fed_link_id` walked the whole window through `idx_usage_ts` and kept the few rows that carry the stamp. That includes `store.FedPeerRedCheck`'s consumed fold, which `proxy/redlimit.go` runs on the federation request path, plus `store.FedPeerTotals` (fairness panel) and `store.FedPerf`'s fed leg.

Migration 0047 adds two **partial** indexes: `(fed_peer_id, ts) WHERE fed_peer_id IS NOT NULL` and `(fed_link_id, ts) WHERE fed_link_id IS NOT NULL`. Partial because these columns are NULL on every non-federation row — the majority on any box that is not a pure hub — so a full index would add an entry per row of the largest table to index a value most rows do not have. Measured on a 300 k-row / 90-day fixture (~10% fed-stamped, median of 7): the red-limit fold 150.2 → 1.6 ms, the fairness served fold 154.0 → 11.8 ms (30 d) and 451.4 → 33.8 ms (90 d), `FedPerf`'s fed leg 137.6 → 14.3 ms. Cost: 0.45 + 0.69 MiB of b-tree (the same indexes un-partialled: 8.6 + 8.6 MiB), ~40 ms per 20 000 fed-stamped inserts with plain local inserts unchanged, and a startup lock while the two b-trees build on an existing DB (39 + 46 ms at 300 k rows, 144 + 169 ms at 1 M, inside `db.Migrate`'s transaction, before any listener accepts traffic).

Partial only works if the planner can prove the query's `WHERE` implies the index predicate, and every reader either names a counterparty (`fed_link_id=?`, `fed_peer_id > 0`) or writes `IS NOT NULL` — so it does, including the `> 0` shape where SQLite has to derive NOT NULL from the comparison. `TestMigrate0047FedIndexesAreUsed` pins the `EXPLAIN QUERY PLAN` of both real shapes; `TestMigrate0047LeavesPlainRowsUnindexed` pins that an unstamped row still costs nothing. An index on `fed_direction` was measured and does **not** help (`''` is the majority value, `!= ''` is a negation) and is deliberately not there.

## Retention

Setting `usage_retention_days` (settings table): `0`=forever (default — upgrading must never delete history), else 30..3650 (`retentionMinDays/MaxDays`; junk/unparseable reads as forever). Rows with `ts < now−days` (strict) are purged; comparison is lexicographic on RFC3339 UTC.

Purge = batches of 1000 rows, each DELETE its own short transaction (`purgeBatch`) — one big DELETE would hold the SQLite write lock and starve the pool (the 504 lesson). Enforcement points, all via `store.PurgeByRetention`:
1. startup pass + every 24 h (`retentionLoop`, capped at `store.RetentionPassBatches` batches per pass — 1 M rows — and cancellable on shutdown; a leftover logs `backlog remains, the daily pass will continue` and rides the next pass);
2. immediately on `PUT /api/admin/settings` lowering the window (capped 20 batches; leftover logged `backlog remains, the daily pass will continue`).

Raising retention does nothing (deleted is deleted). Logs: `retention: purged N usage rows`.

## Settings API

`GET/PUT /api/admin/settings` → `{currency, retention_days, version_warn}`; PUT requires `currency` (2–5 letters, uppercased), `retention_days`/`version_warn` optional (absent = unchanged); audited `settings.update`. Usage reads: `GET /api/usage/{summary,detail,requests,requests/export}` (own) and `/api/admin/usage/*` (all) → surfaced on dashboard Usage pages.

**Naming a usage row's user (#150)**: `usage_log.user_id` is not always a `users` row — `0` is the spoke's federation identity (`store.SpokeFedUserID`, written by `fed/serve.go`), `-1`/`≤ -2` are the federation ledger accounts (`FedVirtualUserID`/`FedConnVirtualID`), `≤ -1e9` a peering partner (`PeerLinkVirtualID`). Every read that labels one resolves it through `store.UserLabeler` (`store/userlabel.go`) — the ledger's own helpers and fallbacks, so the Usage and Fairness pages cannot name the same row differently — and `(deleted user)` (`store.DeletedUserLabel`) is produced only for a `user_id ≥ 1` with no `users` row. `group_by=user` is the one dimension with its own query (`summarizeByUser`: group by id, label in Go, fold same-label buckets); the others stay plain SQL expressions. `UsageRow` carries the raw `user_id` beside the label so a view never parses it. **The labeler is warmed before the row cursor opens** (`store.NewCursorLabeler`, used by `UsageDetail`, `UsageRequests`, `StreamUsageRequests`, `summarizeByUser` and the ledger's by-user fold): `Label`'s lazy name load issues two queries on the same `*sql.DB`, and an open `*sql.Rows` holds its pooled connection for the whole loop — so loading from inside the loop is a hold-and-wait, and with the 4-connection pool (`internal/db/db.go`) four concurrent usage views can each take a cursor and then all four block waiting for a fifth connection nobody will release. The one-off `store.UserLabel` and `store.FedUserSpend`'s fold keep the lazy form: neither runs under a cursor. Pinned by `TestCursorLabelingNeverQueriesUnderAnOpenCursor`, which runs every cursor site against a ONE-connection pool.
Two consequences of folding on the label: `store.ReservedUserLabel` keeps that
vocabulary unregistrable (`api.validateUsername` refuses `federation`,
`Federation`, `Federation - <hub>`, `Peer: <partner>` and `(deleted user)` at
every username writer, so a live account can never merge into an identity
bucket), and the group cap bounds distinct **ids**, not label buckets — a fold
that straddles the cut is only partly materialized, with `truncated` still
honest and totals exact.

## Operator notes

- Disk only shrinks via retention (no auto-vacuum documented); forever = plan your own rotation.
- `retention_days` < red-limit window starves fairness history — red `all` window reads the retained ledger; keep retention ≥ your audit needs.
- Recorder drops are lossy by design (never stall a live request); occasional single drops on bursts are tolerated, floods are not.
