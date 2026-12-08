# Federation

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

## Roles and connections

**Roles** are set on the admin **Federation** page: `standalone` (default, no
federation), `hub`, `spoke`. A spoke saves the role on its own — a **standby
spoke** with no hub connections yet is a legal, honest state (the page says
"this spoke has no hub connections yet — add one below", the dialer simply has
nothing to dial, and the top bar shows the plain `spoke` chip); connections
are added afterwards in their own card, which saves independently in any
order. Every user mints their own `fed-…` server token on
**My keys** and follows the **Connect server** guide (shown while the instance
is a hub). That page also lists the tokens you have minted, each with the spoke's
**Last seen** moment: the cell reads as a relative time and its tooltip carries
the exact instant. The page re-reads both tables every 10 s (#188), so a stale
"3 h ago" follows the spoke instead of sitting there unchanged for the rest of
the session — and a tab you left in the background does not poll at all until
you come back to it. A spoke can also attach to
**several hubs at once**: the Federation page lists every hub connection with
its own live status, and connections are added, edited, disabled or deleted
there (the legacy single-hub form keeps working — it edits the primary
connection). A connection's token is one you **paste in** from the hub's **My
keys** page: it is stored on save and never shown again — the row carries a
**set** badge to confirm it, and later reads only say a token is set.
A hub admin names the federation there (**Federation name**, **required for
role=hub**, ≤64 characters): it is the identity spokes and peers see, so a hub
save without one is refused with a 400 (switching the role select to hub
pre-fills an editable suggestion — and a hub that predates the rule and loads
without a name gets the same suggestion the moment the page opens). While set, every
logged-in user sees a 🌐 name chip beside the role chip in the top bar, so
everyone knows which federation they are on; leaving hub mode clears it.

A spoke also learns **which hub account its own token is** (#151): the hub
answers the connect handshake with the username its side maps that `fed-…`
token to, and the spoke keeps it per connection. Nothing on the page shows it —
it exists so the spoke can tell your own traffic (your hub account consuming the
models you host at home) apart from a stranger's and keep it out of its fairness
figures; see [fairness.md](fairness.md) → *Your own traffic through the hub is
not fairness*. It is compared by name only, so a hub account named differently
from your spoke account is not recognised, and a hub that predates this never
reports one — both cases behave exactly as before.

## One model, one name

A federated model is addressed by the same string on
every box: `<hub>/<owner>/<model>` — the hub's federation name (falling back
to its address when unnamed), the name of the user who shares it, and the
model name (`<hub>/<model>` when the model has no owner). On a spoke every
borrowed model — and every borrowed group (`acme/pool`) — carries that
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
push. Aliases are never advertised on `/v1/models`, only resolved. The alias
is a **convenience, not a claim** (**#208**/**#209**): two models a peer shares
under one plain name (two of its own backends carrying the same name) both
materialize, and the one that cannot hold the alias simply carries none — it
keeps its canonical name, requests still forward to the provider's plain name,
and the plain name keeps one stable winner at resolution instead of one of the
two models going missing.

## Sharing

**Share** is a per-model switch on the admin **Models** page and is
about *who can use the model in the federation* — a different question from
**Visibility** (who can see it on *this* relay): `local` (stored `off`) shares
nothing, `all` shares it with the hub and every peer, `allowlist` shares it with
the relays owned by the selected **users** (a spoke may use the model when its
owner is listed), and `owner only` shares it with the backend owner's relays
only (see the backend Owner field). On a spoke, `allowlist` and `owner only` are
effectively local — only `all` is pushed. Borrowed (materialized) rows are the
exception on a hub — see **Your say on borrowed rows** below; on a spoke the
Share switch on a borrowed row is not editable at all (a spoke never
re-advertises a borrowed row and never serves it onward, so whatever that row
stores there is inert). Nothing leaves the box until you opt a model in.
Quickstart: hub → *My keys → Server token* → spoke → *Admin → Federation →
spoke + hub URL + token* → spoke *Models* → set the models to share to `all`.

## Your say on borrowed rows (hub, #116)

A hub normally re-shares what its spokes share *as-is* — while the provider
keeps sharing a model, the hub re-advertises it to its other spokes and serves
their requests. **You decide whether that is what you want.** On a hub, every
borrowed row (the rows that came from a spoke) opens three controls in its
drawer — and the same Enabled switch and share tag sit in the table row:

- **Enabled** — off takes the model off your hub completely: local users can't
  use it, and the hub neither advertises it to the other spokes nor forwards
  requests for it. The provider's re-pushes will **not** turn it back on.
- **Share** — `all` (the default, *inherit*): re-share to every other spoke
  while the provider shares it. `local` (stored `off`): this hub keeps it to
  itself — local use is unaffected, that is Visibility. `allowlist`: only the
  spokes you tick. The allowlist names **your spokes**, not users — usernames
  never cross between relays.
- **Visibility** — public/internal, like any local row (hide a borrowed row
  from the catalog while you expose it through a group name).

Everything else on the row (name, prices, limits, the declared modalities)
stays owned by the provider. The one field outside these three that is still
yours is the **alias** — a local nickname of yours that never travels to the
peer (**#52**, see *One model, one name* above).

**Worked recipe** — spoke *dev-box* shares `llama-70b`; its provider asks you
to keep it to their own testing while it is beta. On the hub's **Models** page
open `llama-70b` → set **Share** to `allowlist` → tick only **dev-box** in the
**Peer allowlist** that appears. From the next push on, no other spoke sees the
model and requests for it from other spokes are refused with *"model is not
shared with this peer"* — while dev-box keeps using it and your own users are
untouched. Switch Share back to `all` when beta ends.

The three switches are durable: a provider re-push updates the model's data
but never re-enables a row you disabled or undoes your share choice. Disabling
a borrowed row is per model; to stop everything a spoke shares, disable or
remove the peer on the **Federation** page.

## Who shares what with whom

The admin **Federation** page shows **both directions** of every channel
(**#107**). On a hub, the **Servers** table's **Shared** column reads
`2 → / 1 ←` — models this hub shares **to** the peer and models the peer
shares **back** — and expanding a row lists the names in two labeled groups:
**Shared to them** (this hub's own catalog as that peer may see it, per each
model's Share switch) and **Shared by them** (the rows the spoke pushed and
this hub materialized — hovering a chip names what the provider calls the
model at home). An offline peer keeps its last-known inbound list: the
materialized rows survive the disconnect so model ids and this view stay
stable until the next catalog frame. When the hub also **relays** other
spokes' catalogs to that peer, a third group **Relayed to them** appears
(only when there is something to show): the union of every *other* peer's
shared rows — the models that peer can call here even though this hub does
not host them — and hovering a chip names the **source spoke** the row
materializes from. The live relay set is the hub's in-memory cache; the
materialized rows shown are the client-visible proxy (they persist while
the provider shares). The **Shared** counts stay the share-list →/←
figures — relayed rows are deliberately not folded into them. On a spoke,
expanding a hub connection
shows **Shared by this hub** (its own catalog) and, when the hub forwards
other spokes' or peering partners' catalogs on that channel, a **Relayed
through this hub** group; what the spoke shares **out** is spoke-global —
every connection receives the same publish set — so it lives in the
**Shared models** card and the per-channel Publish badge, not per row.

## Provider prices need your approval

(**#59**, reworked by **#124**) A borrowed row mirrors its
provider's catalog — but **no provider price serves or is shared on your relay
before you accept it**, the first materialization included. A provider cannot
silently price a model your users see (the gouging shape: undercut to attract
users, then flip the price 100×), and it cannot even introduce itself that way.

A materialized row is **born gated**: it does not serve (clients see the normal
disabled/404 path), is not listed, is not group-eligible, and is not
re-advertised to your other spokes or peering partners until accepted. The
same gate catches a later **price change**: the new prices park pending, the
row stops serving, and the proposal waits for you. This applies on a hub and on
a spoke alike — whichever box borrows the row decides whether to carry it.

**Accept is your only decision** (#124): the **Models** page shows gated rows
with a **price review** badge, and the model's drawer shows the price table
with **Accept** — applies the prices, restores serving, and can also post a
user-facing announcement notice whose default text is prefilled editable (a
birth accept announces the arrival; a change accept names every old→new pair).
There is no reject: **leaving a row gated IS the no** — the row simply never
starts serving, and you can remove the peer that shares it if you want it gone.
While gated, a provider re-push with **different** prices just refreshes the
proposal (still gated). A re-push **equal** to the stored prices clears a
CHANGE gate by itself — the provider walked back to the price you were
committed to, so serving resumes with no admin round-trip. A **birth** gate
is never cleared this way: the provider re-sending its unchanged catalog is a
routine reconnect, not your acceptance — only **Accept** unlocks a
newly-arrived row.

**Your acceptance survives a restart** (#128): a relay restart clears every
materialized row and the reconnecting provider re-pushes its catalog as a
fresh arrival — without this, every accepted model would fall back to
"awaiting price acceptance" on every restart. Acceptance is recorded
durably per model, so a row re-materialized at the **same accepted prices**
resumes serving on its own (audited `model.price_autoaccepted`) — no
re-acceptance round-trip after a hub or spoke restart. A re-push at a
**changed** price still gates: that is a price you never agreed to — but
every price you *have* agreed to stays remembered, so a provider that
walks back to an older accepted price resumes serving across a restart
without a new round-trip. Your acceptance is also **forgotten when you
remove the provider**: deleting the peer, hub connection or peering link
clears its recorded acceptances, so if that model name is later shared by
a different provider it arrives as a fresh arrival awaiting your decision
again — an approval given to one provider is never inherited by another.

The count of rows awaiting acceptance shows as a **warning banner on every
admin page** (linking to the Models page), so the work can't hide on a page
you never open. Rows that existed before your relay was upgraded to #124 keep
serving untouched — the gate is for arrivals from then on.

## Groups on a spoke

**Groups on a spoke** work exactly like on a hub — same **Groups** panel, same
routing — and an enabled group is shared with the hubs as **one** entry under
the group name: the hub materializes a plain model row and never learns the
members or that a pool stands behind the name. The shared entry carries
conservative numbers (the smallest member's context) and the **union** of the
shared members' declared modalities — a pool with one image-capable member
publishes image input, because that is what this spoke's own gate already
admits (#147). That union is folded over the members whose engine is
**reachable** (#172): an image capability that only a down member has is not
published, and it comes back on its own when that engine answers again — no
operator edit needed. Health moves the modalities and nothing else: the
prices, context and limits describe what the pool *is*, so a member that is
merely offline keeps its say in them. Its four prices are published **uniform across the shared
members** — or, when the group picked a
**hub price** (the member whose prices label the whole pool), from that member
even when the others disagree: the picker lives in the group's drawer on the
**Models** page, and the drawer's first row carries the group's **publish
state** — *published*, or *held* with the fix line — the same verdict the
group rows are badged with and the **Federation** page's problem list carries.
Holds: two shared models sharing one name (*create a model group to share them
as one*), a group whose members carry different prices without a hub price
(*align them or pick one member as the hub price*), and a group with no member
set to **Share=all** (*share a member to publish the group*) — fix the line
and the next push publishes it automatically. A hub request for the group name
tunnels the name home, where the group picks one local member per session (the
`X-Session-Id` affinity survives the hop); the spoke bills that traffic on its
served ledger at the **published** price, so what the hub charged and what the
spoke served stay equal.

## Security

**Security**: server tokens (`fed-…`) authenticate only the federation
channel, never `/v1/*` (and API keys never the channel); they are hashed,
shown once, rotatable, and disabling a peer drops its live channel at once.
Rotating a token asks you to confirm first, because the old value dies at that
moment: the spoke's channel drops and it cannot reconnect until its owner is
given the new token.
Spoke-local usernames never leave the spoke — the hub stamps its own identity
onto forwarded traffic and is the attribution authority for the ledger. The
channel is **TLS-only**: a spoke's hub URL must be `https://`, and against a
self-signed hub it pins the hub's certificate fingerprint (the **Hub pin**
field, from the hub's Settings → TLS page) so an on-path attacker cannot
steal the token. See [tls.md](tls.md).

Hub↔hub **peering** (org links, share lists, depth cap) opens from the
**Peering** button in the Federation page head — a drawer, like Fed
performance (it was an inline section until #90, and its own admin page until
#88; `/admin/peering` redirects to Federation) — and is documented in
`docs/workflows/peering.md`; tunnels and TLS pinning in
`docs/workflows/tunnels.md`. The button shows only while the instance is a
hub (peering requires a named hub). The **Fed performance** button in the page
head opens the routing-headroom drawer (the old `/admin/fedperf` page, see
[fairness.md](fairness.md)).
