// #251 pins: chat-stream parser honesty — (C.151) a stream that ends on an
// unparseable fragment must SAY the tail was dropped instead of losing it
// silently, and (C.152) a usage chunk with absent/corrupt token counts must
// stay UNKNOWN instead of coercing to 0, which in a diagnostic tool renders
// identically to a genuinely free reply.
//
// BEHAVIOR-FIRST: the parser is a pure leaf, so both defects are proven with
// crafted SSE chunk sequences, not source shape. The helpers this ticket
// adds (usageLabel, replyCostMicro) do not exist pre-fix, so the module is
// imported as a NAMESPACE: the file still LOADS before the fix and the
// defect arms fail on assertions (real RED) instead of dying at link time.
// The chatPolicy246.test.ts precedent covers the JSX-only wiring with
// source-shape pins; BLIND SPOTS (disclosed, same discipline): the pins
// prove the wiring exists under stable identifiers and the flag is TIED to
// the setError call, but they cannot execute the component — the render
// decision itself is unit-tested through the extracted helpers.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import * as chat from './chat.ts';

const { createChatStreamParser, MAX_LINE_CHARS } = chat;

const page = readFileSync(new URL('./pages/Chat.tsx', import.meta.url), 'utf8');

const delta = (text: string) => `data: {"choices":[{"delta":{"content":"${text}"}}]}\n\n`;

// ---- C.151: flush-truncation honesty --------------------------------------

test('#251 flush flags an unparseable trailing line as dropped, not silent loss', () => {
  // The connection dies mid-line: the tail looks like a data event but never
  // parses. Pre-fix, flush() drained it into the catch and returned a clean
  // result — the fragment vanished with no signal anywhere on the result.
  const p = createChatStreamParser();
  const mid = p.push(delta('hi') + 'data: {"choices":[{"delta":{"cont');
  assert.equal(mid.content, 'hi'); // the complete line before the cut is safe
  const tail = p.flush();
  assert.equal(tail.dropped, true); // RED pre-fix: the flag does not exist on flush
  assert.equal(tail.content, ''); // the cut fragment yields no text
  assert.equal(tail.done, false);
});

test('#251 flush flags a usage chunk cut mid-JSON — the diagnostics line must not pretend', () => {
  // Same dead-connection shape landing on the USAGE line: pre-fix the
  // reply would render with no usage at all and no hint that a usage chunk
  // was actually streaming when the connection died.
  const p = createChatStreamParser();
  p.push(delta('part'));
  p.push('data: {"usage":{"prompt_tokens":12,"completion_');
  const tail = p.flush();
  assert.equal(tail.dropped, true); // RED pre-fix
  assert.equal(tail.usage, undefined);
});

test('#251 flush never cries wolf: clean endings carry no dropped flag', () => {
  // Honesty in BOTH directions — the flag must stay absent when nothing was
  // lost, or the page would banner a healthy stream.
  // (a) an unterminated but VALID usage line: recovered, no drop.
  const a = createChatStreamParser();
  a.push(delta('x'));
  a.push('data: {"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":4}}');
  const ta = a.flush();
  assert.deepEqual(ta.usage, { prompt: 9, completion: 4 });
  assert.equal(ta.dropped, undefined);
  // (b) an unterminated [DONE]: recovered sentinel, no drop.
  const b = createChatStreamParser();
  b.push(delta('x'));
  b.push('data: [DONE]');
  const tb = b.flush();
  assert.equal(tb.done, true);
  assert.equal(tb.dropped, undefined);
  // (c) a keepalive comment tail: ignored by design, NOT a drop.
  const c = createChatStreamParser();
  c.push(delta('x'));
  c.push(': keepalive');
  const tc = c.flush();
  assert.equal(tc.dropped, undefined);
  assert.equal(tc.content, '');
  // (d) an empty buffer: the clean no-op path stays key-for-key identical.
  const d = createChatStreamParser();
  d.push(delta('x'));
  d.flush();
  const td = d.flush();
  assert.deepEqual(
    { ...td, usage: td.usage ?? null },
    { content: '', reasoning: false, usage: null, done: false },
  );
});

