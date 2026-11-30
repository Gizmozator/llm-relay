# Remote backends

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
| `PROXY_HEAD_TIMEOUT_SECONDS` | `900` | edge proxy mode: how long a forwarded request waits for the relay's response **head** before the edge answers `504` and frees its tunnel slot. Generous by design — non-streaming generations legitimately run 10+ min, so only a wedged-but-connected upstream ever reaches the bound; `0` disables it (wait forever) |

One connector = one engine; run one connector per engine. The connector
serves only `/v1/*` and `/health` to the relay — the tunnel never becomes a
proxy into the box's network. A connector box needs no `JWT_SECRET` (it
serves no dashboard) and binds no ports. Rotating the token on the Backends
page drops the live connection immediately; so do disable and delete.

## Edge proxy mode (`PROXY_LISTEN`)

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
over a backend's channel is never routed back to that same backend. A
forwarded request that sees no response head within
`PROXY_HEAD_TIMEOUT_SECONDS` (default 15 min, above any legitimate
generation) gets an honest `504`: the edge cancels the stalled request on
the relay and releases its tunnel slot, so a wedged upstream can never
occupy the channel forever.

Ready-made copies live in `deploy/remote-backend/`. Bring-up steps, how to
verify on the relay and common failures: `docs/workflows/remote-backend.md`.
