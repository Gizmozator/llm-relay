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
