# llm-relay

OpenAI-compatible relay for local LLMs: share your machines and models with friends (Go + SQLite, Docker).

You have the GPUs; your friends want to use them. Front any OpenAI-compatible server
(llama.cpp, halogen, Ollama, …) and hand out access: everyone gets a dashboard login,
creates one API key per app, and points their tools at your relay. No friends required:
solo, it is a metering front for your own engine — give each harness, agent or script its
own key and see exactly what each one costs you. Capacity can stretch
across several machines — even across homes — through **federation**, and engines behind
NAT dial *in*. One static binary and one SQLite file run the whole thing.

- **Relay API:** `:8080` (`/v1/*`, `sk-` keys) — what friends' apps point at
- **Dashboard + admin API:** `:8081` (JWT, embedded SPA) — the port to front with a reverse proxy
- **Repo:** https://github.com/Gizmozator/llm-relay

![llm-relay dashboard — live traffic, utilization and active streams](docs/screenshots/dashboard.png)

## Features

**Sharing with friends**

- **Invite-only signup**: one-time codes, no open registration; user roles and per-user
  settings → [signup](docs/userguide/signup.md)
- One `sk-` key per app per user; a **live dashboard** (traffic, per-model utilization, who
  is decoding right now), personal usage pages and full request **History with CSV
  export** → [dashboard](docs/userguide/dashboard.md)
- **Key lifecycle that stays tidy**: revoke any key at once, delete a retired one that never
  served, revoked keys sorted last and hidden behind a *show revoked* count →
  [API keys](docs/userguide/api-keys.md)
- **Remember-me** sessions with real revocation: a password change or an admin sign-out
  kills every dashboard session of an account → [sessions](docs/userguide/sessions.md)
- **Chat page**: an ephemeral backend-testing playground in the dashboard — test a box,
  pin a backend, watch served-by / PP / TG; usage meters to a key you pick, conversations
  are never stored → [chat](docs/userguide/chat.md)
- Notices, append-only audit log, usage retention windows →
  [notices](docs/userguide/notices.md), [audit log](docs/userguide/audit-log.md),
  [retention](docs/userguide/retention.md)

**Pooling capacity**

- **Federation**: a hub and its spokes pool model capacity — spokes dial out with a token,
  shared models appear on every member with the same routing, affinity and metering as
  local ones; hub↔hub peering links whole organizations →
  [federation](docs/userguide/federation.md), [peering](docs/workflows/peering.md)
- **Model groups**: one public name over several machines, session-pinned weighted routing
  that keeps prompt caches warm; **provider pools** expose members so users can pick a
  provider → [model groups](docs/userguide/model-groups.md)
- **Declared modalities**: every model says what it eats and what it produces
  (`text`/`image`/`video`/`audio`); discovery auto-detects new rows, your override is
  final, and a request carrying content the model does not declare is refused before
  the relay dials the engine → [models](docs/userguide/models.md#modalities)
- **Self-describing surface**: the relay advertises the generation features **this
  build** serves (`GET /api/info` → `features`: chat, completions, responses, messages,
  embeddings, images, audio, moderations) — derived from its own route registrations, so
  a spoke or SDK can see what its relay has before trying it → [upstreams](docs/userguide/upstreams.md)
- **Self-service backends**: friends contribute their own machines and manage their own
  models — same probe, sync and pricing surface → [backends](docs/userguide/backends.md)
- **Remote backends**: an engine box behind NAT dials *in* over a WebSocket and behaves
  like any other backend; an optional **edge proxy** makes that box the LAN gateway for
  its clients → [remote backends](docs/userguide/remote-backends.md)

**Keeping it smooth**

- Per-model **admission queue** (the N+1th request waits instead of piling on the engine)
  and a **draining** switch for graceful engine shutdown → [abuse protection](docs/userguide/abuse-protection.md)
- Rate limiting on every surface — login, `/v1`, machine channels, admin API — sized so
  legitimate traffic never sees a 429 → [abuse protection](docs/userguide/abuse-protection.md)
- TLS-only machine channels with certificate pinning → [TLS](docs/userguide/tls.md)

**Metering, pricing and fairness — supported, not the headline**

Every request is metered — input / output / cached / cache-write tokens, per key, session
and client IP — across OpenAI chat/text/Responses/embeddings/images/audio/moderations **and** Anthropic
Messages, streaming included ([upstreams](docs/userguide/upstreams.md)). Pricing is optional:
per-model prices with a **cost-recovery calculator** (benchmark a model, enter power draw
and electricity price, get defensible numbers — [models](docs/userguide/models.md)), a
**per-image price** for image generation, edits and variations (micro-units per image —
[upstreams](docs/userguide/upstreams.md#image-generation)) and per-user cost pages. For shared federations that want give-and-take to stay honest, a
**fairness ledger** tracks what each account serves vs consumes — measured in **cost or
total tokens**, whichever fits the group — beside each account's **actual spend** (the
Usage page's own figure, so the panel never asks you to guess which number is the money),
with an optional **red limit** that pauses
accounts that only take
([fairness](docs/userguide/fairness.md)), and a **price-change approval gate** that
stops a provider from silently repricing a shared model
([federation](docs/userguide/federation.md#price-changes-need-your-approval)).
None of it is in the way: a relay with no prices
and no limits just works.

**Privacy and trust**

The official build meters, it does not read: rows carry token counts, timing,
model names and cost — never prompt or response content
([what is recorded](docs/userguide/privacy.md)). Every link between servers —
spoke↔hub, connector↔relay — is **TLS-only**, with certificate pinning for
self-signed setups. But a relay is a proxy, the
source is open, and modifying it is easy — so using *someone else's* relay is
trusting *their deployment*. Build your own from source if you want the
guarantee instead of the promise; pick federations like you pick sysadmins.

**Ops**

- Single static binary + one SQLite file; multi-arch Docker image; every environment
  variable documented → [configuration](docs/userguide/configuration.md),
  [deployment](docs/userguide/deployment.md)

![llm-relay admin — model catalog with the explained side drawer](docs/screenshots/models.png)

![llm-relay admin — backends, health and model sync](docs/screenshots/backends.png)

## Quickstart

```bash
cp .env.example .env      # set JWT_SECRET (+ optional bootstrap admin)
make docker-up            # build image + start: relay :8080, dashboard :8081
```

Open `http://localhost:8081`, log in, then: **Backends → add** the LLM server base URL
(e.g. `http://your-llm-host:8731`) → **Sync** → pick discovered models → set prices →
**My keys → create key** → point any OpenAI-compatible client at `http://localhost:8080/v1`
with the key as bearer token.

For local dev without Docker: `make web && make run`.

## Documentation

| I want to… | read |
|---|---|
| use the dashboard / understand a page | [docs/userguide/](docs/userguide/README.md) — one page per feature |
| see the HTTP surface | [docs/api-contract.md](docs/api-contract.md) |
| set a variable | [configuration](docs/userguide/configuration.md) |
| deploy / release | [deployment](docs/userguide/deployment.md) |
| work on the code | `AGENTS.md` + [docs/workflows/](docs/workflows/README.md) |
| see what is being built | newest file in `docs/plans/` |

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
│   ├── userguide/         user/operator guide — one page per feature
│   ├── screenshots/       dashboard screenshots (shown in README)
│   ├── workflows/         how we work: review, bug loop, feature loop, conventions
│   └── plans/             implementation plans (current + archived)
├── Dockerfile             node → go → scratch multi-stage
└── docker-compose.yml     local stack
```
