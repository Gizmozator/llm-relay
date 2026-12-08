// Ticket #212, site 5: `.catalog-count` carried `white-space: nowrap`, and the
// no-match copy interpolates the operator's raw pasted query into it
// (`No model matches “…” — …`). As a flex item in `.panel-head` its `min-width`
// is `auto`, so a long query kept the line on one row and it spilled past the
// panel edge, clipped by the page's `overflow-x: hidden`. The fix drops the
// nowrap and lets the item shrink and wrap.
//
// CSS is not importable, so this pins the shipped rule directly: the block must
// no longer forbid wrapping and must let the flex item shrink.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8');

/** The body of the `.catalog-count { … }` rule. */
const countRule = (): string => {
  const at = css.indexOf('.catalog-count');
  assert.ok(at >= 0, '.catalog-count is still styled');
  const open = css.indexOf('{', at);
  const close = css.indexOf('}', open);
  assert.ok(open > at && close > open, 'the .catalog-count rule is closed');
  return css.slice(open + 1, close);
};

test('#212 the catalog count line is allowed to wrap', () => {
  const rule = countRule();
  // Fail-first: restoring `white-space: nowrap` (the overflow) dies here.
  assert.doesNotMatch(rule, /white-space:\s*nowrap/, 'the count line must not be forced onto one row');
});

test('#212 the count line can shrink below a long pasted token', () => {
  const rule = countRule();
  // A flex item defaults to min-width:auto (won't shrink below its content); a
  // long unbroken query then overflows. min-width:0 + overflow-wrap let it fit.
  assert.match(rule, /min-width:\s*0/, 'the flex item must be allowed to shrink');
  assert.match(rule, /overflow-wrap:\s*(anywhere|break-word)/, 'a long token must be breakable');
});
