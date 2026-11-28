// utilAxisMax pins (scan2 #49): the utilization axis must never clip a
// plotted line — the limit ceiling is a floor, not a ceiling, exactly the
// AdminFedPerf concYMax rule. The result carries isPeak so the Dashboard
// caption states what the ceiling IS instead of guessing from divisibility
// (scan2 ocr round).
import test from 'node:test';
import assert from 'node:assert/strict';
import { utilAxisMax } from './utilaxis.ts';

test('limit ceiling holds when traffic stays under it', () => {
  // 4 slots → 400 %; a 2-slot model (200 %) never raises it.
  const axis = utilAxisMax([
    { concurrency_limit: 4, values: [10, 50, 90] },
    { concurrency_limit: 2, values: [200] },
  ]);
  assert.deepEqual(axis, { max: 400, isPeak: false });
});

test('unlimited model above every limit line raises the axis and says so', () => {
  // The bug: limit-0 model reconstructs 450 % busy while the only limit is
  // 1 slot (100 %) — the line was cut off at 100.
  const axis = utilAxisMax([
    { concurrency_limit: 1, values: [50] },
    { concurrency_limit: 0, values: [450] },
  ]);
  assert.deepEqual(axis, { max: 450, isPeak: true });
});

test('a peak landing on a round 100 is still reported as a peak', () => {
  // Two fully-busy streams for a minute = exactly 200.0 % over a 1-slot
  // limit: divisibility must not masquerade as a limit line.
  const axis = utilAxisMax([{ concurrency_limit: 1, values: [200] }]);
  assert.deepEqual(axis, { max: 200, isPeak: true });
});

test('busy time reconstructed above a lowered limit raises the axis', () => {
  // Limit lowered from 4 to 1 mid-window: old buckets still exceed 100 %.
  const axis = utilAxisMax([{ concurrency_limit: 1, values: [400, 55, 20] }]);
  assert.deepEqual(axis, { max: 400, isPeak: true });
});

test('no limits anywhere keeps the Chart.js auto-scale', () => {
  assert.deepEqual(utilAxisMax([{ concurrency_limit: 0, values: [10, 20] }]), {
    max: undefined,
    isPeak: false,
  });
  assert.deepEqual(utilAxisMax([]), { max: undefined, isPeak: false });
});

test('non-finite values never raise the axis', () => {
  const axis = utilAxisMax([{ concurrency_limit: 2, values: [NaN, Infinity, 150] }]);
  assert.deepEqual(axis, { max: 200, isPeak: false });
});

test('a missing values array counts as no traffic, never a crash', () => {
  // Older/partial payload: the loop must tolerate the field being absent.
  const axis = utilAxisMax([{ concurrency_limit: 3 }, { concurrency_limit: 1, values: [50] }]);
  assert.deepEqual(axis, { max: 300, isPeak: false });
});
