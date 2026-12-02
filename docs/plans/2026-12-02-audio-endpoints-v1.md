# Plan: Audio endpoints — speech, transcriptions, translations (multipart passthrough)

- **Status:** active
- **Owner:** maintainer
- **Started:** 2026-12-02
- **Issue:** #120
- **Supersedes / superseded by:** —

## Goal

The three OpenAI audio endpoints ride the relay like everything else: auth,
buckets, red limit, selection, metering, the #119 input gate. The real work is
**multipart**: the model-resolution peek must read the `model` FORM FIELD, and
the audio file must reach the engine as the exact bytes the client sent.
Metering is honest per direction: TTS bills the text it received, STT bills the
text it produced, and binary audio never touches the chars/4 estimator.

## Non-goals

- Per-audio-second pricing (no duration probe; ticket open question — v1 is
  input-only for TTS, output-text-only for STT).
- Federation of audio traffic (explicit refusal, #118 pattern).
- Streaming/WebSocket realtime voice (different transport entirely).
- Duration parsing of uploaded audio (container headers — deliberately not
  guessed).
- New pricing dimensions, new UI (audio models are ordinary model rows; the
  dashboard renders endpoint strings dynamically — verified, no enum).

## Current state

- `handle()` (proxy.go ~330) buffers the body (64 MiB cap), JSON-peeks
  `model`/`stream`, resolves the target, gates (#119), admits, dials. A
  multipart body currently dies at the peek ("missing or invalid 'model'
  field").
- Upstream request hardcodes `Content-Type: application/json` (proxy.go:667) —
  multipart forwarding must carry the client's original Content-Type (the
  boundary lives there).
- `rewriteBody` (proxy.go:1284) is JSON-only: unmarshal → set `model` →
  re-marshal. A multipart body unmarshals to nothing → returned untouched —
  which means the engine would receive the client's PUBLIC name, wrong for
  groups (member upstream name) and renamed rows.
- EpImages precedent (#118): explicit no-estimate rule per direction
  (proxy.go ~838-855), `ImageCount`, fed refusal `fedImageRefused`
  (fed/serve.go:1051, strips `?`/`#`, gates `runServed` + `transitFrame`).
- `ExtractUsage(endpoint, body)` (dialects.go:28): no usage block → ok=false →
  caller's estimator fallback.
- #119 gate: `modalityGate(endpoint, body, tgt)` (proxy.go:459); multipart body
  fails open (unparseable claims nothing).
- Modalities already cover audio: heuristics seed whisper→in:audio,
  tts/-audio/speech→out:audio (#119).

## Approach

- **Endpoints:** `EpSpeech = "speech"`, `EpTranscriptions = "transcriptions"`,
  `EpTranslations = "translations"` (dialects.go, beside EpImages). Routes
  `POST /v1/audio/speech|transcriptions|translations` → handlers that call
  `handle(w, r, Ep*, true)` (metered, non-stream-capable — the bool is the
  metered flag, same as Images).
- **Form-aware peek:** when the request Content-Type starts with
  `multipart/form-data`, parse the buffered bytes with `multipart.NewReader`
  (from `bytes.NewReader(body)` — the body is already fully buffered), read
  ONLY the non-file field named `model` (bounded read, e.g. 256 B), ignore
  file parts without buffering them separately. No `model` field or an
  unparseable multipart → 400 (same envelope as the JSON peek failure).
  `peek.Stream` stays false for audio.
- **Forwarding (Decision 1):** for the two multipart endpoints the upstream
  body is the ORIGINAL bytes with ONLY the `model` field value surgically
  spliced to the candidate's upstream name (`spliceMultipartModel`): locate
  the part whose Content-Disposition says `name="model"` (not a file),
  replace the value bytes between its blank line and the next boundary
  delimiter. Every other byte — boundaries, headers, file content — is
  byte-identical. If the structure is ambiguous (zero or 2+ model fields,
  malformed headers) forward the original bytes untouched (honest fallback:
  the engine gets what the client sent). The upstream request carries the
  client's original `Content-Type` header verbatim (boundary!). Speech is
  plain JSON: `rewriteBody` handles its model swap as usual.
- **Metering (per direction, mirrors #118's honesty):**
  - `ExtractUsage` first for all three (an engine that DOES report usage is
    authoritative — Decision 4).
  - **speech** fallback: Prompt = text estimate of the request's `input`
    field (chars/4 — the input IS text), Completion = 0, estimated=true. The
    binary reply NEVER reaches `completionTextStats` (chars/4 over MP3 bytes
    is a lie — Decision 3).
  - **transcriptions/translations** fallback: Completion = text estimate of
    the response's `text` field, Prompt = 0 (audio duration not measurable —
    not guessed), estimated=true.
  - No new pricing dimensions: TTS bills `price_in` on the estimated prompt,
    STT bills `price_out` on the estimated completion. Docs recommend
    `price_in = 0` for STT rows until a duration probe exists.
- **Federation:** generalize the named refusal — `fedImageRefused` becomes
  (or gains a sibling) `fedMediaRefused` covering `/v1/images/generations`
  and the three `/v1/audio/*` paths, same `?`/`#` strip rule, same two gates
  (`runServed` + `transitFrame`), per-path refusal pins. `fedEndpointFor`
  gains nothing (refused before metering).
- **#119 gate claim (Decision 5):** transcriptions and translations CLAIM
  audio input at the endpoint level — a multipart upload to an STT endpoint
  is audio regardless of what any scanner can parse. `modalityGate` gets an
  endpoint switch before the body scanners: those two endpoints carry
  `{audio}`; speech claims nothing (its input is text; text is never
  blocked). A text-only model on an STT endpoint gets the same
  `400 unsupported_modality` before any dial.
- **Response path:** binary speech replies ride the existing buffered path
  (Content-Type forwarded via `ct`); `rewriteRespModel` must no-op on binary
  (JSON unmarshal fails → original bytes — pin it). Response > 64 MiB →
  existing 502 rule; document the cap.

## Tasks

| # | task | blocked by | done |
|---|---|---|---|
| 1 | endpoint constants + routes + handlers | — | ☑ |
| 2 | form-aware peek + original-Content-Type forwarding + spliceMultipartModel | 1 | ☑ |
| 3 | metering rules per endpoint (ExtractUsage-first, speech in-only, STT out-text, no binary estimator) | 1 | ☑ |
| 4 | fed refusal (media paths, serve + transit, per-path pins) | 1 | ☑ |
| 5 | gate endpoint-level audio claim + matrix tests | 1 | ☑ |
| 6 | tests: e2e stub per endpoint (byte-faithful binary, multipart byte-identity of file parts, model splice, metering matrix, zero-dial gate), fed pins, mutation-check all new pins | all | ☑ |
| 7 | docs: userguide audio section (per-endpoint billing + caps), README line, CHANGELOG, plan ticks | all | ☑ |

## Verification

- `make ci` green; leak scan empty.
- Peek matrix: multipart with model field (resolved), missing model (400),
  malformed multipart (400), JSON speech unchanged.
- Splice matrix: file part bytes byte-identical upstream (stub hashes them),
  model field = upstream name (renamed row + group member), ambiguous
  structure → original bytes, Content-Type boundary preserved.
- Metering matrix: speech (usage found wins; no usage → prompt est/0,
  estimated, no binary lie — assert usage_log completion 0 and the estimator
  never saw MP3 bytes), STT (text field estimated as completion, prompt 0).
- Gate: STT endpoint + text-only row → 400 zero-dial; audio-declared row →
  passes; speech + text-only row → passes (text never blocked).
- Fed: each of the 3 audio paths refused on serve AND transit, incl. the
  `?x=1` strip.

## Decisions

| # | decision | why | alternatives considered |
|---|---|---|---|
| 1 | multipart forwarded as original bytes with ONLY the model-field value surgically spliced; ambiguous structure → untouched original | groups must send the member's upstream name and renamed rows must work, but re-encoding multipart risks corrupting file bytes (#31 lesson: never re-encode what you meter/forward) | forward client's string verbatim (rejected: group routing sends the GROUP name to the member engine — silent breakage); full re-encode (rejected: the ticket forbids it, and boundary rewrites are a corruption trap) |
| 2 | TTS bills input text only (prompt = estimate of `input`, completion 0) | ticket default: local engines report no audio-out token truth; inventing output tokens is worse than billing only what is known | per-second price (rejected: no duration signal yet) |
| 3 | STT bills response `text` as completion, prompt 0 | the produced text is real and measurable; the input audio duration is not — not guessed | chars/4 over uploaded bytes (rejected: bytes are not text) |
| 4 | an engine-reported usage block always wins over the per-endpoint rules | same precedence as every other dialect: authoritative beats estimate | always estimate (rejected: throws away real numbers) |
| 5 | transcriptions/translations claim audio at the ENDPOINT level in the #119 gate | a multipart upload to an STT endpoint is unambiguously audio input; the JSON scanner cannot (and need not) parse multipart to know it | leave multipart failing open (rejected: the gate would silently not cover the one endpoint class that is always non-text) |
| 6 | one named-refusal function for images + audio over the fed tunnel | one honest "media is not federated" statement instead of two drifting predicates | sibling functions (rejected: they would drift on the `?`/`#` strip rule) |

## Open questions

- None blocking. (Duration probe / per-second pricing is a future ticket.)

## Changelog

- 2026-12-02 — plan created (ticket body is the scope law; multipart peek +
  byte-faithful forward + per-direction metering honesty are the core).
- 2026-12-02 — shipped (tasks 1–7): endpoint constants/routes/handlers,
  form-aware peek + `spliceMultipartModel` + original-Content-Type
  forwarding, per-endpoint metering on both buffered and stream paths
  (ExtractUsage-first), `fedMediaRefused` (one predicate for images +
  audio, serve + transit), endpoint-level audio claim in the #119 gate,
  e2e matrices (peek / splice byte-identity / metering / zero-dial gate /
  fed per-path) + mutation checks, userguide + api-contract + README +
  CHANGELOG. No deviations from the Decisions table.
