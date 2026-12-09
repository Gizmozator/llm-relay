# Chat page

An ephemeral playground for **testing backends** and chatting with served
models straight from the dashboard — no API key to mint or paste. It is a
debug tool first: "does bob's box actually answer", "is that federated
model alive", "how fast is this pool" — casual chatting second.

Switch: `CHAT_PAGE` (default on). Off, the endpoints answer 404 like they
never existed and the nav entry hides.

## How it works

Pick three things and type:

- **Usage counted to:** one of your own API keys. This is an *attribution
  tag*, not access control — keys are your usage-tracking labels, and every
  model you can see works with any of your keys. Metering runs like normal
  traffic (fairness ledger, red limits and the key's own rate limits all
  apply). Usage rows carry `endpoint=chat` — the same tag ordinary
  `/v1/chat/completions` API traffic uses, so the endpoint alone does not
  isolate playground rows in History. A dedicated key named `test` does:
  picking it here keeps chat usage out of your apps' numbers entirely.
- **Model:** every model this relay shows you (the same list as the Models
  page — public models, groups, and federated ones marked `(fed)`).
- **Pin backend** (optional, when the model has backends you may pin):
  forces the reply to a specific machine — your own backends for
  users, any backend for admins. For a group it restricts the pool to that box;
  the reply line then proves which box actually served.

Each turn streams token by token, and the browser resends the whole
conversation every turn — the server keeps no conversation state.

## The diagnostics line

Under every reply:

```
bob-box · 1.2s to first token · PP 1.6k t/s · TG 43 t/s · 312→188 tok · ≈ 0.004 €
```

- **served-by** — the backend that actually answered. For a pool that
  exposes its members (a provider pool) this is the member's box the routing
  picked or your pin forced; for a pool with hidden membership it is the pool
  name — who is inside a hidden pool stays the operator's business.
- **to first token** — client-measured time to the first token of any kind
  (visible text *or* reasoning).

PP and TG are measured in the browser and include queue and network time;
while a reasoning model is still thinking (its thinking tokens stream before
the answer), the reply shows a muted *thinking…* so a long wait is visibly
explained rather than a frozen bubble.
- **PP / TG** — benchmark-style speeds computed from the timings and the
  usage chunk: prompt tokens / TTFT and completion tokens / generation
  time. Approximations by design (TTFT includes queue and network) —
  enough to compare boxes, not to certify them.
- **tokens and ≈ cost** — per reply, plus a running session total in the
  footer. The cost is the catalog-price estimate (the Models page prices);
  group models bill by the member that served, so their cost shows only
  when the model is a plain row. A token count the engine sent in a shape
  that is not a usable count reads `–`, never `0` — unparseable, negative
  or non-finite, or past the sanity ceiling that mirrors the relay's own
  stored-meter cap (one billion tokens per row); an absurd count is
  rejected as unknown, never clamped to a plausible lie. Unknown and
  genuinely free must not look alike in a diagnostic tool — and that
  reply's cost estimate is withheld rather than fabricated from nothing.
  A session total is marked `≥` (a lower bound, not the session's number)
  whenever any reply it covers cannot be proven exact: an unreadable or
  implausible count, a stream
  that carried no usage object at all (a compat engine ignoring
  `include_usage`, or a connection cut right after the content), or a
  partial reply kept from a failed turn. A stream that closes on a trailing
  fragment which never parses as a chat event gets a banner saying that
  data was dropped, instead of ending quietly. What stays unknowable: the
  dash says the count could not be read — it cannot recover what the engine
  actually counted.

## Privacy

Conversations are **not saved anywhere**: they live in the browser tab and
a reload (or Clear) erases them. The relay records what it always records —
meters (tokens, cost, model, status, latency) — never message content.
This is the same stance as the rest of the relay → [privacy](privacy.md).

## Notes

- The chat dispatch runs through the full proxy pipeline in-process:
  selection, admission queue, fairness, streaming and metering behave
  exactly as for API-key traffic. Chat traffic is real traffic.
- When every backend of the picked model fails to answer, the error banner
  says **why**, per attempt: the failure class (connection refused, i/o
  timeout, DNS, TLS) and — where you could already see them — the backend
  names: a plain model's box, or the members of a pool that exposes them
  (`upstream unavailable — halogen: connection refused (is the engine
  running?)`). A pool with hidden membership lists the classes only
  (`tried 2 candidates: connection refused, i/o timeout`) — who is inside a
  hidden pool stays the operator's business. Ordinary API traffic always
  gets the generic phrase (#101).
- Long conversations resend their whole context every turn, so prompt
  tokens grow quadratically — the footer totals are there so you notice.
- Revoked keys are not offered; a key revoked mid-session is refused.
- Two deadlines guard a turn, and they mean different things. Once the
  reply's headers have arrived the relay keepalives the stream (a comment
  at least every 20 s while the model works), so going completely silent
  for over two minutes MID-reply means the connection is dead — it stops
  with a stall message. An actually-working model is never cut off
  mid-generation, however long it runs. Before the first byte, nothing is
  keepalived: the request may be legitimately queued behind a busy model
  (the server caps that wait at five minutes), so the browser gives up
  only after six minutes with no answer and says so, rather than hanging
  forever. An expired session mid-chat logs you out like everywhere else
  in the dashboard → [sessions](sessions.md).
