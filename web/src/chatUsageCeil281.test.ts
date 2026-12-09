// #281 pins: absurd-but-finite token counts must not render as exact
// totals. tokenCount accepted ANY Number.isFinite && >= 0 value (up to
// ~1.8e308, stringified numbers included) and sessionTotals summed the
// raw floats with NO ceiling, so a hostile usage chunk
// ({"prompt_tokens":1e308,"completion_tokens":1e308} — reachable: the
// relay force-merges include_usage and forwards upstream SSE verbatim)
// printed "session: Infinity in / Infinity out" with BOTH honesty flags
// still true — neither tokensKnown nor costKnown fires on a huge FINITE
// value, and token totals never pass a fmt helper (the money path is
// capped at MAX_SAFE_INTEGER by #141; tokens were not). Third
// violation-shape of #251's honesty law: not unknown→0, but
// ABSURD→printed-as-exact. Display-only harm: server metering is
// independently bounded at the insert chokepoint (maxRowTokens = 1e9,
// store/usage.go, #40) — billing never derives from the browser display.
//
// Fix shape pinned here: per-value ceiling IN tokenCount —
// n > MAX_USAGE_TOKENS → undefined (reject-as-unknown, NOT clamp).
// Clamping 1e308→1e9 would fabricate a plausible lie; undefined rides
// the shipped #251 machinery for free (usageLabel dashes,
// replyCostMicro withholds, sessionTotals marks the sum ≥).
//
// BEHAVIOR-FIRST: the defect is proven through the REAL parser, the REAL
// replyCostMicro and the REAL fold — no DOM, no source shape. The fix
// adds an export (MAX_USAGE_TOKENS) that does not exist pre-fix, so the
// module is imported as a NAMESPACE (the chatUsage251/chatPolicy246
// forced-inversion shape): the file LOADS before the fix and the defect
// arms fail on assertions (real RED) instead of dying at link time.
// The boundary arms HARDCODE their literals (999999999 / 1000000000 /
// 1000000001) instead of deriving them from the constant, so a
// wrong-order-of-magnitude ceiling (1e6 or 1e12) dies on the ARMS, not
// only on the constant's value pin.
import test from 'node:test';
import assert from 'node:assert/strict';
import * as chat from './chat.ts';

const { createChatStreamParser } = chat;

// The ticket's hostile chunk, verbatim: both counts absurd-but-finite.
const ABSURT_CHUNK =
  'data: {"choices":[],"usage":{"prompt_tokens":1e308,"completion_tokens":1e308}}\n\n';

// Parse one chunk and return the usage object it carries.
function parsedUsage(chunk: string): chat.ChatUsage | undefined {
  return createChatStreamParser().push(chunk).usage;
}

// The page's settle chain for one reply, pure: parser usage → meta's
// costMicro through replyCostMicro (Chat.tsx's exact composition).
function settledMsg(usage: chat.ChatUsage | null, priceIn = 100, priceOut = 200) {
  return {
    role: 'assistant',
    content: 'hi',
    meta: { usage, costMicro: chat.replyCostMicro(usage, priceIn, priceOut) },
  };
}

// ---- the constant: lineage, not invention ----------------------------------

test('#281 MAX_USAGE_TOKENS mirrors the server stored-row token cap (#40, 1e9)', () => {
  // The house already legislated this exact quantity SERVER-SIDE:
  // internal/store/usage.go's maxRowTokens = 1_000_000_000 ("two-plus
  // orders of magnitude above the largest conceivable single honest
  // request"). The client ceiling MIRRORS it — NOT MaxMemberWeight
  // (1e12, the #241 bench-rate ceiling: wrong unit semantics).
  // RED pre-fix: the export does not exist (undefined !== 1000000000).
  assert.equal(chat.MAX_USAGE_TOKENS, 1_000_000_000);
});

// ---- parser level: reject-as-unknown at the gate ---------------------------

test('#281 the parser rejects an absurd-but-finite usage count — unknown, not clamped', () => {
  // The ticket's hostile chunk through the REAL parser: both counts are
  // finite, non-negative JSON numbers, so pre-fix tokenCount waved them
  // through (1e308) and the footer later printed "Infinity in". Post-fix
  // each exceeds MAX_USAGE_TOKENS and reads as UNKNOWN. A clamp to 1e9
  // would fabricate a plausible lie — the exact sin #251 outlawed.
  const p = createChatStreamParser();
  const out = p.push(ABSURT_CHUNK);
  assert.ok(out.usage, 'the usage chunk itself must still be reported');
  assert.equal(out.usage.prompt, undefined); // RED pre-fix: 1e308
  assert.equal(out.usage.completion, undefined); // RED pre-fix: 1e308
});

test('#281 stringified absurd counts are rejected too — the string path shares the ceiling', () => {
  // Compat upstreams stringify numbers (#251 kept that door open); the
  // ceiling must bind the STRING path identically, or "1e308" walks in
  // the side while 1e308 dies at the front door.
  const cases = ['"1e+308"', '"1000000001"', '1e+308', '"999999999999999999999"'];
  for (const wire of cases) {
    const out = parsedUsage(`data: {"choices":[],"usage":{"prompt_tokens":${wire}}}\n\n`);
    assert.ok(out, `usage chunk for ${wire} must be reported`);
    assert.equal(out.prompt, undefined, `prompt_tokens:${wire}`); // RED pre-fix on every arm
  }
});

