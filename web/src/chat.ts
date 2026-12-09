/**
 * Chat page helpers (#87) — pure leaves so node --test can pin them without
 * a DOM harness: the SSE reader, the per-reply speed math, and the cost
 * estimate. The page (pages/Chat.tsx) wires them; nothing here touches
 * storage — conversations are browser-memory only by design.
 */
import { fmtMoney } from './format.ts';

export interface ChatUsage {
  /** Prompt token count — UNDEFINED when the engine's usage chunk did not
   *  carry a usable number (#251): unknown must never coerce to 0, which in
   *  a diagnostic tool reads identically to a genuinely free reply. */
  prompt?: number;
  /** Completion token count; same unknown rule as `prompt` (#251). */
  completion?: number;
}

export interface SseChunkResult {
  /** Concatenated assistant text found in this push. */
  content: string;
  /** Reasoning ("thinking") tokens arrived in this push. Reasoning-capable
   *  engines stream `delta.reasoning_content` BEFORE any visible content;
   *  the text itself is deliberately NOT appended to `content` (the reply
   *  shows only the answer), but the flag lets the page time the first
   *  token honestly and show a "thinking…" state (#89). */
  reasoning: boolean;
  /** Usage from a final usage chunk, if one arrived in this push. */
  usage?: ChatUsage;
  /** The [DONE] sentinel arrived. */
  done: boolean;
  /** Streamed data was dropped, so the reply cannot show all of it: either
   *  the un-terminated buffer exceeded MAX_LINE_CHARS mid-stream (#140 — the
   *  upstream is not line-terminating: garbage body, runaway line), or the
   *  stream ENDED on a trailing line that never parsed and flush() dropped
   *  the fragment (#251 — it used to vanish silently). Only set when it
   *  happened. */
  dropped?: boolean;
}

export interface ChatStreamParser {
  /** Feed one decoded chunk; returns what the chunk completed. */
  push(chunk: string): SseChunkResult;
  /** End of stream: process any trailing line the buffer still holds
   *  (an upstream that closes without a final newline must not silently
   *  lose the usage chunk or the [DONE] sentinel). */
  flush(): SseChunkResult;
}

/** Cap on the un-terminated buffer (#140): a body with no newline at all
 *  (a gzipped or HTML error page fed through the reader, a runaway line)
 *  would otherwise grow buf forever and re-scan it on every push —
 *  unbounded memory plus O(n²) work on a remote-data path. Past the cap the
 *  tail is dropped and the result says so. Measured in UTF-16 code units
 *  (buf.length), the unit the buffer actually grows in. */
export const MAX_LINE_CHARS = 1_048_576;

/** Per-value sanity ceiling for wire token counts (#281): MIRRORS the
 *  server's own stored-token bound, maxRowTokens = 1_000_000_000
 *  (internal/store/usage.go, #40 — "two-plus orders of magnitude above
 *  the largest conceivable single honest request"). A count above the
 *  ceiling is REJECTED AS UNKNOWN (undefined), NEVER clamped: this page
 *  exists to expose lying backends, and rewriting 1e308 to 1e9 would
 *  fabricate a plausible lie — the sin #251 outlawed — while undefined
 *  rides the shipped honesty machinery for free (usageLabel prints the
 *  dash, replyCostMicro withholds, sessionTotals marks the sum ≥).
 *  Deliberately NOT applied to the SUM: per-value rejection composes —
 *  one absurd reply among fifty lower-bounds the total without
 *  discarding the forty-nine readable ones. Deliberately NOT
 *  MaxMemberWeight (1e12): that is the #241 bench-rate ceiling, wrong
 *  unit semantics — the token-specific quantity is the 1e9 above. */
export const MAX_USAGE_TOKENS = 1_000_000_000;

/** The TWO member texts of the chat page's drop-banner class (#279): each
 *  says streamed data was lost and why. Exported so the page cannot grow a
 *  third spelling — membership in the class IS these constants plus
 *  combineDropReasons, and both drop paths ride all three. */
export const DROP_OVERFLOW_REASON =
  'Stream carried more than 1M characters without a line break — not an SSE stream; the oversized data was dropped.';
export const DROP_TAIL_REASON =
  'The stream ended on a fragment that never parsed as a chat event — that trailing data was dropped.';

