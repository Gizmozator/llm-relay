# llm-relay

OpenAI-compatible relay for local LLMs: per-key token metering, pricing and a cost dashboard (Go + SQLite, Docker).

Front a local LLM (any OpenAI-compatible server — llama.cpp, halogen, Ollama, …) and share it
with friends: each user logs into the dashboard, creates one API key per app, and every request
is metered (input / output / cache-read / cache-write tokens, per session, per client IP) and
priced. Admins manage backends, the model catalog and prices; users see their own usage and cost.
Several relays can also **federate** — a hub and its spokes pool model capacity across machines.

- **Relay API:** `:8080` (`/v1/*`, `sk-` keys) — what friends' apps point at
- **Dashboard + admin API:** `:8081` (JWT, embedded SPA) — the port to front with a reverse proxy
- **Repo:** https://github.com/Gizmozator/llm-relay

## Dashboard

After login every user lands on the **Dashboard**: a live server-wide view of
the last hour — a per-minute traffic graph with a metric dropdown (requests,
total / in new / cached / cache-write / out tokens), a per-model
**utilization graph** (busy time per minute; the axis scales to the model's
concurrency limit, so 4 parallel slots read as 0–400 %), how many streams are
decoding right now per model, and which catalog models are online (backend
health is re-probed at most once a minute). Cost stays off this view — it is
per-user and lives on the **Usage** pages. Admins additionally see **Active
connections** — who is on which model right now (user, key, endpoint, session,
IP, running time), **one row per running stream**: parallel streams of one
session (e.g. an agent's subagents) each get their own row with its own timer,
while finished requests stay listed for a minute, **folded one dimmed row per
session** as "done 4s ago ×N" — and a per-user **Last used** list, both as
relative times
("1 min ago") refreshed with the same 5 s poll. The **Backends** page shows the
same live health verdict as its Status badge (re-probed at most once a minute,
the page re-polls every 10 s); the **Last probe** column keeps the result of
the last manual Probe.

The **History** page (admins: **All history**) lists every individual
request — time (shown in your local clock), user, key, model, session, client
IP, latency, status, token counts and cost — filterable by date range, user
(admin), key, model and session, paged 100 at a time, with a **CSV export**
of the current filter (newest first, capped at 50 000 rows; the file and the
page both say so when it truncates). History reads the same `usage_log` as
the aggregate Usage pages, so it obeys the usage retention window: rows a
retention pass has purged are gone from History too.

The **Agent API** page explains how to point an AI agent at the relay: hand
your agent the public guide link (`{relay}/v1/agent-guide`), or wire the MCP
endpoint (`{relay}/mcp`, one `check_utilization` tool) so it can check
whether a model is `free` / `busy` / `draining` / `offline` before taking
delegated work. The guide also shows how to use the relay as an
OpenAI-compatible endpoint (`{relay}/v1`: list models, chat/text completions)
once a model is free. Agents authenticate with the same `sk-` keys from **My keys**.

![llm-relay usage dashboard — per-key token metering and cost breakdown](docs/screenshots/usage.png)

![llm-relay admin backends — upstream LLM servers, health probe and model sync](docs/screenshots/backends.png)

Each backend has a **Draining** switch for graceful shutdown: flip it on
before powering the engine's server off and the relay refuses *new* sessions
on that backend (`503` + `Retry-After`), while conversations that are
currently running (active within 15 min) finish their remaining turns.
Agent endpoints report it as `status: "draining"`.

## Invite-only signup

Registration is closed by default — there is no open signup. An admin mints
a **one-time invite code** on the **Invites** page (optionally labelled and
with an expiry), and hands it over out of band. The friend opens the
dashboard, switches the login card to **Sign up**, and enters username +
password + code: they get a normal user account (standard defaults,
`role=user`, default multiplier) and land straight in. Each code works
exactly once; unused codes can be revoked, and a lost code is simply
revoked and re-minted — codes are shown once and only their SHA-256 hash
is stored. Signup rides the same per-IP rate limiter as login, so code
guessing costs the same budget as password guessing. The
`ADMIN_USERNAME`/`ADMIN_PASSWORD` bootstrap is untouched by all this: it
still only applies on the very first run against an empty database.

## Login sessions and remember-me

A dashboard login mints a JWT valid for **12 h** by default. The login form
carries a **Remember me on this device** checkbox (default OFF): checked, the
token gets the long `JWT_TTL_REMEMBER` lifetime instead (default **8760h** —
one year), so a personal machine stays signed in between visits. Signup and
invite redemption always use the default TTL.

A long-lived token is only safe if it can be revoked before its expiry, so
every user carries a **token epoch** (`users.tokens_valid_after`): any JWT
issued before that instant is rejected at the middleware, whatever its `exp`
says. The epoch is bumped — killing every dashboard session the account has
— whenever the **password changes** (self-service or admin reset), the
**role changes**, or an admin presses **Sign out** on the Users page
(force-logout; the account itself and its `sk-` API keys are untouched, only
dashboard sessions die). A token whose role claim no longer matches the live
row is rejected too, so a session can never act on a stale role. The epoch
arrives with migration 0032, which stamps every existing account at migration
time: **upgrading logs out every existing dashboard session once** — all users
sign in again on their next request.

**Residual exposure, honestly:** a stolen remember-me token is a bearer
credential that survives on the stolen device **until the next epoch bump or
its expiry** — up to a year if nobody notices. There is no per-session
registry to revoke one browser out of many; revocation is per-account and
all-or-nothing. If a laptop is lost, sign in as an admin and press **Sign
out** on that user (or change their password): every session they hold dies
at its next request. The bump granularity is one second (JWT `iat`
precision): a token minted in the same second as the bump survives it. The
checkbox is deliberately OFF by default and belongs on personal machines
only — never a shared or borrowed one.

## Self-service backends

By default only admins can add backends. The **Settings** toggle
`user_backends` (off by default) opens a **My servers** page to ordinary
users: they register their own machines (name + base URL + optional key),
sync models from them with the usual probe-and-propose flow, rename them,
toggle them, and delete them. Every registered backend is automatically
owned by its creator (`backends.owner_user_id`), so what the hardware serves
credits that user in the fairness ledger — self-service capacity earns
red-limit quota with no extra setup. Owner reassignment and draining stay
admin-only; another user's backend answers `404` everywhere, and materialized
federation rows never appear on the user surface.

The models on your backends are yours to manage too (**ticket #36**): each
server row opens a **Models** panel where you price, tune and share its models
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
boundary. Creation is additionally rate-limited per user (the login tier's
sizing: burst 10, one sustained per 5 s) and capped by
`USER_BACKENDS_MAX` (default 5 per user; negative = unlimited). Upstream keys
are stored exactly like admin-created backends and never echoed back.
Remote backends (`/api/admin/backends/remote`) stay admin-only — but an admin
can *assign* one to a user (`owner_user_id`), and it then earns fairness
credit for that user like any owned backend.

## Model groups

A **model group** is one public name (e.g. `qwen3-coder`) backed by several
model rows on different machines: users request the group name, the relay
picks a member per request. Admins manage groups on the **Models** page
(**Groups** panel): create a group, add members with weights, enable it.
Groups are born **disabled**, and a memberless group cannot be enabled. A
blank member weight seeds from that machine's last benchmark speed, so faster
machines take proportionally more sessions.

**Routing** is a weighted rendezvous hash of the session id: one conversation
is pinned to one member so each engine's prompt cache stays warm. Send a
stable `X-Session-Id` header to keep that affinity; different sessions spread
across members roughly proportional to their weights. Only *hard exclusions*
reroute — a disabled, draining, or unhealthy member is skipped. A **saturated
member does not reroute**: queueing at the engine beats cold caches for
everyone. If a member dies before its first byte, the request retries on the
next-ranked member; a stream that already started is never retried.

**Visibility** (the **Models** page's per-model switch) is *who can see a model
on this relay*: `public` lists it on `/v1/models` and the dashboard; `internal`
hides it from the catalog while leaving it directly requestable by name. Adding a
model to a group makes its members `internal` — the group name is what users
request; members stay directly requestable (pin/debug) and an admin can re-expose
one. Users see a group badge on the **Models** page, one pooled row per group on
the live dashboard, and usage billed under the requested group name. Sharing a
model with *other relays* is a separate switch — **Share**, see **Federation**.

A group can instead be flagged **Expose members** (a **provider pool**): its
members stay public, listed beside the pool name on `/v1/models` and the
**Models** page. Users then choose: request the pool name and the relay picks
the member (high availability — the pool's price and speed columns show the
**range** across its healthy members, e.g. `0.10–0.30`), or name one member
directly and pay exactly that provider's price. Every reply to a pool request
answers with the name of the member that actually served, so the billed price
can be audited. On a hub the members may be local models, borrowed federated
models, or both — a pool over two spokes is the point; a spoke may only pool
its own machines.

The agent endpoints (`GET /v1/utilization`, MCP `check_utilization`) mirror
this split: non-admin keys get the advertised catalog — group rows (negative
`id`) plus public standalones; admin keys get the physical per-machine rows
(`docs/api-contract.md`).

## Federation

Two or more relays can pool their capacity: a **hub** accepts channels from
**spokes** — other relays that dial in with a server token and share selected
models. A spoke keeps running standalone; its opted-in models appear on the
hub as ordinary catalog rows (and are relayed onward to the other spokes), so
any user on any member can request them, with the same routing, affinity and
metering as local models. The spoke always dials out — the hub never needs to
reach into the spoke's network.

```mermaid
---
title: Federation setup
config:
  flowchart:
    wrappingWidth: 400
---
flowchart LR
    subgraph SP2["Spoke 2 — Beth"]
        direction TB
        U2["👤 beth<br/>👤 jon"]
        C2["📋 available models<br/>• Qwen3.8-flash-next<br/>• Qwen3.8-27b · pool<br/>• llama-70b<br/>• gemma-3-12b · local<br/>• phi-4 · local<br/>• deepseek-r1<br/>• mistral-large"]
        LC(["llama.cpp"])
        M2[("Qwen3.8-27b-Q4")]
        VLLM(["vllm"])
        M3[("llama-70b")]
        LC --- M2
        VLLM --- M3
        U2 -.-> C2
        C2 ~~~ LC
        C2 ~~~ VLLM
    end

    subgraph SP2G["laptop-gpu · remote server"]
        direction TB
        RLAP(["llama.cpp"])
        M5[("gemma-3-12b<br/>not shared")]
        M6[("phi-4<br/>not shared")]
        RLAP --- M5
        RLAP --- M6
    end
    SP2 <-->|"rb- token · WebSocket"| SP2G

    subgraph SP1["Spoke 1 — Alex"]
        direction TB
        U1["👤 alex<br/>👤 gina<br/>👤 hugo"]
        C1["📋 available models<br/>• Qwen3.8-flash-next<br/>• Qwen3.8-27b · pool<br/>• llama-70b<br/>• cloud-model · local<br/>• deepseek-r1<br/>• mistral-large"]
        OLLA(["ollama"])
        M1[("Qwen3.8-27b-Q4")]
        CLOUD(["Cloud"])
        M4[("cloud-model<br/>not shared")]
        OLLA --- M1
        CLOUD --- M4
        U1 -.-> C1
        C1 ~~~ OLLA
        C1 ~~~ CLOUD
    end

    subgraph HUB["Hub relay"]
        direction TB
        HU["👤 alex<br/>👤 beth<br/>👤 carl<br/>👤 dana<br/>👤 eli"]
        CH["📋 available models<br/>• Qwen3.8-flash-next<br/>• Qwen3.8-27b · pool<br/>• llama-70b<br/>• deepseek-r1<br/>• mistral-large"]
        POOL{{"Qwen3.8-27b<br/>pool · group"}}
        HALO(["halogen-flash"])
        HMOD[("Qwen3.8-flash-next")]
        HALO --- HMOD
        POOL ~~~ HU
        POOL ~~~ HALO
        HU -.-> CH
    end

    subgraph HUBG["cloud-gpu · remote server"]
        direction TB
        RCLO(["vllm"])
        HREM1[("deepseek-r1")]
        HREM2[("mistral-large")]
        RCLO --- HREM1
        RCLO --- HREM2
    end
    HUBG ==>|"rb- token · WebSocket"| HUB

    SP1 ==>|"fed- token · WebSocket"| HUB
    SP2 ==>|"fed- token · WebSocket"| HUB
    SP1 -.->|"peer://1"| POOL
    SP2 -.->|"peer://2"| POOL
    SP2 -.->|"peer://2"| CH

    style HUB fill:#eff6ff,stroke:#2563eb,stroke-width:2px
    style SP1 fill:#f0fdf4,stroke:#16a34a,stroke-width:2px
    style SP2 fill:#f0fdf4,stroke:#16a34a,stroke-width:2px
    style SP2G fill:#fef2f2,stroke:#dc2626,stroke-width:2px
    style HUBG fill:#fef2f2,stroke:#dc2626,stroke-width:2px
    classDef backend fill:#e2e8f0,stroke:#475569,color:#0f172a
    classDef model fill:#ffffff,stroke:#64748b,color:#0f172a
    classDef local fill:#f1f5f9,stroke:#94a3b8,stroke-dasharray:5 4,color:#64748b
    classDef pool fill:#fef3c7,stroke:#d97706,stroke-width:2px,color:#0f172a
    classDef cat fill:#faf5ff,stroke:#9333ea,stroke-width:2px,color:#0f172a,text-align:left
    classDef users fill:none,stroke:none,color:#0f172a,text-align:left
    class HALO,OLLA,LC,VLLM,CLOUD,RLAP,RCLO backend
    class HMOD,M1,M2,M3,HREM1,HREM2 model
    class M4,M5,M6 local
    class POOL pool
    class C1,C2,CH cat
    class HU,U1,U2 users
```

**Roles** are set on the admin **Federation** page: `standalone` (default, no
federation), `hub`, `spoke`. A spoke enters the hub URL + token there and sees
its live channel status; every user mints their own `fed-…` server token on
**My keys** and follows the **Connect server** guide (shown while the instance
is a hub). A spoke can also attach to **several hubs at once**: the Federation
page lists every hub connection with its own live status, and connections are
added, edited, disabled or deleted there (the legacy single-hub form keeps
working — it edits the primary connection). A connection's token is shown once
when it is saved and never echoed back; later reads only say a token is set.
A hub admin can also give the federation a human-readable name there
(**Federation name**, optional, ≤64 characters): while it is set, every
logged-in user sees a 🌐 name chip beside the role chip in the top bar, so
everyone knows which federation they are on; leaving hub mode clears it.

**One model, one name.** A federated model is addressed by the same string on
every box: `<hub>/<owner>/<model>` — the hub's federation name (falling back
to its address when unnamed), the name of the user who shares it, and the
model name (`<hub>/<model>` when the model has no owner). On a spoke every
borrowed model — and every borrowed group (`ranta/pool`) — carries that
prefix, so two hubs that both share a `llama` never collide on a shared
spoke. On the hub the spoke rows get the same shape (a genuine clash is
suffixed `-2`, `-3 …`), and the hub's own models keep their plain names
there. Nothing breaks for existing clients: every borrowed row remembers the
plain name its hub serves it under as an **alias**, so the old name keeps
resolving everywhere it used to — only the model *listing* shows the
canonical name. Usage follows the same rule: the by-model rollup and the
`model` filter on the usage and History views fold alias requests into the
canonical bucket, so one model never splits into two cost lines. An **admin
may re-claim that alias** for a local nickname (**#52**): requests to the
alias route and meter to the same row, the peer's wire name moved to its own
column (`models.fed_wire_name`, what forwarding actually rewrites to) so
serving is untouched, and re-materialization frames leave an admin alias
alone — clearing it hands the name back to the materializer on the next
push. Aliases are never advertised on `/v1/models`, only resolved. **Share** is a per-model switch on the admin **Models** page and is
about *who can use the model in the federation* — a different question from
**Visibility** (who can see it on *this* relay): `local` (stored `off`) shares
nothing, `all` shares it with the hub and every peer, `allowlist` shares it with
the relays owned by the selected **users** (a spoke may use the model when its
owner is listed), and `owner only` shares it with the backend owner's relays
only (see the backend Owner field). On a spoke, `allowlist` and `owner only` are
effectively local — only `all` is pushed.
Nothing leaves the box until you opt a model in. Quickstart: hub → *My keys →
Server token* → spoke → *Admin → Federation → spoke + hub URL + token* → spoke
*Models* → set the models to share to `all`.

**Price changes need your approval.** (**#59**) A borrowed row mirrors its
provider's catalog — but a provider re-pushing it with **changed prices** does
not silently reprice a model your users are already committed to (the gouging
shape: undercut, then flip the price 100×). The new prices park **pending** and
the row stops serving (clients see the normal disabled/404 path) until the
relay's admin accepts. Gated rows carry a **price review** badge on the
**Models** page plus a count banner; the model's drawer shows the old→new price
table with **Accept** — applies the prices, restores serving, and can also post
a user-facing announcement notice whose default text (model + old→new per
field) is prefilled editable — or **Reject**, which keeps the old price and
leaves the row disabled until the provider restores the agreed prices. A
provider that re-pushes the stored prices clears the gate by itself; first
shares and name-only changes are never gated.

**Groups on a spoke** work exactly like on a hub — same **Groups** panel, same
routing — and an enabled group is shared with the hubs as **one** entry under
the group name: the hub materializes a plain model row and never learns the
members or that a pool stands behind the name. The shared entry carries
conservative metadata (the smallest member's context, and prices must be
uniform across the shared members). The spoke's **Federation** page shows the
exact published set and flags everything the publish validation holds back —
two shared models sharing one name (*create a model group to share them as
one*) or a group whose members carry different prices (*align them to share*)
— fix the line and the next push publishes it automatically. A hub request for
the group name tunnels the name home, where the group picks one local member
per session (the `X-Session-Id` affinity survives the hop); per-member usage
stays on the spoke.

**Users see models, admins see the cluster**: a federated model behaves like
any other row (its health *is* the channel; groups may pool several peers'
copies), while the admin **Federation** page — role switch, the **Servers**
peer registry and the fairness ledger in one place — lists every peer with its
online state, version, shared models and the served-vs-consumed ledger, per
user and per server. Usage through a federated model is metered to the
consuming user and credited to the serving account: fairness bookkeeping,
not billing. The ledger tables carry the token usage itself — requests, new
input tokens, output tokens and cost per user and per server, each entry laid
out as a two-row pair (identity + served/consumed on line 1, the context
columns + Net delta on line 2) so the table reads without a sideways scroll.
The ledger counts
**cross-account** traffic whichever transport it took: using another account's
hosted model directly on the hub is credited just like traffic arriving through
a connected server (own-model and unowned-backend usage stays out of the
balance). Beside the ledger, two display-only context columns: **Own** shows
what each account consumed on hardware it owns — "I served 50M to others but
ran 200M myself" at a glance — and **Local** shows what it consumed on
server-owned backends (the relay's own capacity, free inside the family, which
the ledger deliberately never books). Neither column ever changes served,
consumed or Net (on a spoke Own's cross-user rows are traffic the ledger
already books), so fairness stays cross-account and the red limit still gates
on the ledger alone. An account with nothing attributable in the window has no
row there by design, so the page names those accounts ("nothing to attribute —
their usage is on the Usage page") instead of leaving a blank that reads as
missing data. The window is a
rolling last-N-days range, a UTC calendar month, a UTC ISO week or the whole
retained ledger (this/last month and week, plus all-time, presets on the
page).

**How much more could we handle?**: the admin **Fed performance** page reads the same
history back as routing headroom (ticket #45): per-peer concurrency against the
16-per-channel cap (headline per peer: "peak used X% of the routing ceiling (N×
headroom)"), per-peer request rate against the tier-3b sustained ceiling (50/s default
= 3000/min), latency min/avg/p95/max with fed-served overlaid on local, and an estimated
tunnel bandwidth series (tokens × 4 B + 33 % base64 overhead). Nothing new is recorded —
each request's busy window `[ts − latency, ts]` is reconstructed from existing usage
rows, so the view works retroactively. The page prints the caveat: for **streamed**
requests latency is the full stream wall time including queue wait, so the fed-vs-local
gap is effectively the WAN+tunnel cost. Hub-side only (a spoke's rows carry no per-peer
attribution); engine occupancy stays on the **Dashboard**.

**Crediting the hub's own hardware**: a spoke's served capacity is credited to
its peer's owner user, but the hub's own backends had no such owner, so hub-local
serving left the per-user fairness table silent. An admin can now set an
**Owner** on any backend (the **Backends** page, or `owner_user_id` on the
backends API): usage that backend's own hardware serves to a peer is credited to
that user's *served* total — the hub-side mirror of a spoke's capacity crediting
its peer owner. Leaving the owner empty means the **server itself** owns the
backend — the selector reads **"Server — free to downstream"** — and that
capacity is **free within the server's own federation family**: the hub's users
pay nothing for it, and a spoke consuming a hub server-owned model is charged
nothing either (the flag rides the catalog frame; old peers keep today's
billing). Usage crossing *into* the family from upstream — another spoke's
models relayed by the hub, even server-owned ones — is metered normally and
earns the fairness credit.

**The spoke sees its own fairness too**: a spoke's Federation page carries the
same per-user fairness table. Your users' spending on hub-hosted models counts
as *consumed* (the virtual **Federation** account carries the remote serving
side), incoming hub traffic on backends you own counts as *served* for their
owner, and the Federation row mirrors this box's account on the hub — seen from
the other side. When the hub has set a federation name, the spoke learns it at
the handshake and that row reads **Federation - <hub name>**; the plain
**Federation** label returns when the hub clears its name (or predates it).
On a multi-hub spoke each federation gets **its own row** —
**Federation - <hub>** per connection, fed by the connection stamped on every
served and consumed row — so a debt to one hub never hides inside another's
black ink; rows from before per-connection stamping fold into the plain
**Federation** bucket.
Summed over the table, served equals consumed: the ledger
balances exactly when every serving backend has a fairness owner — server-owned
backends keep the balance by being free on both sides inside their own family.

**Everyone sees their own fairness**: every user gets a **My fairness** page —
their own ledger row (what their hosted models and owned backends served to
other accounts vs what they spent on hardware owned by others, local and
federated alike) plus their own display-only **Local** figure — what they ran
on hardware they own. The other users' rows and the Federation account are
admin-only views.

**The red limit — consuming requires contributing**: fairness bookkeeping
becomes enforcement when the admin sets a **red limit** on the Federation
page. A user's *net* is served − consumed over a reset window (rolling 7/30
days, UTC calendar week or month, or the whole retained ledger); when it
falls below the configured maximum red, their `/v1` consumption is cut off
with `429` + `Retry-After` (seconds to the next reset) until the window
rolls over. The limit is measured in the display currency or in total
tokens, `-1` (the default) keeps enforcement off, and admins are exempt;
individual accounts carry their own three-state override on the **Users**
page — `inherit` the global limit (default), an explicit limit, or
**exempt (∞)**: never cut off whatever the global limit (#58). Only
consumption is blocked — serving and metering
keep running, so hosting models earns the quota back immediately. The check
runs on the hub and on a spoke alike, each against its own ledger, and reuses
exactly the fairness table's numbers, so the cutoff and the table can never
disagree.

**Security**: server tokens (`fed-…`) authenticate only the federation
channel, never `/v1/*` (and API keys never the channel); they are hashed,
shown once, rotatable, and disabling a peer drops its live channel at once.
Spoke-local usernames never leave the spoke — the hub stamps its own identity
onto forwarded traffic and is the attribution authority for the ledger. The
channel is **TLS-only**: a spoke's hub URL must be `https://`, and against a
self-signed hub it pins the hub's certificate fingerprint (the **Hub pin**
field, from the hub's Settings → TLS page) so an on-path attacker cannot
steal the token. See **TLS for machine channels**.

## TLS for machine channels

Both machine-to-machine channels — spoke→hub federation connect and
connector→relay remote-backend connect — run over **TLS only**. There is no
cleartext opt-out: the connect endpoints answer `403 TLS required` to any
request that did not arrive over TLS. Two deployment shapes are supported:

- **Self-signed (the relay holds its own cert).** On the admin **Settings**
  page, the **TLS certificate** panel mints an ECDSA self-signed cert for the
  host names peers dial, and shows its **fingerprint** (`sha256:…`). The relay
  serves the relay mux over TLS on `TLS_PORT` (default `8443`) with that cert.
  Each peer pins the fingerprint: a spoke pastes it into the Federation page's
  **Hub pin** field; a connector sets `RELAY_PIN` in its `.env`. Regenerating
  replaces the key pair (every peer must re-pin); deleting stops all handshakes
  until a new cert exists.
- **TLS-terminating reverse proxy (the reference shape).** The proxy holds a
  real CA cert and forwards to the relay over plain HTTP. Then set
  `TLS_PORT=0` (no TLS listener) and **`TRUST_PROXY_HEADERS=true`** — with
  `TLS_PORT=0`, `X-Forwarded-Proto: https` from the proxy satisfies the gate.
  Peers dial the proxy's `https://` URL and verify normally against the system
  CA store: no pin, no generated cert. **Without `TRUST_PROXY_HEADERS` a
  proxied relay refuses its own spokes and connectors with 403** — set it.
  (`X-Forwarded-Proto` is honoured *only* with `TLS_PORT=0`: a relay that binds
  its own TLS listener has no proxy in front of the machine channels, so a
  forged header on the plain port must not bypass the gate — peers there dial
  the `wss` listener instead.)

The plain relay port (`PORT`) is untouched and keeps serving `/v1/*` over
whatever it always did; only the two connect endpoints are gated. The cert
lives in the database (single row), its private key plaintext-at-rest like every
other secret there — the file's permissions are the boundary.

## Data retention

`usage_log` is the only table that grows without bound. The admin **Settings**
page has a **Usage data retention** control: keep forever (the default —
upgrading never deletes history silently) or a window of 30 to 730 days.
Rows older than the window are deleted by a background pass at startup and
once a day, in small batches so each delete stays a short transaction (a
single big `DELETE` would stall the write path on the small deployment
this relay targets). Lowering the window on the Settings page applies
immediately for the first batch; a larger backlog drains over the following
daily passes. The database file keeps freed pages for reuse — the file does
not shrink, it stops growing.

## Notices

Admins post **notices** — maintenance windows, incidents, model changes — on
the admin **Notices** page (API: `/api/admin/notices`), and every user sees
them as colored banners at the top of the dashboard (info/warn/error, newest
first, max 3 + "+N more"). A notice is active until deleted or expired
(`expires_at` optional); at most 10 stay active — posting an 11th auto-retires
the oldest and says so. Dismissal is per-browser (localStorage). On a **hub**
the set also reaches every spoke's users: the hub pushes its full active set
to each spoke (on connect and on every change), the spoke keeps it as a local
cache, so spoke users see hub notices too — and keep seeing the cached set
while the hub is offline. Spoke notices stay on the spoke. Agents and
harnesses can check the same set with their `sk-` key: `GET /v1/notices`
(documented in the agent guide).

## Audit log

The admin **Audit log** page is an append-only trail of every state change:
user account changes (create, update, self-edit, delete), settings and
federation config changes, backend and model changes (including benchmarks
and groups), peer server enrollment, and machine-channel events — spoke
connects/disconnects and remote-backend connects/disconnects, logged with
actor `system`. Each entry carries the time and the acting user's
**username as a snapshot**: renaming or deleting an account cannot rewrite
history (this is also why user deletion is safe for attribution). The API
exposes read only (`GET /api/admin/audit`, filterable by category, actor
and free text) — there is no modify or delete path anywhere, by design.
User deletion (`DELETE /api/admin/users/{id}`, the Users page **Delete**
button) removes the account and its API keys for good; usage history
survives, and owners of federation servers must hand those off first.

## Abuse protection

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

- **Login**: a successful login resets the per-IP bucket; five consecutive
  failures for one (IP, username) pair lock that pair out for 30 s,
  doubling per additional failure up to 15 min — the correct password is
  refused with 429 until the window passes, then works again.
- **Connect endpoints**: a valid token resets the bucket, so a legitimately
  reconnecting spoke/connector never drains its own credits; only failing
  traffic does.
- **Streaming is never broken**: there is deliberately no blanket
  `WriteTimeout`/`ReadTimeout` on the HTTP servers — long SSE streams stay
  bounded by per-handler deadlines and idle timeouts, not by a wall clock on
  the socket.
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
  capacity"). Tuning: `FASTPASS_*` / `QUEUE_*` below; per-model switches in
  the admin Models page. Details: `docs/workflows/fairness.md`.

**Source IP and `TRUST_PROXY_HEADERS`**: every per-IP tier keys on the peer
address, and consults `X-Forwarded-For` (rightmost entry — the one appended
by your own proxy) **only when `TRUST_PROXY_HEADERS=true`**. That flag is
not optional behind a reverse proxy: without it every client behind the
proxy shares the proxy's IP and one bucket, so a single abuser locks
everyone out of login, `/v1` and the connect endpoints. Conversely, turning
it on while clients can reach the relay directly lets them mint one bucket
per forged header — the flag means *"every request arrives through my
proxy"*.

## Remote backends

A **remote backend** is an engine on another machine — typically behind NAT —
that dials **into** this relay over a WebSocket and then behaves like any
other backend on the Backends page: probeable, group-eligible, routable.
No inbound ports on the remote box, and it works on any relay role
(standalone, hub or spoke).

Flow: an admin clicks **+ Remote backend** on the Backends page and gets a
one-time connect token (`rb-…`). The remote box runs the same `llm-relay`
binary in connector mode (`HEADLESS=true`) and dials
`<RELAY_URL>/remote/v1/connect`. From then on every request the relay routes
to that backend — including **Probe / Sync models** — travels over the
connection. Health = the live connection: when it drops the backend reads
offline and traffic fails over like a refused socket; the connector redials
on its own.

| var | default | meaning |
|---|---|---|
| `HEADLESS` | `false` | connector mode: binds nothing (except the optional `PROXY_LISTEN` listener below), owns no state; when true the three vars below are **required** (missing = boot error) |
| `RELAY_URL` | — **required** | the relay to dial in to (server root); **must be `https://`** — remote connections require TLS |
| `RELAY_TOKEN` | — **required** | the `rb-…` connect token minted on the Backends page |
| `RELAY_PIN` | — | the relay cert fingerprint (`sha256:…`) to pin when the relay uses a self-signed cert; empty verifies against the system CA store (a TLS-terminating proxy with a real cert) |
| `ENGINE_URL` | — **required** | the local OpenAI-compatible engine to expose |
| `ENGINE_TOKEN` | — | bearer token for the engine (optional) |
| `PROXY_LISTEN` | — (off) | **edge proxy mode**: bind a local `/v1` listener on this box that forwards its clients' traffic over the channel to the relay (see below). Empty = the connector binds nothing |

One connector = one engine; run one connector per engine. The connector
serves only `/v1/*` and `/health` to the relay — the tunnel never becomes a
proxy into the box's network. A connector box needs no `JWT_SECRET` (it
serves no dashboard) and binds no ports. Rotating the token on the Backends
page drops the live connection immediately; so do disable and delete.

### Edge proxy mode (`PROXY_LISTEN`)

A box on a remote LAN can also be that LAN's **gateway to the relay**: with
`PROXY_LISTEN` set (e.g. `8080`), the connector binds a local `/v1` listener
and forwards whatever its clients send over the existing channel. The relay
runs each request through its full pipeline — the client's `sk-` key is
authenticated by the relay itself, usage lands on the real key and user,
routing and groups work as always. Clients point their OpenAI base URL at
the box instead of the relay; no keys live on the box.

> **⚠ The default bind is `127.0.0.1`.** A bare port or `:port` binds
> loopback only. Only an explicit host (`0.0.0.0:8080`, a LAN address)
> opens the listener to other machines — **rebinding public is on you**:
> the relay rate-limits each channel per-backend, but it cannot defend a
> connector box exposed to the open internet. Keep the listener on the LAN.

Guards on the path: a per-channel rate limit (tier 5, keyed on the backend,
`RATELIMIT_REMOTE_CHANNEL_*`), a local concurrency cap with immediate `503`
shed (never a queue), a body-size cap, and a loop guard — traffic arriving
over a backend's channel is never routed back to that same backend.

Ready-made copies live in `deploy/remote-backend/`. Bring-up steps, how to
verify on the relay and common failures: `docs/workflows/remote-backend.md`.

## Supported upstream dialects

| Route | Dialect | Metered |
|---|---|---|
| `POST /v1/chat/completions` | OpenAI chat (streaming + tools) | yes |
| `POST /v1/completions` | OpenAI text | yes |
| `POST /v1/responses` | OpenAI Responses (Codex CLI) | yes |
| `POST /v1/messages` | Anthropic Messages (Claude Code) | yes |
| `POST /v1/messages/count_tokens` | Anthropic | pass-through |
| `POST /v1/embeddings` | OpenAI embeddings | yes |
| `GET /v1/models` | catalog listing | — |

Usage is taken from upstream `usage` reports (streaming included); a chars/4 heuristic is the
fallback and such rows are flagged `usage_estimated`. Sessions come from the `X-Session-Id`
header or a derived conversation hash. Streams carry an SSE comment line (`: keepalive`)
roughly every 20 s of upstream silence so edge proxies (Cloudflare's ~100 s idle limit)
don't cut long prefills; compliant SSE parsers ignore comments.

## Quickstart

```bash
cp .env.example .env      # set JWT_SECRET (+ optional bootstrap admin)
make docker-up            # build image + start: relay :8080, dashboard :8081
```

Open `http://localhost:8081`, log in, then: **Backends → add** the LLM server base URL
(e.g. `http://your-llm-host:8731`) → **Sync** → pick discovered models → set prices →
**My keys → create key** → point any OpenAI-compatible client at `http://localhost:8080/v1`
with the key as bearer token.

For self-hosted engines, the admin Models page has a **Benchmark** button per model:
it measures generation speed (TG — decode of a natural prose prompt) and prompt-
processing speed (PP — a ~10k-token randomized prompt, time to first token) against
the upstream. A **remote backend** is benchmarked through its live channel, exactly
like the probe — the tunnel carries the timed stream, so the numbers measure the
engine, not a refused `remote://` dial. The **Calc prices** calculator prefills both speeds from the last run;
enter the machine's power draw for generation and prompt processing plus the
electricity price, and it derives cost-recovery prices (rounded up to 1 cent per 1M
tokens, editable before applying).

Engines that advertise per-request **output token limits** on their `/v1/models`
entries (`max_tokens_cap` — hard output ceiling; `max_tokens_default` — what the
engine generates when the client omits `max_tokens`; halogen-style) have them
carried into the catalog under the engine's own names: **Sync** proposes them for
newly discovered models (admin-set values are never overwritten by a later probe),
the Models page edits them as **Out cap** / **Out default** cells beside Context,
and `/v1/models` plus the agent utilization view surface them so clients size
`max_tokens` correctly. They are informational — the relay passes request
`max_tokens` through untouched.

For local dev without Docker: `make web && make run`.

## Common tasks

| task | command |
|---|---|
| list all targets | `make` |
| build binary / web dashboard | `make build` / `make web` |
| full check (fmt + vet + tests) | `make ci` (selective `-race`, see note below) |
| full `-race` sweep (nightly / pre-release) | `make ci-full-race` |
| run locally | `make run` (relay `:PORT`, dashboard `:ADMIN_PORT`) |
| build container | `make docker-build` |
| start / stop local stack | `make docker-up` / `make docker-down` |
| publish container image | `make docker-release` (tags `:<git-stamp>` + `:latest`; `VERSION=x.y.z` to name it) |
| federation e2e (manual, localhost 18xxx) | `scripts/e2e-federation.sh` |

`make ci` runs `-race` on the packages whose tests exercise shared state
from goroutines (fed, admission, proxy, remote, store, ratelimit — fed
always alone first, see the Makefile note); every other package still runs
in full, just without instrumentation. That
plus a test-only bcrypt cost (production hashing is unchanged) cut a cold
run from ~8 min to a fraction of it. The complete sweep — every package
under `-race` — is `make ci-full-race`: run it nightly and before releases.
This repo has no CI workflow file, so the nightly is an operator habit (a
cron or systemd timer running `make ci-full-race`), not automation.

## Configuration

Environment (or `.env`, see `.env.example`):

| var | default | meaning |
|---|---|---|
| `PORT` / `LISTEN_ADDR` | `8080` | relay API port (host mapping); must be a real port `1-65535` — checked at boot **only for the value actually used** (a stale `PORT` behind a `LISTEN_ADDR` override is dead config; a typo in the override itself, e.g. `:0`, is refused too; service names like `:http` are allowed) |
| `ADMIN_PORT` / `ADMIN_ADDR` | `8081` | dashboard + `/api/*` port; same scoped `1-65535` boot check as `PORT` |
| `DB_PATH` | `/data/llm-relay.db` | SQLite file (parent dir auto-created) |
| `JWT_SECRET` | — **required** | dashboard JWT signing key (≥32 chars after trimming surrounding whitespace, HS256 floor; `openssl rand -hex 32`); **not needed when `HEADLESS=true`** — a connector has no dashboard to sign into |
| `JWT_TTL_REMEMBER` | `8760h` | dashboard JWT lifetime when **Remember me on this device** is checked at login (unchecked logins always get the fixed 12 h default). Any positive Go duration (`"8760h"`, `"720h30m"`); non-positive or unparseable refuses boot. Revocation is the per-user token epoch, not the expiry — see **Login sessions and remember-me** |
| `ADMIN_USERNAME` / `ADMIN_PASSWORD` | — | bootstrap admin, first run on empty DB only (values are trimmed); **must be set together** — a half-set pair is refused **while the DB has no users** (it would leave the server with no admin); the password must be **at least 8 characters** (the same floor both dashboard paths enforce) — a shorter one refuses to boot while the bootstrap applies; once users exist the pair is dead config and a half-set pair only logs a warning |
| `TRUST_PROXY_HEADERS` | `false` | trust `X-Forwarded-For` on both listeners (set behind a reverse proxy): the proxy's metering and **every per-IP rate limit** key on the real client (rightmost XFF entry); without it all proxied clients share the proxy's bucket. **Also required for a TLS-terminating proxy**: with it on **and `TLS_PORT=0`**, `X-Forwarded-Proto: https` satisfies the machine-channel TLS gate (see **TLS for machine channels**) |
| `TLS_PORT` / `TLS_ADDR` | `8443` | TLS listener for the machine channels (federation + remote-backend connect), serving the same relay mux with the dashboard-generated cert. `TLS_PORT=0` disables it (the TLS-terminating-proxy deployment, where the proxy holds the real cert); `TLS_ADDR="0"` is rejected — the sentinel is `TLS_PORT` |
| `RATELIMIT_LOGIN_RATE` / `_BURST` | `0.2` / `10` | login per-source-IP token bucket (sustained req/s / burst). `0` on either disables the tier |
| `RATELIMIT_LOGIN_LOCK_AFTER` / `_SECONDS` | `5` / `30` | consecutive failures per (IP, username) before lockout / initial lockout seconds (doubles per extra failure, capped 15 min). `0` disables the lockout |
| `RATELIMIT_CONNECT_RATE` / `_BURST` | `0.2` / `10` | per-source-IP bucket on `/federation/v1/*` + `/remote/v1/connect`. `0` disables |
| `RATELIMIT_V1_IP_RATE` / `_BURST` | `100` / `200` | per-source-IP bucket on the public `/v1` surface (pre-auth). `0` disables |
| `RATELIMIT_V1_KEY_RATE` / `_BURST` | `50` / `100` | per-API-key bucket on authenticated `/v1` traffic; tunneled federation traffic buckets per peer (hub) / per hub connection (spoke) instead of the synthetic key. `0` disables |
| `RATELIMIT_REMOTE_CHANNEL_RATE` / `_BURST` | `100` / `200` | per-remote-backend bucket on edge-proxy traffic forwarded over a backend's channel (tier 5). `0` disables |
| `RATELIMIT_ADMIN_RATE` / `_BURST` | `100` / `200` | per-user bucket on the authenticated dashboard API. `0` disables |
| `RATELIMIT_GLOBAL_MAX_INFLIGHT` | `1024` | server-wide in-flight cap; at saturation new requests get 503 + `Retry-After`. `0` disables the shed |
| `RELAY_PEER_MAX_INFLIGHT` | `16` | concurrent tunneled requests per peering link, enforced both directions — one partner org's in-flight load on this box and this box's outbound. `0`/negative falls back to 16 (not off). See [peering workflow](docs/workflows/peering.md) |
| `RELAY_CGROUP_PATH` | `/sys/fs/cgroup` | cgroup v2 directory the perf page's CPU/RAM headroom graphs sample (`cpu.stat`, `memory.current`). The Docker default measures the relay container itself; point it at the relay's cgroup on other setups. Unreadable (bare metal, cgroup v1) degrades to a caption on the page — never an error. See [federation workflow](docs/workflows/federation.md) |
| `USER_BACKENDS_MAX` | `5` | how many backends one user may own through the self-service **My servers** page (the `user_backends` Settings toggle gates the surface itself). Negative = unlimited. See **Self-service backends** |
| `FASTPASS_IDLE_WINDOW` | `300` | seconds a model's priority window stays armed after its last fast-pass stream ends (the reduced `fastpass_limit` stands between the owner's consecutive requests) |
| `FASTPASS_HOLD_SECONDS` | `5` | after a fast-pass stream ends, seconds a freed slot is reserved for the next priority request before batch resumes (prevents interleaving from stealing the gap) |
| `QUEUE_MAX_WAITING` | `0` | max queued requests per model row; `0` = default to the row's gate limit (queue depth ≈ one service time) |
| `QUEUE_MAX_WAIT_SECONDS` | `300` | how long a queued request waits before `429` ("queue wait expired") |
| `QUEUE_RETRY_AFTER_SECONDS` | `10` | the `Retry-After` value stamped on admission `429`s |
| `PUBLIC_RELAY_URL` / `PUBLIC_DASHBOARD_URL` | — | URLs shown in the dashboard copy buttons and interpolated into the agent guide; **include the scheme**, and a hostname or a plain IP:port both work (LAN hosting: `http://192.0.2.10:8080`); relay is the **root** (no `/v1` — the dashboard appends `/v1` for the OpenAI base) |
| `HEADLESS` (+ `RELAY_URL`/`RELAY_TOKEN`/`ENGINE_URL`/`ENGINE_TOKEN`, opt `PROXY_LISTEN`) | `false` | remote-backend connector: dial in to a relay and expose a local engine — see **Remote backends** |
| `TZ` | `Europe/Helsinki` | timezone |

## Deployment

`deploy/` ships a sample container-compose stack. Point it at your own registry and
data directory, set `JWT_SECRET` (+ optional bootstrap admin) in the stack `.env`,
and publish a new image version with `make docker-release`. That
target cross-builds a multi-arch manifest (`linux/amd64` + `linux/arm64` by
default, override with `PLATFORMS=…`), tags it with the git stamp (or your
`VERSION=…`) **and** `:latest`, and pushes both in one step via BuildKit —
the Go binary is a static cross-compile, so no emulation is needed. The
first run auto-creates a `docker-container` buildx builder (`BUILDER=…` to
name it). `make docker-build` remains the fast single-arch local build for
development.

Every binary carries its build version: `make build` stamps it with
`git describe --tags --always --dirty` (`-ldflags "-X main.version=…"`), and
`make docker-build` / `make docker-release` pass the same stamp (or the
release `VERSION=…`) into the image build via `--build-arg VERSION=…` — the
`.git` dir is not in the Docker build context, so the version cannot be
derived inside the image. **The image tag and the version the binary reports
are the same string**: `docker-release` tags the image `:<stamp>` and stamps
the binary with it. An unstamped build falls back to the Go build-info
module version, then to `dev`. The relay reports this version in the
federation handshake (hello/hello_ack), so the admin Federation page's peer
**Version** column and the spoke's **Hub version** card show the version each
side actually runs, and the dashboard topbar shows the relay's own.

**Version awareness.** When a connected instance (spoke, hub or remote
backend) reports a *different* semver version at handshake, the relay logs
one line about it and annotates the Federation page. If a connected
instance runs **newer** than this server — this relay is the outdated one —
the log line is a `VERSION WARNING` and every user sees a red banner under
the topbar until an admin mutes it (Settings → *Warn when this relay is out
of date*). Instances whose versions don't parse as semver (`dev`, bare
shas from untagged builds) are never compared or flagged. To cut a release:
`git tag v0.2.0 && git push origin v0.2.0 && make docker-release` — the
image lands as `:v0.2.0` and `:latest`, and every connected relay learns
the new stamp from the next handshake.

Every non-200 request is mirrored to stdout: a one-line summary (`relay: 499
…` with user, key, model, IP, duration and token counts) and, for streams, a
diagnostic of what the relay saw before the connection died — time to the
upstream's first line, lines/bytes forwarded, keepalives sent, context error.
That distinguishes "the client gave up during a long prefill" from "the
upstream broke mid-generation", and is the line to cross-reference against a
reverse proxy's access log when a 499 appears (the relay cannot see *which*
hop upstream hung up — an app, a tunnel and a proxy all look the same).

## Layout

```
llm-relay
├── cmd/llm-relay/         main: config, wiring, dual-port servers, embedded SPA
├── internal/config        env parsing
├── internal/db            SQLite open + embedded migrations
├── internal/auth          bcrypt, JWT, API key generation/hashing
├── internal/store         all SQL: CRUD + usage aggregation
├── internal/pricing       cost snapshots (integer micro-units)
├── internal/usage         buffered usage recorder
├── internal/proxy         dialect forwarder, SSE scanning, backend discovery
├── internal/fed           federation: hub/spoke channel, dialer, peer registry
├── internal/remote        remote backends: server registry + headless connector
├── internal/tlscert       self-signed cert mint + SHA-256 pin dialing (machine channels)
├── internal/api           dashboard JSON API (user + admin)
├── web/                   Vite + React + Chart.js dashboard (embedded via go:embed)
├── scripts/               manual tools: federation e2e (two relays + mock engines)
├── deploy/                sample container-compose stacks (incl. remote-backend/)
├── docs/
│   ├── api-contract.md    authoritative HTTP API contract
│   ├── screenshots/       dashboard screenshots (shown in README)
│   ├── workflows/         how we work: review, bug loop, feature loop, conventions
│   └── plans/             implementation plans (current + archived)
├── Dockerfile             node → go → scratch multi-stage
└── docker-compose.yml     local stack
```

## Documentation

Start at `AGENTS.md` for working rules, `docs/api-contract.md` for the HTTP surface,
`docs/workflows/README.md` for the runbooks, and `docs/plans/` for what is being built now.
