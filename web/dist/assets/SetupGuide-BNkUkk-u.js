import{n as e}from"./chunk-YDNE64FV-CVzhCgfw.js";import{a as t,s as n}from"./index-B5bIIcWG.js";import{V as r,X as i,d as a,i as o,o as s,t as c}from"./ui-fLmLGwM7.js";import{a as l}from"./relayurl-Ckqmk_T6.js";import{n as u}from"./auth-LcFSIu67.js";var d=`# llm-relay — remote-backend connector: expose one local engine to a relay
# over an outbound WebSocket. No published ports, no volumes, no state.
# Copy this file and .env.example (as .env) onto the machine that runs your
# engine, fill in .env, then:  docker compose up -d
# Docs: docs/workflows/remote-backend.md
services:
  llm-relay:
    # IMAGE from .env (or the shell) pins the connector version, matching
    # the root and Dockge stacks; unset resolves to the published multi-arch
    # image exactly as before (version-lock = set IMAGE, don't edit here).
    image: \${IMAGE:-ghcr.io/gizmozator/llm-relay:latest}
    restart: unless-stopped
    env_file: .env
    # The connector dials out only — it binds no ports (unless PROXY_LISTEN
    # is set in .env: the edge proxy listener then binds that address on
    # this host; with host networking, 127.0.0.1 is the box's loopback and
    # a LAN-facing listener needs an explicit host, see .env.example).
    # Host networking lets ENGINE_URL=http://localhost:PORT reach the engine
    # on this machine; if your engine runs on a shared docker network, drop
    # this and use the service name in ENGINE_URL instead.
    network_mode: host
`,f=`# llm-relay — remote-backend connector env. Copy to .env, fill in, restart
# to change. No JWT_SECRET needed: a connector never serves the dashboard.
# Docs: docs/workflows/remote-backend.md

HEADLESS=true

# The relay to dial in to (server root, relay port) and the rb- connect
# token minted on its Backends page (+ Remote backend). BOTH REQUIRED.
# RELAY_URL must be https:// — remote connections require TLS.
RELAY_URL=https://relay.example.fi
RELAY_TOKEN=rb-

# If the relay uses a SELF-SIGNED cert (generated on its Settings → TLS
# page), paste its fingerprint here so this box can verify it. Leave empty
# when the relay has a real CA cert (e.g. behind a TLS-terminating proxy).
# RELAY_PIN=sha256:0000000000000000000000000000000000000000000000000000000000000000

# Your local OpenAI-compatible engine, exposed through the relay. REQUIRED.
ENGINE_URL=http://localhost:8080
# ENGINE_TOKEN=             # bearer token for the engine, if it needs one

# EDGE PROXY MODE (optional, ticket #17): bind a local /v1 listener that
# forwards this box's LAN clients over the channel to the relay. The relay
# authenticates each client's sk- key itself — no keys live on this box.
# EMPTY (default) = this box binds nothing. A bare port or :port binds
# 127.0.0.1; only an explicit host (0.0.0.0:8080, a LAN address) binds
# elsewhere — the relay cannot defend a public connector box, keep it on
# the LAN. Clients then point their OpenAI base URL at http://THIS-BOX:8080/v1.
# PROXY_LISTEN=8080

# How long an edge-forwarded request waits for the relay's response HEAD
# before answering 504 and freeing its tunnel slot (default 900 = 15 min,
# above any legitimate non-streaming generation; 0 disables). Only a
# wedged-but-connected upstream ever reaches it (#62).
# PROXY_HEAD_TIMEOUT_SECONDS=900

# Max silence BETWEEN body bytes of an edge response once the first byte has
# been forwarded, before the edge ends the stream and frees its tunnel slot
# (default 300 = 5 min; 0 disables). Arms only after the first byte: silence
# before it is a legitimate long generation and stays unbounded; after it,
# silence is never legitimate (#79).
# PROXY_BODY_IDLE_TIMEOUT_SECONDS=300

# Hard TOTAL cap on one edge response — head wait + body together (default
# 3600 = 1 h; 0 disables). Bounds what the idle timer cannot: an engine that
# headers then freezes before the first body byte forever, and a slow-drip
# stream that keeps resetting the idle timer (#79).
# PROXY_MAX_RESPONSE_SECONDS=3600

# Optional: version-lock the connector image. Unset (default) resolves the
# published multi-arch image (amd64 + arm64), matching the root and Dockge
# stacks; set IMAGE only to hold one version — set it here, never edit the
# compose line.
# IMAGE=ghcr.io/gizmozator/llm-relay:latest
`,p=`# llm-relay — full relay server: dashboard + admin API, several models, users.
# Copy this file and .env.example (as .env) onto your server, fill in .env,
# then:  docker compose up -d   — open the dashboard at http://<host>:8081.
# Docs: README.md
services:
  llm-relay:
    image: ghcr.io/gizmozator/llm-relay:latest
    restart: unless-stopped
    ports:
      - "8080:8080"   # relay API (/v1/*) — apps point here
      - "8081:8081"   # dashboard + admin API over PLAIN HTTP — front it with a
                      # reverse proxy (TLS), or bind it to loopback
                      # ("127.0.0.1:8081:8081") and publish on all interfaces
                      # only on a trusted/firewalled network: on a public box
                      # this exposes the admin login and every token unencrypted
      - "8443:8443"   # machine channels over TLS (federation + remote backends);
                      # drop this line and set TLS_PORT=0 in .env when a reverse
                      # proxy terminates TLS instead
    env_file: .env
    environment:
      # Container-internal listen ports stay pinned: the published ports above
      # forward to these fixed values, so a PORT/ADMIN_PORT sitting in .env
      # (a copied .env.example carries them) must NOT move the listeners
      # inside the container — that would leave the mappings above pointing at
      # nothing. environment: wins over env_file. To publish on different host
      # ports, edit the LEFT side of the mappings above. TLS_PORT is
      # deliberately NOT pinned — TLS_PORT=0 in .env is the documented
      # reverse-proxy escape (no TLS listener; drop the 8443 mapping above).
      PORT: "8080"
      ADMIN_PORT: "8081"
    volumes:
      - ./data:/data
`,m=`# llm-relay — full relay server env. Copy to .env, fill in, restart to change.
# Docs: README.md

# Required. A long random secret:  openssl rand -hex 32
JWT_SECRET=

# First-run bootstrap admin (created once; manage users in the dashboard after).
# Bootstrap admin — first run on an empty DB only. Password must be at least
# 8 characters (boot refuses below); both must be set together.
ADMIN_USERNAME=admin
ADMIN_PASSWORD=

# URLs shown in the dashboard copy buttons and the agent guide. Include the
# scheme; a hostname or a plain IP:port both work (LAN hosting is fine).
PUBLIC_RELAY_URL=http://relay.example.fi:8080
PUBLIC_DASHBOARD_URL=http://relay.example.fi:8081

# Trust X-Forwarded-For from a reverse proxy. Keep false if the relay port is
# published directly to users — the header is then client-controlled. With a
# TLS-terminating proxy in front, set this true AND TLS_PORT=0: it then lets
# X-Forwarded-Proto: https satisfy the machine-channel TLS gate (federation +
# remote backends). With TLS_PORT!=0 the relay serves its own TLS and ignores
# the header (peers dial the wss listener).
TRUST_PROXY_HEADERS=false

# TLS listener for the machine channels (federation + remote-backend connect),
# serving the relay API over TLS with the cert generated on Settings → TLS.
# Set 0 when a reverse proxy terminates TLS instead (the common deployment).
TLS_PORT=8443
`,h=r();function g(){let{user:r}=u(),g=t(()=>i.fedRole(),[]),_=t(()=>i.info(),[]),v=l(_.data?.relay_url),y=_.data?.tls_fingerprint??``,b=f;return v&&(b=b.replace(/^RELAY_URL=.*$/m,()=>`RELAY_URL=${v}`)),y&&(b=b.replace(/^#?[ \t]*RELAY_PIN=.*$/m,()=>`RELAY_PIN=${y}`)),g.loading&&!g.data?(0,h.jsx)(a,{}):g.error?(0,h.jsxs)(`div`,{className:`page`,children:[(0,h.jsx)(`div`,{className:`page-head`,children:(0,h.jsx)(`h2`,{children:`Connect your server`})}),(0,h.jsxs)(c,{children:[`Could not load federation role: `,g.error]})]}):g.data?.role===`hub`?(0,h.jsxs)(`div`,{className:`page`,children:[(0,h.jsxs)(`div`,{className:`page-head`,children:[(0,h.jsx)(`h2`,{children:`Connect your server`}),(0,h.jsx)(`span`,{className:`dim`,children:`share your machine’s models with the group`})]}),(0,h.jsxs)(`section`,{className:`panel`,children:[(0,h.jsx)(`h3`,{children:`What this does`}),(0,h.jsxs)(`p`,{className:`dim`,children:[`Your relay joins this hub as a `,(0,h.jsx)(`b`,{children:`spoke`}),`: it keeps running on its own, and the models you opt in become visible (and usable) for the group through the hub. Your spoke dials the hub out over one encrypted channel — the hub never needs to reach into your network.`]})]}),(0,h.jsxs)(`section`,{className:`panel`,children:[(0,h.jsx)(`h3`,{children:`1. Create your server token`}),(0,h.jsxs)(`p`,{className:`dim`,children:[`On `,(0,h.jsx)(`b`,{children:`this`}),` dashboard, open `,(0,h.jsx)(e,{to:n.keys,children:`My keys`}),` and create a credential of type `,(0,h.jsx)(`b`,{children:`Server token`}),`, named after your machine. The `,(0,h.jsx)(`code`,{className:`mono`,children:`fed-…`}),` token is shown once — copy it now.`]})]}),(0,h.jsxs)(`section`,{className:`panel`,children:[(0,h.jsx)(`h3`,{children:`2. Point your relay at this hub`}),(0,h.jsxs)(`p`,{className:`dim`,children:[`On `,(0,h.jsx)(`b`,{children:`your own`}),` relay’s dashboard, open`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`Admin → Federation`}),`, set the role to`,` `,(0,h.jsx)(`b`,{children:`spoke`}),`, and fill in:`]}),(0,h.jsxs)(`div`,{className:`form-stack`,children:[_.loading&&!_.data?(0,h.jsx)(a,{label:`Loading hub URL…`}):_.error?(0,h.jsxs)(c,{children:[`Could not load this relay’s URL: `,_.error]}):(0,h.jsx)(s,{label:`Hub URL`,value:v,hint:`Not configured by the hub admin (PUBLIC_RELAY_URL) — ask the admin for the hub’s base URL.`}),v&&!v.startsWith(`https://`)&&(0,h.jsxs)(c,{children:[`This hub advertises a URL that is not `,(0,h.jsx)(`code`,{className:`mono`,children:`https://`}),`. Federation requires TLS — a spoke will not connect to it (and the token would cross the wire unencrypted). The hub admin must set`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`PUBLIC_RELAY_URL`}),` to the`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`https://`}),` address.`]}),y?(0,h.jsx)(s,{label:`Hub pin (this hub uses a self-signed cert — paste as hub_pin)`,value:y,hint:``}):null]}),(0,h.jsxs)(`p`,{className:`dim`,children:[`and paste your `,(0,h.jsx)(`code`,{className:`mono`,children:`fed-…`}),` token`,y?` and the hub pin above`:``,`. Save — the channel comes up within seconds; the page shows its live status.`]})]}),(0,h.jsxs)(`section`,{className:`panel`,children:[(0,h.jsx)(`h3`,{children:`3. Choose what to share`}),(0,h.jsxs)(`p`,{className:`dim`,children:[`Nothing is shared until you opt in: on your relay’s`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`Admin → Models`}),` page set each model’s`,` `,(0,h.jsx)(`b`,{children:`Share`}),` to `,(0,h.jsx)(`code`,{className:`mono`,children:`all`}),`. Paid or private models simply stay `,(0,h.jsx)(`code`,{className:`mono`,children:`local`}),` and never appear on the hub. (The `,(0,h.jsx)(`code`,{className:`mono`,children:`allowlist`}),` and`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`owner only`}),` choices share with selected relays only — on a spoke they are effectively local: only`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`all`}),` is pushed to the hub.)`]})]}),(0,h.jsxs)(`section`,{className:`panel`,children:[(0,h.jsx)(`h3`,{children:`No relay on that machine yet?`}),(0,h.jsx)(`h4`,{children:`Option A — full relay server`}),(0,h.jsxs)(`p`,{className:`dim`,children:[`Steps 1–3 assume the machine already runs its own relay. If it does not and you want the full server — a dashboard, several models, your own users and keys — start it with these two files. Fill in`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`.env`}),`, run`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`docker compose up -d`}),`, open the dashboard on port 8081, then come back to steps 2–3 above to point it at this hub.`]}),(0,h.jsx)(o,{title:`docker-compose.yml`,text:p}),(0,h.jsx)(o,{title:`.env`,text:m}),(0,h.jsx)(`h4`,{children:`Option B — bare engine box (remote backend, no dashboard)`}),(0,h.jsxs)(`p`,{className:`dim`,children:[`If that machine runs just one engine and you only want to expose it to`,` `,(0,h.jsx)(`b`,{children:`this`}),` relay: have an admin create a`,` `,(0,h.jsx)(`b`,{children:`remote backend`}),` on the `,(0,h.jsx)(e,{to:n.adminBackends,children:`Backends`}),` `,`page — the `,(0,h.jsx)(`code`,{className:`mono`,children:`rb-…`}),` connect token is shown once. Put these two files next to each other, fill in the engine and that token, then `,(0,h.jsx)(`code`,{className:`mono`,children:`docker compose up -d`}),`. The box dials in over one outbound channel (no inbound ports), shows up as a backend here, and its models arrive via `,(0,h.jsx)(`b`,{children:`Sync models`}),`.`]}),(0,h.jsxs)(`p`,{className:`dim`,children:[`The connector is the same `,(0,h.jsx)(`code`,{className:`mono`,children:`llm-relay`}),` `,`binary in connector mode (`,(0,h.jsx)(`code`,{className:`mono`,children:`HEADLESS=true`}),`): it owns no state and serves no dashboard — everything it exposes belongs to its relay. By default it binds no ports at all; to let this box also act as its LAN’s gateway to the relay, uncomment`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`PROXY_LISTEN=8080`}),` in the`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`.env`}),` below — the connector then serves a local `,(0,h.jsx)(`code`,{className:`mono`,children:`/v1`}),` listener and forwards clients over the channel (the relay authenticates each client’s`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`sk-`}),` key itself — no keys live on the box). It is `,(0,h.jsx)(`b`,{children:`not`}),` a relay itself and cannot join the federation as a spoke; for that, use option A.`]}),(0,h.jsx)(o,{title:`docker-compose.yml`,text:d}),(0,h.jsx)(o,{title:`.env`,text:b}),_.error&&(0,h.jsxs)(`p`,{className:`dim`,children:[`Could not read this relay’s URL (`,_.error,`), so`,` `,(0,h.jsx)(`code`,{className:`mono`,children:`RELAY_URL`}),` above is still the example host — replace it with this relay’s URL before starting.`]}),_.data&&!v&&(0,h.jsxs)(`p`,{className:`dim`,children:[`The hub admin has not set `,(0,h.jsx)(`code`,{className:`mono`,children:`PUBLIC_RELAY_URL`}),`, so `,(0,h.jsx)(`code`,{className:`mono`,children:`RELAY_URL`}),` above is still the example host — replace it with this relay’s URL before starting.`]})]}),(0,h.jsxs)(`section`,{className:`panel`,children:[(0,h.jsx)(`h3`,{children:`Good to know`}),(0,h.jsx)(`p`,{className:`dim`,children:`Usage through your models is metered to the hub user who asked, and credited to your account as served capacity — the hub’s Federation page keeps the fairness ledger. If your spoke goes offline, its models vanish from the hub until it reconnects; the token can be rotated (or revoked) at any time from My keys.`})]})]}):(0,h.jsxs)(`div`,{className:`page`,children:[(0,h.jsx)(`div`,{className:`page-head`,children:(0,h.jsx)(`h2`,{children:`Connect your server`})}),(0,h.jsxs)(c,{kind:`info`,children:[`This relay is not a federation hub right now, so there is nothing to connect to.`,` `,r?.role===`admin`?(0,h.jsxs)(h.Fragment,{children:[`An admin can enable the hub role on the`,` `,(0,h.jsx)(e,{to:n.adminFederation,children:`Federation`}),` page.`]}):`An admin can enable the hub role in the admin Federation settings.`]})]})}export{g as default};