/**
 * Join two drop reasons into ONE banner text (#279). Both drop paths can
 * fire in the SAME send — a >1M un-terminated run mid-push, then a stream
 * that ends on an unparseable tail — and the banner channel holds one
 * string: an unconditional second set silently REPLACED the first reason.
 * DEDUP-JOIN: a reason already stated reads once — identity OR containment
 * (the overflow cap re-arms, so a pathological stream raises it repeatedly,
 * and a future reordering cannot compound a reason already inside the
 * banner) — distinct ones concatenate in arrival order with a single space.
 * Deliberately SCOPED to the drop class:
 * every other setError on the page keeps overwrite semantics, because
 * appending across classes would compound unrelated stories (a deadline
 * notice glued to a dropped tail) — the hazard the scoping exists to
 * avoid. Pure: node --test pins it without a DOM harness.
 */
export function combineDropReasons(prev: string, next: string): string {
  const p = prev.trim();
  const n = next.trim();
  if (p === '') return n;
  if (n === '' || p.includes(n)) return p;
  return `${p} ${n}`;
}

/** A wire token count is only a count when it is a usable non-negative
 *  number (#251) at or below the sanity ceiling (#281). Absent, null, "",
 *  booleans, NaN, ±Infinity and negatives are UNKNOWN: the old
 *  `Number(x) || 0` mapped every one of them to a readable 0 (and `true`
 *  to 1, `"1e400"` to Infinity). Stringified numbers are accepted —
 *  compat upstreams send them — and the ceiling binds that path
 *  identically. Finite non-negative floats pass through up to
 *  MAX_USAGE_TOKENS; beyond it the count is absurd-but-finite garbage
 *  (two 1e308 replies rendered the session footer "Infinity in" with both
 *  honesty flags still true, #281) and is rejected as UNKNOWN, never
 *  clamped — a clamp would fabricate a plausible lie. Every downstream
 *  consumer divides only behind a >0 guard (computeSpeeds) or clamps
 *  (estimateCostMicro). */
function tokenCount(v: unknown): number | undefined {
  const n = typeof v === 'string' && v.trim() !== '' ? Number(v) : v;
  return typeof n === 'number' && Number.isFinite(n) && n >= 0 && n <= MAX_USAGE_TOKENS
    ? n
    : undefined;
}

/**
 * Incremental parser for the SSE stream the relay forwards. Feed it decoded
 * text chunks via push; it keeps the partial line across pushes and answers
 * with what the chunk completed. Call flush() once the reader is done so a
 * final unterminated line is still parsed. It ignores SSE comments (the
 * relay's `: keepalive` lines), blank lines, and unparseable payloads (a
 * debug tool must not die on one odd engine line).
 */
export function createChatStreamParser(): ChatStreamParser {
  let buf = '';
  // `discarded`, when supplied, counts lines that LOOKED like data events but
  // failed to parse. push() ignores it (one odd engine line mid-stream must
  // not kill a debug tool — that contract predates #251); flush() reads it:
  // there the tail is the LAST thing the stream will ever say, and a fragment
  // dropped there is data loss the caller must be able to see.
  const drain = (discarded?: { count: number }): SseChunkResult => {
    let content = '';
    let reasoning = false;
    let usage: ChatUsage | undefined;
    let done = false;
    let idx: number;
    while ((idx = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, idx).replace(/\r$/, '');
      buf = buf.slice(idx + 1);
      const t = line.trim();
      if (!t.startsWith('data:')) continue; // comments (: keepalive), event:, blank
      const payload = t.slice(5).trim();
      if (payload === '[DONE]') {
        done = true;
        continue;
      }
      try {
        const j = JSON.parse(payload);
        const delta = j?.choices?.[0]?.delta?.content;
        if (typeof delta === 'string') content += delta;
        // Reasoning engines (#89): thinking deltas arrive as
        // delta.reasoning_content before any content. Two shapes exist:
        // a plain string, and — on compat upstreams — an ARRAY of content
        // parts (the shape internal/proxy's flattenContent handles
        // server-side): text parts carry `text`, Anthropic thinking
        // blocks carry `thinking`. Presence is all the flag needs; the
        // text is never appended to content. Engines echo the field as
        // "" / an empty array on final chunks — not a token.
        const rc = j?.choices?.[0]?.delta?.reasoning_content;
        if (typeof rc === 'string') {
          if (rc !== '') reasoning = true;
        } else if (Array.isArray(rc)) {
          for (const part of rc) {
            const text = part?.text;
            const think = part?.thinking;
            if ((typeof text === 'string' && text !== '') || (typeof think === 'string' && think !== '')) {
              reasoning = true;
              break;
            }
          }
        }
        const u = j?.usage;
        if (u && typeof u === 'object') {
          // Absent/corrupt counts stay UNDEFINED (#251) — never a coerced 0
          // that would read as a genuinely free reply.
          usage = {
            prompt: tokenCount(u.prompt_tokens),
            completion: tokenCount(u.completion_tokens),
          };
        }
      } catch {
        // Not JSON (or truncated): skip the line, keep the stream alive.
        // flush() counts these so a dropped tail is not silent (#251).
        if (discarded) discarded.count++;
      }
    }
    return { content, reasoning, usage, done };
  };
  return {
    push: (chunk: string) => {
      buf += chunk;
      const r = drain();
      // Cap AFTER draining: complete lines were already consumed, so what
      // remains over the cap is a tail with no newline in 1M chars — not an
      // SSE stream. Drop it instead of buffering and rescanning forever,
      // and flag the loss so the page can say so (#140).
      if (buf.length > MAX_LINE_CHARS) {
        buf = '';
        r.dropped = true;
      }
      return r;
    },
    flush: () => {
      if (buf === '') return drain(); // clean no-op
      // The tail is exactly ONE unterminated line — drain ate every '\n'.
      // Terminating it recovers content/usage/[DONE] when it parses; when it
      // does not, the catch drops the fragment, and THAT loss must not be
      // silent (#251): the counter raises the same dropped flag the overflow
      // path raises. A tail WITHOUT a `data:` prefix is indistinguishable
      // from an SSE comment/keepalive and stays ignored by design (the
      // stream still ended without [DONE], so the page's truncated marker
      // covers it — disclosed residual, #251).
      const discarded = { count: 0 };
      buf += '\n';
      const r = drain(discarded);
      if (discarded.count > 0) r.dropped = true;
      return r;
    },
  };
}

