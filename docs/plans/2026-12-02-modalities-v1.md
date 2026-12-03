# Plan: Declared modalities + discovery auto-detect + input gating

- **Status:** active
- **Owner:** maintainer
- **Started:** 2026-12-02
- **Issue:** #119
- **Supersedes / superseded by:** —

## Goal

Every model row declares what it eats and produces — `input_modalities` and
`output_modalities` over the fixed set `text, image, video, audio`. Discovery
auto-fills them (engine-declared fields first, pinned name heuristics
second), the backend owner can always override and the override survives
every re-scan, and the public `/v1/models` carries the truth so clients stop
guessing from model names. A declared input modality is a real control: a
request carrying content the model does not declare is refused with a clear
400 before any upstream work.

## Non-goals

- Output-side enforcement (can't cheaply verify what the engine returns;
  declared output is advertising, not a wall — documented at the field).
- Federation: the catalog frame does not carry modalities; borrowed rows
  show the defaults on the hub. Follow-up stamp (same pattern as #113).
- Per-modality pricing beyond #118's price_image.
- Audio/video endpoints themselves (#120; this ticket only defines the enum
  the gate and catalog use).

## Current state

- `internal/proxy/discover.go`: `Probe`/`ProbeWith` list engine models into
  `DiscoveredModel{ID, ContextLength, MaxTokensCap, MaxTokensDefault}`;
  `parseEngineMetaNum` reads engine sizing fields. Discovery PROPOSES — the
  admin adds rows from the proposal (admin.go ~632 `AdminProbeBackend`).
- `handle()` in proxy.go buffers the request body (peek) before routing —
  the gate rides there, after model resolution, before the upstream dial.
- `/v1/models` (`api.go Models`) already emits additive per-model fields
  (#37 sizing trio, omitempty).
- Doors: admin PATCH (`updateModelPatchTx`) + owner PATCH
  (`UpdateModelPatchOwned`, #36) share `updateModelPatchTx`; synthetic rows
  are refused wholesale.
- Migration latest: 0035 (#118).

## Approach

- **Schema (migration 0036):** `models.input_modalities TEXT NOT NULL
  DEFAULT 'text'`, `models.output_modalities TEXT NOT NULL DEFAULT 'text'`,
  `models.modalities_source TEXT NOT NULL DEFAULT 'auto'` ('auto'|'manual').
  CSV storage (`"text,image"`), parsed to a sorted deduped set; unknown
  tokens parse to nothing (displayed raw, never matched).
- **Enum:** `store.Modality` constants `text|image|video|audio` +
  `ParseModalities(csv) (set, unknownTokens)` + `ValidateModalities` for
  the door (unknown value → ErrInvalid → 400).
- **Doors:** admin + owner PATCH accept `input_modalities` /
  `output_modalities` (JSON string arrays) — setting either flips
  `modalities_source` to `manual`. Synthetic rows: existing wholesale
  refusal already covers.
- **Discovery auto-detect (seed only):** `DiscoveredModel` gains
  `InputModalities/OutputModalities []string`. Detection order: engine
  fields (`input_modalities`/`output_modalities`, else `supported_modalities`
  for both) filtered to the enum → name heuristics table (ONE place,
  every entry test-pinned: `whisper`→in:audio; `-vision`,`vl`→in:image;
  `tts`,`-audio`,`speech`→out:audio; `sd`,`sdxl`,`flux`,`dall-e`,`imagen`→
  out:image) → default text/text. Proposal payload carries the detected
  values + a `detected: true` marker; model creation from a proposal stores
  them with source `auto`. A re-scan NEVER touches existing rows'
  modalities (nothing in the probe path writes them — pin that).
- **Re-detect action:** the drawer's re-detect button calls the existing
  backend probe path extended with a per-model response (or a small new
  admin endpoint `POST /api/admin/models/{id}/redetect` — builder picks
  whichever rides the existing probe idiom cleaner, cites the choice):
  re-runs detection from the engine entry, writes values + source `auto`.
  The drawer shows current values and, when source is `auto`, labels them
  "detected".
- **Public /v1/models:** every entry carries `input_modalities` /
  `output_modalities` as JSON arrays (ALWAYS emitted — defaults are
  meaningful; unlike the #37 trio). Group entries: union over enabled
  members (empty → `["text"]`).
- **Input gate (proxy.handle, after resolution, before upstream):** a
  per-dialect scanner reports which non-text modalities the request body
  carries: chat/completions `messages[].content[]` parts of type
  `image_url`/`input_audio` (+ `video` if present as a typed part);
  responses `input[].content[]` type `input_image`/`input_audio`; messages
  blocks type `image`/`audio`/`document`→image? NO — document is NOT a
  modality claim (document blocks map to `image` only when source is
  base64 image; keep the table minimal: image, audio). Video parts have no
  standard OpenAI shape — the scanner recognizes a `{"type":"video"}`
  part and nothing else. If a carried modality is not in the resolved
  row's input set → `400 {"error":{"message":"model does not accept image
  input","type":"invalid_request_error","code":"unsupported_modality"}}`.
  Text is NEVER blocked (empty/odd input set still admits text). Groups
  gate on their union. The gate reads the STORED row (effective = stored,
  engine claims never consulted).
- **UI:** drawer row per direction (chip toggles over the four values) +
  source label + re-detect button; user Models page shows small chips
  beside the name.

## Tasks

| # | task | blocked by | done |
|---|---|---|---|
| 1 | migration 0036 + store Model fields + parse/validate helpers | — | ☑ |
| 2 | doors: admin + owner PATCH arrays, source flip, synthetic refusal | 1 | ☑ |
| 3 | discovery detection (engine fields → heuristics → default) + proposal payload + create-from-proposal stores auto | 1 | ☑ |
| 4 | re-detect endpoint/action + drawer UI (chips, source label, re-detect) | 2,3 | ☑ |
| 5 | /v1/models arrays + group union | 1 | ☑ |
| 6 | input gate per dialect + 400 shape + group union | 1 | ☑ |
| 7 | user Models page chips | 5 | ☑ |
| 8 | Go+JS tests (matrix per area; every heuristic entry pinned; mutation-check all new pins) | all | ☑ |
| 9 | docs (userguide modalities section incl. gate semantics + output-not-enforced note, api-contract fields, README, CHANGELOG) | all | ☑ |

## Verification

- [x] `make ci` green.
- [x] Migration: existing rows text/text/auto; door matrix (valid arrays, unknown value 400, synthetic refusal, owner path).
- [x] Detection: engine-declared wins; heuristics table per entry; unknown engine value filtered; re-scan leaves existing rows untouched (pin).
- [x] Gate matrix per dialect: declared-vs-carried (image in, audio in, video in; text never blocked; group union case); 400 body shape pinned; gate fires BEFORE upstream (stub counts zero dials).
- [x] /v1/models: arrays always present; group union incl. disabled-member exclusion.
- [x] Leak scan empty.

## Decisions

| # | decision | why | alternatives considered |
|---|---|---|---|
| 1 | CSV column + parse helpers, not a join table | three tiny fixed values, read-whole-row access pattern; a join table buys nothing | join table (rejected: ceremony), JSON blob (rejected: SQL-side filtering impossible later) |
| 2 | gate on the resolved row's STORED value | owner's word is final (owner comment 3); engine claims are untrusted at request time | consult engine (rejected: re-introduces the lie the ticket exists to fix) |
| 3 | text never blocked even if absent from the set | fail-open on text: a corrupt/empty set must not silence a working text model | strict (rejected: silent outage on bad data) |
| 4 | document blocks are NOT a modality claim | Anthropic documents are usually PDF-as-text pipelines, not vision | map to image (rejected: false gate hits) |
| 5 | modalities_source flips manual on ANY admin/owner PATCH | "auto" must mean nobody chose | per-field source (rejected: overkill for 2 fields) |
| 6 | heuristic hits EXTEND the text default (never replace) | a name match proves the extra modality, never that text went away — llava-vl is text+image in; only engine-declared lists are taken verbatim | replace (rejected: builder's original; would have made every heuristic hit text-intolerant) |
| 7 | migration 0036 backfills pre-existing rows via the same name heuristics (SQL CASE mirroring the Go table, pinned consistent by a db_test) | the input gate ships in the same release: a pre-existing whisper/-vision row born text/text would get its real traffic 400'd on upgrade | leave text/text + operator fixes manually (rejected: silent outage on upgrade for exactly the models the feature is about) |
| 6 | re-detect is a NEW endpoint (`POST /api/admin/models/{id}/redetect`), not an extension of the backend probe | the probe must never write (#37 invariant) — re-detect is an explicit human action, so the write rides the explicit door; the drawer button calls it and reloads | extend the probe response (rejected: blurs propose-vs-write, the one line #37 drew) |

## Open questions

- Re-detect as new endpoint vs extension of the backend probe response —
  resolved: new endpoint (Decision 6).

## Changelog

- 2026-12-02 — plan created (ticket body + owner clarification comment are
  the scope law: auto-detect seeds, owner overrides final, input gating
  in-scope, output side not enforced).
- 2026-12-02 — gate round (ocr + reviewer): two real gate bypasses fixed
  (Responses bare content items; nested `tool_result` content — Decision 4's
  table now walks nested block lists), heuristics changed to EXTEND text
  (Decision 6), migration backfills pre-existing multimodal rows (Decision 7),
  `SetModelModalitiesAuto` refuses empty pairs, `ErrBadModality` separates
  enum refusals from other create failures, proposal arrays always emitted,
  reviewer's three test gaps closed with dedicated pins.
- 2026-12-02 — shipped: all tasks done; re-detect chose the dedicated
  endpoint (Decision 6); the heuristics table lives in
  `internal/store/modalities.go` (`modalityHeuristics`), every entry
  test-pinned in `internal/store/modalities_test.go`.
- 2026-12-03 — follow-up **#129** (scope of this plan's detection step, not a
  new plan): the engine-field read was hardcoded to three TOP-LEVEL fields, so
  halogen (`architecture.input_modalities`) and Lemonade (labels / recipe /
  checkpoint keys, no arrays at all) fell through to the name heuristics. The
  read is now an embedded, data-driven table — PATH rules (dot-path +
  direction) and KEYWORD rules (fields + match + modality + direction) in
  `internal/store/modalities_config.go`, compiled in by owner decision (no
  settings key, no UI: extension is a PR with a real engine to test). Owner
  refinement carried as a hard rule: **direction is mandatory** — every cue
  names `in` or `out`, a bare ambiguous word is a cue nowhere. Runbook:
  `docs/workflows/modality-detection.md`.
- 2026-12-03 — review B1 on #129: the keyword tier no longer extends the text
  floor for specialized pipelines. Keyword rules gained `Exclusive` — an
  additive cue (vision → image IN) keeps the floor, an exclusive cue (image
  OUT, audio IN, audio OUT) makes its direction exactly the cue modality. The
  four owner lines now come out literally: vision `in{text,image}/out{text}`,
  generation `in{text}/out{image}`, whisper `in{audio}/out{text}`, TTS
  `in{text}/out{audio}`. The name-heuristics tier and the untouched
  `DetectModalities` path still extend text (migration 0036 seed unaffected).
- 2026-12-03 — ocr round on #129 (five findings, all fixed): a plain keyword
  field spec now also reads an OBJECT's string values (an engine that spells
  `labels` as a mapping is no longer a silent no-op; `.*` still scans keys);
  the field walk stops at its element bound (256 entries looked at) instead of
  traversing a hostile field per rule; a wholly unreadable `/v1/models` list
  and a crawler panic are both logged by the probe (detection reports `ok`,
  `internal/store` has no logger); the heuristics-only entry point is renamed
  `DetectModalitiesByName` (it had no production caller and skipped the
  PATH/KEYWORD tiers). Live Lemonade v11.9 checked: `labels` is an ARRAY of
  strings, `checkpoints` is the mapping — the mapping fix is defensive.
- 2026-12-03 — second ocr round on #129 (three findings, all in the
  "degradation must leave a trail" theme): `DetectEntryModalities` returns a
  `degrade string` reason instead of an `ok bool` — an undecodable entry
  (oversized / invalid JSON / not an object) is now reported rather than
  silently heuristics-only, and a recovered panic carries its value plus a
  bounded one-line stack; the probe logs the reason per entry. The map half of
  the field walk sorts its keys before the element bound can cut it, so
  detection is deterministic across runs (a drawer re-detect must be
  reproducible).
