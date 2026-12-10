# Fairness ledger and the red limit

## The ledger

**Users see models, admins see the cluster**: a federated model behaves like
any other row (its health *is* the channel; groups may pool several peers'
copies), while the admin **Federation** page — role switch, the **Servers**
peer registry and the fairness ledger in one place — lists every peer with its
online state, version, shared models and the served-vs-consumed ledger, per
user and per server. Usage through a federated model is metered to the
consuming user and credited to the serving account: fairness bookkeeping,
not billing. The ledger tables carry the token usage itself — requests, new
input tokens, output tokens and cost per user and per server. Each user is
**one compact row** — Total (cost · requests), Net (cost, **signed**: `+` when
giving, `-` when taking, and coloured green/red as reinforcement — the sign
rides the digits, so it survives a greyscale screen or a colour-blind reader
(#182)), Served and Consumed (cost · requests), Own and Local (tokens
· cost, dashes when not attributable) — and clicking a row opens an
**explained side drawer** with the full labeled breakdown: requests, new-input,
output and cost for each of Total, Served, Consumed, Own, Local and Net, every
figure under its own label — and every figure in the drawer's Net section is
signed: its cost is the same signed figure the table's Net column shows (both
read one formatter), and its requests, new-input and output counts carry the
same `+`/`-`, because all four are served minus consumed and all four are
coloured by sign (#182). The table stays narrow and the drawer carries the
detail.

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
on the ledger alone.

**Total is the money; Net is a score.** Net is a fairness balance — what an
account's hardware served minus what it consumed, over cross-account traffic
only — so it is normal for it to be nothing like what the account spent. **Total
counts every row that carries that account's id**, and nothing else. So your own
usage and your usage on the relay's own free capacity are in it and in no
fairness column — and so are the served credits this box books in the account's
own name, the mirror row a hub writes for traffic your own spoke hardware
served. What is *not* in it is the served credit the ledger **derives** from
another account's row: the backend owner credited from a row somebody else
spent. That credit moves Served and Net, and it is not money this account spent.
Because the rule is simply "rows carrying this id", Total is always the same
figure the **Usage** page reports for that account (it is literally the Usage
aggregation, not a second calculation), so you never have to open a second page
to check what a Net of -1.97 actually cost. Two honest caveats, both shared with the
Usage page rather than invented here: the two pages' *windows* are anchored
differently **on purpose** — the fairness window is a rolling UTC instant, the
Usage default is local calendar days — so for the same nominal "30 days" the two
figures can differ by roughly two days of traffic. Every panel now prints the
exact interval it is bounding and its anchor (the fairness panel ends in
`(UTC)`, the Usage page says `your local days (UTC+2)`), so you can always tell
which interval a number came from; compare the pages over a UTC month or week
preset, where both use the same interval. The ledger stays UTC-anchored because
it is reconciled across boxes and read for audit — it must not change depending
on who is looking (#154). A failed refresh is named where it shows: the admin
ledger polls every 10 s while its tab is in the foreground (#188), and when a
poll fails the panel keeps the last good
payload on screen and puts a **Refresh failed** note above the figures saying
they come from the last successful load — a frozen ledger never gets to read as
live (#181). And one request
that leaves one of your spokes and lands on another spoke of **the same owner**
writes two rows both credited to you (your consumption plus the host credit the
hub mirrors), so Total reads double for that request. It is the same pair the
Usage page bills, so it is a wording caveat about what "spend" counts, not a
wrong sum.

**Deleting a model no longer skews anyone's Net (#173).** Every usage row
remembers whose capacity served it, so deleting a model (or a whole backend)
later does not erase the credit its owner earned: the account that spent on it
keeps its debt and the account that hosted it keeps its credit, and the ledger
keeps balancing. Before this, a deleted model's past traffic was still charged
to whoever spent it while crediting nobody, so that spender's Net went negative
for capacity that had simply been deleted. Two honest limits: history written
before this release is remembered only where the model row still exists (an
already-orphaned row cannot be attributed after the fact — an admin can re-point
it at a stub backend if the money matters), and a row whose serving backend had
**no owner** still credits nobody, because there is nobody to credit.

**Traffic on your own spoke is no longer shown as a debt (#174).** If you host a
spoke and also use it through this server, that traffic used to appear twice in
the table: once as your **Consumed** (you spent it) and once as your **Served**
(your spoke hosted it). Your Net already cancelled the pair, but the row read
like a debt you were paying yourself, and it could not be explained by **Own** —
Own is this box's own engines, and a spoke is by definition not this box. Now
both sides are left out, exactly as your own local usage is: **Own** and
**Total** still show that traffic, your Net is unchanged, and every request is
still on the Usage page. What the table is left saying is the interesting part —
who gave capacity to whom across accounts.

**Own survives deleting a backend (#175).** When a backend or model is retired
and its row deleted, the traffic it served used to vanish from **Own** — the
column asked the deleted row who owned the hardware and got no answer. It now
remembers: each usage row already records the owner it served, and **Own**
reads that record when the backend row is gone, exactly as the fairness ledger
has since #173. **Local** cannot do this, because server-owned capacity has no
owner to record — it keeps showing only what still resolves.

If the panel says **Total is unavailable for this window**, the account list was
too large for one pass — the fairness columns are still exact and the amounts are
on the **Usage** page. A **0** in that column is a different statement: nothing in
the window carries that account's id, so it spent nothing of its own (the usual
case is a host whose only ledger presence is a served credit the ledger derives
from another account's row). Only those two states and a row that is not an
account at all — this box's own federation identity, a hub connection or a
peering partner org — are ever without a figure, and the drawer says which one you
are looking at.

The panel can also find accounts that spent money the ledger cannot attribute to
anyone and that Own/Local do not cover either (federation-stamped rows the fold
exempts, or rows whose model row has since been deleted **and that carry no
write-time owner stamp** — #155; a row that was stamped when it was written is still
attributed, and `docs/workflows/fairness.md` keeps the detail). It then says
"nothing to attribute between accounts" and lists their totals below, rather than
claiming the window had no usage.

An account with nothing attributable in the window has no
row there by design, so the page names those accounts ("nothing to attribute —
their usage is on the Usage page") instead of leaving a blank that reads as
missing data. The window is a
rolling last-N-days range, a UTC calendar month, a UTC ISO week or the whole
retained ledger (this/last month and week, plus all-time, presets on the
page).

## Crediting the hub's own hardware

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

## The spoke's view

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
When the hub connection or peering link a row was stamped with is **gone** (or
its name was cleared), the row keeps naming the bucket it folded into by its id:
**Federation - hub 7**, **Peer: link 3**. That id-shaped fallback is the same
one the Usage pages use, so the two pages cannot name one row differently
(#150).
One deliberate difference: this table is keyed by **id**, so two identities that
share a label stay two rows here, while the All usage breakdown folds same-label
ids into one display row. The ledger is double-entry and feeds the red-limit
check per account, so merging two identities there would merge two debts; the
usage list is a display rollup and folding is what makes it readable. Same
names, different grain, on purpose (#150).
Summed over the table, served equals consumed: the ledger
balances exactly when every serving backend has a fairness owner — server-owned
backends keep the balance by being free on both sides inside their own family.

**The `Served to hub users` list is capped (#185)**: the panel beside that table
lists which hub accounts this box served, grouped by the name the hub stamped on
each row. That name arrives from the hub, so nothing on this box bounds how many
different ones can appear, and the list is bounded to one pass's worth of
identities — the same bound the Usage page's grouped totals use. When it bites,
the panel says **this list is incomplete** rather than letting a short table read
as "everyone we served": every row it does show is exact (the cap drops whole
identities, never part of one) and the fairness ledger above is unaffected.
Reaching it takes a hub with **just over ten thousand** distinct accounts sending
you traffic, so most spokes never see the note.

The cap keeps the first identities **by name**, which is what makes the same list
come back on every refresh — and it has a blind spot worth naming: the identities
it drops are always the alphabetically last ones, so while the note is up a hub's
`zoe…` accounts stay invisible here even if they are the heaviest things it ever
served you. Their traffic is still in the ledger above in full; only this
per-identity list is cut, and only from the end of the alphabet.

**Your own traffic through the hub is not fairness (#151)**: if you host models
on a spoke and reach them by connecting to the hub (the hub is the address you
can reach while travelling), the hub already charges your account for that
traffic. The spoke used to book it a second time — you as a net contributor for
serving it, the **Federation - <hub>** row as a net consumer for taking it —
for what was really you serving yourself. Now the hub tells the spoke which of
its own accounts your server token belongs to, and any traffic it stamped as
coming from that account is left out of the spoke's ledger on both sides, so
the spoke's fairness figures match the hub's stats for the same traffic and
your Net is untouched by it. One limitation to know: the two boxes can only
compare **usernames** (account ids never leave the box that issued them), so if
your hub account and your spoke account are named differently, the spoke cannot
recognise the traffic and it counts as before — make the names match, or accept
the extra bookkeeping. Nothing changes if your hub has not been updated: the
spoke simply keeps counting that traffic as it always did.

## My fairness

**Everyone sees their own fairness**: every user gets a **My fairness** page —
their own ledger row (what their hosted models and owned backends served to
other accounts vs what they spent on hardware owned by others, local and
federated alike) plus their own display-only **Own** figure (what they ran on
hardware they own) and **Local** figure (what they ran on the relay's own
server-owned capacity). Their **Total** — the same spend the Usage page shows
for them — sits beside Net for the same reason it does on the admin table: the
fairness score is not the money. The other users' rows and the Federation
account are admin-only views.

## The red limit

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

## Fed performance

**How much more could we handle?**: the **Fed performance** drawer on the admin
**Federation** page (its own page until #88; `/admin/fedperf` redirects there) reads the same
history back as routing headroom (ticket #45): per-peer concurrency against the
16-per-channel cap (headline per peer: "peak used X% of the routing ceiling (N×
headroom)"), per-peer request rate against the tier-3b sustained ceiling (50/s default
= 3000/min), latency min/avg/p95/max with fed-served overlaid on local, and an estimated
tunnel bandwidth series (tokens × 4 B + 33 % base64 overhead). Nothing new is recorded —
each request's busy window `[ts − latency, ts]` is reconstructed from existing usage
rows, so the view works retroactively. The drawer prints the caveat: for **streamed**
requests latency is the full stream wall time including queue wait, so the fed-vs-local
gap is effectively the WAN+tunnel cost. Hub-side only (a spoke's rows carry no per-peer
attribution); engine occupancy stays on the **Dashboard**.

The latency figures are exact, not sampled: **p95 is the nearest-rank
percentile** — the value at index `ceil(0.95·n)` of that bucket's sorted
latencies — computed over every request that completed in the bucket. That
exactness has a price the drawer pays out loud: the local overlay reads every
non-fed row the window covers, so a window wider than the endpoint's ceiling
answers **400 “fed perf window too large — narrow the time range”**, and the
drawer says so in its failed-refresh banner over the figures from the last
window that did load. It is a refusal with a next step, never a silently
shortened chart (#192). Narrowing the range — or picking a month instead of
**all time** — is the operator's lever; the ceiling itself is a build-time
constant, not a page setting.

The charts and cards name the window they cover with the interval the server actually
bounded — `6 Nov 2026, 14:23 → now (UTC)` for a rolling window, `1–30 Nov 2026 (UTC)`
for a month — the same statement the fairness panel and the Usage page make, so the
drawer can no longer be compared against them on a vague "last 7 days" (#164,
finishing #154).

The two live-telemetry series — link latency (the tunnel's pong round-trip, sampled every
20 s) and the container's own CPU/RAM headroom — come from in-memory rings, so after a
restart their history starts from zero: sparse series render as visible points until
enough samples accumulate to draw a line, and while a tunnel is live but no pong has
landed yet the link-latency chart says "history begins after the last restart" instead
of showing an empty plot (#61). The CPU/RAM headroom stays on screen through a transient
sampler blip: availability follows the samples actually present (and a usable time axis),
so the sampler's reason shows as a warning beside the charts instead of hiding days of
valid history (#69) — and the warning lifts itself: the next healthy sample
clears the failure channel, so a recovered cgroup is never left classified as
broken (#306). The sampler's failure channel stays failure-only (#306): the
metric-definition fallback is reported beside the charts as its own informational
**metric note**, never as a failure — when `memory.stat` cannot be read, the RAM
headroom degrades to raw `memory.current` (page cache included) and the note says so,
instead of one series silently mixing two definitions (#261); a degraded-but-charting
relay is never classified as a broken cgroup and never gets the remediation lecture.

The internals of the fairness ledger and the red limit live in
`docs/workflows/fairness.md`.
