# Fairness & rate limiting — concepts + tuning

Gate layers on `/v1` + admin surface: abuse tiers, login lockout, in-flight shed, red limit (fairness ledger enforcement), session affinity, backend selection. Code: `internal/ratelimit`, `internal/proxy/{redlimit,inflight,sessions,groups,utilization}.go`, `internal/store/{fedredlimit,fedstats}.go`.

## Abuse tiers (ticket #18)

In-process token buckets (`ratelimit.Store`, `StoreMax=65536` buckets, TTL sweep + LRU to 90%). **rate≤0 or burst≤0 disables the tier.** Deny = 429 + `Retry-After: ceil((1-tokens)/rate)`. Bucket TTL = full-refill time (`burst/rate+1s`); eviction ≡ reset.

| tier | guards | key | rate/burst env `RATELIMIT_*` | notes |
|---|---|---|---|---|
| 1a Login | `POST /api/auth/login`, `POST /api/signup` | src IP | `LOGIN_RATE/BURST` 0.2/10 | 200 response resets bucket |
| 1b Connect | `/federation/v1/*` (PeerAuth), `/remote/v1/connect` (RemoteAuth), shared store | src IP | `CONNECT_RATE/BURST` 0.2/10 | valid token resets bucket |
| 2 Lockout | login failures | IP+NUL+username | `LOGIN_LOCK_AFTER`=5, `LOGIN_LOCK_SECONDS`=30 | see below |
| 3a V1IP | public `/v1/` pre-auth (`PathPrefix` scope; `/healthz` + machine channels exempt) | src IP | `V1_IP_RATE/BURST` 100/200 | |
| 3b V1Key | per resolved key, post-auth (`Handler.KeyLimit`, key `k:<id>`) | key id | `V1_KEY_RATE/BURST` 50/100 | tunneled fed traffic = synthetic key 0 → ONE shared bucket |
| 4 Admin | JWT dashboard API (`Auth` wrapper) | `u:<userID>` | `ADMIN_RATE/BURST` 100/200 | |
| 5 RemoteChannel | edge-proxy requests over remote-backend channel | `rb:<backendID>` (never socket IP) | `REMOTE_CHANNEL_RATE/BURST` 100/200 | |
| 6 Shed | server-wide in-flight, all listeners | counter | `GLOBAL_MAX_INFLIGHT`=1024 (0=off) | 503 + `Retry-After: 1` |

