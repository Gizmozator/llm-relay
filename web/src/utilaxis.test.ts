// utilAxisMax pins (scan2 #49): the utilization axis must never clip a
// plotted line — the limit ceiling is a floor, not a ceiling, exactly the
// AdminFedPerf concYMax rule.
import test from 'node:test';
import assert from 'node:assert/strict';
import { utilAxisMax } from './utilaxis.ts';

test('limit ceiling holds when traffic stays under it', () => {
  // 4 slots → 400 %; a 2-slot model (200 %) never raises it.
  const axis = utilAxisMax([
    { concurrency_limit: 4, values: [10, 50, 90] },
    { concurrency_limit: 2, values: [200] },
  ]);
  assert.equal(axis, 400);
});

test('unlimited model above every limit line raises the axis (no clipping)', () => {
  // The bug: limit-0 model reconstructs 450 % busy while the only limit is
  // 1 slot (100 %) — the line was cut off at 100.
  const axis = utilAxisMax([
    { concurrency_limit: 1, values: [50] },
    { concurrency_limit: 0, values: [450] },
  ]);
  assert.equal(axis, 450);
});

test('busy time reconstructed above a lowered limit raises the axis', () => {
  // Limit lowered from 4 to 1 mid-window: old buckets still exceed 100 %.
  const axis = utilAxisMax([{ concurrency_limit: 1, values: [400, 55, 20] }]);
  assert.equal(axis, 400);
});

test('no limits anywhere keeps the Chart.js auto-scale', () => {
  assert.equal(utilAxisMax([{ concurrency_limit: 0, values: [10, 20] }]), undefined);
  assert.equal(utilAxisMax([]), undefined);
});

test('non-finite values never raise the axis', () => {
  const axis = utilAxisMax([
    { concurrency_limit: 2, values: [NaN, Infinity, 150] },
  ]);
  assert.equal(axis, 200);
});
