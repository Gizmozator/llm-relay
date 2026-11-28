// groupSpeedLabel + spanLabel pins (scan2 #43 + ocr round): a group's speed
// cell must never render benchmark 0 as "0.0 tok/s" — model rows dash the
// same zero — and the partly-benchmarked case must read as an upper bound,
// not as "every member agrees". The span skeleton is shared with the price
// columns so the two families cannot drift.
import test from 'node:test';
import assert from 'node:assert/strict';
import { groupSpeedLabel, spanLabel } from './groupSpeed.ts';

const fmt = (n: number) => `${n.toFixed(1)} tok/s`;

test('spanLabel is the shared dash/single/span rule', () => {
  assert.equal(spanLabel(undefined, 2, fmt), '—');
  assert.equal(spanLabel({ min: 5, max: 5 }, 0, fmt), '—'); // nothing counted
  assert.equal(spanLabel({ min: 5, max: 5 }, 2, fmt), '5.0 tok/s'); // all agree
  assert.equal(spanLabel({ min: 5, max: 9 }, 2, fmt), '5.0 tok/s–9.0 tok/s');
});

test('all-unbenchmarked group dashes instead of advertising 0.0 tok/s', () => {
  assert.equal(groupSpeedLabel({ min: 0, max: 0 }, 2, fmt), '—');
});

test('half-benchmarked group renders an upper bound, not a fake 0 floor', () => {
  // One benchmarked (42) + one unbenchmarked (0): the measured members
  // only prove "up to 42" — a bare "42.0" would read as "all agree".
  assert.equal(groupSpeedLabel({ min: 0, max: 42 }, 2, fmt), '≤ 42.0 tok/s');
});

test('fully benchmarked group keeps the span (and the single-number case)', () => {
  assert.equal(groupSpeedLabel({ min: 20, max: 42 }, 2, fmt), '20.0 tok/s–42.0 tok/s');
  assert.equal(groupSpeedLabel({ min: 42, max: 42 }, 2, fmt), '42.0 tok/s');
});

test('nothing counted and missing range dash (existing rules kept)', () => {
  assert.equal(groupSpeedLabel({ min: 1, max: 9 }, 0, fmt), '—');
  assert.equal(groupSpeedLabel(undefined, undefined, fmt), '—');
});
