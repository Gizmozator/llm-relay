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
| `PROXY_BODY_IDLE_TIMEOUT_SECONDS` | `300` | edge proxy mode: max **silence between body bytes** once the first byte has been forwarded, before the edge ends the stream and frees its tunnel slot. Arms only after the first byte — pre-first-byte silence is a legitimate long generation and stays unbounded; after it, silence is never legitimate (SSE keepalives flow every 20 s at worst, non-streaming bodies arrive in one burst). `0` disables it. The SAME knob on the RELAY bounds its pre-routing request-body reads (#275) — there the bound arms immediately and resets per received chunk; see [configuration.md](configuration.md) |
| `PROXY_MAX_RESPONSE_SECONDS` | `3600` | edge proxy mode: hard **total cap** on one forwarded response (head wait + body together). Bounds what the other two cannot: an engine that sends headers then freezes before the first body byte forever, and a slow-drip stream that keeps resetting the idle timer. `0` disables it |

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
over a backend's channel is never routed back to that same backend. Three
response timers keep a stalled engine from pinning a tunnel slot forever,
each with `0` to disable it:

- **`PROXY_HEAD_TIMEOUT_SECONDS`** (default 15 min) — time to the response
  **head**. A request that sees no headers in time gets an honest `504`; the
  edge cancels the stalled request on the relay and frees its slot. Generous
  because a late head is legitimate for long non-streaming generations.
- **`PROXY_BODY_IDLE_TIMEOUT_SECONDS`** (default 5 min) — max **silence between
  body bytes**, armed only once the first byte has been forwarded. Before the
  first byte silence is a normal long generation and stays unbounded; after
  it, silence is never legitimate (SSE keepalives flow every 20 s at worst,
  non-streaming bodies arrive in one burst), so a stream that starts then
  freezes is ended and its slot freed. The same knob also bounds the relay's
  own pre-routing request-body reads (#275) — on that side the bound arms
  immediately and resets per received chunk, so an honest slow upload is
  never cut.
- **`PROXY_MAX_RESPONSE_SECONDS`** (default 1 h) — a hard **total cap** on the
  whole response (head + body). It bounds the two cases the idle timer cannot:
  an engine that headers then freezes before the first body byte forever, and
  a slow-drip stream that keeps resetting the idle timer.

Ready-made copies live in `deploy/remote-backend/`. Bring-up steps, how to
verify on the relay and common failures: `docs/workflows/remote-backend.md`.
