# Server modes — roles, listeners, env matrix

One binary (`cmd/llm-relay`): full server (standalone/hub/spoke role) or headless connector (`HEADLESS=true`). Code: `cmd/llm-relay/main.go`, `internal/config/config.go`. Role mechanics → [federation.md](federation.md); connector bring-up → [remote-backend.md](remote-backend.md).

## Binary modes

| | full server | headless connector |
|---|---|---|
| `HEADLESS` | false (default) | true |
| binds | relay + admin + TLS listeners | nothing (unless `PROXY_LISTEN`) |
| state | SQLite `DB_PATH` (default `/data/llm-relay.db`), migrations | none — stateless pipe |
| needs | `JWT_SECRET` ≥32 chars (HS256 floor; `openssl rand -hex 32`) | `RELAY_URL` (https-only), `RELAY_TOKEN` (rb-), `ENGINE_URL`; opt `ENGINE_TOKEN`, `RELAY_PIN`, `PROXY_LISTEN` (+ `PROXY_HEAD_TIMEOUT_SECONDS`, `PROXY_BODY_IDLE_TIMEOUT_SECONDS`, `PROXY_MAX_RESPONSE_SECONDS`) |
| job | proxy + API + dashboard + federation | dial `RELAY_URL/remote/v1/connect`, expose engine, redial forever |

Headless fail-fast at `config.Load`: missing/empty required vars, non-`https` `RELAY_URL` (no opt-out), malformed `RELAY_PIN`, bad `PROXY_LISTEN` → refuse boot (no dashboard to fix typos). Values trimmed at boot. `PROXY_LISTEN` bare port/`:port` → binds 127.0.0.1.

## Listeners (full server)

| listener | env (default) | mounts |
|---|---|---|
| relay | `PORT` 8080 / `LISTEN_ADDR` | `/v1/*` (sk-key: chat/completions/responses/messages/count_tokens/embeddings/models/agent-guide/utilization), `/mcp`, `/healthz`, `/federation/v1/{ping,connect}`, `/remote/v1/connect`, fed+remote tunneled traffic (`AttachServe`) |
| admin | `ADMIN_PORT` 8081 / `ADMIN_ADDR` | `/api/*` (JWT), `/api/admin/*`, embedded SPA (index.html fallback) — the reverse-proxy target |
| TLS | `TLS_PORT` 8443 / `TLS_ADDR`; `0`=off | same relay mux over TLS; cert from `remote_tls` row served by a 5 s cache (generate/rotate/delete apply within it; missing row = handshake fails, no fallback) |

Machine channels (`/federation/v1/*`, `/remote/v1/connect`) are TLS-gated (`RequireTLS`) on every listener: pass = `r.TLS!=nil` or (`TRUST_PROXY_HEADERS` && `TLS_PORT=0` && `X-Forwarded-Proto: https`). `TLS_PORT=0` = reverse-proxy-terminates-TLS deployment. Relay ≠ admin address enforced; TLS addr must not clash either.

Wrapping (all roles): tier 3a per-IP limiter on `/v1/` only; tier 6 global shed (`RATELIMIT_GLOBAL_MAX_INFLIGHT` 1024) on both muxes; no blanket read/write timeouts (SSE survives) — per-handler deadlines. One of those deadlines is now real on the request side too (#275): the pre-routing request-body read is bounded by an idle bound (`PROXY_BODY_IDLE_TIMEOUT_SECONDS`, default 300 s, 0 = off) that resets per received chunk — a stalled upload aborts with the 400 body-read envelope and frees its slot, an honest slow-but-steady upload is never cut.

## Role axis (full server, runtime)

`standalone` (default) / `hub` / `spoke` — stored in `settings.federation_role`, switched live via `PUT /api/admin/federation` (no restart). Same binary/muxes in all roles; role gates federation acceptance, dialers, materialization. Details → [federation.md](federation.md).

## Boot sequence (full server)

config.Load → db.Open+Migrate → `bootstrapAdmin` (first admin from `ADMIN_USERNAME`/`ADMIN_PASSWORD`, only when users table empty; both empty = no admin, use signup/invite later; password under 8 characters = boot refused — the dashboard enforces the same floor) → usage recorder Start → fed Manager → remote Registry → wire proxy seams (fed transport, health synthetic/remote, red gate) → mount routes → `fedMgr.Reload` (non-fatal on error) → serve; SIGINT/TERM → 10 s graceful shutdown, recorder drain ≤5 s. Retention loop: purge at startup + every 24 h → [usage-and-retention.md](usage-and-retention.md).

## Env quick-ref

Required (server): `JWT_SECRET`. Optional: `PORT/LISTEN_ADDR`, `ADMIN_PORT/ADMIN_ADDR`, `TLS_PORT/TLS_ADDR`, `DB_PATH`, `ADMIN_USERNAME/PASSWORD` (first boot only), `TRUST_PROXY_HEADERS` (behind proxy: true — see fairness.md XFF rule), `PUBLIC_RELAY_URL`/`PUBLIC_DASHBOARD_URL` (advertised URLs, verbatim — a set value must start with `http://` or `https://` or boot fails (#227); dashboard copy-buttons + agent guide), `PROXY_BODY_IDLE_TIMEOUT_SECONDS` (request-side body idle bound on every listener, default 300 s, 0 = off — #275; the same name also carries the headless connector's pump bound, see configuration.md), `RATELIMIT_*` (fairness.md), headless block above. Settings (DB, not env): role, fed_name, red limit, retention, currency, version_warn → respective docs.
