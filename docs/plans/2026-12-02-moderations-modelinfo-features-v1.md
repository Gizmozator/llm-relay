# Plan: Moderations + GET /v1/models/{id} + the features enum

- **Status:** active
- **Owner:** maintainer
- **Started:** 2026-12-02
- **Issue:** #122
- **Supersedes / superseded by:** —

## Goal

Complete the standard surface and make it self-describing. `POST
/v1/moderations` passes through like any JSON endpoint (input text estimated,
completion 0); `GET /v1/models/{id}` answers the single-model fetch SDKs
call (today it 404s while the list works); and a FEATURE enum derived from
the mux's own registrations advertises on `/api/info` what THIS relay
serves — registered ⇒ advertised, nothing hand-synced. This ticket is LAST
in the wave so the enum enumerates the complete surface in one pass.

## Non-goals

- No new columns, no migration.
- The modality enum (#119) and the feature enum stay DISTINCT concepts
  (what a MODEL does vs what a RELAY serves) — shared vocabulary where they
  overlap, no shared code.
- Output-side anything for moderations (the reply is the engine's verdict).

## Current state

- Mux (proxy.go ~125-140): plain `mux.HandleFunc` lines; no feature
  declaration anywhere. Generation routes: chat, completions, responses,
  messages, embeddings, images ×3, audio ×3 (+ moderations incoming).
  Non-generation GETs: /v1/models, /v1/notices, /v1/agent-guide.
- `handle()` metering switch already has per-endpoint honesty rules
  (EpImages no-estimate, audio per-direction) — moderations joins as
  "input IS text" like speech.
- `fedEndpointFor` (fed/serve.go) names ONLY chat/completions/messages/
  embeddings; the serve gate is HasPrefix "/v1/" — a tunneled path it does
  not name would be SERVED UNMETERED (no fairness row). Media avoids this
  via explicit `fedMediaRefused` (MediaPaths). `/v1/moderations` must not
  become the unmetered hole — named refusal required (builder verifies the
  refusal actually fires before the local handler, pin per path).
- `Models` handler (proxy.go ~255): authKey → ListPublicCatalog → pubModel
  entries (sizing trio + #119 modality arrays + ranges for groups).
- `/api/info` = api.Server.Info (api.go ~500, session auth): additive JSON
  (flags appear only when ON — old clients unaffected). api.Server has no
  view of the proxy today; main.go wires both.

## Approach

- **Feature enum (internal/proxy):** `Feature` string type + constants
  `chat, completions, responses, messages, embeddings, images, audio,
  moderations`. The mux wiring becomes the authority: a registration table
  `[]routeFeature{{"POST /v1/chat/completions", h.Chat, FChat}, …}` drives
  BOTH `mux.HandleFunc` and `Features() []string` (sorted, deduped — audio
  ×3 and images ×3 collapse to one member each). GET routes declare
  nothing (the enum enumerates generation capabilities). A route in the
  table without a feature is a compile error (struct field), a hand-added
  `mux.HandleFunc` outside the table is caught by the pin (below).
- **`/api/info` gains `features: [...]`:** main.go wires
  `apiSrv.Features = proxyHandler.Features()` (or equivalent one-liner at
  the existing wiring site); Info emits it ALWAYS (a stable baseline, unlike
  the ON-only flags). Additive: no existing field changes.
- **`POST /v1/moderations`:** `EpModerations = "moderations"`, route via
  `handle(w, r, EpModerations, true)`. Metering: ExtractUsage first
  (engines that report usage win — same law everywhere); fallback =
  EstimateTokens over the request's `input` field text (string OR
  string-array — OpenAI allows both), Completion 0, estimated=true; the
  reply never hits completionTextStats (it is a verdict JSON, not content).
  Fed: named refusal — extend the refusal concept honestly: the invariant
  is "a /v1/ path the transit meter does not name is REFUSED, not served
  unmetered". Builder chooses: fold moderations into the MediaPaths
  predicate (rename to something honest like `RefusedPaths`/`IsRefusedPath`)
  or a sibling — decision must state why, and the ?/# strip rule is shared
  either way. Pin: refusal on serve AND transit for /v1/moderations.
- **`GET /v1/models/{id}`:** mux GET route; same authKey as the list;
  ListPublicCatalog; exact-name match over the SAME entries (groups
  included — a group name resolves like the list); reply = the single
  entry object (OpenAI shape: the object, not wrapped in data[]). Miss /
  disabled / internal-hidden → OpenAI 404:
  `{"error":{"message":"The model 'x' does not exist","type":"invalid_request_error"}}`
  (builder: check whether the repo has a shared OpenAI-error writer —
  reuse it; the 404 must not leak existence of internal rows — same 404
  for unknown and hidden).

## Tasks

| # | task | blocked by | done |
|---|---|---|---|
| 1 | Feature enum + route table driving mux registration + Features() | — | ☑ |
| 2 | /api/info features wiring (main.go + Info) | 1 | ☑ |
| 3 | moderations: constant + route + metering rule + fed refusal | 1 | ☑ |
| 4 | GET /v1/models/{id} + OpenAI 404 | — | ☑ |
| 5 | tests: features pins (every generation route declared; advertised == registered; /api/info additive), moderations e2e (byte-faithful passthrough, input estimated incl. array form, usage-wins, fed pins serve+transit+?x=1), models/{id} matrix (hit/miss/disabled/internal-hidden/group) | all | ☑ |
| 6 | docs: userguide (moderations + models/{id} + features advertisement), api-contract (2 endpoints + /api/info field), README, CHANGELOG, plan ticks | all | ☑ |

## Verification

- `make ci` green; leak scan empty.
- Features pin: add a fake route line to the mux WITHOUT a feature (mutation) → pin red; remove one → advertised-set pin red.
- Moderations: stub e2e (reply byte-faithful, prompt = chars/4 of input text, completion 0, estimated=true; usage block wins when present); fed refusal zero-dial.
- models/{id}: entry shape byte-equal to the same entry from /v1/models (pin compares the two responses — no drift possible).
- /api/info: old fields byte-identical (pin against current shape), features sorted+stable.

## Decisions

| # | decision | why | alternatives considered |
|---|---|---|---|
| 1 | the mux registration table IS the feature source (registered ⇒ advertised) | the owner's addendum: "nothing to keep in sync by hand"; a hand-maintained list drifts the same way MediaPaths almost did (#120 ocr) | hand list + pin (rejected: two sources) |
| 2 | features emitted ALWAYS on /api/info (not ON-only like the flags) | the enum is the relay's identity, not a feature flag; clients branch on absence = old relay | ON-only (rejected: the whole point is discovery) |
| 3 | moderations refused over fed via the named-refusal pattern | fedEndpointFor does not name it → serving it tunneled = unmetered multi-kb bodies with no fairness row (the #118 invariant); refusal is honest, metering it is out of scope | add to fedEndpointFor (rejected: spoke-side moderation models are a real feature but fairness metering for a new endpoint is its own design) |
| 4 | models/{id} answers from the SAME catalog call as the list | one truth: what is listed is what is fetchable, byte-identical entries | separate query (rejected: drift between list and fetch) |
| 5 | moderations input estimate covers BOTH string and string-array input | OpenAI allows both; billing only the first element would under-bill a batch | string-only (rejected: silent under-bill) |

## Open questions

- ~~Refusal predicate naming (fold vs sibling) — builder chooses, cites.~~
  Resolved at ship: **fold + rename** to `FedRefusedPaths`/`IsFedRefusedPath`
  (see Changelog — the invariant is about fed metering, not media size, so
  one honestly-named refusal list beats a sibling pair that can drift).

## Changelog

- 2026-12-02 — plan created (ticket body + owner features-enum addendum are
  the scope law; LAST in the wave by design).
- 2026-12-02 — gate fix round (reviewer REQUEST_CHANGES + ocr): lock-step
  direction 2 was vacuous (source-pin kept the verb in the extracted path —
  one-char fix, mutation re-proven); moderations array metering now sums
  PER ELEMENT (a non-string element no longer zeroes the batch — billing
  evasion); models/{id} became the catch-all {name...} (slash names were
  listed but unfetchable); moderations `model` documented as required
  (metering needs a row); main.go now registers generation routes FROM THE
  TABLE (#126 — the full server never routed images/audio, live-verified
  404 on the hub) + TestMainGoRegistersFromTheTable pin; /api/info
  features snapshot concern closed as false positive (fresh slice per
  call, static table).
- 2026-12-02 — shipped. Refusal design (open question): **fold + rename** —
  `MediaPaths`/`IsMediaPath` became `FedRefusedPaths`/`IsFedRefusedPath`
  (fed side `fedMediaRefused` → `fedRefusedPath`) with `/v1/moderations`
  folded in: the invariant is "a /v1/ path the transit meter does not name
  is REFUSED, not served unmetered" — moderations joins on that reason, not
  on being media, so the honest name is the refusal list, and one list
  cannot drift (#120 ocr lesson). Pins: features table (declared features,
  advertised == registered, no bare `mux.HandleFunc("POST /v1/` outside
  the table, every table route routed), refused-paths lock-step, fed
  metered-or-refused over the whole table (two documented pre-existing
  exceptions: count_tokens pass-through; `/v1/responses` is NOT named by
  the transit meter — a real pre-existing fairness gap, flagged to the
  owner, out of #122 scope), moderations e2e (byte-faithful, input
  estimated incl. summed array form, usage-wins, verdict never estimated
  as completion, stream-path rule), models/{id} matrix with byte-equal
  entry pins against the list, /api/info additive pins (features always,
  empty never null).
