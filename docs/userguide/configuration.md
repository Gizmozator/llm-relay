# Configuration

Environment (or `.env`, see `.env.example`): the shipped compose stacks load
`.env` into the container with `env_file:`, so every key below works in a
compose deployment too — compose's own `.env` substitution alone would only
apply to keys the compose file interpolates (#131).

| var | default | meaning |
|---|---|---|
| `PORT` / `LISTEN_ADDR` | `8080` | relay API port (host mapping); must be a real port `1-65535` — checked at boot **only for the value actually used** (a stale `PORT` behind a `LISTEN_ADDR` override is dead config; a typo in the override itself, e.g. `:0`, is refused too; service names like `:http` are allowed) |
| `ADMIN_PORT` / `ADMIN_ADDR` | `8081` | dashboard + `/api/*` port; same scoped `1-65535` boot check as `PORT` |
| `DB_PATH` | `/data/llm-relay.db` | SQLite file (parent dir auto-created); the relay opens it in WAL at `synchronous=NORMAL` — what that costs, how to check it and how to get `FULL` back: [deployment.md](deployment.md) → SQLite durability |
| `JWT_SECRET` | — **required** | dashboard JWT signing key (≥32 chars after trimming surrounding whitespace, HS256 floor; `openssl rand -hex 32`); **not needed when `HEADLESS=true`** — a connector has no dashboard to sign into |
| `JWT_TTL_REMEMBER` | `8760h` | dashboard JWT lifetime when **Remember me on this device** is checked at login (unchecked logins always get the fixed 12 h default). Any positive Go duration (`"8760h"`, `"720h30m"`); non-positive or unparseable refuses boot. Revocation is the per-user token epoch, not the expiry — see [sessions.md](sessions.md) |
| `ADMIN_USERNAME` / `ADMIN_PASSWORD` | — | bootstrap admin, first run on empty DB only (values are trimmed); **must be set together** — a half-set pair is refused **while the DB has no users** (it would leave the server with no admin); the password must be **at least 8 characters** (the same floor both dashboard paths enforce) — a shorter one refuses to boot while the bootstrap applies; once users exist the pair is dead config and a half-set pair only logs a warning |
| `TRUST_PROXY_HEADERS` | `false` | trust `X-Forwarded-For` on both listeners (set behind a reverse proxy): the proxy's metering and **every per-IP rate limit** key on the real client (rightmost XFF entry); without it all proxied clients share the proxy's bucket. **Also required for a TLS-terminating proxy**: with it on **and `TLS_PORT=0`**, `X-Forwarded-Proto: https` satisfies the machine-channel TLS gate (see [tls.md](tls.md)) |
| `TLS_PORT` / `TLS_ADDR` | `8443` | TLS listener for the machine channels (federation + remote-backend connect), serving the same relay mux with the dashboard-generated cert. `TLS_PORT=0` disables it (the TLS-terminating-proxy deployment, where the proxy holds the real cert); `TLS_ADDR="0"` is rejected — the sentinel is `TLS_PORT` |
| `RATELIMIT_LOGIN_RATE` / `_BURST` | `0.2` / `10` | login per-source-IP token bucket (sustained req/s / burst). `0` on either disables the tier |
| `RATELIMIT_LOGIN_LOCK_AFTER` / `_SECONDS` | `5` / `30` | consecutive failures per (IP, username) before lockout / initial lockout seconds (doubles per extra failure, capped 15 min). `0` disables the lockout |
| `RATELIMIT_CONNECT_RATE` / `_BURST` | `0.2` / `10` | per-source-IP bucket on `/federation/v1/*` + `/remote/v1/connect`. `0` disables |
| `RATELIMIT_V1_IP_RATE` / `_BURST` | `100` / `200` | per-source-IP bucket on the public `/v1` surface (pre-auth). `0` disables |
| `RATELIMIT_V1_KEY_RATE` / `_BURST` | `50` / `100` | per-API-key bucket on authenticated `/v1` traffic; tunneled federation traffic buckets per peer (hub) / per hub connection (spoke) instead of the synthetic key. `0` disables |
| `RATELIMIT_REMOTE_CHANNEL_RATE` / `_BURST` | `100` / `200` | per-remote-backend bucket on edge-proxy traffic forwarded over a backend's channel (tier 5). `0` disables |
| `RATELIMIT_ADMIN_RATE` / `_BURST` | `100` / `200` | per-user bucket on the authenticated dashboard API. `0` disables |
| `RATELIMIT_GLOBAL_MAX_INFLIGHT` | `1024` | server-wide in-flight cap; at saturation new requests get 503 + `Retry-After`. `0` disables the shed |
| `RELAY_PEER_MAX_INFLIGHT` | `16` | concurrent tunneled requests per peering link, enforced both directions — one partner org's in-flight load on this box and this box's outbound. `0`/negative falls back to 16 (not off). See [peering workflow](../workflows/peering.md) |
| `RELAY_CGROUP_PATH` | `/sys/fs/cgroup` | cgroup v2 directory the perf page's CPU/RAM headroom graphs sample (`cpu.stat`, `memory.current`). The Docker default measures the relay container itself; point it at the relay's cgroup on other setups. Unreadable (bare metal, cgroup v1) degrades to a caption on the page — never an error. See [federation workflow](../workflows/federation.md) |
| `USER_BACKENDS_MAX` | `5` | how many backends one user may own through the self-service **My backends** page (the `user_backends` Settings toggle gates the surface itself). Negative = unlimited. See [backends.md](backends.md) |
| `FASTPASS_IDLE_WINDOW` | `300` | seconds a model's priority window stays armed after its last fast-pass stream ends (the reduced `fastpass_limit` stands between the owner's consecutive requests) |
| `FASTPASS_HOLD_SECONDS` | `5` | after a fast-pass stream ends, seconds a freed slot is reserved for the next priority request before batch resumes (prevents interleaving from stealing the gap) |
| `QUEUE_MAX_WAITING` | `0` | max queued requests per model row; `0` = default to the row's gate limit (queue depth ≈ one service time) |
| `QUEUE_MAX_WAIT_SECONDS` | `300` | how long a queued request waits before `429` ("queue wait expired") |
| `QUEUE_RETRY_AFTER_SECONDS` | `10` | the `Retry-After` value stamped on admission `429`s |
| `UPDATE_CHECK` | `true` | periodically check GitHub for a newer release and show a dashboard banner when one exists. `0`/`false` turns the outbound check off entirely (the checker never runs). A `dev`/git-describe/dirty build skips it regardless — those are moving targets. See [deployment.md](deployment.md) |
| `UPDATE_CHECK_INTERVAL` | `12h` | how often the update check re-runs (any positive Go duration, e.g. `6h`). The first check lands ~30 s after boot |
| `CHAT_PAGE` | `true` | the dashboard **Chat** page: an ephemeral backend-testing playground (pick one of your own keys as the usage attribution tag, a visible model, optionally pin a backend). `0`/`false` turns the surface off entirely: the chat endpoints answer 404 like they never existed and the nav entry hides. See [chat.md](chat.md) |
| `PUBLIC_RELAY_URL` / `PUBLIC_DASHBOARD_URL` | — | URLs shown in the dashboard copy buttons and interpolated into the agent guide; **the scheme is required** (`http://` or `https://`) — a set value without one refuses boot (#227); a hostname or a plain IP:port both work (LAN hosting: `http://192.0.2.10:8080`); relay is the **root** (no `/v1` — the dashboard appends `/v1` for the OpenAI base) |
| `INSTANCE_NAME` | hostname | this relay's display name on every machine channel — the identity peers see in the federation handshake and the remote-backend registry, and what the red version banner names a peer by (`hub <name> (vX.Y.Z)`). Unset falls back to the hostname, and a Docker short container ID (a bare 12-hex hostname) to `llm-relay` — a raw container ID reads like a version hash, not a machine (#123). Set it on a containerised hub/spoke so the other side shows a real name |
| `HEADLESS` (+ `RELAY_URL`/`RELAY_TOKEN`/`ENGINE_URL`/`ENGINE_TOKEN`, opt `PROXY_LISTEN` + `PROXY_HEAD_TIMEOUT_SECONDS` + `PROXY_BODY_IDLE_TIMEOUT_SECONDS` + `PROXY_MAX_RESPONSE_SECONDS`) | `false` | remote-backend connector: dial in to a relay and expose a local engine — see [remote-backends.md](remote-backends.md) |
| `TZ` | `Europe/Helsinki` | timezone |
