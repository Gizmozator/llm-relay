# Plan: Image generation passthrough (/v1/images/generations)

- **Status:** active
- **Owner:** maintainer
- **Started:** 2026-12-02
- **Issue:** #118
- **Supersedes / superseded by:** —

## Goal

A client holding a relay API key can call `POST /v1/images/generations`
(OpenAI shape) and get a byte-faithful passthrough of the backend's reply,
while the relay meters the call honestly: how many images came back, which
tokens the upstream reported (when it reports any), and a cost built from a
new per-image price on the model row. The dashboard shows the images line
where it shows the other usage lines.

## Non-goals

- `/v1/images/edits` and `/v1/images/variations` (multipart bodies — separate ticket).
- Video generation (no standard shape).
- Federation of image traffic: image paths are EXPLICITLY refused on the
  fed tunnels — `runServed` (serve gate, shared by hub- and spoke-side
  serving) and `transitFrame` (hub transit) answer the existing
  `path not served over the federation` refusal for
  `/v1/images/generations` before the local mux sees the frame. (The
  original premise — that `fedEndpointFor` answering `""` produced a
  refusal — was factually wrong: that map only drives transit METERING,
  `""` means "no ledger row", never a denial. Amended after parent
  code-check.) This is a PINNED behavior, not an accident.
- Streaming (image replies are plain JSON).
- User-facing Models-page price column for `price_image` (admin editor +
  drawer only in v1; the user Models page stays a token-price table).

## Current state

- `internal/proxy/proxy.go` registers the six generation endpoints; all run
  through `handle(w, r, endpoint, record)` — auth, per-key bucket, red
  limit, selection, proxy, usage recording. `Embeddings` is the closest
  sibling: plain JSON, non-streamed.
- `internal/proxy/dialects.go` defines the endpoint constants and
  `ExtractUsage(endpoint, body)`; unknown endpoints return `ok=false`.
  When no usage is reported, callers fall back to a char/4 token ESTIMATE
  (`estimateTokens`, dialects.go ~393).
- `internal/pricing.Compute(m, Tokens)` multiplies token counts by
  per-1M-token micro-unit prices (`mulDiv`). All money is int64 micro-units.
- `usage_log` (migration 0001) has token + cost columns; `store.InsertUsage`
  writes them; the Usage pages aggregate via `internal/store/usage.go`.
- The upstream `http.Client` has NO overall timeout (proxy.go ~101:
  "generations may run for many minutes") — slow image engines already fit.
- Latest migration is 0034.

## Approach

- **Route + constant:** `EpImages = "images"` in dialects.go;
  `mux.HandleFunc("POST /v1/images/generations", h.Images)`;
  `h.Images = h.handle(w, r, EpImages, true)`.
- **Image count:** new `ImageCount(endpoint, reqBody, respBody) int64` in
  dialects.go — `len(resp.data)` when the reply is a parseable image reply
  with a non-empty `data` array; else request `n` (default 1); never
  negative. The recording path (where ExtractUsage is called) stores it.
- **Tokens:** `ExtractUsage` gains an `EpImages` case for the gpt-image
  shape `usage:{input_tokens,output_tokens,total_tokens}` →
  `Tokens{Prompt, Completion}`. NO char/4 estimate for images: an image
  reply without usage meters 0 tokens (cost comes from the image line);
  the estimate fallback is skipped for this endpoint.
- **Schema (migration 0035):** `models.price_image INTEGER NOT NULL DEFAULT 0`
  (micro-units PER IMAGE — not per 1M); `usage_log.images INTEGER NOT NULL
  DEFAULT 0`, `usage_log.cost_images INTEGER NOT NULL DEFAULT 0`.
- **Pricing:** `pricing.Tokens` gains `Images int64`, `Costs` gains
  `Images int64`; `Compute` adds `images × price_image` WITHOUT the /1M
  divisor (plain overflow-guarded multiply), same saturation discipline as
  `mulDiv`. `cost_total` includes it.
- **Usage row + API:** `InsertUsage` carries images + cost_images; the
  usage detail/summary JSON gains `images` (and `cost_images` in totals)
  so the dashboard can show it; the endpoint filter already lists
  `images` automatically once rows exist.
- **Admin:** model create/patch accepts `price_image` wherever `price_in`
  is accepted (same door rules: refused on synthetic rows — the existing
  door covers it since price fields are already peer-owned-frozen);
  admin Models drawer gains the field with the unit spelled out
  ("micro-units per image").
- **Docs:** userguide section (endpoint, per-image pricing unit warning),
  README feature line, CHANGELOG line.

## Tasks