test('#251 an over-cap push keeps the complete lines that preceded the junk', () => {
  // Refutation pin for C.151's first claim: the cap is checked AFTER the
  // drain, and the drain consumes every '\n' — so the discarded remainder
  // provably holds NO complete line. A valid leading line must survive the
  // overflow push, the junk must be flagged, and the parser must recover.
  const p = createChatStreamParser();
  const out = p.push(delta('kept') + 'x'.repeat(MAX_LINE_CHARS + 1));
  assert.equal(out.content, 'kept');
  assert.equal(out.dropped, true);
  const next = p.push(delta('after'));
  assert.equal(next.content, 'after'); // buffer reset: the parser is not wedged
  assert.equal(next.dropped, undefined);
});

// ---- C.152: unknown must not coerce to zero -------------------------------

test('#251 an absent token count stays unknown, never becomes 0', () => {
  // The usage chunk arrived; only completion_tokens is present. Pre-fix the
  // missing prompt coerced through Number(undefined)||0 to 0 — in the
  // diagnostics line "0→12 tok" reads as a genuinely free reply.
  const p = createChatStreamParser();
  const out = p.push('data: {"choices":[],"usage":{"completion_tokens":12}}\n\n');
  assert.ok(out.usage, 'the usage chunk itself must still be reported');
  assert.equal(out.usage.prompt, undefined); // RED pre-fix: 0
  assert.equal(out.usage.completion, 12);
});

test('#251 corrupt, negative and non-numeric counts are unknown too; stringified numbers survive', () => {
  // Every shape the old `Number(x) || 0` silently rewrites:
  //   "abc"→0, null→0, ""→0, true→1(!), "NaN"→0, "1e400"→Infinity(!),
  //   -5→-5 (renders "-5→…"). Only a usable non-negative number is a count.
  const cases: [string, number | undefined][] = [
    ['"abc"', undefined],
    ['null', undefined],
    ['""', undefined],
    ['true', undefined],
    ['{}', undefined],
    ['"NaN"', undefined],
    ['"1e400"', undefined],
    ['-5', undefined],
    ['123', 123],
    ['"456"', 456], // compat upstreams stringify numbers
    ['0', 0],
    ['2.5', 2.5], // finite non-negative floats pass through, unguarded below
  ];
  for (const [wire, want] of cases) {
    const p = createChatStreamParser();
    const out = p.push(`data: {"choices":[],"usage":{"prompt_tokens":${wire}}}\n\n`);
    assert.ok(out.usage, `usage chunk for ${wire} must be reported`);
    assert.equal(out.usage.prompt, want, `prompt_tokens:${wire}`);
  }
});

test('#251 a genuinely zero count stays zero — unknown must not swallow free', () => {
  // Honesty in BOTH directions: 0 is a real reading (free tier / reasoning-
  // free echo) and must NOT collapse into the unknown dash.
  const p = createChatStreamParser();
  const out = p.push('data: {"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}\n\n');
  assert.ok(out.usage);
  assert.equal(out.usage.prompt, 0);
  assert.equal(out.usage.completion, 0);
});

// ---- the render decisions the fix extracts (pure, no DOM) -----------------

test('#251 usageLabel prints the unknown dash, never undefined and never a coerced 0', () => {
  assert.equal(chat.usageLabel({ prompt: 12, completion: 34 }), '12→34 tok');
  assert.equal(chat.usageLabel({ prompt: undefined, completion: 34 }), '–→34 tok');
  assert.equal(chat.usageLabel({ prompt: 12, completion: undefined }), '12→– tok');
  assert.equal(chat.usageLabel({}), '–→– tok');
  assert.equal(chat.usageLabel({ prompt: 0, completion: 0 }), '0→0 tok'); // free stays free
});

