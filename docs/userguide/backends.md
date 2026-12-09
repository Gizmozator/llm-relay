# Self-service backends

By default only admins can add backends. The **Settings** toggle
`user_backends` (off by default) opens a **My backends** page to ordinary
users: they register their own machines (name + base URL + optional key),
sync models from them with the usual probe-and-propose flow, rename them,
toggle them, and delete them. Every registered backend is automatically
owned by its creator (`backends.owner_user_id`), so what the hardware serves
credits that user in the fairness ledger — self-service capacity earns
red-limit quota with no extra setup. Owner reassignment and draining stay
admin-only; another user's backend answers `404` everywhere, and materialized
federation rows never appear on the user surface.

The models on your backends are yours to manage too (**ticket #36**): each
backend row opens a **Models** panel where you price, tune and share its models
with the same fields admins edit — prices, context, concurrency, busy
threshold, the admission fast-pass, visibility, federation sharing and the
local **alias** (**#52** — a second name your model answers to).
What you price is what consumers pay and what your hardware earns: owner-set
prices feed billing and the fairness ledger exactly like admin-set ones.
Platform fields stay admin-only — model renames, benchmark runs, group
membership and model removal — and mentioning one on the user API is a
refusal, never a silent drop.

**Trust model.** The toggle is meant for **spoke / standalone** deployments —
one person's home box or a small group of colleagues the operator already
trusts; self-service is the whole point there. On a **hub** leave it off:
user capacity arrives through federation (spokes connect as peer backends,
already owned via `peers.owner_user_id`), so hub users never need to register
backends directly. There is no role-based enforcement — it is a plain
operator choice, and this is the guidance.

**Defence-in-depth.** A user-supplied `base_url` is fetched server-side
(probe, health, proxy), so it is an SSRF vector. By default the relay refuses
user URLs that resolve to **link-local or cloud-metadata** addresses
(`169.254.0.0/16` — which contains `169.254.169.254` — and `fe80::/10`);
private LAN ranges and localhost stay allowed (the user's engine usually
*is* on the local network). `user_backends_allow_private` (Settings, off by
default) drops that block entirely. The check runs at write time against the
resolved addresses — a guard rail for trusted deployments, not a hard
boundary. Separately from the resolver check, a `base_url` carrying userinfo
credentials (`user:pass@host`) is refused on every backend door (#227): it
would persist verbatim and echo into the admin views and the audit trail.
Creation is additionally rate-limited per user (the login tier's
sizing: burst 10, one sustained per 5 s) and capped by
`USER_BACKENDS_MAX` (default 5 per user; negative = unlimited). Upstream keys
are stored exactly like admin-created backends and never echoed back.
Remote backends (`/api/admin/backends/remote`) stay admin-only — but an admin
can *assign* one to a user (`owner_user_id`), and it then earns fairness
credit for that user like any owned backend.

**Same-host engine under Docker.** All of the above pass the relay's SSRF
check, but there is a networking trap when the relay itself is containerised
and the engine runs on the *same host*: the stock compose stack is on a
**bridge** network, where `localhost` / `127.0.0.1` inside the container is the
container's own loopback, **not** the host's — so a backend URL of
`http://localhost:PORT` dials the container's empty port space and never
reaches the engine. Three ways out:

- **`host.docker.internal`** — a special name that resolves to the host from
  inside the container; use `http://host.docker.internal:PORT`. On Linux add
  `extra_hosts: ["host.docker.internal:host-gateway"]` to the service (Docker
  Desktop provides it automatically).
- **The host's LAN IP** — always works, but hard-codes the address into every
  backend URL.
- **`network_mode: host`** — the container shares the host's network namespace,
  so `localhost` *is* the host loopback; this is exactly what
  `deploy/remote-backend/docker-compose.yml` already does for its
  `ENGINE_URL=http://localhost:PORT`. The trade-off: `ports:` mappings are
  **ignored** (the process binds the host's real listeners directly — compose
  still pins `PORT=8080` / `ADMIN_PORT=8081`, so those remain the host ports),
  so to keep the dashboard loopback-only set `ADMIN_ADDR=127.0.0.1:8081` (the
  `LISTEN_ADDR` / `TLS_ADDR` overrides work the same way). Host networking is
  Linux-first; on Docker Desktop (Mac/Windows) prefer `host.docker.internal`.
