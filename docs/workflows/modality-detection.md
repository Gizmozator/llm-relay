# Modality detection — how the relay learns what an engine's models do

Ticket **#119** gave every catalog row a declared `input_modalities` /
`output_modalities` pair; **#129** made the *discovery* of that pair
data-driven. This is the maintainer runbook: what the table is, and how to add
an engine to it.

User-facing description: [`docs/userguide/models.md` → Modalities](../userguide/models.md).

## Where it lives

| piece | file |
|---|---|
| the embedded table (path + keyword rules) and the entry crawler | `internal/store/modalities_config.go` |
| the pipeline (precedence, name heuristics, text floor) | `internal/store/modalities.go` (`DetectEntryModalities`) |
| the heuristics-only variant (no entry JSON ⇒ no PATH/KEYWORD tiers; no production caller) | `internal/store/modalities.go` (`DetectModalitiesByName`) |
| the call site — the probe hands over the entry's RAW JSON | `internal/proxy/discover.go` (`ProbeWith`) |
| behavioural matrix, direction pins, garbage bounds | `internal/store/modalities_detect_test.go` |
| the table pin + the "a rule is data, not code" pin + the panic-containment pin | `internal/store/modalities_config_internal_test.go` |
| probe-level matrix (what an engine's JSON actually detects to) | `internal/proxy/modality_test.go` (`TestProbeDetectsModalities`) |
| the federation wire (a borrowed row's pair is its PROVIDER's declaration, not a local guess) | `internal/fed/frames.go` (`CatalogModel`) + `internal/store/fedmaterialize.go` (`sanitizeFedModalities`) |

The table is **compiled in** — deliberately. There is no settings key, no
migration and no UI: a maintainer extends it by PR, with the real engine in
hand to test against. Detection is a *proposal* made during a probe; the probe
never writes, and the drawer's **Re-detect from engine**
(`POST /api/admin/models/{id}/redetect`) runs the same pipeline and stores it
with source `auto`. A manual PATCH (`modalities_source=manual`) outranks all
of it forever.

## Precedence, per direction

```
engine-declared PATH tokens   → taken verbatim (the engine knows)
KEYWORD cue                   → additive: adds to the text floor
                              → exclusive: IS that side's set (floor dropped)
pinned name heuristics (id)   → extends the text floor
text                          → the default
```

Directions are resolved independently: an engine that declares only input
still gets its output guessed.

**Direction is mandatory** (#129, owner). Every rule names `in` or `out`;
`both` is reserved for a genuinely bidirectional engine declaration
(`supported_modalities` is the one seeded case). A bare ambiguous word —
`image`, `audio`, `video` — is a cue nowhere in the table, because the word
alone does not say which side it belongs to.

**Additive vs exclusive** (#129 review B1). A cue on a *text model that gained
a modality* is additive: the text floor stays. A cue that names a *specialized
pipeline* is exclusive (`Exclusive: true`): the direction it fires on becomes
exactly that cue's modality and the text floor is dropped — a transcriber does
not read text, a generator does not answer in text. When both fire on one
direction, exclusive wins (the floor stays down) and the additive cue's
modality is kept in the set.

The four net effects a reviewer should expect:

| engine shape | input | output |
|---|---|---|
| vision LLM (`labels:["vision"]`, `checkpoints.mmproj`) — additive cue | text, image | text |
| image generation (recipe `sd-cpp`, `flux`, `dall-e`) — exclusive cue | text | image |
| whisper / transcription — exclusive cue | audio | text |
| TTS (`kokoro`, `tts`) — exclusive cue | text | audio |

## The two rule kinds

**PATH** — `{Path, Dir}`. `Path` is a dot-path into the entry JSON
(`architecture.input_modalities`); the value must be a JSON array of strings,
anything else is not a declaration. Rules are ordered and the **first** one
that yields enum-valid tokens fills its direction, which is what keeps
`input_modalities` ahead of `supported_modalities`.

**KEYWORD** — `{Fields, Match, Modality, Dir, Exclusive}`. `Fields` are
dot-paths whose string values get scanned: a string yields itself, an array
yields its string elements, and an **object yields its string VALUES** —
engines disagree about whether `labels` is an array or a mapping and both
spellings must yield their cues (#129 ocr 5). A `.*` suffix instead scans the
**keys** of the object there (`checkpoints.*` — the key `mmproj` is the cue, its
value is a file path), so a mapping whose cues live in its keys needs a `.*`
spec. `Match` tokens are case-insensitive substrings. `Exclusive` says the cue
is a specialized pipeline (its side loses the text floor) rather than a
modality a text model gained. Keep match tokens specific: a keyword rule is a
guess, and the only thing bounding a wrong guess is the manual override.

Bounds, so a hostile engine costs nothing: entry ≤ 1 MiB, path ≤ 6 segments,
≤ 64 collected strings per field, ≤ 256 array elements / object entries
**looked at** per field (the walk stops there, it does not traverse a 100k
element and drop what it finds — #129 ocr 4), ≤ 4 KiB per scanned string.
Anything past a bound reads as unset. Nothing in the crawler can fail a probe —
a malformed rule is inert, a malformed entry is skipped, and a panic anywhere
in the crawl degrades to "the engine said nothing".

## When detection degrades

Detection is a proposal, so it never fails a probe — but a silent degradation is
a wrong catalog with no trail, so every way the tiers can be starved comes back
with a **reason** (`DetectEntryModalities` returns `degrade string`, empty =
clean) and the probe logs it per entry (`internal/proxy/discover.go`):

* **the entry could not be decoded** — over the 1 MiB entry cap, invalid JSON,
  or a value that is not an object. The entry is NOT skipped (it still gets a
  row proposal from the name heuristics), so it must say so:
  `entry not decodable (N bytes, over the M byte cap)` / `(invalid JSON)` /
  `(not a JSON object)`. An absent entry (empty raw) is not a degradation —
  nothing was withheld. Pinned by
  `TestDetectEntryModalitiesGarbageIsBounded/undecodable entries degrade with a reason, never silently`.
* **the crawler panicked** — the reason is `crawler panic: <value> [stack: …]`,
  the stack flattened to one line and truncated to 500 bytes (the value alone
  never names the frame; an unbounded dump would bury the log). Pinned by
  `TestDetectEntryModalitiesPanicIsReported` (the crawler is a var precisely so
  this path is testable).
* **every entry was unreadable** — e.g. `{"data":["gpt-4","gpt-3.5"]}`, a shape
  real OpenAI-compatible stubs return. The verdict stays `OK` with no models
  (the engine did answer, and "no models" is the honest reading), and the probe
  logs `listed N /v1/models entries and none could be read (N skipped)`. Pinned
  by `TestProbeAllEntriesUnreadableIsVisible`, which also pins that a list that
  produced models stays silent.

The log line is `modality detection degraded for "id" at <base>: <reason>`.
`TestProbeSurvivesHostileEntries` pins that a hostile list produces exactly one
such line, for the right entry.

A bound that cuts a walk must also be **deterministic**: map iteration in Go is
randomised, so the map walk sorts its keys first — otherwise the same entry
could detect two different ways on two runs and a drawer re-detect would not be
reproducible. Pinned by `TestModalityMapWalkCutIsDeterministic`.

## When a detection is wrong — reporting it (#132)

A wrong guess costs the operator a refused request (`400 unsupported_modality`)
or a model that advertises something it cannot do. The fix is a table entry or a
manual PATCH, but the maintainer cannot write either without the engine's actual
entry — so the relay keeps it.

**What is stored.** `models.raw_entry` (migration **0038**) holds the exact JSON
the engine replied for that model's `/v1/models` entry. It is written wherever
detection writes a pair, and nowhere else:

* `POST /api/admin/backends/{id}/probe` — for every catalog row the probe saw
  (`serveProbeBackend` → `store.SetModelRawEntries`, one transaction). The probe
  still writes **no catalog value** (#37): the entry is diagnostic state, in the
  same class as the probe verdict `RecordProbe` books.
* `POST /api/admin/models/{id}/redetect` — `store.SetModelDetection` writes the
  pair and the entry it was read from in one UPDATE, so a modal can never show a
  pair from one probe and the JSON from another.
* **Never** by a manual PATCH: the PATCH door writes the columns it is given, and
  `raw_entry` is not a PATCHable field. Editing prices or modalities keeps the
  evidence.

One value per row, overwritten by each probe that sees the model — the column
cannot grow. `store.BoundRawEntry` caps it at `store.MaxRawEntryBytes` (8 KiB)
and replaces the cut with a visible marker, on a rune boundary; an oversized
entry truncates and the probe that found it still succeeds
(`TestOversizedRawEntryTruncatesWithoutBreakingProbe`). NULL means nothing was
captured: the row predates 0038, has not been probed since, or is a federated row
(the spoke never sees the origin engine's reply).

**How the operator reports it.** Model drawer → MODALITIES → **Report wrong
detection** (`web/src/components/RawEntryModal.tsx`): the stored entry formatted
and scrollable, **Copy JSON**, the detected pair + source, and **File a report**
opening the tracker with the model, backend and pair prefilled (the JSON rides
the clipboard, never the URL). A row with no stored entry is told so and pointed
at **Re-detect from engine**, which captures it. The row advertises the flag as
`has_raw_entry` (a boolean on the catalog payload — the body has its own
endpoint and rides no list).

**The endpoint.** `GET /api/admin/models/{id}/raw-entry` (admin-gated) answers
`{stored, raw, truncated}` — `stored:false` with no body is an honest answer, not
an error, and a missing row is 404.

**The tracker URL is one constant.** `updatecheck.repoPath` is the only place the
project location is written; `IssuesPage` (and `ReleasesPage`, #97) derive from
it, and `/api/version` serves it as `issues_url` — always, even when update
checking is off, because it names the project rather than a fetch result. The
bundle carries no copy: `TestVersionIssuesURLSingleSource` pins the served value
to the literal, `TestReleasesURLsShareRepoPath` pins the derivation, and
`#132 no web source names the repo` in `web/src/rawentry132.test.ts` sweeps every
shipped web source for the repo path. Moving the repo is one Go line and turns
those pins red together.

**Filing one.** A useful report is the raw entry (Copy button), the model name,
what the drawer detected, and what it should have been. A fix then follows
[Adding a new engine's modality shape](#adding-a-new-engine39s-modality-shape)
below — usually one PATH or KEYWORD entry plus the three tests it names, with the
reported entry pasted in verbatim as the fixture.

## A federated row's pair is its provider's (#147)

Detection is a LOCAL act: it reads an engine this box can dial. A borrowed
(materialized) row on a synthetic `peer://`/`hub://` backend has no engine here
to ask — re-detect is refused for those backends and the borrowed-row PATCH door
(#116) does not write these columns — so the pair a borrowed row carries is the
PROVIDER relay's own declaration, arriving on the catalog frame and refreshing
whenever the provider re-pushes a changed one. That refresh is the only repair
path the row has, which is why the materializer's UPDATE arms write the pair
(whereas the admin's `enabled`/`visibility`/`fed_visibility` overrides survive
every push). A frame from a peer that predates #147 carries nothing, and the
row keeps the `text` column default — additive wire, no version pairing. The
wire fields, the sanitizing rule, and what a spoke GROUP publishes (the union
over its shareable members) are in
[federation.md](federation.md) → *What a borrowed row declares about
modalities*.

**A group's published union is folded over its REACHABLE members (#172).** The
union is a promise about what the pooled name will accept, and a promise an
offline member made is not one the spoke can keep: with the vision engine down
and a text-only engine up, the old union still said `image`, the hub's gate
admitted vision traffic, and the spoke's member walk — which already skips
offline members — dialed it to a model that cannot see it. So
`SpokePublishReport(db, online)` folds the modality union over members whose
backend passes the same #113 provider-health gate that stamps single-backend
rows (`publishGate`, i.e. `HealthCache.CachedOnline`: never-probed counts as
online), and a health flip already re-pushes the catalog through
`BackendHealthChanged`, so the hub's copy narrows and restores itself with no
operator action. Two boundaries keep the change surgical: a `nil` predicate (no
health cache wired) counts every member, byte-for-byte the pre-#172 fold; and
the gate moves the MODALITIES ONLY — price, context, limits and fast-pass still
fold over every shareable member, because a member that is merely offline has
not changed what it is, and re-folding the numbers on health would make the
hub's copy flap and could re-fire the #59 price gate. On the serving side the
same honesty is enforced per request: the group's candidate list is narrowed to
members declaring every carried modality, and when none of the reachable
members does the request is refused 503 + `Retry-After` (`no_capable_member`)
rather than the gate's 400 — the capability is real, the engine may come back.

## Adding a new engine's modality shape

1. **Get the real JSON.** `curl -s <engine>/v1/models` and keep the entry.
   Guessing a shape is how a rule ships that matches nothing.
2. **Declare it if the engine can** — a PATH rule is a fact, a KEYWORD rule is
   a guess. Prefer the engine's own field, wherever it lives.
3. **Add one table entry** in `internal/store/modalities_config.go`
   (`modalityDetection.Paths` or `.Keywords`). No algorithm change — if you
   feel the need to touch the crawler, the shape is not expressible and the
   ticket should say so.
   - PATH: put it in the right order (specific before general).
   - KEYWORD: name ONE direction, decide ADDITIVE or EXCLUSIVE (does the cue
     describe a text model that gained a modality, or a pipeline that only
     does this one thing on that side?), and pick a cue that cannot fire inside
     an unrelated word (`sd` is fine because generation ids say `sd`; `image`
     is banned because it says nothing about direction).
4. **Add the tests**:
   - `TestModalityDetectionConfig` — the literal pin; it must match the table
     you just edited, and it refuses a rule without a direction, a modality
     outside the enum, or a path past the depth bound.
   - `TestDetectEntryModalitiesEngineShapes` — your entry verbatim → the exact
     pair you expect.
   - `TestProbeDetectsModalities` — the same entry through the real probe.
   - If the engine has both a vision and a generation model, pin both: the
     direction rule is only believable when you can see it not leak.
5. **Docs**: the CHANGELOG line, and the engine list in
   `docs/userguide/models.md` if the release teaches the relay a new shape.

`TestModalityDetectionRuleIsDataNotCode` is the guard rail for step 3: it
appends a rule for a fictional engine and asserts the detector reads it
correctly with nothing else touched. If that test ever needs a code change to
pass, the table has stopped being data.
