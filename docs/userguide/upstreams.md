# Supported upstream dialects

| Route | Dialect | Metered |
|---|---|---|
| `POST /v1/chat/completions` | OpenAI chat (streaming + tools) | yes |
| `POST /v1/completions` | OpenAI text | yes |
| `POST /v1/responses` | OpenAI Responses (Codex CLI) | yes |
| `POST /v1/messages` | Anthropic Messages (Claude Code) | yes |
| `POST /v1/messages/count_tokens` | Anthropic | pass-through |
| `POST /v1/embeddings` | OpenAI embeddings | yes |
| `POST /v1/images/generations` | OpenAI images (non-streaming JSON passthrough) | yes |
| `POST /v1/images/edits` | OpenAI images edits (multipart in, non-streaming JSON passthrough) | yes |
| `POST /v1/images/variations` | OpenAI images variations (same plumbing as edits) | yes |
| `POST /v1/audio/speech` | OpenAI TTS (JSON in, binary audio out) | yes |
| `POST /v1/audio/transcriptions` | OpenAI STT (multipart in, JSON `{text}` out) | yes |
| `POST /v1/audio/translations` | OpenAI STT (same plumbing as transcriptions) | yes |
| `GET /v1/models` | catalog listing | — |

Usage is taken from upstream `usage` reports (streaming included); a chars/4 heuristic is the
fallback and such rows are flagged `usage_estimated`. The heuristic counts all visible output
text, model reasoning (thinking) blocks included. Sessions come from the `X-Session-Id`
header or a derived conversation hash. Streams carry an SSE comment line (`: keepalive`)
roughly every 20 s of upstream silence so edge proxies (Cloudflare's ~100 s idle limit)
don't cut long prefills; compliant SSE parsers ignore comments.

## Image generation

`POST /v1/images/generations` passes the OpenAI image shape through byte-for-byte
(`{created, data:[{b64_json|url}], usage?}`), non-streamed, through the same pipeline as
every other endpoint (auth, per-key buckets, red limit, selection, recording). The usage
row records **how many images came back** — the reply's `data` length, falling back to the
request `n` (default 1) — and the tokens the upstream reports when it reports any
(gpt-image-1 does, DALL-E 3 does not). An image reply without a usage block meters
**0 tokens, not an estimate**: the image line carries the bill
([models → price per image](models.md#price-per-image)). Image traffic is **not federated**:
a peer-forwarded image request is refused over the federation tunnels
(`path not served over the federation`) — image bodies are multi-MB and unbudgeted for
tunnel bandwidth.

### Image edits and variations

`POST /v1/images/edits` (multipart: `image` file, `prompt`, optional `mask` file, `n`,
`size`, `quality`) and `POST /v1/images/variations` (multipart: `image`, `n`, `size`)
answer the **same reply shape as generations** (`{created, data:[…], usage?}`) — ticket
#121. The upload rides the same multipart plumbing as the STT endpoints: the relay resolves
the model from the `model` **form field** and forwards the upload with **only the
model-field value rewritten** to the engine's upstream name — the image and mask file parts
reach the engine byte-identical, never re-encoded.

Billing is the #118 rule unchanged: the usage row records the reply's `data` length (the
reply is what the client got), falling back to the request `n` — read from the multipart
**form field** on these endpoints — default 1, and bills `price_image` per image. An engine
`usage` block wins when present (gpt-image style engines report tokens); a no-usage reply
meters 0 tokens, never an estimate.

**Gate note**: an upload to an image endpoint IS image input — the #119 gate claims `image`
at the **endpoint** level here, so the model row must declare `image` in its input
modalities or the request answers `400 unsupported_modality` before any dial
([models → modalities](models.md)). Edits and variations traffic is **not federated**,
like every other media path.

## Audio

The three OpenAI audio endpoints ride the same pipeline (auth, per-key buckets, red limit,
selection, recording — ticket #120).

`POST /v1/audio/speech` takes the OpenAI TTS JSON (`model`, `input`, `voice`) and forwards
the engine's **binary audio reply byte-for-byte** with its own Content-Type. The usage row
bills the **input text**: prompt tokens = a chars/4 estimate of the request's `input`
field, completion **0** — binary audio carries no token truth, and the text estimator
never runs over audio bytes (that would be a lie, not an estimate).

`POST /v1/audio/transcriptions` and `POST /v1/audio/translations` take a **multipart
upload** (audio file + `model` form field) and answer the engine's JSON `{"text": …}`.
The relay resolves the model from the form field and forwards the upload with **only the
model-field value rewritten** to the engine's upstream name — every other byte (boundaries,
part headers, file content) reaches the engine byte-identical; the upload is never
re-encoded. The usage row bills the reply's `text` as an estimated **completion** and
prompt **0**: audio duration is not measured at the proxy, so it is not guessed. Until a
duration probe exists, **set `price_in = 0` on STT rows** — the input side carries no
billable number.

On all three endpoints an engine that reports a `usage` block wins over these rules (same
precedence as every other dialect), and such rows are not flagged `usage_estimated`.
Caps: the shared **64 MiB** body cap bounds an upload (`413` above it) and a binary reply
over 64 MiB answers `502` like any oversized response. The two STT endpoints claim
**audio input at the endpoint level** in the modality gate: a model row that does not
declare `audio` input answers `400 unsupported_modality` before any dial — discovery
auto-detects whisper-style rows as audio-capable ([models → modalities](models.md)).
Audio traffic is **not federated**: like images, the audio paths are refused over the
federation tunnels (`path not served over the federation`).
