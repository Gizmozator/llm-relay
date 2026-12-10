# Dashboard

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
session (e.g. an agent's subagents) each get their own row with its own timer
(the list is ordered by start time, same-start ties broken by stream id
(#240), so rows never reshuffle between polls), while finished requests stay
listed for a minute, **folded one dimmed row per
session** as "done 4s ago ×N" — and a per-user **Last used** list, both as
relative times
("1 min ago") refreshed with the same 5 s poll. The **Backends** page shows the
same live health verdict as its Status badge (re-probed at most once a minute,
the page re-polls every 10 s); the **Last probe** column keeps the result of
the last manual Probe.

Every page that polls follows the same three rules (#188): a tab in the
**background does not poll at all** — the requests stop while you are looking at
something else and one fires the moment you switch back, rather than waiting out
the rest of the interval — and a page never has two refreshes of the same list
in flight at once, however slow the relay is answering. So a laptop left open
with the dashboard in a background tab costs the box nothing, and the numbers
you see when you come back are the fresh ones.

On the **utilization graph** a model group and its members are no longer drawn
as two peer lines for the same traffic: each member folds into an indented
sub-row (`└─ member`) directly beneath its group's line (#158). The group's
line stays the group's own figure — the **MAX** per-member load, never a total —
and every member's line stays an individual reading; the graph never sums the
members into the group, because that would double-count the same busy time. The
fold works on both views: an admin sees the physical member rows nested under
the group, and on the personal route — where a group is one synthetic pool row
and only an `expose_members` provider pool keeps its members public — a public
member nests under the pool it belongs to. A member whose group emitted no line
in the window (no completed work under the group's name yet) simply renders on
its own rather than disappearing.

Both charts carry a **screen-reader summary** (#191): the canvas is announced
with the metric, the window its plotted points span and the highest point with
the label it happened at — and, for a single line, the total over that window
plus the last few points as a hidden list. A chart drawn from several series is
announced differently on purpose: it names how many lines there are and the one
highest point across all of them, with **no total**, because summing twelve
utilization curves would invent a figure the axis never shows. That rule follows
how the chart is drawn, not how many lines it happens to be holding at the
moment (#211): a series chart with exactly one line — *Utilization by model*
with one busy model, or the Fed-performance CPU and RAM panels — is announced as
that line (`llama-3.1-8b — 00:00 to 05:00. Peak 100% at 01:00.`), never as a
summed `Total 480%` of a percentage. The hidden list names itself (`Requests —
last 5 of 60 points`), because an unnamed one announces only "list, 5 items", and
a series with nothing plottable says *no data points* and lists nothing, instead
of reading five gap markers right after that sentence. The Chart.js tooltips only
appear under a pointer, so this is the only way a keyboard or screen-reader user
hears what the line says. The summary is computed from the same data the line is
drawn from, so it cannot disagree with the axis, and it is deliberately a
summary: the individual points are still not keyboard-reachable. Every table on
these pages names itself and marks its header cells as columns, so a row reads as
"Latency, 12 480 ms" rather than "12 480 ms"; a column of row buttons says what
it holds instead of announcing nothing, a sortable header's hover explanation
sits on the button a keyboard can actually focus, and a hidden caption repeats
what the subtitle beside it already promises (#211). On the Federation page's
**Per server** table, whose header spans two rows, each cell says whether it
labels one column or a group of four.

Every logged-in user also sees **🐛 Report a bug** on the left of the top bar:
it opens the project's issue tracker in a new tab — the address rides
`/api/version` → `issues_url` (the same single source as the drawer's *Report
wrong detection* in [models.md](models.md)), and no link renders when the
server serves no usable address (#133).

![llm-relay usage dashboard — per-key token metering and cost breakdown](../screenshots/dashboard.png)

## Usage and History

The **Usage** pages show per-user cost and token totals (the aggregate rollups),
respecting the usage retention window ([retention.md](retention.md)).

Under the filter bar the page states the interval its figures bound — e.g.
`Window: 7 Nov – 6 Dec 2026 · your local days (UTC+2)` — taken from the server's
own resolved bounds, not from the dates you typed. Those are **your local
calendar days**: the day buckets split at your midnight, not UTC's. The
**Fairness** page next door is bounded in UTC instead (a rolling `now − 30×24h`,
or the UTC calendar week/month you picked), because that ledger is reconciled
across boxes and must not read differently depending on who is looking — so the
same "last 30 days" label can cover different requests on the two pages, and
each one now says which interval it used (#154). To compare a figure across the
two pages **exactly**, set Usage's date range to the interval the fairness panel
prints and leave its offset at 0 — sharing a preset name is not enough, because
Usage anchors that month on your local midnight, so a UTC+2 viewer's November
starts two hours before the UTC one.

![llm-relay usage — per-user cost, tokens and cost-by-day](../screenshots/usage.png)

The **History** page (admins: **All history**) lists every individual
request — time (shown in your local clock), user, key, model, session, client
IP, latency, status, token counts and cost — filterable by date range, user
(admin), key, model and session, paged 100 at a time, with a **CSV export**
of the current filter (newest first, capped at 50 000 rows; the file and the
page both say so when it truncates). History reads the same `usage_log` as
the aggregate Usage pages, so it obeys the usage retention window: rows a
retention pass has purged are gone from History too.

Any sortable column header reorders the table (#189) — **Latency** for the
slowest request of the range, **Cost** for the dearest, **Time** to flip the
page oldest-first. History is paged by the server, so a sort orders the 100 rows
on screen and the page says exactly that beside the table; the CSV export keeps
the server's newest-first order whatever the table is showing. The same headers
work on the **Backends** page (name, URL, Enabled, model count) and on the
**Model catalog** and **Models** pages ([models.md](models.md)).

![llm-relay history — every request with tokens, latency and cost](../screenshots/history.png)

### Who a usage row is credited to

Every view that names the user of a usage row — the Usage page's **Breakdown by
user**, the **User** column of the request tables, and the `username` column of
the CSV export — uses one vocabulary, the same one the fairness ledger uses
([fairness.md](fairness.md)). A usage row's user is not always an account:

| the row's user | it reads | meaning |
|---|---|---|
| a local account | its username | ordinary traffic |
| a deleted account | `(deleted user)` | the account existed and is gone — and **only** then |
| this box serving the federation | `federation` | a spoke's own served rows: no local account is behind them |
| the remote side, unsplit | `Federation` | rows from before per-hub stamping, or a hub that reports no name |
| one federation | `Federation - <hub>` | traffic through that hub connection |
| a peering partner org | `Peer: <partner>` | hub↔hub peering — the org is the principal, its usernames never cross |

So a spoke's federation traffic no longer piles into a `(deleted user)` row
that reads as data corruption (#150): it was always federation traffic, and now
it says so — the same names the Federation and Fairness pages already use, so
the pages cannot disagree about who did it. `(deleted user)` is back to meaning
exactly one thing: an account that was deleted.

And an account can never *take* one of these names: signup, admin create and
both rename paths refuse them (#150), so a label always means what it says.
Where a view must tell an account from a federation identity it keys on the
row's `user_id` (which the request feeds carry beside the name), never on the
text — two deleted accounts share `(deleted user)`.

## Agent API

The **Agent API** page explains how to point an AI agent at the relay: hand
your agent the public guide link (`{relay}/v1/agent-guide`), or wire the MCP
endpoint (`{relay}/mcp`, one `check_utilization` tool) so it can check
whether a model is `free` / `busy` / `draining` / `offline` before taking
delegated work. The guide also shows how to use the relay as an
OpenAI-compatible endpoint (`{relay}/v1`: list models, chat/text completions)
once a model is free. Agents authenticate with the same `sk-` keys from **My keys**.

## Draining a backend

Each backend has a **Draining** switch for graceful shutdown: flip it on
before powering the engine's server off and the relay refuses *new* sessions
on that backend (`503` + `Retry-After`), while conversations that are
currently running (active within 15 min) finish their remaining turns.
Agent endpoints report it as `status: "draining"`.