Sub-limit (ticket #35): self-service backend **creation** (`POST /api/backends`, user_backends on) rides the login tier's sizing (0.2/s, burst 10) in its own store keyed `u:<userID>` — no env of its own; plus the `USER_BACKENDS_MAX` per-user row cap (default 5, negative = unlimited, `400` when reached).

`TRUST_PROXY_HEADERS` (default false): on → `SourceIP` takes **rightmost** XFF entry (own-proxy-appended; left is spoofable); off → RemoteAddr. On without a proxy = attacker mints one bucket per forged XFF. Set it whenever behind a reverse proxy, else all clients share one IP bucket (mass-lockout).

Login lockout: checked before DB/bcrypt. 5 consecutive fails → 30 s, doubles per extra fail, cap 15 min (`Max`, `IdleTTL`=15 min not env-tunable). Idle past IdleTTL or a success clears the streak; unknown user feeds it (dummy bcrypt for timing); DB error does not.

Shed: atomic counter, slot held for the whole request incl. streams + WS channels (hence 1024). Saturation → 503 "server at capacity". Distinct from proxy `InFlight` (below).

## Red limit (ticket #26) — fairness enforcement

Ledger net = served − consumed over a window; `net < −limit` → user's **/v1 consumption** cut: 429 + Retry-After ("fairness red limit reached…"). Serving + metering keep running (climb-out must be recorded). Admins exempt.

Settings (`settings` table, one tx): `fed_red_limit` (float, `-1`=off default, ≥0 = max red, ≤1e12), `fed_red_unit` (`eur` default | `tokens`), `fed_red_window` (`7d`/`30d` default rolling; `week` ISO Mon UTC; `month` 1st UTC; `all` = retained ledger, fixed Retry-After 3600 s). Per-user override `users.fed_red_limit` (NULL=inherit; PATCH `/api/admin/users/{id}` tri-state: absent=nchange, negative=clear, ≥0=override in global unit).

Gate (`proxy/redlimit.go`): in `handle()` after auth+KeyLimit, only `record && user.ID>0 && (!tunneled || FedDirection==FedConsumed)`. Verdict cache `RedTTL=30s` (settings + per-user, singleflight per user); fails **open** on DB error (logged) — accounting tool, not security boundary. Hub transit frames bypass `handle()`; `fed.Manager.transitFrame` consults `RedCheckUser(origin peer OwnerUserID)` → `ResEnd` error frame, no metering rows.

API: `GET/PUT /api/admin/federation/redlimit` `{limit,unit,window}` (PUT = full replacement, audited `federation.redlimit`).

Reset semantics: rolling 7d/30d → guaranteed release after one full window (blocked consumption adds no debt); week/month → next UTC boundary; all → never auto-resets. Verdict cache ⇒ a fix bites ≤30 s late.

## Fairness ledger

No separate structure: double-entry query over `usage_log` (`store.FedUserTotals`/`FedLedger`, `store/fedstats.go`), role-agnostic. Cutoff + stats run the same query ⇒ can't disagree. Passes keyed by `user_id`:
1. stamped rows `fed_direction∈{served,consumed}` (`fed_peer_id` = hosting peer).
2. `backends.owner_user_id` credit (rows `fed_peer_id IS NULL` on owned backend → owner served). Self-service user backends (ticket #35) are ordinary owned rows — a user's own registered hardware earns quota through this same pass, no special case.
3. hub-local cross-user: plain rows on owned backend, `user_id≠owner` → owner served / spender consumed.
4. federation consumption on synthetic `peer://`/`hub://` backends: user consumed, virtual account served — `FedConnVirtualID(connID)=-1-connID` label `Federation - <hub>`; pre-#24 rows → `FedVirtualUserID=-1` "Federation".
5. spoke incoming: per-connection Federation account consumed.

Balances iff every serving backend has an owner (`SetBackendOwner`). Hub mirrors each consumed `peer://` row as served crediting host owner (`fedMirrorRow`). Surfaced: `GET /api/admin/federation/stats`, `GET /api/federation/stats` (caller totals); window params `?days=1..365` (def 30) | `month=YYYY-MM` | `week=YYYY-Www` | `all=1`. No routing effect — gates consumption only.

## Session affinity & selection

Session id: `X-Session-Id` header else `DeriveSession(endpoint, body, keyID, model)` = hash(key, requested model, first non-empty user msg); `""` if not conversation-shaped. Keys on **requested** name (group name) ⇒ survives membership edits.

Group pick (`proxy/groups.go`): `eligibleMembers` hard-excludes model/backend disabled, draining, health-cache offline, fed filters (`fedMemberFilter`: hub loop guard, spoke local-only); **saturation does not reroute**. `rankMembers`: with session → weighted rendezvous HRW `score=weight/-ln(u)`, u=fnv1a(session‖0x1f‖memberModelID)+splitmix64; share ∝ `model_group_members.weight` (≤0→1); keyed on member **model id**. Without session → least-loaded (`InFlight.CountModels`, excludes own provisional entry), position breaks ties. Pre-first-byte retry walks the ranked list; last candidate fails → 502 + metered row.

`SessionTracker` (sessions.go) = drain support, not routing: `Mark(session)` every request; draining backend refuses NEW sessions (503 + `Retry-After: 60`) but lets sessions recent ≤`drainSessionWindow=15min` (memory, `store.SessionRecent` usage_log fallback after restart) continue.

`InFlight` (inflight.go): memory map of active streams (user/key/model/endpoint/session/IP/start). Feeds `/api/live`, `/api/admin/live`, utilization, session-less ranking. `Recent` = finished ≤60 s, cap 200. `FoldBusyWindows` folds in-flight into busy-ms series.

## Utilization API

`GET /v1/utilization` (sk-key) + MCP `check_utilization` (`POST /mcp`, `{"model"?}`) + public `GET /v1/agent-guide` (markdown, `{{RELAY_URL}}`/`{{DASHBOARD_URL}}` from `PUBLIC_RELAY_URL`/`PUBLIC_DASHBOARD_URL`). Payload `{window_minutes:5, models:[{id,name,online,draining,active,concurrency_limit,utilization_pct,status}]}`; `status` precedence offline > draining > busy (`active≥concurrency_limit`) > busy (`pct≥busy_threshold_pct` override, else default 80) > free. Busy % = busy-ms/elapsed incl. in-flight, may exceed 100. Global (no per-user scope). Non-admin keys see advertised catalog: pool rows (id `-groupID`) busy = EVERY accepting member over threshold, pct = MAX member load.

## Operator quick-ref

- 429 = behavior (tier or red limit; Retry-After tells when). 503 = capacity (shed `RA:1`, no eligible group member `RA:60`, drain refusal `RA:60`). 502 = all upstream candidates failed.
- Tune: one env pair per tier, 0 = off. Defaults sized so honest traffic never sees 429.
- Red trips: user 429s on consumption; hub refuses their spoke's transit. Climb out by hosting or window reset.
- Env/settings/constants: all `RATELIMIT_*` above; settings `fed_red_limit/-unit/-window`; `StoreMax=65536`, `RedTTL=30s`, `fedRedAllRetry=3600s`, `drainSessionWindow=15min`, `busyPctThreshold=80.0`, util window 5 min.