export interface ReplyTimings {
  /** Client-measured ms from request start to the first content token. */
  ttftMs: number;
  /** Client-measured ms from request start to stream end. */
  totalMs: number;
  prompt: number;
  completion: number;
}

/**
 * TTFT bookkeeping (#89): the clock stops at the first token of ANY kind.
 * Reasoning engines stream thinking deltas long before the first visible
 * character; stamping only on content made the whole reasoning phase count
 * as prefill (PP collapsed) while TG divided reasoning-inclusive
 * completion tokens by the visible-only window (inflated several-fold).
 * Returns the arrival time to record, or null when there is nothing to
 * record — no token in this chunk, or TTFT was already measured (the first
 * arrival wins, later chunks must not re-stamp it).
 */
export function firstTokenMs(
  ev: Pick<SseChunkResult, 'content' | 'reasoning'>,
  ttftMs: number,
  nowMs: number,
): number | null {
  if (ttftMs > 0) return null;
  if (ev.content === '' && !ev.reasoning) return null;
  return nowMs;
}

export interface ReplySpeeds {
  /** Generation speed: completion tokens / (total − TTFT), tokens/s. */
  tg: number | null;
  /** Prompt-processing speed: prompt tokens / TTFT, tokens/s. */
  pp: number | null;
}

/**
 * Benchmark-style speeds for one reply, computed client-side from what the
 * stream gives: client-measured TTFT/total plus the usage chunk's token
 * counts. Approximations by design (TTFT includes queue and network) — the
 * chat page is a debug tool, and a ballpark PP/TG is what "is this box
 * actually fast" needs. Every division is guarded: missing timings or zero
 * tokens answer null (never Infinity, never NaN). A zero/absent TTFT (no
 * content token was ever parsed) yields null TG too — without a measured
 * first-token time the "generation window" would silently include prefill,
 * flattering the number the comment promises. With #89 the TTFT is stamped
 * on the first token of any kind, so for reasoning models the generation
 * window covers the reasoning phase too — which is honest, because
 * completion_tokens include those reasoning tokens.
 */
export function computeSpeeds(t: ReplyTimings): ReplySpeeds {
  const genMs = t.totalMs - t.ttftMs;
  const tg = t.completion > 0 && t.ttftMs > 0 && genMs > 0 ? (t.completion * 1000) / genMs : null;
  const pp = t.prompt > 0 && t.ttftMs > 0 ? (t.prompt * 1000) / t.ttftMs : null;
  return { tg, pp };
}

/** Minimal shape the list helpers below need (kept structural so the page's
 *  ChatMsg satisfies it without an import cycle). */
export interface ChatMsgLike {
  role: string;
  content?: string;
  truncated?: boolean;
  thinking?: boolean;
}

