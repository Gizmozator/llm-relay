import{n as e}from"./chunk-YDNE64FV-3WemGjUU.js";import{F as t,V as n,d as r,i,o as a,t as o}from"./ui-CZyCWvDB.js";import{r as s}from"./relayurl-tNcTxzh2.js";import{n as c}from"./auth-BeDoqcWV.js";import{t as l}from"./useLoad-_gm8xI9n.js";var u=`# llm-relay — remote-backend connector: expose one local engine to a relay
# over an outbound WebSocket. No published ports, no volumes, no state.
# Copy this file and .env.example (as .env) onto the machine that runs your
# engine, fill in .env, then:  docker compose up -d
# Docs: docs/workflows/remote-backend.md
services:
  llm-relay:
    image: gitea.example.fi/you/llm-relay:latest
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
`,d=`# llm-relay — remote-backend connector env. Copy to .env, fill in, restart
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
`,f=`# llm-relay — full relay server: dashboard + admin API, several models, users.
# Copy this file and .env.example (as .env) onto your server, fill in .env,
# then:  docker compose up -d   — open the dashboard at http://<host>:8081.
# Docs: README.md
services:
  llm-relay:
    image: gitea.example.fi/you/llm-relay:latest
    restart: unless-stopped
    ports:
      - "8080:8080"   # relay API (/v1/*) — apps point here
      - "8081:8081"   # dashboard + admin API
      - "8443:8443"   # machine channels over TLS (federation + remote backends);
                      # drop this line and set TLS_PORT=0 in .env when a reverse
                      # proxy terminates TLS instead
    env_file: .env
    volumes:
      - ./data:/data
`,p=`# llm-relay — full relay server env. Copy to .env, fill in, restart to change.
# Docs: README.md

# Required. A long random secret:  openssl rand -hex 32
JWT_SECRET=

# First-run bootstrap admin (created once; manage users in the dashboard after).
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
`,m=t();function h(){let{user:t}=c(),h=l(()=>n.fedRole(),[]),g=l(()=>n.info(),[]),_=s(g.data?.relay_url),v=g.data?.tls_fingerprint??``,y=d;return _&&(y=y.replace(/^RELAY_URL=.*$/m,()=>`RELAY_URL=${_}`)),v&&(y=y.replace(/^#?\s*RELAY_PIN=.*$/m,()=>`RELAY_PIN=${v}`)),h.loading&&!h.data?(0,m.jsx)(r,{}):h.error?(0,m.jsxs)(o,{children:[`Could not load federation role: `,h.error]}):h.data?.role===`hub`?(0,m.jsxs)(`div`,{className:`page`,children:[(0,m.jsxs)(`div`,{className:`page-head`,children:[(0,m.jsx)(`h2`,{children:`Connect your server`}),(0,m.jsx)(`span`,{className:`dim`,children:`share your machine’s models with the group`})]}),(0,m.jsxs)(`section`,{className:`panel`,children:[(0,m.jsx)(`h3`,{children:`What this does`}),(0,m.jsxs)(`p`,{className:`dim`,children:[`Your relay joins this hub as a `,(0,m.jsx)(`b`,{children:`spoke`}),`: it keeps running on its own, and the models you opt in become visible (and usable) for the group through the hub. Your spoke dials the hub out over one encrypted channel — the hub never needs to reach into your network.`]})]}),(0,m.jsxs)(`section`,{className:`panel`,children:[(0,m.jsx)(`h3`,{children:`1. Create your server token`}),(0,m.jsxs)(`p`,{className:`dim`,children:[`On `,(0,m.jsx)(`b`,{children:`this`}),` dashboard, open `,(0,m.jsx)(e,{to:`/keys`,children:`My keys`}),` and create a credential of type `,(0,m.jsx)(`b`,{children:`Server token`}),`, named after your machine. The `,(0,m.jsx)(`code`,{className:`mono`,children:`fed-…`}),` token is shown once — copy it now.`]})]}),(0,m.jsxs)(`section`,{className:`panel`,children:[(0,m.jsx)(`h3`,{children:`2. Point your relay at this hub`}),(0,m.jsxs)(`p`,{className:`dim`,children:[`On `,(0,m.jsx)(`b`,{children:`your own`}),` relay’s dashboard, open`,` `,(0,m.jsx)(`code`,{className:`mono`,children:`Admin → Federation`}),`, set the role to`,` `,(0,m.jsx)(`b`,{children:`spoke`}),`, and fill in:`]}),(0,m.jsxs)(`div`,{className:`form-stack`,children:[g.loading&&!g.data?(0,m.jsx)(r,{label:`Loading hub URL…`}):g.error?(0,m.jsxs)(o,{children:[`Could not load this relay’s URL: `,g.error]}):(0,m.jsx)(a,{label:`Hub URL`,value:_,hint:`Not configured by the hub admin (PUBLIC_RELAY_URL) — ask the admin for the hub’s base URL.`}),_&&!_.startsWith(`https://`)&&(0,m.jsxs)(o,{children:[`This hub advertises a plain `,(0,m.jsx)(`code`,{className:`mono`,children:`http://`}),` URL. Federation requires TLS — a spoke will not connect to it (and the token would cross the wire unencrypted). The hub admin must set `,(0,m.jsx)(`code`,{className:`mono`,children:`PUBLIC_RELAY_URL`}),` `,`to the `,(0,m.jsx)(`code`,{className:`mono`,children:`https://`}),` address.`]}),g.data?.tls_fingerprint?(0,m.jsx)(a,{label:`Hub pin (this hub uses a self-signed cert — paste as hub_pin)`,value:g.data.tls_fingerprint,hint:`No certificate configured.`}):null]}),(0,m.jsxs)(`p`,{className:`dim`,children:[`and paste your `,(0,m.jsx)(`code`,{className:`mono`,children:`fed-…`}),` token`,g.data?.tls_fingerprint?` and the hub pin above`:``,`. Save — the channel comes up within seconds; the page shows its live status.`]})]}),(0,m.jsxs)(`section`,{className:`panel`,children:[(0,m.jsx)(`h3`,{children:`3. Choose what to share`}),(0,m.jsxs)(`p`,{className:`dim`,children:[`Nothing is shared until you opt in: on your relay’s`,` `,(0,m.jsx)(`code`,{className:`mono`,children:`Admin → Models`}),` page set each model’s`,` `,(0,m.jsx)(`b`,{children:`Share`}),` to `,(0,m.jsx)(`code`,{className:`mono`,children:`all`}),`. Paid or private models simply stay `,(0,m.jsx)(`code`,{className:`mono`,children:`local`}),` and never appear on the hub. (The `,(0,m.jsx)(`code`,{className:`mono`,children:`allowlist`}),` and`,` `,(0,m.jsx)(`code`,{className:`mono`,children:`owner only`}),` choices share with selected relays only — on a spoke they are effectively local: only`,` `,(0,m.jsx)(`code`,{className:`mono`,children:`all`}),` is pushed to the hub.)`]})]}),(0,m.jsxs)(`section`,{className:`panel`,children:[(0,m.jsx)(`h3`,{children:`No relay on that machine yet? Option A — full relay server`}),(0,m.jsxs)(`p`,{className:`dim`,children:[`Steps 1–3 assume the machine already runs its own relay. If it does not and you want the full server — a dashboard, several models, your own users and keys — start it with these two files. Fill in`,` `,(0,m.jsx)(`code`,{className:`mono`,children:`.env`}),`, run`,` `,(0,m.jsx)(`code`,{className:`mono`,children:`docker compose up -d`}),`, open the dashboard on port 8081, then come back to steps 2–3 above to point it at this hub.`]}),(0,m.jsx)(i,{title:`docker-compose.yml`,text:f}),(0,m.jsx)(i,{title:`.env`,text:p})]}),(0,m.jsxs)(`section`,{className:`panel`,children:[(0,m.jsx)(`h3`,{children:`Option B — bare engine box (remote backend, no dashboard)`}),(0,m.jsxs)(`p`,{className:`dim`,children:[`If that machine runs just one engine and you only want to expose it to`,` `,(0,m.jsx)(`b`,{children:`this`}),` relay: have an admin create a`,` `,(0,m.jsx)(`b`,{children:`remote backend`}),` on the `,(0,m.jsx)(e,{to:`/admin/backends`,children:`Backends`}),` `,`page — the `,(0,m.jsx)(`code`,{className:`mono`,children:`rb-…`}),` connect token is shown once. Put these two files next to each other, fill in the engine and that token, then `,(0,m.jsx)(`code`,{className:`mono`,children:`docker compose up -d`}),`. The box dials in over one outbound channel (no inbound ports), shows up as a backend here, and its models arrive via `,(0,m.jsx)(`b`,{children:`Sync models`}),`.`]}),(0,m.jsxs)(`p`,{className:`dim`,children:[`The connector is the same `,(0,m.jsx)(`code`,{className:`mono`,children:`llm-relay`}),` `,`binary in connector mode (`,(0,m.jsx)(`code`,{className:`mono`,children:`HEADLESS=true`}),`): it owns no state and serves no dashboard — everything it exposes belongs to its relay. By default it binds no ports at all; to let this box also act as its LAN’s gateway to the relay, uncomment`,` `,(0,m.jsx)(`code`,{className:`mono`,children:`PROXY_LISTEN=8080`}),` in the`,` `,(0,m.jsx)(`code`,{className:`mono`,children:`.env`}),` below — the connector then serves a local `,(0,m.jsx)(`code`,{className:`mono`,children:`/v1`}),` listener and forwards clients over the channel (the relay authenticates each client’s`,` `,(0,m.jsx)(`code`,{className:`mono`,children:`sk-`}),` key itself — no keys live on the box). It is `,(0,m.jsx)(`b`,{children:`not`}),` a relay itself and cannot join the federation as a spoke; for that, use option A.`]}),(0,m.jsx)(i,{title:`docker-compose.yml`,text:u}),(0,m.jsx)(i,{title:`.env`,text:y}),g.data&&!_&&(0,m.jsxs)(`p`,{className:`dim`,children:[`The hub admin has not set `,(0,m.jsx)(`code`,{className:`mono`,children:`PUBLIC_RELAY_URL`}),`, so `,(0,m.jsx)(`code`,{className:`mono`,children:`RELAY_URL`}),` above is still the example host — replace it with this relay’s URL before starting.`]})]}),(0,m.jsxs)(`section`,{className:`panel`,children:[(0,m.jsx)(`h3`,{children:`Good to know`}),(0,m.jsx)(`p`,{className:`dim`,children:`Usage through your models is metered to the hub user who asked, and credited to your account as served capacity — the hub’s Federation page keeps the fairness ledger. If your spoke goes offline, its models vanish from the hub until it reconnects; the token can be rotated (or revoked) at any time from My keys.`})]})]}):(0,m.jsxs)(`div`,{className:`page`,children:[(0,m.jsx)(`div`,{className:`page-head`,children:(0,m.jsx)(`h2`,{children:`Connect your server`})}),(0,m.jsxs)(o,{kind:`info`,children:[`This relay is not a federation hub right now, so there is nothing to connect to.`,` `,t?.role===`admin`?(0,m.jsxs)(m.Fragment,{children:[`An admin can enable the hub role on the`,` `,(0,m.jsx)(e,{to:`/admin/federation`,children:`Federation`}),` page.`]}):`An admin can enable the hub role in the admin Federation settings.`]})]})}export{h as default};