test('#251 replyCostMicro withholds the estimate when a count is unknown', () => {
  // A corrupt usage chunk must not manufacture "≈ 0.0000 EUR" — null rides
  // the page's existing costKnown pattern (footer omits money, marks the
  // session not-fully-metered).
  assert.equal(chat.replyCostMicro({ prompt: 1_000_000, completion: 500_000 }, 100, 200), 200);
  assert.equal(chat.replyCostMicro({ completion: 500_000 }, 100, 200), null);
  assert.equal(chat.replyCostMicro({ prompt: 1 }, 100, 200), null);
  assert.equal(chat.replyCostMicro(null, 100, 200), null);
  assert.equal(chat.replyCostMicro(undefined, 100, 200), null);
});

// ---- page wiring (source-level pins, the chatPolicy246 pattern) -----------

test('#251 wiring: the flush-tail drop is TIED to the user-visible banner', () => {
  // meta.truncated is VACUOUS for this signal — the page flushes only when
  // !done, so truncated is already true whenever a flush can drop — so the
  // drop rides the existing error-banner channel the overflow drop uses.
  // The pin is tied to the call, not a bare identifier count (#246 lesson):
  // reading tail.dropped into a variable nobody shows would fail it. The
  // `[^{}]*` allows comments between the brace and the call but never lets
  // the block close in between.
  assert.match(page, /if \(tail\.dropped\) \{[^{}]*setError\(/, 'the flush drop must reach setError');
});

test('#251 wiring: unknown counts render distinctly from zero on the page', () => {
  assert.ok(page.includes('usageLabel(meta.usage)'), 'the token readout must go through usageLabel');
  assert.ok(
    !page.includes('${meta.usage.prompt}→'),
    'raw interpolation of possibly-undefined counts must be gone',
  );
  assert.ok(page.includes('replyCostMicro('), 'the cost estimate must go through replyCostMicro');
  assert.ok(page.includes('tokensKnown'), 'session totals must mark a partial sum');
});

// ---- session totals (#251 round 2): the aggregate fold --------------------
//
// Round 1's honesty stopped at the transcript: the fold that prints the
// SESSION sums lived inside Chat.tsx's useMemo — outside the pure leaves, so
// no arm could reach it — and guarded everything behind `if (m.meta.usage)`.
// A reply whose stream carried NO usage object then contributed 0 while
// leaving tokensKnown true: an exact-looking sum folding silent replies in
// as free, right next to a money path that already withheld
// (replyCostMicro(null) → null → costKnown false). Reachability is routine:
// a compat engine ignoring the relay's forced include_usage (the proxy can
// set stream_options.include_usage but cannot force third-party compliance —
// this page exists to probe such backends), or a stream cut right after
// content (the proxy answers 200 on clean EOF, so the reply settles with
// meta.usage null). Round 2 extracted the fold into chat.ts so these arms
// pin its BEHAVIOR; the wiring pin below keeps the page riding it.

test('#251r2 sessionTotals: a reply whose stream carried NO usage is UNKNOWN, never a folded zero', () => {
  const t = chat.sessionTotals([
    { role: 'user', content: 'hi' },
    { role: 'assistant', content: 'hello', meta: { usage: null, costMicro: null } },
  ]);
  // RED pre-fix: the gate skips the null-usage reply entirely — the sum
  // stays "exact" (tokensKnown true) with the silent reply folded in as 0.
  assert.equal(t.tokensKnown, false, 'a usage-less settled reply must mark the session sum ≥');
  assert.equal(t.costKnown, false); // the money half was already honest (round 1)
  assert.equal(t.prompt, 0); // contributes nothing definite either way
  assert.equal(t.completion, 0);
});

test('#251r2 sessionTotals: readable counts stay summed beside an unknown one — the mix is ≥, not exact', () => {
  const t = chat.sessionTotals([
    { role: 'assistant', content: 'a', meta: { usage: { prompt: 10, completion: 5 }, costMicro: 7 } },
    { role: 'assistant', content: 'b', meta: { usage: null, costMicro: null } },
  ]);
  assert.equal(t.prompt, 10);
  assert.equal(t.completion, 5);
  assert.equal(t.cost, 7);
  // RED pre-fix: tokensKnown stays true — the readable reply masks the silent one.
  assert.equal(t.tokensKnown, false);
  assert.equal(t.costKnown, false);
});

test('#251r2 sessionTotals: a GENUINE zero usage stays exact — unknown must not become always-≥', () => {
  const t = chat.sessionTotals([
    { role: 'assistant', content: 'a', meta: { usage: { prompt: 0, completion: 0 }, costMicro: 0 } },
  ]);
  assert.equal(t.tokensKnown, true, 'the engine said 0 — that IS the count');
  assert.equal(t.costKnown, true);
  assert.equal(t.prompt, 0);
  assert.equal(t.completion, 0);
  assert.equal(t.cost, 0);
});

test('#251r2 sessionTotals: ONE unreadable count inside a present usage still lower-bounds (round-1 law preserved)', () => {
  const t = chat.sessionTotals([
    { role: 'assistant', content: 'a', meta: { usage: { completion: 5 }, costMicro: null } },
  ]);
  assert.equal(t.completion, 5); // the readable half still sums
  assert.equal(t.prompt, 0);
  assert.equal(t.tokensKnown, false);
  assert.equal(t.costKnown, false); // replyCostMicro withholds on the missing prompt
});

test('#251r2 sessionTotals: a rollback-truncated partial marks the sum ≥ — tokens AND money', () => {
  // Scope decision (round 2): rollbackTurn KEEPS a streamed partial and marks
  // it truncated:true, but the failed turn never wrote a meta — its counts
  // were metered server-side and never reached the browser. Skipping it (the
  // pre-round-2 shape) folds a real reply into the sum as a silent 0: the
  // same conflation as the null-usage class. The truncated mark separates it
  // from the IN-FLIGHT placeholder churn-free — placeholders are born with
  // neither meta nor truncated, so a mid-stream send never prints a transient ≥.
  const t = chat.sessionTotals([
    { role: 'user', content: 'q' },
    { role: 'assistant', content: 'partial answer', truncated: true },
  ]);
  // RED pre-fix: `!m.meta` skips it entirely — both flags stay true.
  assert.equal(t.tokensKnown, false);
  assert.equal(t.costKnown, false);
});

test('#251r2 sessionTotals: the IN-FLIGHT placeholder does NOT churn the flags mid-stream', () => {
  const t = chat.sessionTotals([
    { role: 'user', content: 'q1' },
    { role: 'assistant', content: 'a1', meta: { usage: { prompt: 3, completion: 4 }, costMicro: 2 } },
    { role: 'user', content: 'q2' },
    { role: 'assistant', content: '', thinking: false }, // streaming now: no meta, no truncated
  ]);
  // Dies if the undefined-meta class is flagged wholesale: every send would
  // transiently print ≥ while its own reply streams.
  assert.equal(t.tokensKnown, true);
  assert.equal(t.costKnown, true);
  assert.equal(t.prompt, 3);
  assert.equal(t.completion, 4);
  assert.equal(t.cost, 2);
});

test('#251r2 wiring: the session fold RIDES the extracted helper — the inline loop is gone', () => {
  // Tie-to-call shape (#246 lesson): a bare identifier could survive a fold
  // nobody computes with. The page must compute totals THROUGH sessionTotals
  // and must not grow the inline accumulator back.
  assert.match(page, /sessionTotals\(messages\)/, 'the page must ride the pure fold');
  assert.ok(!page.includes('let tokensKnown'), 'the inline fold must not come back into the component');
});