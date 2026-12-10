# Abuse protection

Rate limiting and concurrency caps are a **server-wide property**: every
listener answers with bounded work per client in **every mode** (standalone,
hub, spoke — all serve the relay and admin muxes). All limiters are in-memory
(single-instance app), size-capped with TTL/LRU eviction so the limiter
itself can never become the DoS, and every denial carries a truthful
`Retry-After`. **Setting a tier's rate or burst to `0` turns that tier off**
(the dev/LAN escape); defaults are sized so legitimate traffic never sees a
429/503.

| tier | keyed on | protects | knobs (default) |
|---|---|---|---|
| pre-auth endpoints | source IP | `POST /api/auth/login` | `RATELIMIT_LOGIN_RATE`/`_BURST` (`0.2`/`10`) |
| login failure backoff | source IP **+ username** | per-account password spraying across many source IPs | `RATELIMIT_LOGIN_LOCK_AFTER`/`_SECONDS` (`5`/`30`) |
| machine endpoints | source IP | `/federation/v1/*`, `/remote/v1/connect` (each bad token costs a hash + DB lookup) | `RATELIMIT_CONNECT_RATE`/`_BURST` (`0.2`/`10`) |
| `/v1` per client | source IP | the public relay surface, pre-auth (bad-key floods) | `RATELIMIT_V1_IP_RATE`/`_BURST` (`100`/`200`) |
| `/v1` per key | resolved API key (`k:<id>`); tunneled federation traffic per peer on a hub (`p:<peerID>`) / per hub connection on a spoke (`c:<connID>`) | authenticated abuse, applied after auth before proxy work | `RATELIMIT_V1_KEY_RATE`/`_BURST` (`50`/`100`) |
| remote edge channel | remote-backend id | client requests forwarded over a backend box's channel (tier 5, ticket #17) — keyed on the **backend**, not the socket IP: one box shares one source for all its users | `RATELIMIT_REMOTE_CHANNEL_RATE`/`_BURST` (`100`/`200`) |
| admin API | dashboard user | runaway scripts / stolen sessions on `/api/*` | `RATELIMIT_ADMIN_RATE`/`_BURST` (`100`/`200`) |
| global shed | server-wide | total in-flight requests → `503` at saturation | `RATELIMIT_GLOBAL_MAX_INFLIGHT` (`1024`) |

Behaviour notes:

- **Login**: a successful login (or signup — any 2xx answer) resets the
  per-IP bucket; five consecutive
  failures for one (IP, username) pair lock that pair out for 30 s,
  doubling per additional failure up to 15 min — the correct password is
  refused with 429 until the window passes, then works again.
- **Connect endpoints**: the per-IP bucket refills only with time — a valid
  token spends a credit instead of resetting the bucket, so one honest token
  can no longer keep an unlimited stream of failed token lookups running from
  the same address (#74). A single reconnecting spoke or connector is not
  affected: it holds one long-lived channel and its dialer backs off (first
  retry jittered 0.5–1 s, up to 60 s), well under the 0.2/s refill. The bucket
  is keyed per **address**, so N relays behind one NAT or lab host draw N
  credits at once — a startup fan-out past the burst answers `429` +
  `Retry-After` and those connectors simply back off and connect a second or
  two later. Nobody is locked out; a drained address is waited out.
- **Streaming is never broken**: there is deliberately no blanket
  `WriteTimeout`/`ReadTimeout` on the HTTP servers — long SSE streams stay
  bounded by per-handler deadlines and idle timeouts, not by a wall clock on
  the socket. The request side carries its share of that doctrine (#275):
  the pre-routing request-body read is bounded by an idle deadline
  (`PROXY_BODY_IDLE_TIMEOUT_SECONDS`, default 300 s, 0 = off) that resets
  per received chunk — a client that stalls mid-upload aborts with the 400
  body-read envelope and frees its handler slot instead of pinning it,
  while an honest slow-but-steady upload survives any total duration.
- **Tunnel channels (reserved seam)**: per-backend/per-peer channel admission
  (tier 5 of the plan) is the future home of the federation channel's
  bespoke `fed.MaxInflight` cap; it moves over when the channel rework
  (#17) lands. Per-socket IP is the wrong key there — one spoke box is one
  shared source for all its channels.
- **Per-model admission queue (ticket #33)**: distinct from every tier above —
  it is capacity management, not abuse control. A model's
  `concurrency_limit` is enforced: the N+1th request on that row waits in a
  short FIFO instead of piling onto the engine; the backend owner (and an
  optional allowlist) can fast-pass the queue inside an optional daily
  window, optionally squeezing the limit to `fastpass_limit` while the owner
  is active. Queue overflow answers `429` + `Retry-After` ("model is at
  capacity"). Tuning: `FASTPASS_*` / `QUEUE_*` in
  [configuration.md](configuration.md); per-model switches in the admin
  Models page. Details: `docs/workflows/fairness.md`.

**Source IP and `TRUST_PROXY_HEADERS`**: every per-IP tier keys on the peer
address, and consults `X-Forwarded-For` (rightmost entry — the one appended
by your own proxy) **only when `TRUST_PROXY_HEADERS=true`**. That flag is
not optional behind a reverse proxy: without it every client behind the
proxy shares the proxy's IP and one bucket, so a single abuser locks
everyone out of login, `/v1` and the connect endpoints. Conversely, turning
it on while clients can reach the relay directly lets them mint one bucket
per forged header — the flag means *"every request arrives through my
proxy"*.
