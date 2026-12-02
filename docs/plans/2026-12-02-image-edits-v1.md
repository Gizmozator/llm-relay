# Plan: Image edits + variations (multipart rides #120)

- **Status:** active
- **Owner:** maintainer
- **Started:** 2026-12-02
- **Issue:** #121
- **Supersedes / superseded by:** —

## Goal

Complete the images surface: `POST /v1/images/edits` (multipart: `image`
file, `prompt`, optional `mask` file, `n`, `size`, `quality`) and
`POST /v1/images/variations` (multipart: `image`, `n`, `size`), replies
identical to generations (`{created, data:[…], usage?}`). Everything hard
is already built: #120's form-aware peek + byte-surgical splice +
original-Content-Type forwarding, #118's metering honesty (data-length
image count, `price_image`, no char/4 estimate), and the #120
`MediaPaths` lock-step that makes adding the fed refusal a one-line change
with a drift test behind it.

## Non-goals

- New pricing (price_image covers both), new UI, migration — none.
- Streaming image replies (replies are plain JSON; a streaming upstream
  gets the #118 no-estimate rule as always).
- Federation (media refusal extends by one list entry).

## Current state

- `multipart.go` (#120): `multipartBoundary` (request-driven, endpoint-
  independent), `peekMultipartModel` (bounded 256 B), `spliceMultipartModel`
  (byte-surgical, ambiguity → original bytes). All fire on Content-Type,
  so edits/variations get the peek + splice + boundary-preserving forward
  for free.
- `ImageCount(endpoint, reqBody, respBody)` (dialects.go): returns 1 for
  any endpoint != EpImages; reply `data` length wins, request-`n` fallback
  is **JSON-only** — on a multipart request `n` is a FORM FIELD, so the
  fallback would silently bill 1 where the client asked for n>1.
- Metering branches: buffered `case EpImages:` (no-estimate + ImageCount)
  and the stream-side EpImages branch in proxy.go.
- `MediaPaths` + `IsMediaPath` (proxy.go) with `TestMediaPathsLockStep`
  pinning both directions (every entry routed; every media mux registration
  listed) — adding a media route without the fed refusal is now a red test.
- `modalityGate` endpoint switch (#120 Decision 5 pattern): transcriptions/
  translations claim `{audio}` unconditionally.
- `fedMediaRefused` delegates to `proxy.IsMediaPath` — serve + transit.

## Approach

- **Endpoints:** `EpImageEdits = "image_edits"`, `EpImageVariations =
  "image_variations"` (usage_log endpoint names; dashboard renders strings
  dynamically). Routes `POST /v1/images/edits|variations` → handlers →
  `handle(w, r, Ep*, true)`.
- **MediaPaths:** append `/v1/images/edits`, `/v1/images/variations` —
  fed refusal (serve + transit) follows automatically; per-path refusal
  pins added (the audio120 test idiom).
- **Metering:** extend the buffered `case EpImages:` and the stream-side
  EpImages branch to the two new constants (ExtractUsage-first: gpt-image
  style engines DO report usage; no-estimate otherwise; image count from
  reply `data` length). `ImageCount` gains the multipart-aware `n`
  fallback: signature takes the request boundary ("" = JSON); a non-empty
  boundary reads `n` from the form field (bounded read, non-negative
  parse, default 1 — same hostility rules as the JSON path). Reply
  `data` length still wins whenever parseable.
- **Gate:** edits and variations claim `{image}` at the endpoint level
  (same law as STT audio): an upload to an image-editing endpoint IS image
  input regardless of scanners. A row without image input gets the 400
  unsupported_modality pre-dial.
- **Forward:** untouched — #120 plumbing already handles any multipart
  request (mask = a second file part; byte-identity covers it).

## Tasks

| # | task | blocked by | done |
|---|---|---|---|
| 1 | constants + routes + handlers + MediaPaths entries | — | ☑ |
| 2 | metering: EpImages branches extended + ImageCount multipart n-fallback | 1 | ☑ |
| 3 | gate endpoint-level image claim | 1 | ☑ |
| 4 | tests: e2e stub per endpoint (multipart byte-identity incl. mask part, model from form field, reply byte-faithful, images metered + priced, usage wins when present, n-fallback via form field incl. hostile n), fed pins per path (serve + transit, ?x=1), gate zero-dial matrix; mutation-check all new pins | all | ☑ |
| 5 | docs: userguide extend #118 section (edits/variations + billing note + modalities note: rows need image input declared), api-contract 2 endpoints, README, CHANGELOG, plan ticks | all | ☑ |

## Verification

- `make ci` green; leak scan empty.
- ImageCount matrix: reply data length wins (both new endpoints); no/empty
  data → form-field n (multipart) / JSON n (unchanged); hostile n (negative,
  string, absent) → 1; boundary="" keeps the JSON path byte-for-byte.
- Gate: text-only row on edits/variations → 400 zero-dial; image-input row
  passes.
- Fed: both paths refused on serve AND transit incl. ?x=1; lock-step test
  still green (it guards the mux<->MediaPaths pair).
- Byte-identity: edits body with TWO file parts (image + mask) forwarded
  with only the model value spliced (hash both file parts upstream).

## Decisions

| # | decision | why | alternatives considered |
|---|---|---|---|
| 1 | reuse #120 multipart plumbing unchanged (request-driven) | edits/variations are ordinary multipart requests; the splice/peek already endpoint-independent | endpoint-gating multipart (rejected: #120 deviation (a) already judged — request-driven is the contract) |
| 2 | ImageCount takes the boundary and reads n from the form field | the JSON-only fallback would bill 1 where the client asked n>1 — a silent under-bill on exactly the reply shape (no data array) where the fallback exists | leave JSON-only (rejected: money lie in a known case); parse n at the peek and thread it (rejected: ImageCount already receives reqBody, boundary is the missing fact, not the parse site) |
| 3 | endpoint-level `{image}` claim for edits/variations | an upload to an image endpoint is image input unconditionally — same law as #120 Decision 5 | fail open (rejected: the gate would not cover the endpoint class it exists for) |

## Open questions

- None.

## Changelog

- 2026-12-02 — shipped: constants/routes/handlers + `MediaPaths` entries, `ImageCount`
  takes the request boundary ("" = JSON path unchanged; multipart reads `n` from the
  form field via a new shared bounded reader `peekMultipartField`, `peekMultipartModel`
  now delegates to it), gate endpoint-level `{image}` claim, ExtractUsage + buffered +
  stream metering branches extended to both endpoints; tests in `image121_test.go`,
  `images_dialect_test.go` (multipart matrix) and `fed/image121_internal_test.go`
  (serve + transit pins, ?x=1); docs updated (upstreams, models, api-contract,
  README, CHANGELOG)
- 2026-12-02 — plan created (ticket body is the scope law; the two real
  deltas over "just reuse everything" are the multipart-aware n-fallback
  and the endpoint-level image claim).