/**
 * Patch the trailing assistant message, or no-op (same array reference)
 * when the list is empty or its last entry is not an assistant message —
 * a stream that outlived a Clear or a re-render must never write into
 * index -1 or replace some other turn.
 */
export function patchLastAssistant<T extends ChatMsgLike>(msgs: T[], make: (last: T) => T): T[] {
  if (msgs.length === 0) return msgs;
  const last = msgs[msgs.length - 1];
  if (!last || last.role !== 'assistant') return msgs;
  const next = [...msgs];
  next[next.length - 1] = make(last);
  return next;
}

/**
 * Raise the thinking… indicator on the trailing assistant message (#89 fix
 * round): returns the SAME array when the flag is already up. A reasoning
 * engine streams thinking deltas by the thousand; re-rendering the whole
 * transcript (new array identity, scroll effect) for a state that cannot
 * change is pure waste. The content-append path clears the flag, so a
 * later turn still gets its first patch.
 */
export function markThinking<T extends ChatMsgLike>(msgs: T[]): T[] {
  const last = msgs[msgs.length - 1];
  if (!last || last.role !== 'assistant' || last.thinking === true) return msgs;
  return patchLastAssistant(msgs, (m) => ({ ...m, thinking: true }));
}

/**
 * Roll back the in-flight turn after a failed request: only an EMPTY
 * assistant placeholder is removed together with the user message. If
 * content already streamed before the failure, the partial answer was
 * really generated (and metered) — it stays, marked truncated, instead of
 * vanishing from the transcript.
 */
export function rollbackTurn<T extends ChatMsgLike>(msgs: T[]): T[] {
  if (msgs.length < 2) return msgs;
  const last = msgs[msgs.length - 1];
  if (last.role !== 'assistant') return msgs;
  if ((last.content ?? '') === '') return msgs.slice(0, -2);
  return patchLastAssistant(msgs, (m) => ({ ...m, truncated: true }));
}

/**
 * Cost estimate in micro-currency for one reply at the catalog prices
 * (same rounding as the relay's billing: per-component half-up over
 * price-per-1M). The user's price multiplier is admin-only and never
 * reaches the browser, so this is the catalog-price estimate — the same
 * number the Models page advertises.
 */
export function estimateCostMicro(
  priceIn: number,
  priceOut: number,
  prompt: number,
  completion: number,
): number {
  // Inputs arrive from a remote usage chunk and the catalog: a non-finite or
  // negative value would render "≈ NaN EUR" in the transcript (and Math.round
  // only rounds half-up for positives, so the billing-parity claim above
  // needs non-negative operands). Clamp before dividing.
  const n = (v: number) => (Number.isFinite(v) && v > 0 ? v : 0);
  const inCost = Math.round((n(prompt) * n(priceIn)) / 1e6);
  const outCost = Math.round((n(completion) * n(priceOut)) / 1e6);
  // The sum too: two finite-but-huge components each pass the input clamp
  // and add past Number.MAX_SAFE_INTEGER (or to Infinity), which would
  // render as a garbage or "Infinity" money string (#141 review).
  return Math.min(inCost + outCost, Number.MAX_SAFE_INTEGER);
}

/** A model is free when the catalog price is zero on BOTH sides (#89 fix
 *  round): "free" must come from the price, never from the rounded
 *  estimate — a paid model with a short reply also rounds to 0 micro. */
export function isFreeModel(priceIn: number, priceOut: number): boolean {
  return priceIn === 0 && priceOut === 0;
}

/**
 * Cost label for one reply (#89): a free model reads "free" instead of the
 * meaningless "≈ 0.0000 EUR"; anything else keeps the money format used
 * everywhere else in the dashboard — including a paid model whose tiny
 * reply rounds to 0 micro (that one is cheap, not free).
 */
export function costLabel(costMicro: number, currency: string, free: boolean): string {
  return free ? 'free' : `≈ ${fmtMoney(costMicro, currency)}`;
}

/** Catalog-price estimate for one reply, or null when the usage chunk did
 *  not carry BOTH counts (#251): estimating from an unknown input would
 *  print a fabricated "≈ 0.0000 EUR" for a corrupt chunk — the coerced-zero
 *  reading in money clothing. null rides the page's existing costKnown
 *  pattern: the footer omits the money and marks the session not-fully-
 *  metered, the same way a group model's cost already does. */
