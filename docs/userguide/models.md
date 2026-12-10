# Model catalog: benchmark, pricing, output limits, aliases

## Status column

Both model pages carry a **Status** column — the user-facing **Models** page
and the admin **Model catalog** (#144): an `online` / `offline` badge per
model row, plus `draining` while online (a draining backend still serves
running conversations but takes no new sessions). It is the dashboard's
badge, same verdict and same fold: the server stamps each row from the shared
backend-health cache (re-probed at most once a minute) and, for borrowed
federation rows, folds in the provider's own health stamp — a row whose
provider's engine is down reads offline everywhere even while the channel is
up. The admin catalog stamps disabled rows too (it lists them; the live
view's skip-disabled rule is a routing concern, not a display one). Group
rows show a dash: a pool has no single per-row status, and the page dashes
instead of inventing an aggregate. The catalog re-reads the list every 10 s
while the tab is in the foreground, so the badges stay fresh without a manual
reload and stop costing anything while the tab sits in the background (#188).

## Backend column

The admin catalog's second column is **Backend**: the engine serving the row
(federation rows name the peer) with the owning user as a dim sub-line.
Ownership rides the backends — a model row has no owner of its own — so the
sub-line shows the backend owner's name, `Server` for a server-owned
backend, or the neutral dash when a federation row's ownership lives with
the provider: the same labels the Backends page uses (one implementation,
the claims cannot drift). The column used to read **Owner** while showing
the backend, which sent admins looking for a user that was never there
(#144).

## Sorting the tables

Every column that holds a plain value on the **Models** page and the admin
**Model catalog** is sortable: click the header and the table re-reads itself in
that order (#189). On the user-facing Models page that is **Model**, the four
price columns, **Context**, **TG**, **PP** and **Parallel** — so "which model is
cheapest per 1M" and "which decodes fastest" are one click instead of a scan. A
group row sorts by the number its cell actually shows: the low end of the range
the server folds over its healthy members, and a pool with nothing healthy (or
nothing benchmarked) has no value to sort by.

Clicking a header once sorts ascending, clicking it again reverses, and a third
click returns to ascending — there is no third state that quietly re-sorts to
something else. The active header announces its direction to a screen reader
(`aria-sort`) and the arrow beside the label is that direction made visible.
Rows with no value in the column — an unbenchmarked speed, an unset context
window — sort **last in both directions**, so reversing the order never moves
the empty cells to the top of the table.

The order you picked survives the 10 s refresh: these pages re-read their list
while the tab is in the foreground, and the fresh rows are put back into the
order you chose rather than the order the server sent.

The admin catalog sorts by **Model** and **Enabled**; its Backend and Status
columns are covered by the catalog filter below.

## Filtering the catalog

The admin **Model catalog** has a **Filter** box above the table (#190). It is a
client-side search over the rows already loaded — the public **name**, the
**alias**, the **backend** (a federation row names the peer there) and the
**upstream** model id the engine actually serves — so on a hub that materializes
a row per peer model you can type `peer-a` or an upstream id and read just those
rows. It is case-insensitive, ignores stray whitespace, and every word you type
must match somewhere (`qwen gpu1` narrows to rows whose name or alias contains
`qwen` and whose backend is `gpu1`). Clearing the box — or the **Clear filter**
button beside it — brings every row back.

Beside the panel head the page states what it is showing: `Showing all 42
models`, `Showing 3 of 42 models`, or, when nothing matches, `No model matches
“xyz” — the catalog still has 42 models`. That last one is the point of the line:
an empty table under a filter is not an empty catalog, and the count follows the
10 s refresh, so M is the catalog's real size whenever the page re-reads it.

Filtering changes nothing about what the page fetches or when, and it does not
disturb an edit in flight: it runs over the merged rows (the fresh list plus any
confirmed change the page is still holding against a racing poll), so hiding a
row never drops a change you just made — clear the filter and the value you set
is still there. A drawer you opened before filtering stays open on its live row
even when the filter hides that row.

The filter and the sort compose: the filter decides which rows are on screen,
the sort decides the order they are read in, and narrowing or widening the
filter keeps the order you picked.

## Benchmark

For self-hosted engines, the admin Models page has a **Benchmark** button per model:
it measures generation speed (TG — decode of a natural prose prompt) and prompt-
processing speed (PP — a ~10k-token randomized prompt, time to first token) against
the upstream. A **remote backend** is benchmarked through its live channel, exactly
like the probe — the tunnel carries the timed stream, so the numbers measure the
engine, not a refused `remote://` dial.

**A measured speed is a whole number.** One timed run of a live engine is an
estimate, so both measured speeds (TG and PP) are stored as **whole tokens/second**
— the raw division's fourteen decimals (`75.28718696522287`) claim a precision the
measurement does not have, and they seeded group member weights the editor could not
read or save (**#161**). A reading slower than half a token per second still stores
`1`, never `0`: `0` means *no speed measured*, so a `0` would make a measured-slow
model indistinguishable from a never-measured one — a dash in the speed column, a
group's published speed range pulled down to `0`, and a `0` published onward to spokes.
A reading far faster than any real engine — an upstream whose usage block claims absurd
token counts — clamps at the shared member-weight ceiling (**1e12**, **#241**), the
same bound the manual speed cells and the federation wire enforce, so a measured speed
can never seed a group weight the editor cannot save.
A speed you **type in yourself** (the model drawer's speed cells) is your configured
number and is stored exactly as entered — rounding applies only to what the relay
measures.

**Reasoning models are measured too.** A thinking engine streams its reasoning as
`reasoning_content` deltas before any answer text, and a short benchmark budget can
be spent entirely on thinking — so a healthy run can stream zero `content` deltas.
Reasoning tokens decode at the same rate as answer tokens, so they count toward TG
exactly like content does; the benchmark never refuses a model for "thinking too
much". (The old behaviour answered `502 …too few streamed tokens` on precisely those
engines.)

## Price calculator

The **Calc prices** calculator prefills both speeds from the last benchmark run;
enter the machine's power draw for generation and prompt processing plus the
electricity price, and it derives cost-recovery prices (rounded up to 1 cent per 1M
tokens, editable before applying).

## Price per image

Image models (`POST /v1/images/generations`, and the #121 `POST /v1/images/edits` /
`POST /v1/images/variations`) carry a fourth price: **Price per image**,
in the model drawer. ⚠ Its unit is **micro-units per image** — deliberately NOT the
per-1M-token unit the other three prices use (images are discrete events; a per-1M unit
would make every realistic price a 10⁶-scaled fraction). Each image a reply delivers
bills `1 × price_image` as its own `cost_images` line inside the request total; token
prices still apply on top when the upstream reports token usage (gpt-image-1 does,
DALL-E 3 does not — a no-usage reply meters 0 tokens, never an estimate). The Usage
summary carries `images` / `cost_images` alongside the token lines.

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

## Modalities

Every model declares what it **eats** and what it **produces** — `input_modalities`
and `output_modalities` over the fixed set `text`, `image`, `video`, `audio`
(**#119**). The defaults are `text` / `text`. On upgrade, rows that already
existed are seeded with the same name heuristics discovery uses — a pre-existing
`whisper` or `*-vision` row is not born `text`/`text` while the same release's
input gate would block its real traffic — and stay source **detected**, so
re-detect and manual edit remain the override paths. Everything else keeps the
`text` / `text` default.

**Discovery seeds, you decide.** When models are synced from a backend, the relay
detects the pair for each NEW row by reading the engine's whole `/v1/models`
entry through a detection table compiled into the build (**#129**). Per
direction, in order:

1. **engine-declared lists**, wherever that engine puts them — OpenAI-aligned
   engines carry `input_modalities` / `output_modalities` /
   `supported_modalities` on the entry, a llama.cpp-style (halogen) server
   nests them under `architecture.input_modalities`, and any other path an
   engine is known to use is in the table;
2. **direction cues** for engines that declare no arrays at all — Lemonade
   implies modality from `labels`, a `recipe` name and its checkpoint keys, so
   `vision`/`vl`/`mmproj` means image **in**, `sd`/`flux`/`dall-e`/`imagen`
   (or recipe `sd-cpp`) image **out**, `whisper`/`whispercpp`/`transcription`
   audio **in**, `tts`/`kokoro`/`text-to-speech` audio **out**;
3. the pinned **name heuristics** on the model id (`whisper` → audio in,
   `-vision`/`vl` → image in, `tts`/`-audio`/`speech` → audio out,
   `sd`/`flux`/`dall-e`/`imagen` → image out);
4. `text` / `text`.

A cue always names ONE direction (**#129**), and it also says what happens to
the `text` floor: a cue on a text model that *gained* a modality keeps the
floor — a vision LLM is `in{text,image}` / `out{text}`, its image input never
becomes image output — while a cue that names a *specialized pipeline*
replaces it on its own side: a generator is `in{text}` / `out{image}`, a
whisper `in{audio}` / `out{text}`, a TTS `in{text}` / `out{audio}`. A bare
ambiguous word (`image`, `audio`) is a cue nowhere. Engine-declared lists are
taken verbatim; the name heuristics only ever *add* to the `text` floor. Junk
in an entry (a string where an array belongs, a megabyte blob, JSON nested 500
deep) reads as "nothing declared" and never fails the probe. The table is
compiled in, so teaching the relay a new engine shape is a code change with a
test — see [`docs/workflows/modality-detection.md`](../workflows/modality-detection.md).

The sync
modal shows what was guessed before you accept. A **re-scan never touches** a
row's modalities after creation — whatever you set (or accept) in the drawer is
final, and any edit marks the pair **manual**. The drawer shows the source
(**detected** vs **manual**) and offers **Re-detect from engine**: one click
re-seeds from what the engine advertises right now and resets the source to
detected — an engine that advertises wrong is a visible, one-click-fixable
condition, not a silent lie.

**Guess wrong? Show what the engine said.** Beside re-detect, the drawer offers
**Report wrong detection** (**#132**). Every probe stores the raw `/v1/models`
entry it read for the models already in your catalog (one bounded copy per row,
overwritten by each probe that sees the model, never by a manual edit), so the
dialog can show the exact JSON the detector crawled even when that engine is
reconfigured or offline right now. It is formatted and scrollable, with **Copy
JSON** to take it with you verbatim, and **File a report** opens the project's
issue tracker in a new tab with the model, its backend and the detected pair
already typed in — the JSON itself rides the clipboard, not the URL. If the row
has no stored entry (it predates this release, or nothing has probed it since),
the dialog says so and points you at **Re-detect from engine**, which captures
it. Borrowed federation rows have no entry to show — the spoke never sees the
origin engine's reply — so they get no affordance. The tracker address itself is
not baked into the dashboard: the server serves it from the one place the
project location is written (`/api/version` → `issues_url`).

**The input side is a real control.** A request that carries content the resolved
model does not declare is refused with `400` (`code: unsupported_modality`,
message `model does not accept image input`) **before the relay dials the
engine** — no queue slot, no metered row. The scan is per dialect: chat
`image_url`/`input_audio` parts, Responses `input_image`/`input_audio` (message
items *and* bare content items), Anthropic `image`/`audio` blocks — nested
inside `tool_result` content too — (a `document` block is NOT an image claim),
and a `{"type":"video"}` part anywhere. A body the scanner cannot parse claims
nothing and rides to the engine's own validation (fail-open, never an invented
refusal). **Text is never blocked** — even a model with
an empty input set still gets plain text through (bad data must not silence a
working model). **Groups gate on the union** of their enabled members: a pool
that routes a vision member accepts image (which member serves stays the
relay's routing decision) — but **the member that answers must be able to keep
that promise** (#172): a request carrying image input is only ever offered to
members that declare image, so a pooled name never sends vision traffic to a
text-only member. When the members that declare the modality are all offline or
draining the request is refused **503** with `Retry-After` (the capability is
real and its engine may come back — that is why it is not the gate's 400).
The gate reads the STORED row — the engine's live
claims are never consulted at request time, so what the drawer shows is exactly
what the relay means.

**A borrowed federation row carries the provider's declaration (#147).** A model
you borrowed from a hub or a peering partner shows the pair the *provider's*
relay declares for its engine: it arrives with the catalog push and refreshes
whenever the provider re-pushes a changed declaration. There is nothing to
re-detect on your side (your relay cannot dial a machine that is only reachable
over the federation channel) and this pair is not editable on a borrowed row
even where the row is editable (the hub's own borrowed-row switches are a
different set — see the Federation guide) — the provider's own drawer is where
that pair is corrected. A borrowed row from a peer that predates this release
reads `text`/`text` until that peer upgrades. A spoke's model group publishes
the union over the members
it shares, so the pooled name means the same thing on both boxes — and since
#172 that union is folded over the members whose engine is **reachable**, so a
capability that lives only on a member that is currently down is not advertised
to the hub either; it returns to the pooled name when that engine comes back.

**The output side is advertising, not a wall.** Declared `output_modalities`
tell clients what to expect; the relay does not verify what the engine returns
(cheaply verifying generated media is out of scope). `/v1/models` and
`/api/models` always carry both arrays on every entry (OpenAI-aligned field
names — aligned clients read them for free); group entries carry the union
over their enabled members.

## Aliases

Every model can carry an **alias** — a second name it answers to (**#52**, all
model types). Requests to the alias route and meter to the same row; aliases
are never advertised on `/v1/models`, only resolved. On materialized
federation rows the peer's wire name lives in its own column
(`models.fed_wire_name`, what forwarding actually rewrites to), so an admin
may re-claim the plain name as a local nickname without touching serving —
clearing the alias hands the name back to the materializer on the next push.
See [federation.md](federation.md) for the naming rules.

**One caveat about what an alias refusal reveals (#303).** Alias uniqueness is
global, and the uniqueness check is deliberately unscoped: in its alias arm
it counts every other model's name or alias and every non-empty group's name,
with no owner or visibility filter — a model row carries no owner of its own (ownership rides
the backend), and the database itself only requires an alias to be unique per
backend, so the global namespace rule lives entirely in application code. An
alias that collides is therefore refused with `409 "alias already in use"`
whether the row holding the name is yours, another tenant's hidden
(`internal`) model you cannot see, or a materialized federation row owned by
nobody — and when syncing models from a backend, an upstream id that matches
someone's alias lands in the response's `skipped` list instead of being
created. What that tells you is exactly one bit — "this string is already
claimed by SOMEONE" — never who: the refusal names no owner and no id, and no
public listing or `/v1` endpoint exposes aliases or ownership, so there is
nothing to browse that answers "who holds that name". The signal is inherent
to a globally unique alias namespace (scoping it per owner would let two
models answer to one name and split routing), triaged and accepted as
residual risk in #299/#303; the uniform-`404` protection of row identities
elsewhere on this surface is unaffected.
