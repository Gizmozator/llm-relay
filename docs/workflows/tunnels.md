# Tunnels — concepts & mechanics

Two independent outbound-WS tunnel systems share one frame codec + `fed.Conn` (`internal/fed/frames.go`, `conn.go`): **federation** (relay↔relay, `fed-` tokens, catalog+requests) and **remote backends** (relay↔headless box, `rb-` tokens, requests only). Bring-up runbook: [remote-backend.md](remote-backend.md); fairness tiers: [fairness.md](fairness.md).

## Frame protocol (`fed/frames.go`, `Protocol=1`)

JSON text frames `{"t":type,"id"?:reqid,…}`. `MaxBody=32MiB−4KiB` body/frame (base64 on wire, ≈42.7 MiB); `ReadLimit` is DERIVED from it — `((MaxBody+2)/3)*4 + 2MiB` ≈ 44.7 MiB (base64 body + envelope/header headroom) — so a MaxBody-compliant peer can never produce a frame the read pump refuses (#316). Unknown `t` ignored (forward-compat); bad envelope → close 1008 "bad frame". The limit is applied right after `Accept`, before the first (hello) read, so the handshake frame itself is bounded by the same cap (#71).

**Upgrade pairing (#316):** the cap is NOT negotiated in the handshake, so during a split-version window (one side new, one old) a new build can emit frames the old peer's 6 MiB `ReadLimit` refuses — and a refused frame kills the whole channel, repeatedly, in either direction (request or response chunk). Sub-3 MiB traffic is unaffected. Raise traffic past 3 MiB only after BOTH hub and spoke (and every remote-backend connector) run the new build. The structural fix — advertise the cap in `hello`, honor `min(both)` — is tracked as #317.

**Minimum sustained link rate (#316):** every frame must flush AND arrive inside the 10 s `WriteTimeout`/`PongTimeout` envelope — coder/websocket kills the whole connection when a write deadline expires mid-flush, and a receiver mid-assembly of one data frame cannot pong, so a slower-than-that link dies no matter how healthy it is. Response streaming stays inside the envelope: `res_body` chunks at 3 MiB (≈4 MiB base64), so the streaming lanes need only **~400 KiB/s sustained** — the rate the pre-#316 cap implied. The REQUEST lane is the known gap: a `req` frame carries the whole body as one frame, so a max-size request (≈42.7 MiB base64) needs **~4.3 MB/s sustained** or the channel dies mid-transfer (the request fails; the channel reconnects). Plan traffic accordingly on slow WAN links; request-lane chunking (a `req_body` lane mirroring `res_body`) is the structural fix and is deferred as protocol work alongside #317.

| `t` | direction | payload/purpose |
|---|---|---|
| `hello` | client→server | `{proto,name,version}` |
| `hello_ack` | server→client | `{proto,name,version,fed_name?,peer_owner?}` |
| `catalog` | fed only | shared models/groups (see federation.md) |
| `status` | fed, hub→spoke | `{peer_id,online}` liveness broadcast |
| `req` | requester→server | `{id,target?,origin?,fed_user?,method,path,query?,headers,body}` |
| `res` / `res_body` / `res_end` | server→requester | head / chunk / end (`res_end.error`=transport failure) |
| `cancel` | requester→server | abort served request |
| `ping`/`pong` | both | liveness |

`query` carries the original request's query string end-to-end: each sender
(the edge listener, the remote registry, the fed tunnel) stamps it from its
own `RawQuery`, and each receiver re-attaches **exactly one** `?query` per hop
(frame → engine URL on the connector, frame → pipeline URL on the relay), so
no hop can double or drop it. Plain engine forwards still never carry a query
(the relay's own API surface never forwarded one).

## Conn plumbing (`fed/conn.go`)

Single writer goroutine, `out` queue cap 64 (`Send` blocks = backpressure); `ping`/`pong` ride a small control lane the writer drains first, so liveness never queues behind bulk data (a pong that cannot even enter the control lane is dropped — the writer is wedged and the channel dies on its write deadline anyway). `SendTimeout` bounds the queue wait for callers that must not head-of-line-block (catalog pushes). Read pump: dispatch by `t`, or route id-bearing frames to `OpenRequest` registry — `MaxInflight=16` per channel (`ErrTooManyInflight`), per-request chan buffer 32, consumers must select `Done()`. Pinger: `ping` every `PingInterval=20s`; any inbound = liveness; silence > 20+10 s → close "liveness timeout"; no pong within `PongTimeout=10s` → close. `WriteTimeout=10s`. `HelloTimeout=5s`. `Touch` hook runs from read pump throttled `TouchThrottle=30s` — doubles as revocation sweep. Reconnect (both clients): jittered exp backoff 1s→60s, reset after `StableAfter=60s` held; `DialTimeout=10s`. Reconnect replaces old channel ("replaced"); unregister is CAS (old channel must not evict new).

## Federation channel

- Endpoint `GET /federation/v1/connect` (+ `/ping` probe) on relay port & TLS listener, `RequireTLS(PeerAuth(…))`, hub-role-gated per request (404 otherwise).
- Token `fed-`+40hex, SHA-256 in `peers.key_hash`; minted `POST /api/peers`, shown once. Spoke stores verbatim in `hub_connections.fed_token` (read path shows only `token_set`).
- Handshake: hello ≤5s else 1008; proto mismatch 1002; ack carries `fed_name` and (since #151) `peer_owner` — the hub-side username the spoke's token maps to, so the spoke can recognise its own owner in a served row's `fed_user` stamp; both fields are optional and `omitempty`, so an old peer ignores them and an old hub sends neither (no version pairing either way). Touch sweep: peer gone/disabled/owner-disabled → 1008 "revoked" (DB error keeps channel).
- Tier 1b connect limiter shared with `/remote/v1/connect` (0.2/s burst 10 per src IP; a successful auth consumes a credit — the bucket refills by time only, #74).

## Remote-backend channel

- Endpoint `GET /remote/v1/connect`, `RequireTLS(RemoteAuth(…))`, NOT role-gated (any relay hosts remote backends).
- Token `rb-`…, hash in backend row (`store/remote.go`); minted ONLY by admin `POST /api/admin/backends/remote` (shown once); rotate = `POST /api/admin/backends/{id}/remote/rotate` + instant Kick.
- Same hello/hello_ack; registry `remote.Registry` keyed by backend id; connector restart takes over at once. Touch sweep = `RemoteTokenLive` → "revoked".
- Proxy seam: backend `base_url = remote://<id>`; `Registry.RoundTrip` = dial-class errors (`ErrNotConnected`, `ErrTooManyInflight`) → group failover. Health = live channel (`BackendOnline`). Probe (admin Sync/benchmark) rides the same RoundTrip, 10 s deadline.
- Connector (`remote/client.go`): dumb pipe, binds nothing, no state. Serves `req` frames against `ENGINE_URL` (+`ENGINE_TOKEN` as Bearer). Path gate `servedPathOK`: only `/v1/*` + `GET /health`, dot-segments refused (incl. percent-encoded) — tunnel never becomes a LAN proxy. Self-cap `MaxInflight` per channel (hostile-relay defense) → ResEnd "connector at capacity". Channel death cancels all served engine calls.
- Hard TLS rule both sides: URL must be `https://`, no opt-out.

## Edge proxy (`PROXY_LISTEN`, ticket #17)

Connector-side LAN `/v1` gateway (`remote/edge.go`): forwards client requests as `req` frames; relay runs them through its full mux (`Registry.AttachServe`) — sk- key auth, metering on real key/user, tier-5 bucket per `rb:<backendID>`. Client sk- rides verbatim; rb- token auths the channel only.
- Bind: bare port/`:port` → 127.0.0.1; explicit host only = loud decision (public box undefended).
- Fail fast never queue: local cap 64 → 503 `RA:1`; channel slots full → 503; body ≤ MaxBody → local 413; slow-loris timeouts (hdr 15s, body 120s).
- XFF: connector strips client XFF/X-Real-IP, appends the real client IP — relay sees honest chain (honor needs `TRUST_PROXY_HEADERS`).
- Loop guard: request arrived over backend X never routed back to X (ctx-stamped, receiver-derived).
- Cancel both ways: client hangup → Cancel frame; channel death ends streams.
- Head wait bounded (`PROXY_HEAD_TIMEOUT_SECONDS`, default 900 s, 0 = off): no head in time → Cancel frame + `504` + tunnel slot released (#62) — stalled engines can't pin all 16 slots.
- Pump bounded after first byte (`PROXY_BODY_IDLE_TIMEOUT_SECONDS`, default 300 s, 0 = off): inter-chunk silence once ≥1 body byte has been forwarded → Cancel + stream closed + slot released (#79). Arms only after the first byte, so a legitimate long non-streaming generation (headers, minutes of compute, then body) is never cut.
- Total response cap (`PROXY_MAX_RESPONSE_SECONDS`, default 3600 s, 0 = off): hard cap on head wait + pump together (#79) — bounds a headers-then-freeze-before-first-byte engine and a slow-drip stream that keeps resetting the idle timer; `504` if the head hasn't arrived, else stream closed + slot released.

## TLS (`internal/tlscert`, `api/tls.go`)

Self-signed ECDSA P-256 leaf, EKU server_auth, 10 y, SANs 1..10 (DNS/IP), single row `remote_tls(id=1)`, fingerprint `sha256:<hex(sha256(DER))>`. TLS listener `GetCertificate` serves the row through a 5 s TTL cache (failures cached too; #40) → generate/rotate/delete apply within 5 s, no restart; missing row = handshake fails (no fallback). `TLS_PORT=0` disables listener (reverse-proxy case). Pinning: `hub_pin`/`RELAY_PIN` accepts `sha256:<hex>`/bare hex; `DialConfig(pin)` = InsecureSkipVerify + leaf-only VerifyPeerCertificate; empty pin = normal CA verify (real-cert proxy case). `RequireTLS` passes if `r.TLS!=nil` or `TrustProxy && !SelfTLS && X-Forwarded-Proto==https`; else 403. Gated: `/federation/v1/*`, `/remote/v1/connect`.

## Failure quick-ref

- Link down → jittered redial 1→60 s forever; fix config, it joins without restart (fed: update stored conn; remote: restart connector — no API on the box).
- Rotate/revoke token → live channel kicked now ("rotated"/"revoked"), far side must update its stored token or 401-backoff forever.
- Cert rotate → new handshakes need new pin; live channels unaffected. Cert delete → handshakes fail deliberately.
- 429 at connect = tier 1b drained (bad-token loop); 403 "TLS required" = dialing a non-TLS endpoint (see remote-backend.md failures).
- Mid-stream channel loss: requester sees RoundTrip error / truncated body; served side's ctx cancels (generation stops).
