// Ticket #212, site 4: `sortNum`'s `min === 0 → max` fallback ran unconditionally,
// including for the price columns. For a SPEED column a 0 low end means "some
// members unbenchmarked", so the row sorts at the `≤ max` it shows — but for a
// PRICE column 0 is a real price (free), and the function's own doc says so.
// A group whose `price_in` range is 0–500 000 rendered `0.00–0.50` yet sorted at
// 500 000, i.e. behind a uniformly-priced 0.40 pool. The fallback now applies to
// the speed columns only.
//
// `sortNum` lives in a .tsx page the runner cannot import, so — like
// backendsDeleteTip202.test.ts — this extracts the REAL function body from the
// shipped source and EVALUATES it. Nothing here restates the logic.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const page = readFileSync(new URL('./pages/Models.tsx', import.meta.url), 'utf8');

/** The body of `sortNum`, brace-matched out of the source (plain JS already). */
const sortNumBody = (): string => {
  const at = page.indexOf('function sortNum(');
  assert.ok(at > 0, 'sortNum is still a function in Models.tsx');
  const sig = page.indexOf('): number | null {', at);
  assert.ok(sig > at, 'sortNum still ends its signature with `): number | null {`');
  const open = page.indexOf('{', sig + 1);
  let depth = 0;
  let end = -1;
  for (let i = open; i < page.length; i++) {
    if (page[i] === '{') depth += 1;
    else if (page[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        end = i;
        break;
      }
    }
  }
  assert.ok(end > open, 'sortNum is brace-balanced');
  const body = page.slice(open + 1, end);
  // Guard against the body gaining TS type annotations (which `new Function`
  // could not run). `null` is deliberately absent: the body's `flat ? flat : null`
  // ternary is valid JS, not an annotation.
  assert.ok(
    !/:\s*(number|string|PublicModel|MemberRange|boolean)\b/.test(body),
    'sortNum body is no longer plain JS — update the extraction',
  );
  return body;
};

const sortNum = new Function(
  'm',
  'flat',
  'range',
  'zeroIsValue',
  sortNumBody(),
) as (
  m: { kind: string; ranges?: { count: number } },
  flat: number,
  range: { min: number; max: number } | undefined,
  zeroIsValue?: boolean,
) => number | null;

const group = { kind: 'group', ranges: { count: 3 } };

test('#212 a group price range starting at 0 sorts at 0, not at its max', () => {
  // The exact case from the ticket: price_in 0–500 000 (renders 0.00–0.50).
  assert.equal(sortNum(group, 0, { min: 0, max: 500000 }, true), 0);
  // …so it sorts BEFORE a uniform 0.40 pool (400 000), not behind it.
  const freeLow = sortNum(group, 0, { min: 0, max: 500000 }, true)!;
  const uniform40 = sortNum(group, 400000, { min: 400000, max: 400000 }, true)!;
  assert.ok(freeLow < uniform40, 'a 0–500 000 pool must sort ahead of a 0.40 pool');
});

test('#212 a genuinely free group pool (0–0) still sorts at 0, not missing', () => {
  // count > 0 with zero prices is a real free pool (renders 0.00), so it is a
  // value, not a gap — the null guard must not swallow it for prices.
  assert.equal(sortNum(group, 0, { min: 0, max: 0 }, true), 0);
});

test('#212 the speed columns keep the min===0 → max fallback', () => {
  // zeroIsValue is false here: a 0 low end means "some members unbenchmarked",
  // so the row sorts at the ≤max figure it shows.
  assert.equal(sortNum(group, 0, { min: 0, max: 50 }, false), 50);
  // A benchmarked low end sorts at the low end.
  assert.equal(sortNum(group, 10, { min: 10, max: 50 }, false), 10);
  // Nothing benchmarked (max 0) is no value at all.
  assert.equal(sortNum(group, 0, { min: 0, max: 0 }, false), null);
});

test('#212 a non-group row is unchanged by the fix', () => {
  const model = { kind: 'model' };
  assert.equal(sortNum(model, 0, undefined, true), 0, 'a free model price is a value');
  assert.equal(sortNum(model, 0, undefined, false), null, 'an unset speed is the em dash');
  assert.equal(sortNum(model, 5, undefined, false), 5);
});