// ---- boundary arms: hardcoded literals, both directions ---------------------

test('#281 boundary UNDER the ceiling: counts up to exactly 1e9 stay exact — no over-rejection', () => {
  // Honesty in BOTH directions: the ceiling must not swallow a large but
  // honest count, and == cap must PASS (the server clamps `v > cap`, the
  // mirror includes that edge). Hardcoded literals (NOT derived from
  // MAX_USAGE_TOKENS) so a shrunken ceiling (1e6) dies HERE.
  const cases: [string, number][] = [
    ['999999999', 999_999_999],
    ['1000000000', 1_000_000_000],
    ['12345', 12345],
  ];
  for (const [wire, want] of cases) {
    const out = parsedUsage(`data: {"choices":[],"usage":{"prompt_tokens":${wire}}}\n\n`);
    assert.equal(out?.prompt, want, `prompt_tokens:${wire}`);
  }
});

test('#281 boundary OVER the ceiling: one token past 1e9 reads as unknown', () => {
  // Hardcoded literal so a GREW ceiling (1e12) dies HERE: 1000000001
  // would sail through as a finite count.
  const out = parsedUsage('data: {"choices":[],"usage":{"prompt_tokens":1000000001}}\n\n');
  assert.ok(out, 'the usage chunk itself must still be reported');
  assert.equal(out.prompt, undefined); // RED pre-fix: 1000000001
});

// ---- totals level: the ticket's end-to-end chain through the real leaves ----

test('#281 sessionTotals: two absurd replies give a FINITE ≥ sum, never Infinity', () => {
  // The footer chain through the REAL parser + replyCostMicro + fold
  // (Chat.tsx's exact composition). Pre-fix: usage 1e308 ×2 →
  // "Infinity in / Infinity out" with tokensKnown AND costKnown still
  // true — the money half saturated at MAX_SAFE_INTEGER instead, and a
  // non-null cost keeps costKnown true; the token half had no cap.
  const u = parsedUsage(ABSURT_CHUNK) ?? null;
  const t = chat.sessionTotals([settledMsg(u), settledMsg(u)]);
  assert.ok(Number.isFinite(t.prompt), `prompt sum must be finite, got ${t.prompt}`); // RED pre-fix: Infinity
  assert.ok(Number.isFinite(t.completion), `completion sum must be finite, got ${t.completion}`); // RED pre-fix: Infinity
  assert.equal(t.tokensKnown, false); // RED pre-fix: true — a huge FINITE value flipped nothing
  assert.equal(t.costKnown, false); // RED pre-fix: true — the saturated estimate is non-null
  assert.equal(t.prompt, 0); // unknown contributes 0 but lower-bounds (#251 law preserved)
  assert.equal(t.completion, 0);
});

test('#281 one absurd reply among honest ones: the honest sums SURVIVE — kills the sum-clamp variant', () => {
  // Composition is why the ceiling lives PER-VALUE, not on the sum: a
  // sum-level clamp would have to discard or fabricate around the
  // readable 12345, and the flags would stay TRUE (1e308 IS a defined
  // number — nothing flips tokensKnown, the readout keeps its garbage
  // digits). Per-value rejection composes: one absurd reply of fifty
  // lower-bounds the total, the readable forty-nine still sum exactly.
  const absurd = parsedUsage(ABSURT_CHUNK) ?? null;
  const t = chat.sessionTotals([settledMsg(absurd), settledMsg({ prompt: 12345, completion: 678 })]);
  assert.equal(t.prompt, 12345); // the readable reply sums EXACTLY
  assert.equal(t.completion, 678);
  assert.equal(t.tokensKnown, false); // RED pre-fix AND sum-clamp variant: true
  assert.equal(t.costKnown, false);
  // The per-reply readout dashes instead of printing the garbage digits.
  assert.equal(chat.usageLabel(absurd ?? {}), '–→– tok'); // RED pre-fix + sum-clamp: "1e+308→1e+308 tok"
});

// ---- control: the ceiling is invisible below it -----------------------------

test('#281 controls: reasonable counts flow EXACTLY as before — #251 machinery untouched', () => {
  // The #251 machinery must be untouched BEHAVIORALLY: ordinary
  // diagnostics read identically, and a reasonable count flips NOTHING.
  const u = parsedUsage('data: {"choices":[],"usage":{"prompt_tokens":12345,"completion_tokens":678}}\n\n');
  assert.deepEqual(u, { prompt: 12345, completion: 678 });
  assert.equal(chat.usageLabel(u ?? {}), '12345→678 tok');
  const t = chat.sessionTotals([settledMsg(u ?? null)]);
  assert.equal(t.prompt, 12345);
  assert.equal(t.completion, 678);
  assert.equal(t.tokensKnown, true);
  assert.equal(t.costKnown, true);
  assert.equal(chat.replyCostMicro({ prompt: 0, completion: 0 }, 100, 200), 0); // free stays free (#251)
});