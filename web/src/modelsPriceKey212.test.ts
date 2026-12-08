// Ticket #212, site 6: `asPrice = (key: string) => key as PriceKey` cast an
// arbitrary string to `PriceKey`, throwing away the narrowing `PRICE_FIELDS`'
// `as const satisfies` already keeps. Redundant today, harmful tomorrow: a fifth
// entry whose key is not a price/range key would still compile through the cast
// and yield `undefined` at runtime (every row sorting as missing) instead of
// failing to build. Dropping the cast makes the compiler the gate.
//
// The runtime behaviour of the cast and of `p.key` is identical, so no runtime
// test can tell them apart — the compiler is the catch (see the report). This
// source pin locks the wiring so the cast cannot creep back and re-widen the key.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const page = readFileSync(new URL('./pages/Models.tsx', import.meta.url), 'utf8');

test('#212 the price columns read p.key directly, no PriceKey cast', () => {
  // Fail-first: restoring `asPrice` / an `as PriceKey` cast dies here.
  assert.doesNotMatch(page, /\basPrice\b/, 'the asPrice helper must not come back');
  assert.doesNotMatch(page, /as PriceKey/, 'no cast may re-widen a PRICE_FIELDS key');
  // The value expression indexes the row and its ranges with the narrowed key.
  assert.match(
    page,
    /sortNum\(m, m\[p\.key\], m\.ranges\?\.\[p\.key\], true\)/,
    'the price column must index with p.key directly',
  );
});
