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