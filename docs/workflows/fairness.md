# Fairness & rate limiting — concepts + tuning

Gate layers on `/v1` + admin surface: abuse tiers, login lockout, in-flight shed, red limit (fairness ledger enforcement), per-model admission queue, session affinity, backend selection. Code: `internal/ratelimit`, `internal/admission`, `internal/proxy/{redlimit,inflight,sessions,groups,utilization,admission}.go`, `internal/store/{fedredlimit,fedstats}.go`.

## Abuse tiers (ticket #18)

In-process token buckets (`ratelimit.Store`, `StoreMax=65536` buckets, TTL sweep + LRU to 90%). **rate≤0 or burst≤0 disables the tier.** Deny = 429 + `Retry-After: ceil((1-tokens)/rate)`. Bucket TTL = full-refill time (`burst/rate+1s`); eviction ≡ reset.

| tier | guards | key | rate/burst env `RATELIMIT_*` | notes |
|---|---|---|---|---|
| 1a Login | `POST /api/auth/login`, `POST /api/signup` | src IP | `LOGIN_RATE/BURST` 0.2/10 | 200 response resets bucket |
| 1b Connect | `/federation/v1/*` (PeerAuth), `/remote/v1/connect` (RemoteAuth), shared store | src IP | `CONNECT_RATE/BURST` 0.2/10 | success consumes a credit, **no reset** — time is the only refill, so one valid token cannot subsidize a failed-lookup flood from its own IP (#74); the peering gate (`PeerConnectLimit`) shares the store and never reset it |
| 2 Lockout | login failures | IP+NUL+username | `LOGIN_LOCK_AFTER`=5, `LOGIN_LOCK_SECONDS`=30 | see below |
| 3a V1IP | public `/v1/` pre-auth (`PathPrefix` scope; `/mcp` rides the same bucket — its authKey pays a hash + DB lookup per request, #40; `/healthz` + machine channels exempt) | src IP | `V1_IP_RATE/BURST` 100/200 | |
| 3b V1Key | per resolved key, post-auth (`Handler.KeyLimit`) | `k:<keyID>`; tunneled fed: hub `p:<peerID>`, spoke `c:<connID>` | `V1_KEY_RATE/BURST` 50/100 | fed buckets key on the receiver-derived channel identity, never request content (synthetic key 0 is never a bucket); per-owner-user rejected for v1 — peer identity is what the connection guarantees, owners with several peers get one bucket each (#34) |
| 4 Admin | JWT dashboard API (`Auth` wrapper) | `u:<userID>` | `ADMIN_RATE/BURST` 100/200 | |
| 5 RemoteChannel | edge-proxy requests over remote-backend channel | `rb:<backendID>` (never socket IP) | `REMOTE_CHANNEL_RATE/BURST` 100/200 | |
| 6 Shed | server-wide in-flight, all listeners | counter | `GLOBAL_MAX_INFLIGHT`=1024 (0=off) | 503 + `Retry-After: 1` |

Sub-limit (ticket #35): self-service backend **creation** (`POST /api/backends`, user_backends on) rides the login tier's sizing (0.2/s, burst 10) in its own store keyed `u:<userID>` — no env of its own; plus the `USER_BACKENDS_MAX` per-user row cap (default 5, negative = unlimited, `400` when reached).

`TRUST_PROXY_HEADERS` (default false): on → `SourceIP` takes **rightmost** XFF entry (own-proxy-appended; left is spoofable); off → RemoteAddr. On without a proxy = attacker mints one bucket per forged XFF. Set it whenever behind a reverse proxy, else all clients share one IP bucket (mass-lockout).

Login lockout: checked before DB/bcrypt. 5 consecutive fails → 30 s, doubles per extra fail, cap 15 min (`Max`, `IdleTTL`=15 min not env-tunable). Idle past IdleTTL or a success clears the streak; unknown user feeds it (dummy bcrypt for timing); DB error does not.

Shed: atomic counter, slot held for the whole request incl. streams + WS channels (hence 1024). Saturation → 503 "server at capacity". Distinct from proxy `InFlight` (below).

## Red limit (ticket #26) — fairness enforcement

Ledger net = served − consumed over a window; `net < −limit` → user's **/v1 consumption** cut: 429 + Retry-After ("fairness red limit reached…"). Serving + metering keep running (climb-out must be recorded). Admins exempt.

Settings (`settings` table, one tx): `fed_red_limit` (float, `-1`=off default, ≥0 = max red, ≤1e12), `fed_red_unit` (`eur` default | `tokens`), `fed_red_window` (`7d`/`30d` default rolling; `week` ISO Mon UTC; `month` 1st UTC; `all` = retained ledger, fixed Retry-After 3600 s). Per-user override `users.fed_red_limit` (NULL=inherit; `-1`=exempt, never cut off, #58; ≥0=override in global unit). PATCH `/api/admin/users/{id}`: `fed_red_limit` absent=nchange, negative=clear to inherit, ≥0=override; `fed_red_exempt` true=exempt, false=clear to inherit, absent=unchanged; exempt+limit together → 400; audit reads `fed_red_limit=exempt|inherit|<value>`.

Gate (`proxy/redlimit.go`): in `handle()` after auth+KeyLimit, only `record && user.ID>0 && (!tunneled || FedDirection==FedConsumed)`. Verdict cache `RedTTL=30s` (settings + per-user, singleflight per user); fails **open** on DB error (logged) — accounting tool, not security boundary. Hub transit frames bypass `handle()`; `fed.Manager.transitFrame` consults `RedCheckUser(origin peer OwnerUserID)` → `ResEnd` error frame, no metering rows.

API: `GET/PUT /api/admin/federation/redlimit` `{limit,unit,window}` (PUT = full replacement, audited `federation.redlimit`).

Reset semantics: rolling 7d/30d → guaranteed release after one full window (blocked consumption adds no debt); week/month → next UTC boundary; all → never auto-resets. Verdict cache ⇒ a fix bites ≤30 s late.

## Fairness ledger

No separate structure: double-entry query over `usage_log` (`store.FedUserTotals`/`FedLedger`, `store/fedstats.go`), role-agnostic. Cutoff + stats run the same query ⇒ can't disagree. Passes keyed by `user_id`:
1. stamped rows `fed_direction∈{served,consumed}` (`fed_peer_id` = hosting peer).
2. `backends.owner_user_id` credit (rows `fed_peer_id IS NULL` on owned backend → owner served). Self-service user backends (ticket #35) are ordinary owned rows — a user's own registered hardware earns quota through this same pass, no special case. The prices a backend owner sets on their own models (ticket #36) are what consumers pay and what the owner earns — owner-set and admin-set prices are indistinguishable to the ledger. A backend with NO owner is **server-owned** (ticket #47, the UI's "Server — free to downstream"): the relay itself owns that capacity and gives it away free inside its own federation family, so this pass (and pass 3) simply never see it — nobody is charged, nobody earns.
3. hub-local cross-user: plain rows on owned backend, `user_id≠owner` → owner served / spender consumed.
4. federation consumption on synthetic `peer://`/`hub://` backends: user consumed, virtual account served — `FedConnVirtualID(connID)=-1-connID` label `Federation - <hub>`; pre-#24 rows → `FedVirtualUserID=-1` "Federation". **Server-owned exemption (#47):** a `hub://` row whose frame carried the server-owned flag (`models.server_owned=1`) is the hub's own capacity — free for the whole family — so it moves neither side of the double entry (the hub skipped its consume stamp for the same traffic). Scheme-scoped on purpose: a flagged `peer://c<conn>.<p>` row is ANOTHER spoke's capacity — reaching it crossed this box's boundary, so it bills normally. `FedConsumedSlice` (the consumed view) carries the same exclusion.
5. spoke incoming: per-connection Federation account consumed.

Balances iff every serving backend has an owner (`SetBackendOwner`) — server-owned backends (#47) keep it balanced by being free on BOTH sides of every boundary inside the owning server's family (no charge, no credit; the flag rides the catalog frame as `server_owned`). Hub mirrors each consumed `peer://` row as served crediting host owner (`fedMirrorRow`). Surfaced: `GET /api/admin/federation/stats`, `GET /api/federation/stats` (caller totals); window params `?days=1..365` (def 30) | `month=YYYY-MM` | `week=YYYY-Www` | `all=1`. No routing effect — gates consumption only.

**Context columns (display-only, NEVER enter served/consumed/Net — the red limit gates on the ledger alone).** **Own** (`store.FedOwnUsageHub/Spoke`, `store/fedown.go`; ticket #29 as the "Local" column, renamed OWN in #56 so the name says what the data is): hub — self-use, plain rows on a backend the consuming user owns (exactly what passes 2–3 exclude); spoke — usage on the box's own non-synthetic engines (cross-user rows overlap the ledger by design, the UI footnote says so). **Local** (`store.FedServerOwnedUsageHub/Spoke`, `store/fedserverowned.go`; #56): consumption on server-owned capacity — hub — plain rows on UNOWNED non-synthetic backends (the relay's own engines); spoke — `hub://` rows flagged `server_owned`, the positive form `serverOwnedWhereB` of the pass-4 exemption (`serverOwnedFreeWhereB = NOT(serverOwnedWhereB)`, one composed pair pinned by `TestServerOwnedPredicateShared`), so the column shows exactly what the ledger exempts. Both ride the stats payloads as `own`/`local` (scoped to the caller on the personal endpoint); the fairness table renders each entry as ONE compact row (Net cost · Served · Consumed · Own · Local — #60) and the row's drawer carries the full labeled REQ/In-new/Out/Cost breakdown per side.

## Session affinity & selection

Session id: `X-Session-Id` header else `DeriveSession(endpoint, body, keyID, model)` = hash(key, requested model, first non-empty user msg); `""` if not conversation-shaped. Keys on **requested** name (group name) ⇒ survives membership edits.

Group pick (`proxy/groups.go`): `eligibleMembers` hard-excludes model/backend disabled, draining, health-cache offline, fed filters (`fedMemberFilter`: hub loop guard, spoke local-only); **saturation does not reroute**. `rankMembers`: with session → weighted rendezvous HRW `score=weight/-ln(u)`, u=fnv1a(session‖0x1f‖memberModelID)+splitmix64; share ∝ `model_group_members.weight` (≤0→1); keyed on member **model id**. Without session → least-loaded (`InFlight.CountModels`, excludes own provisional entry), position breaks ties. Pre-first-byte retry walks the ranked list; last candidate fails → 502 + metered row.

`SessionTracker` (sessions.go) = drain support, not routing: `Mark(session)` every request; draining backend refuses NEW sessions (503 + `Retry-After: 60`) but lets sessions recent ≤`drainSessionWindow=15min` (memory, `store.SessionRecent` usage_log fallback after restart) continue.

`InFlight` (inflight.go): memory map of active streams (user/key/model/endpoint/session/IP/start). Feeds `/api/live`, `/api/admin/live`, utilization, session-less ranking. `Recent` = finished ≤60 s, cap 200. `FoldBusyWindows` folds in-flight into busy-ms series.

## Per-model admission queue (ticket #33)

`internal/admission` (pure stdlib leaf): `models.concurrency_limit` is now ENFORCED — the N+1th request on a row waits in a per-row FIFO instead of piling onto the engine. Code: `internal/admission/{admission,schedule}.go`, wired in `proxy.go handle()` (per candidate, after InFlight Enter, before dial; release deferred for the whole stream). Group ranking unchanged: queued requests already count in `InFlight` ⇒ `rankMembers` sees queued+running.

**Classes.** Batch = everyone; priority = backend owner (`fastpass_mode=owner`) or owner+allowlist (`allowlist`, `fastpass_user_ids` — local ids only, never cross the federation wire). Priority only inside `fastpass_schedule` (`HH:MM-HH:MM` server-local, end<start wraps midnight, `""`=all-day; unparseable = fail-closed). Two FIFO lists; priority class drains first, per-class arrival order never reverses. Priority is exempt from the depth cap; batch over depth → 429 + Retry-After ("admission queue full"); wait > `QUEUE_MAX_WAIT_SECONDS` (300) → 429 ("queue wait expired"). Client abort while queued = O(1) list removal, no slot, no metering row. **Walk budget:** the wait is ONE `QUEUE_MAX_WAIT_SECONDS` clock per request, shared across the whole group retry-walk — each candidate gets what is left (`AcquireWait`; ≤0 → admit-now-or-timeout), so N gated members cannot hold the connection N× the wait and failover starts as soon as the shared budget is spent, not after the first member consumed a full one.

**Dynamic limit.** Window = armed while a priority stream runs OR one ended ≤ `FASTPASS_IDLE_WINDOW` (300 s) ago, inside the schedule. Armed + `fastpass_limit=X>0` → effective limit = X (squeeze applies to NEW admissions only — no preemption; batch drains toward X as streams finish). `concurrency_limit=0` + X: unlimited while unarmed, gate X while armed; window close releases ALL queued at once (gate off). `fastpass_limit=0` = dynamic off (arming never opens a gate).

**Priority cap P.** `fastpass_slots=P` (clamped to min(P,X) while armed): at the cap priority waits ONLY while batch demand queues (batch keeps limit−P slots under a priority flood); batch queue empty → priority head spills into free slots (no preemption of spilled streams). P=0 = unlimited.

**Holdback.** After every priority release, `FASTPASS_HOLD_SECONDS` (5) where freed slots go only to priority — while armed and batch waits; no priority arrives → normal FIFO resumes. Gates queue RELEASE, not arrival into free capacity.

**Timers.** One one-shot per queue (no tickers): earliest of {any waiter deadline (walk budgets vary, so all waiters are scanned — queues are depth-bounded), holdback expiry, window/schedule end}; re-armed on every state change; a fire that races a Reset is harmless (pure re-evaluation). Queue state is memory-only — a restart clears it (like InFlight).

**Env** (`FASTPASS_*`, `QUEUE_*`, guard-tested against `admission.DefaultKnobs`): `FASTPASS_IDLE_WINDOW=300`, `FASTPASS_HOLD_SECONDS=5`, `QUEUE_MAX_WAITING=0` (0 = depth defaults to the gate limit), `QUEUE_MAX_WAIT_SECONDS=300`, `QUEUE_RETRY_AFTER_SECONDS=10`. Model fields + PATCH validation rules: `docs/api-contract.md`; fed propagation (spoke group fold, honesty rule = advertise only what EVERY member honors): mode survives only a uniform `owner` fold; ANY schedule difference (incl. `""` vs a window — `""` means ALL DAY, so intersecting to `""` would over-claim) drops the whole fast-pass claim; `fastpass_limit` folds 0-wins (a member that never squeezes cannot honor a squeeze claim), else min-of-stated; `fastpass_slots` folds min-over-stated (0 = unlimited imposes no cap, never wins); a folded combination violating the local invariants (limit > conc, slots > gate, no gate) is dropped, not published. Peer frames are sanitized on materialization (`sanitizeFedFastpass`): mode via the shared normalizer, unparseable schedule blanked, negatives clamped, gate-rule violations drop the claim whole.

## Utilization API

`GET /v1/utilization` (sk-key) + MCP `check_utilization` (`POST /mcp`, `{"model"?}`) + public `GET /v1/agent-guide` (markdown, `{{RELAY_URL}}`/`{{DASHBOARD_URL}}` from `PUBLIC_RELAY_URL`/`PUBLIC_DASHBOARD_URL`). Payload `{window_minutes:5, models:[{id,name,online,draining,active,concurrency_limit,utilization_pct,status,queued,fastpass_armed}]}`; `status` precedence offline > draining > busy (`active≥concurrency_limit`) > busy (`pct≥busy_threshold_pct` override, else default 80) > free. Busy % = busy-ms/elapsed incl. in-flight, may exceed 100. `queued` = admission waiting depth (#33; `active` counts running AND queued → honest running = active−queued); `fastpass_armed` omits when false; pool rows sum members. Global (no per-user scope). Non-admin keys see advertised catalog: pool rows (id `-groupID`) busy = EVERY accepting member over threshold, pct = MAX member load.

## Operator quick-ref

- 429 = behavior (tier, red limit, or admission queue full/expired; Retry-After tells when). 503 = capacity (shed `RA:1`, no eligible group member `RA:60`, drain refusal `RA:60`). 502 = all upstream candidates failed.
- Tune: one env pair per tier, 0 = off. Defaults sized so honest traffic never sees 429.
- Tunneled federation traffic rides tier 3b per tenant, not on the synthetic key 0: the hub gives each peer its own bucket (`p:<peerID>`), a spoke gives each hub connection its own (`c:<connID>`) — one loud spoke cannot starve the hub's other peers, and two hubs cannot drain each other on a multi-hub spoke (#34). Bucket count is bounded by peer/connection count.
- Red trips: user 429s on consumption; hub refuses their spoke's transit. Climb out by hosting or window reset.
- Env/settings/constants: all `RATELIMIT_*` above; settings `fed_red_limit/-unit/-window`; `StoreMax=65536`, `RedTTL=30s`, `fedRedAllRetry=3600s`, `drainSessionWindow=15min`, `busyPctThreshold=80.0`, util window 5 min; admission `FASTPASS_IDLE_WINDOW=300`, `FASTPASS_HOLD_SECONDS=5`, `QUEUE_MAX_WAITING=0`, `QUEUE_MAX_WAIT_SECONDS=300`, `QUEUE_RETRY_AFTER_SECONDS=10`.
