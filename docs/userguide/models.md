# Model catalog: benchmark, pricing, output limits, aliases

## Benchmark

For self-hosted engines, the admin Models page has a **Benchmark** button per model:
it measures generation speed (TG — decode of a natural prose prompt) and prompt-
processing speed (PP — a ~10k-token randomized prompt, time to first token) against
the upstream. A **remote backend** is benchmarked through its live channel, exactly
like the probe — the tunnel carries the timed stream, so the numbers measure the
engine, not a refused `remote://` dial.

## Price calculator

The **Calc prices** calculator prefills both speeds from the last benchmark run;
enter the machine's power draw for generation and prompt processing plus the
electricity price, and it derives cost-recovery prices (rounded up to 1 cent per 1M
tokens, editable before applying).

## Output token limits

Engines that advertise per-request **output token limits** on their `/v1/models`
entries (`max_tokens_cap` — hard output ceiling; `max_tokens_default` — what the
engine generates when the client omits `max_tokens`; halogen-style) have them
carried into the catalog under the engine's own names: **Sync** proposes them for
newly discovered models (admin-set values are never overwritten by a later probe),
the Models page edits them as **Out cap** / **Out default** cells beside Context,
and `/v1/models` plus the agent utilization view surface them so clients size
`max_tokens` correctly. They are informational — the relay passes request
`max_tokens` through untouched.

## Aliases

Every model can carry an **alias** — a second name it answers to (**#52**, all
model types). Requests to the alias route and meter to the same row; aliases
are never advertised on `/v1/models`, only resolved. On materialized
federation rows the peer's wire name lives in its own column
(`models.fed_wire_name`, what forwarding actually rewrites to), so an admin
may re-claim the plain name as a local nickname without touching serving —
clearing the alias hands the name back to the materializer on the next push.
See [federation.md](federation.md) for the naming rules.