| # | task | blocked by | done |
|---|---|---|---|
| 1 | migration 0035 (price_image, usage_log.images, usage_log.cost_images) | — | ☑ |
| 2 | EpImages constant + route + handler | — | ☑ |
| 3 | ImageCount + ExtractUsage images case + no-estimate rule wired into recording | 1,2 | ☑ |
| 4 | pricing: Images fields + Compute line (no /1M) | 1 | ☑ |
| 5 | InsertUsage + usage JSON carry images/cost_images | 1,4 | ☑ |
| 6 | admin door + drawer field for price_image | 1 | ☑ |
| 7 | Go tests: passthrough byte-faith (stub upstream, incl. multi-MB b64), images=1/n>1/data-length precedence, usage-tokens recorded when present and absent-when-not (no estimate), cost math incl. overflow saturation, fed image refusal (serve gate + hub transit refuse the image path even when the local mux would serve it; local non-fed image call unaffected), door matrix | 3,4,5,6 | ☑ |
| 8 | JS pins (drawer field, unit copy) + Usage page images column (JSON-only, see Open questions) | 5,6 | ☑ |
| 9 | docs + CHANGELOG | all | ☑ |

## Verification

- [x] `make ci` green (Go + node:test pins).
- [x] Stub-upstream end-to-end test: POST /v1/images/generations → reply
    with `data:[{b64_json}]` + `usage` → usage row has images=1, tokens
    recorded, cost = images×price_image + token costs; reply bytes pass
    through unchanged (compare body hash).
- [x] Multi-MB b64 reply (≥5 MB) arrives intact (no truncation).
- [x] DALL-E-3 shape (no usage block): images recorded, tokens 0, NO
    char/4 estimate on the row.
- [x] n=3 with data length 3 → images=3; malformed reply → falls back to
    request n (default 1).
- [x] Fed refusal: a Req frame for `/v1/images/generations` (also with
    `?query`/`#fragment`) gets `path not served over the federation` on
    both the serve gate and hub transit — even when the local mux would
    serve it; a local (non-fed) image call on the same relay still works
    (pinned in fed tests).
- [x] price_image on a synthetic (peer://) row stays refused (existing door
    message).
- [x] Leak scan of added lines empty.

## Decisions

| # | decision | why | alternatives considered |
|---|---|---|---|
| 1 | `price_image` is micro-units PER IMAGE | images are discrete; a per-1M unit would make every realistic price a fraction | per-1M like tokens (rejected: 10⁶-scaled fractions), per-size/quality tiers (rejected for v1: no engine in the fleet needs tiers yet) |
| 2 | image count from RESPONSE data length, request n as fallback | the reply is what the client got; n lies when the engine returns fewer | trust n always (rejected: lies on partial replies) |
| 3 | no token ESTIMATE for images | an image reply without usage is a real 0-token billable image event; estimating prompt chars/4 invents tokens | estimate anyway (rejected: phantom tokens in the ledger) |
| 4 | federation EXPLICITLY refuses image paths: `runServed` and `transitFrame` gate `/v1/images/generations` (query/fragment stripped) with the existing `path not served over the federation` refusal | image bodies are large and unbudgeted for tunnels, and the transit meter never names the endpoint — serving would move large unbilled MBs between relays. Amended after parent code-check: the original "endpointFromPath untouched answers `""` → refusal" premise was wrong (that map only skips metering; the serve gate is the `/v1/` prefix check, so a both-sides-new federation would silently SERVE image frames) | forward like chat (rejected: needs frame-size work, separate ticket); rely on the meter-map gap (rejected: silently serves, meters nothing) |
| 5 | reuse `handle()` unchanged | auth/buckets/red-limit/selection all apply for free, same as Embeddings | bespoke handler (rejected: forks the pipeline) |

## Open questions

- Should the Usage page gain a visible Images column in v1 or is the JSON
  field enough? (Builder: implement the column if the existing table makes
  it a one-liner; otherwise JSON-only and note it here.)
  - **Resolved (builder):** JSON-only in v1. It is not a one-liner: the
    Usage page has TWO tables (summary groups + per-request detail) each
    needing a header cell, a body cell, the day/user/key/model roll-up
    copy, and the ≤720px column-shed rules — plus pins for all of it. The
    store JSON now carries `images` on every detail row and
    `images`/`cost_images` on summary totals/groups, so the column is a
    pure UI follow-up whenever it is wanted.

## Changelog

- 2026-12-02 — plan created.
- 2026-12-02 — Decision #4 amended after parent code-check:
  `fedEndpointFor` only drives transit METERING (`""` = no ledger row,
  never a refusal; the serve gate is the `/v1/` prefix check), so the
  original "untouched mapper ⇒ refusal" premise was wrong — a both-sides-
  new hub would have SERVED spoke-forwarded image frames while skipping
  fairness metering. Image paths are now explicitly refused in `runServed`
  and `transitFrame`; Tasks row 7 and the Verification bullet updated to
  the refusal tests.
