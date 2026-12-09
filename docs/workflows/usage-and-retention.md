# Usage recording & retention

Two coupled loops: buffered write path (`internal/usage/recorder.go`) and retention purge (`internal/store/retention.go`). `usage_log` is the only table retention bounds — `audit_log` is append-only by design and grows forever → [audit-log.md](audit-log.md).

## Recorder

Handlers `Submit(*store.UsageEvent)` / `SubmitPair(...)` → buffered chan (1024) → single writer goroutine that drains **up to 64 queued events per pass and lands them in ONE transaction**: every event's usage row (both legs of a #167 pair together) plus one coalesced `last_used_at` touch per distinct key, key 0 (the synthetic federation key) skipped (#193). One pass runs under one deadline (#49/#76), so a wedged write fails loud instead of parking the queue behind it. Contract:
- `Submit` never blocks: full buffer → event dropped, logged throttled (1st + every 100th: `usage recorder full, dropped N events`). A sustained drop rate = SQLite write path slower than traffic.
- `Submit` after `Close` drops instead of panicking (streams finishing past the shutdown deadline), logged throttled like the full-buffer case (1st + every 100th).
- `Close(timeout)` drains; on timeout abandons the queue (logged count) and waits a further bounded grace for the writer to exit its in-flight **batch** — the in-flight unit is a batch since #193, bounds in [Shutdown bounds](#shutdown-bounds-re-derived-for-batches-193). If even that grace expires (wedged driver) Close logs loudly and returns anyway: guaranteed return over unbounded hang (#39). Shutdown calls `Close(5s)`.
- A failed batch is never silently a lost batch → [What a failed batch costs](#what-a-failed-batch-costs). Request unaffected by any of it.

### What the batching is worth (and what it is not)

The ticket's framing was "two WAL commits (two fsyncs) per request". The two commits were real; the fsyncs stopped being the bill when #184 put `synchronous=NORMAL` on the DSN. Measured on this repo's own fixture (`internal/usage/batch193_bench_test.go`, the two-write-per-request pattern over 200 requests): `synchronous=FULL` 41.9–44.1 µs/row, `NORMAL` 41.9–46.0, `OFF` 41.9–46.3 — durability mode makes no measurable difference here, so what batching removes is **per-transaction overhead, not fsyncs**.

| measured | before #193 | after #193 |
|---|---|---|
| drain of a full 1024-event queue | 12.3–19.3 k events/s (52–84 ms) | 26.1–31.6 k events/s (32–39 ms) |
| per event, sustained | 52–82 µs | 32–38 µs |
| lone event, `Submit` → durable | 58–60 µs | 73–102 µs |
| paced at 50 / 500 / 2 000 req/s | queue high-water **1**, 0 drops | queue high-water **1**, 0 drops |

Read the last row honestly: **the recorder was never the ceiling at plausible traffic.** Paced at 50, 500 and 2 000 requests/s the queue's high-water mark is one event and nothing is dropped — the pre-#193 writer already kept up with ~16 k requests/s, four orders of magnitude above a homelab relay. The drop path the ticket points at is real but only reachable at rates this box will never see. What the change buys is headroom (≈1.9× drain rate), commits per request (2 per event → 1 per ≤64 events) and per-row write-lock time — not a fixed outage. The cost is the lone-event row: one event now pays for a transaction (`BEGIN IMMEDIATE` + `COMMIT`) instead of two autocommit writes, ~+20 µs to durability. It is invisible to request latency (`Submit` is asynchronous and never waits for the write) and the idle recorder has three orders of magnitude of headroom either way.

### Batch size: 64

`drainBatch = 64`, from the sweep in `internal/usage/batch193_sweep_test.go` (full queue, median of 30, timed to durability): 17.3 k events/s at N=1, 25.1 k at 8, 30.0 k at 32, **33.2 k at 64**, 34.8 k at 128 (+5 %), 36.4 k at 256 (+4.6 %). Past 64 every doubling buys ~5 % while the write lock it holds doubles — 1.56 ms at 64, 3.07 ms at 128, 6.4 ms at 256 (`BEGIN IMMEDIATE` → `COMMIT`) — and every other writer on the file (the fed meter on the request path, the retention purge, admin writes) waits that out under `busy_timeout`. The ticket's example of 50 sits on the same plateau.

Touch coalescing is a second win on the same pass: 1024 events against one key are one `UPDATE` instead of 1024 (~20 % of the drain at that shape). The coalesced stamp is the **newest** `ts` seen for that key (RFC3339 UTC, so a lexicographic max), not the last one in queue order — two requests can finish out of order and `last_used_at` must not step backwards. Touches are best-effort in both paths: a touch that fails is logged (`key touch failed …`) and never costs a usage row (#213) — inside the batch the rows are re-landed without the stamps, and in the replay only the keys whose rows actually landed are touched, so `last_used_at` never names a key the ledger has no row for.

### What a failed batch costs

Batching moves the loss granularity from one row to a batch, so the recorder has an explicit policy per failure:

| failure | what happens | rows lost |
|---|---|---|
| a statement inside the batch fails (bad row, trigger, constraint) | the transaction rolls back and the batch is replayed **one event at a time** under one shared `insertTimeout` — the pre-#193 path, and it touches only the keys whose rows landed | only rows that fail on their own (usually 1) |
| a key `UPDATE api_keys` touch fails | best-effort (#213): the touch is logged and the batch is re-landed **once** as a rows-only transaction riding the batch's own deadline — the rows land, the stamps are skipped. A stamp is never worth a per-event replay on a database that just failed | none (the `last_used_at` stamps) |
| the batch's `COMMIT` fails | **not replayed**: "commit refused" cannot be told from "commit landed, error came after", and replaying that double-bills. Logged `usage batch commit failed (N so far): … — M rows lost` | up to 64 events / 128 rows |
| the `ROLLBACK` after a failed statement fails too | **not replayed** (#213), same rule as a failed commit: `database/sql` returns that connection to the pool unless the driver says it is dead (putConn discards only on `driver.ErrBadConn` or a failing `IsValid`), so the transaction may still be open on it and replaying through the pool could land every row twice. Logged `usage batch rollback failed (N so far): … — M rows lost` | up to 64 events / 128 rows |
| the replay's shared deadline expires | logged `salvage deadline spent, N rows lost` | what the deadline cut off |
| `Close` abandons mid-replay | logged `salvage abandoned at shutdown, N rows lost` | what was not yet replayed |
| buffer full at `Submit` | unchanged, documented lossy path | whatever overflowed |

The rule is that **a batch is never silently a lost batch**, and that **no row is ever written twice**: the two failures that cannot be replayed are the two whose outcome the writer cannot see — a `COMMIT` that failed and a `ROLLBACK` that failed — and both are counted and logged instead. That bounds the loss the batching itself introduces at one batch (64 events, 128 rows when every event is a federation pair), and it needs a storage-level failure: `_txlock=immediate` means the write lock is already held from `BEGIN` to `COMMIT`, so contention cannot produce either — disk-full, an I/O error, or the deadline expiring inside the commit can. Against the >99 % accuracy bar: a box would have to lose a whole batch for every ~64 rows of traffic to breach it, and every other row above replays instead of dropping.

Pair-atomicity (#167/#173) survives batching: inside a batch both legs ride the same transaction as everything else in it, and in the replay a pair goes through `store.InsertUsagePair` as its own transaction. A pair is never split across two commits — pinned by `TestPairStaysAtomicInsideABatch`.

### Shutdown bounds (re-derived for batches, #193)

`insertTimeout` (10 s) bounds one **pass**, not one write: the batch transaction runs under a single deadline, and the replay pass that can follow it runs under one shared deadline of its own (one for the pass, not one per event). One loop iteration after an abandon signal is therefore at most two bounded passes — the batch write, then the replay if the batch failed before its commit — so `abandonGrace` stays **2×`insertTimeout` = 20 s** while its derivation changes from "insert + key touch" to "batch write + replay pass". The writer re-checks the abandon signal at the loop top and between those two passes, so it usually abandons right after the batch.

#213 added a third shape and deliberately did not move the bound: a batch whose key touches failed is re-landed once as a rows-only transaction, and that transaction **rides the batch's own deadline** rather than starting a third pass, so batch + rows-only replay together still cost at most one `insertTimeout` and the 2× derivation is unchanged.

What lands after `Close` abandons: at most the batch already in flight — up to 64 events (128 rows), rows and touches together in one commit, because a committed batch has no seam to cut in. Before #193 the same bound covered one event plus its touch. `Close` still guarantees a return: the grace is finite, and a wedged driver past it logs `writer goroutine stuck after abandon signal; proceeding with shutdown` and returns anyway (#39).

Row content (highlights): ts UTC RFC3339, user/key, **the key's display name as a snapshot on the row** (`key_name`, see Key identity below), client_ip, session_id, endpoint, model id/requested/upstream/uid, token buckets (prompt incl. cached/cache-write, completion), cost micro-units, price snapshot, plus fed stamps `fed_direction`/`fed_peer_id`/`fed_user`/`fed_conn_id` → [federation.md](federation.md). The same table IS the fairness ledger (query, not structure) → [fairness.md](fairness.md). Client `X-Session-Id` is bounded at the proxy boundary before recording (#72): since #226 every id — whatever its length or shape — collapses to the sessions tracker's stable `h:<sha256>` digest, so headers can never bloat rows and a raw id can never impersonate another session's digest. Rows written before #226 keep their older form (ids ≤128 B were stored verbatim), so one session's history can split across the upgrade boundary once.

## Federation credit stamp (migration 0043, #165)

`usage_log.fed_credit` (INTEGER NOT NULL DEFAULT 0) marks a row as the **credit leg** of a federation double entry: the ledger half saying "this account served this request", written beside the primary leg for the same request that this box also holds. The three writers that create a pair stamp their credit leg — `proxy.fedMirrorRow` (hub mirror crediting the hosting peer's owner), `fed.meterTransit` and `fed.meterTransitLink` (the served leg of a transit pair) — and the busy/utilization reconstruction (`store.busyBuckets`) counts only legs with `fed_credit = 0`, so one physical occupation contributes one `[ts − latency_ms, ts]` window instead of two.

**The pair is written atomically (#167).** Both legs are one fact about one request, so each writer submits them as a single unit that lands in ONE transaction: the hub mirror and both transit meters hand the pair to the usage recorder as one `SubmitPair` item (#194), and the recorder's writer lands both legs in the batch's transaction — or, in the per-event replay after a failed batch, through `store.InsertUsagePair` as its own transaction. A partial pair is therefore impossible — a failed leg rolls the whole pair back, and a full buffer or a closed recorder drops **both legs or neither**. The defect this closes: written as two separate inserts, a failed *consumed* insert left the *stamped* credit leg alone, and since `busyBuckets` counts only `fed_credit = 0` legs, that request then contributed **0** busy windows for a real occupation (it contributed 1 before #165). All-or-nothing also closes the recorder's drop seam: a full buffer now drops both legs or neither, where two separate `Submit` calls could keep the mirror and drop the primary. The connection budget is unchanged — the recorder's writer holds exactly one pooled conn per pair it lands, and its `insertTimeout` bounds conn acquisition, the `BEGIN IMMEDIATE` lock wait and both inserts, so a wedged write lock fails the pair at the deadline and releases its conn rather than parking a writer. No migration: this is a pure write-path change.

### Transit metering is asynchronous (#194)

Before #194 the transit pump ran `store.InsertUsagePair` **on the requester's tail** — `meterTransit`/`meterTransitLink` did `BEGIN IMMEDIATE` + two inserts + `COMMIT` under a detached `fedMeterTimeout` (10 s) *before* forwarding `ResEnd`, so every spoke→spoke and spoke→partner transit paid the write-lock wait behind a retention purge or a fairness poll, worst exactly when the DB was contended. The pair now goes to the process usage recorder via `SubmitPair` (the same non-blocking path the proxy already uses): the pump hands it over and forwards `ResEnd` immediately. Measured on this repo's fixture (a second connection holding the write lock, `meterTransit` wall time): a retention-purge batch (1000 rows) holds the lock ~16 ms and cost the transit request ~20 ms of tail latency synchronously, now ~0.8 ms; a 500 ms contention window cost ~532 ms, now ~0.6 ms; a wedged lock cost the full `busy_timeout` (5 s), now ~0.9 ms. The recorder column is flat because the reads `meterTransit` still does are WAL reads (they do not wait on the write lock) and `SubmitPair` never blocks.

**The new loss mode, stated both ways.** The recorder is lossy by contract, so a transit pair can now be dropped where the synchronous insert could only fail on a wedged lock:

| condition | pre-#194 (synchronous) | post-#194 (recorder) |
|---|---|---|
| write lock held by a purge/poll | the transit request **blocks** up to `busy_timeout` (5 s), then the pair fails and is logged | the request is **not** blocked; the pair waits in the recorder buffer and lands when the lock frees |
| recorder buffer full (sustained saturation) | n/a (no buffer) | the **whole pair** is dropped, logged throttled (`usage recorder full, dropped N events`) |
| pair submitted during `Close` | n/a | the **whole pair** is dropped, logged throttled (`usage recorder closed, dropped N events`) |
| recorder batch `COMMIT` fails | n/a | up to one batch of rows lost (both legs of every pair in it), logged with its row count |

Every drop is a **whole pair**, never one leg — an under-count, not the #167/#173 half-pair corruption — because the recorder treats the `usageItem` (both legs) as its atomic unit at every seam (buffer, `Close`/abandon, mid-batch rollback, failed commit). Against the >99 % accuracy bar: the recorder drains ~33 k events/s (#193) against plausible hub traffic of ~2 k req/s, so a full-buffer drop needs a sustained write stall far past anything a homelab hub sees; a single lost request is inside the bar, a blocked stream on the tail of every transit is not free either. The red-limit gate is untouched — it runs in `transitFrame` **before** forwarding, on the ledger state, not on this write, so making metering asynchronous lets through nothing the gate would have blocked and does not change what the gate sees (the consumed row becomes visible to later gate checks on the recorder's sub-second flush, exactly as every proxy row already does).

**Shutdown.** `main.go`'s defer order closes the fed manager **before** the recorder (`fedMgr.Close()` then `rec.Close(5s)`), so a transit pair submitted while the pumps wind down lands in the recorder and is drained by `rec.Close`. A pair submitted *after* the recorder has closed is dropped by contract — a whole pair, logged — and reaching it needs a transit pump descheduled past the whole `fedMgr.Close` + `rec.Close` budget, which the non-blocking `SubmitPair` makes pathological. No fed-side drain was added: the existing ordering already covers the normal shutdown, and a drain would only convert a logged whole-pair drop into a shutdown stall.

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

Migration 0047 adds two **partial** indexes: `(fed_peer_id, ts) WHERE fed_peer_id IS NOT NULL` and `(fed_link_id, ts) WHERE fed_link_id IS NOT NULL`. Partial because these columns are NULL on every non-federation row — the majority on any box that is not a pure hub — so a full index would add an entry per row of the largest table to index a value most rows do not have. Measured on a 300 k-row / 90-day fixture (~10% fed-stamped, median of 7): the red-limit fold 136.3 → 1.6 ms, the fairness served fold 139.8 → 11.2 ms (30 d) and 416.8 → 33.5 ms (90 d), `FedPerf`'s fed leg 143.3 → 13.6 ms. Cost: 0.4 + 0.7 MiB of b-tree (the same indexes un-partialled: 8.6 + 8.6 MiB), +50 ms per 20 000 fed-stamped inserts and +7 ms per 20 000 plain ones, and a startup lock while the two b-trees build on an existing DB (41 + 47 ms at 300 k rows, 144 + 169 ms at 1 M, inside `db.Migrate`'s transaction, before any listener accepts traffic).

One cost the served fold hides: it binds the index's leading column only through `IS NOT NULL`, which the planner takes as a range bound — the plan is `idx_usage_peer_ts (fed_peer_id>?)` — so a second key column that is not ordered across all those peers means **`ts` does not constrain the index scan at all**. The read has a **floor proportional to the stamped history the box retains**, not to the window it asks for, and that is a property of the plan, not of tuning: `TestMigrate0047FedIndexesAreUsed` pins it by asserting the served fold's plan must *not* claim a `ts` bound. The consequence is that below about a week, asking for a shorter window buys almost nothing. Measured on a 300 k-row / 90-day / 5 %-stamped fixture built from this repo's own migrations (median of 11, same DB with and without the indexes): the fold reads 4 ms → 1 ms at 1 d, 30 → 2 ms at 7 d, 133 → 6 ms at 30 d, 399 → 20 ms at 90 d, and an index-only walk over every stamped row costs ~1 ms at 1 d and at 90 d alike — that flat ~1 ms is the floor. Where it lands against the scan it replaces is box-dependent, because it is a race between the per-row cost of the plain `idx_usage_ts` window scan and the per-entry cost of walking the stamped index: on a box where that plain scan is already cheap per row, a sub-week fairness read can come out slightly slower than it was before 0047, and that is that box's scan cost rather than something to fix here. Either way the win lives at the month-scale windows the panels actually ask for — and a one-day read is reachable (`?days=1..365`, `?week=`, `?month=` in `internal/api/federation.go`).

Partial only works if the planner can prove the query's `WHERE` implies the index predicate, and every reader that filters on one stamp alone either names a counterparty (`fed_link_id=?`, `fed_peer_id > 0`) or writes `IS NOT NULL` — so it does, including the `> 0` shape where SQLite has to derive NOT NULL from the comparison. The one reader that does not qualify is `store.FedUserTotals`' by-user fold, which writes `fed_link_id IS NOT NULL` **inside an OR** (`(u.user_id > 0 OR u.fed_link_id IS NOT NULL)`, `internal/store/fedstats.go`): the planner cannot prove the index predicate from that, so that fold keeps its old `idx_usage_ts` plan — not broken by 0047, just not helped by it. The same trap caught `FedPeerRedCheck`'s **served** fold, which buried its `fed_link_id` test in an `OR` across three `LEFT JOIN`s: 0047's indexes could not reach it and it stayed at ~270 ms on the request path; #196 split it into two arms so the stamp test stands alone and really seeks `idx_usage_link_ts` ([peering.md](peering.md) → *Serving & ledger*). `TestMigrate0047FedIndexesAreUsed` pins the `EXPLAIN QUERY PLAN` of both real shapes and of the calendar-window form; `TestMigrate0047LeavesPlainRowsUnindexed` pins that an unstamped row still costs nothing. An index on `fed_direction` was measured and does **not** help (`''` is the majority value, `!= ''` is a negation) and is deliberately not there.

## Fed-perf overlay index (migration 0048, #207)

`usage_log`'s fifth index, `idx_usage_local_ts_lat ON (ts, latency_ms) WHERE
fed_direction = ''`, exists so the Fed-performance local overlay stops paying a
rowid lookup per row: the pass reads `ts` and `latency_ms` out of the index instead
of seeking `idx_usage_ts` and throwing every rowid back at the table. Read-side
numbers — see [federation.md](federation.md) — *Fed performance reconstruction*;
this section is the side that lands on the write path, because that is the
expensive half.

**Write cost, and why it is acceptable.** Every index entry is maintained inside
the recorder's insert, and the recorder is the ceiling on all metering — when it
falls behind it drops usage rows. Measured through the recorder's real write shape
(`InsertUsageContext` + `TouchKeyContext`, one transaction each, one writer) on a
grown ledger, fresh fixture per configuration, median of 4 runs: saturation
throughput **18 762 → 17 046 events/s (−9.1 %)**, per event 48 → 53 µs median
and 172 → 187 µs p99. Against the ~1 k requests/day a busy homelab hub offers,
17 046/s is three orders of magnitude of headroom either way, and a burst that fills
the recorder's whole 1 024-slot queue drains with zero drops on both sides. The
number that would have made this a bad trade is 20 %.

**Size and startup.** 3.20 MiB at 135 000 rows, 35.96 MiB at 1 500 000 — about 12 %
on top of the file, forever, on the one table retention does not bound. `DROP
INDEX` does not return it to the filesystem (freelist pages, the file keeps its
high-water mark), so the only way back down is retention or a rebuild. The build
itself runs inside `db.Migrate`'s transaction before any listener accepts traffic:
70 ms at 135 000 rows, 762 ms at 1 500 000, about 0.5 µs per row. Readers keep
working during it (WAL: a 312 000-row count finished in 54 ms next to a build in
flight); writers wait (measured: 180 ms, landing after the commit). Because the DSN
sets `busy_timeout(5000)`, a build past five seconds makes a second process sharing
the file fail startup with `SQLITE_BUSY` instead of queueing — roughly 10 million
rows, which a box with years of history and retention=forever reaches. A crash
mid-build is safe: the index and its `schema_version` row commit together or not at
all, so a killed boot leaves an intact file with no half-built index and the next
boot finishes the job (`TestMigrate207CrashMidIndexBuild`).

**What else it does to the planner.** Six other readers also write `WHERE
fed_direction = ''`, and a partial index is eligible for every query whose
predicate the planner can prove implies it — `fedOwnUsage`, `fedServerOwnedUsage`,
`FedUserTotals`' local pass, `FedLocalOnlyUsers`, `FedConsumedSlice` and the
peering served fold. They aggregate columns this index does not carry, so being
lured onto it means the rowid lookup the index exists to remove. Measured on a
200 000-row hub-shaped ledger at 30 d, median of 4 per cell
(`fedperf207_collateral_bench_test.go`): the served fold gets **1.81x** and the
consumed slice **1.20x**, `FedUserTotals` and the OWN hub hold their medians at
1.01–1.03x, and the OWN passes plus `FedLocalOnlyUsers` occasionally pick a plan
that costs them up to **0.76x** of their old time — run to run, not deterministically.
That trade was accepted for the heaviest read in the backend, and
`TestMigrate0048LedgerReadPlanDrift` fails if the planner ever chooses a third
option nobody measured. The #192 window-row guard is the one read that must not
move (it counts rows the index excludes) and
`TestMigrate0048WindowGuardStaysOnUsageTs` keeps it on `idx_usage_ts`. One plan
moved outside the fed panels: the pre-#196 served-fold statement that
`peering196_internal_test.go` keeps as a plan-pin foil now decomposes its OR-ed
stamp test (MULTI-INDEX OR over this index and `idx_usage_link_ts`), which is what
#196 recorded as impossible. The live fold is the split one and its pin is
unaffected; the teeth-check names the decomposition it sees now.

**Why the predicate is not narrower**, which is the shape most likely to be proposed
again. Predicating on the overlay's own junk-ts guard — `WHERE fed_direction = ''
AND unixepoch(ts) IS NOT NULL` — makes the index invisible to all six readers above
(their plans come back byte-identical, timings 0.94–0.97x with no coin flip) and
measures *better* on the overlay: 1.64x at 30 d against 1.57x. It is not shippable,
because a partial index predicate may not call a non-deterministic function and
`unixepoch(X)` is non-deterministic whenever X is a constant SQLite reads as a
clock: with that index, `INSERT INTO usage_log(ts, endpoint)
VALUES(''now'',''chat'')` fails at prepare time with `non-deterministic use of
unixepoch() in an index`. `CREATE INDEX` still succeeds, so the schema change looks
applied and only the insert fails, far from its cause. The recorder binds real
timestamps and never sees it; `internal/db`'s own migration test does.
`TestMigrate0048LiteralNowStillInserts` is the pin.

**Measured and rejected as well:** the six-column index the ticket sketched
(`ts, fed_direction, latency_ms, prompt_tokens, completion_tokens, cost_total`)
costs 65 % more index (62.1 vs 36.0 MiB at 1.5 M rows), builds slower (1.06 s vs
762 ms), writes slightly worse, and reads no better — the overlay never touches
tokens or cost. A non-partial `(ts, latency_ms)` index measured *worse than no
index* at 30 d (0.65–0.97x) while costing the most to write. Harnesses:
`internal/store/fedperf207_bench_test.go`,
`internal/store/fedperf207_collateral_bench_test.go`,
`internal/db/migration207_test.go` (all benchmarks; `make ci` does not pay for
them).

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
- Recorder drops are lossy by design (never stall a live request); occasional single drops on bursts are tolerated, floods are not. A drop is either a full-buffer `Submit` drop or a batch the database refused — the second always names its row count in the log (`usage batch commit failed … N rows lost`, `usage batch rollback failed … N rows lost`, `salvage deadline spent, N rows lost`), so a gap in the ledger is never unexplained.
