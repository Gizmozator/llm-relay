// groupSpeedLabel pins (scan2 #43): a group's speed cell must never render
// benchmark 0 as "0.0 tok/s" — model rows dash the same zero, so the group
// range must exclude unbenchmarked members instead of folding 0 into the
// min/max the server sends.
import test from 'node:test';
import assert from 'node:assert/strict';
import { groupSpeedLabel } from './groupSpeed.ts';

const fmt = (n: number) => `${n.toFixed(1)} tok/s`;

test('all-unbenchmarked group dashes instead of advertising 0.0 tok/s', () => {
  assert.equal(groupSpeedLabel({ min: 0, max: 0 }, 2, fmt), '—');
});

test('half-benchmarked group drops the fake 0 floor', () => {
  // One benchmarked (42) + one unbenchmarked (0): the honest span is the
  // measured value alone, not "0.0–42.0".
  assert.equal(groupSpeedLabel({ min: 0, max: 42 }, 2, fmt), '42.0 tok/s');
});

test('fully benchmarked group keeps the span (and the single-number case)', () => {
  assert.equal(groupSpeedLabel({ min: 20, max: 42 }, 2, fmt), '20.0 tok/s–42.0 tok/s');
  assert.equal(groupSpeedLabel({ min: 42, max: 42 }, 2, fmt), '42.0 tok/s');
});

test('nothing counted and missing range dash (existing rules kept)', () => {
  assert.equal(groupSpeedLabel({ min: 1, max: 9 }, 0, fmt), '—');
  assert.equal(groupSpeedLabel(undefined, undefined, fmt), '—');
});
