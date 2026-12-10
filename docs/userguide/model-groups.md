# Model groups and provider pools

A **model group** is one public name (e.g. `qwen3-coder`) backed by several
model rows on different machines: users request the group name, the relay
picks a member per request. Admins manage groups on the **Models** page
(**Groups** panel): create a group, add members with weights, enable it.
Groups are born **disabled**, and a memberless group cannot be enabled. A
blank member weight seeds from that machine's last benchmark speed (a whole
tokens/second since **#161**), so faster machines take proportionally more
sessions. A weight is only a *relative* share, so the relay refuses one above
**1e12** (#163): nothing a real machine produces comes near it, and a number that
large is a misplaced decimal or a script gone wrong. The mirror image is refused
too (#238): a positive weight *smaller* than any normal number (below roughly
2.2e-308 — a floating-point *subnormal*) would win effectively no sessions at
all, an enabled member no request ever reaches, so it is refused as the same
kind of typo; a deliberately tiny-but-real weight still stores, and 0 or a
negative weight still means "seed from the benchmark". The ceiling is deliberately
far below the point where a value becomes *unsavable* — at or above 1e21 the
member editor cannot round-trip it at all, and because saving a group replaces
its whole member list, one such row would make every edit fail. If a row ever
reports its weight **out of range**, clear that field: it re-seeds from the
benchmark. On a **borrowed** (federated) row the benchmark belongs to the
provider, so clearing re-fails — type an explicit weight instead (#166). The
same bounds guard the federation wire: a peer-supplied weight outside them —
above 1e12 or subnormal — is dropped at materialization rather than stored
(#166, #238).

**Routing** is a weighted rendezvous hash of the session id: one conversation
is pinned to one member so each engine's prompt cache stays warm. Send a
stable `X-Session-Id` header to keep that affinity; different sessions spread
across members roughly proportional to their weights. Only *hard exclusions*
reroute — a disabled, draining, or unhealthy member is skipped. "Unhealthy"
follows the shape of the failure: an engine that **refused** the probe (or
answered with a server error) is out at once, excluded on the first probe,
while an engine whose `/health` merely **timed out** — the saturated-engine
shape, busy but alive — keeps its last known good online verdict (while that
reading is still recent) through the first two consecutive timeouts and is
dropped only on the third (#312), so one slow probe under load no longer
pulls a serving engine out of rotation for a full minute. A **saturated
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
model with *other relays* is a separate switch — **Share**, see
[federation.md](federation.md).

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

A group that **arrived from another relay** — a hub's copy of one of your
spokes' groups, or a partner's shared pool — is read-only where it landed:
its name, members, exposure and hub price belong to the relay that shares
it, so saving an edit is refused (`cannot edit a federated group - managed
by the peer`) rather than silently overwritten by the next sync. Change it
at its source, or manage the sharing peer and its backends on the
Federation page.

On a **spoke**, an enabled group is also shared to the hub as one entry under
the group name (the hub never learns a group stands behind it). Its published
prices are uniform across the shared members by default; to publish a pool
whose members carry **different prices**, pick a **hub price** — one member's
prices label the whole pool on the hub (group drawer → **Hub price**). The
same drawer carries the group's **publish state** (*published*, or *held*
with the fix line), and the group table badges a held group; traffic the hub
tunnels back is billed on the spoke at that same published price, so what the
hub charged and what the spoke served stay equal. The concurrency a group
publishes is the pool's capacity **right now** — the sum of the limits stated
by its *online* members (#216), so a healthy pool is no longer masked by its
weakest sibling — while each member's own limit is still enforced on the
spoke; the other published numbers (context, speed) stay conservative minima
over the shared members. See
[federation.md](federation.md).

The agent endpoints (`GET /v1/utilization`, MCP `check_utilization`) mirror
this split: non-admin keys get the advertised catalog — group rows (negative
`id`) plus public standalones; admin keys get the physical per-machine rows
(`docs/api-contract.md`).
