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
| the call site — the probe hands over the entry's RAW JSON | `internal/proxy/discover.go` (`ProbeWith`) |
| behavioural matrix, direction pins, garbage bounds | `internal/store/modalities_detect_test.go` |
| the table pin + the "a rule is data, not code" pin | `internal/store/modalities_config_internal_test.go` |
| probe-level matrix (what an engine's JSON actually detects to) | `internal/proxy/modality_test.go` (`TestProbeDetectsModalities`) |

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
dot-paths whose string values get scanned (a string yields itself, an array its
string elements); a `.*` suffix scans the **keys** of the object there
(`checkpoints.*` — the key `mmproj` is the cue, its value is a file path).
`Match` tokens are case-insensitive substrings. `Exclusive` says the cue is a
specialized pipeline (its side loses the text floor) rather than a modality a
text model gained. Keep match tokens specific: a keyword rule is a guess, and
the only thing bounding a wrong guess is the manual override.

Bounds, so a hostile engine costs nothing: entry ≤ 1 MiB, path ≤ 6 segments,
≤ 64 collected strings per field, ≤ 4 KiB per scanned string. Anything past a
bound reads as unset. Nothing in the crawler can fail a probe — a malformed
rule is inert, a malformed entry is skipped, and a panic anywhere in the crawl
degrades to "the engine said nothing".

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