export function replyCostMicro(
  usage: ChatUsage | null | undefined,
  priceIn: number,
  priceOut: number,
): number | null {
  if (!usage || usage.prompt === undefined || usage.completion === undefined) return null;
  return estimateCostMicro(priceIn, priceOut, usage.prompt, usage.completion);
}

/** One transcript entry the session fold reads (#251 round 2): the list
 *  helpers' minimal shape plus the settled-reply meta, so the page's ChatMsg
 *  satisfies it without an import cycle. `meta` exists only once a stream
 *  has settled or been rolled back; a retained partial carries rollbackTurn's
 *  `truncated` mark and never a meta. */
export interface SessionMsgLike extends ChatMsgLike {
  meta?: {
    /** null when the stream carried NO usage object at all (#251 round 2) */
    usage: ChatUsage | null;
    costMicro: number | null;
  } | null;
}

/** The session sums the footer prints, plus the flags that qualify them:
 *  both known flags start true and drop the moment any settled reply leaves
 *  a count unreadable — a partial sum must never print as exact (#251). */
export interface SessionTotals {
  prompt: number;
  completion: number;
  cost: number;
  costKnown: boolean;
  tokensKnown: boolean;
}

export function sessionTotals(msgs: SessionMsgLike[]): SessionTotals {
  let prompt = 0;
  let completion = 0;
  let cost = 0;
  let costKnown = true;
  let tokensKnown = true; // every reported count was readable (#251)
  for (const m of msgs) {
    if (m.role !== 'assistant') continue;
    if (!m.meta) {
      // A SETTLED reply without meta is a rollback-retained partial:
      // rollbackTurn marks exactly those `truncated`, and an IN-FLIGHT
      // placeholder never carries the mark (it is born bare and only gains
      // meta when its stream settles). Its counts were metered server-side
      // but never reached this browser, so they are UNKNOWN on BOTH axes —
      // skipping it folded a real reply into the sum as a silent 0. The
      // truncated discriminator keeps the flags churn-free: a mid-stream
      // send never transiently prints ≥ over its own placeholder. Residual,
      // stated honestly: the discriminator RIDES rollbackTurn's mark — a
      // future class of settled messages carrying NEITHER meta NOR truncated
      // would be skipped as if the turn never happened, so any new producer
      // of meta-less settled messages must set the mark (or give them meta).
      if (m.truncated) {
        tokensKnown = false;
        costKnown = false;
      }
      continue;
    }
    const u = m.meta.usage;
    if (u) {
      // An unknown count contributes 0 to the sum but marks the total a
      // LOWER BOUND (the footer prints ≥) — silently treating unreadable
      // as zero would recreate #251's defect at the aggregate level.
      prompt += u.prompt ?? 0;
      completion += u.completion ?? 0;
      if (u.prompt === undefined || u.completion === undefined) tokensKnown = false;
    } else {
      // The stream carried NO usage object at all (#251 round 2): a compat
      // engine ignoring the relay's forced include_usage, or a stream cut
      // right after content (the proxy answers 200 on clean EOF). That is
      // UNKNOWN, not zero — the same law the money path below already obeys
      // (replyCostMicro(null) withholds there); folding it into an exact
      // sum as a silent 0 would recreate #251 at the session level.
      tokensKnown = false;
    }
    if (m.meta.costMicro === null) costKnown = false;
    else cost += m.meta.costMicro;
  }
  return { prompt, completion, cost, costKnown, tokensKnown };
}

/** The per-reply token readout (#251): an unreadable count prints the house
 *  unknown dash — the same glyph fmtSpeed/fmtMs use for "no reading" —
 *  never a coerced 0 and never the literal "undefined". A diagnostic tool
 *  must be able to tell "the engine said 0" from "the engine said nothing
 *  usable"; both used to render as 0. */
export function usageLabel(usage: ChatUsage): string {
  return `${usage.prompt ?? '–'}→${usage.completion ?? '–'} tok`;
}

/** Compact one-line speed label: 1612 → "1.6k", 43 → "43". */
export function fmtSpeed(n: number | null): string {
  if (n === null || !isFinite(n)) return '–';
  if (n >= 1000) return (n / 1000).toFixed(1) + 'k';
  return String(Math.round(n));
}

/** Compact ms label: 1234 → "1.2s", 87 → "87ms". */
export function fmtMs(ms: number): string {
  if (!isFinite(ms) || ms < 0) return '–';
  if (ms >= 1000) return (ms / 1000).toFixed(1) + 's';
  return Math.round(ms) + 'ms';
}
