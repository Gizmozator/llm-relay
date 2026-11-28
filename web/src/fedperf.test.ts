// Node's built-in test runner over the fed-performance page math (ticket
// #45): `node --test "web/src/**/*.test.ts"`.
import test from 'node:test';
import assert from 'node:assert/strict';
import { perfHeadline, latencySeries, chartBucketLabel } from './fedperf.ts';

test('perfHeadline: share of ceiling and headroom multiple, one decimal', () => {
  assert.deepEqual(perfHeadline(5, 16), { pct: 31.3, headroom: 3.2 });
  assert.deepEqual(perfHeadline(16, 16), { pct: 100, headroom: 1 });
  assert.deepEqual(perfHeadline(20, 16), { pct: 125, headroom: 0.8 });
  assert.deepEqual(perfHeadline(1, 3000), { pct: 0, headroom: 3000 });
});

test('perfHeadline: zero peak has no finite headroom (UI shows ∞)', () => {
  const h = perfHeadline(0, 16);
  assert.equal(h.pct, 0);
  assert.equal(h.headroom, null);
});

test('perfHeadline: a zero ceiling cannot divide (degenerate, no crash)', () => {
  assert.deepEqual(perfHeadline(3, 0), { pct: 0, headroom: null });
});

test('latencySeries: projects the chosen stat, nulls become NaN gaps', () => {
  const lat = [
    { min: 10, avg: 20, p95: 30, max: 40, n: 5 },
    null,
    { min: 1, avg: 2, p95: 3, max: 4, n: 1 },
  ];
  assert.deepEqual(latencySeries(lat, 'p95'), [30, NaN, 3]);
  assert.deepEqual(latencySeries(lat, 'min'), [10, NaN, 1]);
  assert.deepEqual(latencySeries([], 'avg'), []);
});

test('chartBucketLabel: hour/day axes carry the date (ocr #45)', () => {
  // Minute axis: one window is at most a day, HH:MM is enough — and it is
  // sliced straight off the UTC axis label (no Date parse, no local drift).
  assert.equal(chartBucketLabel('minute', '2026-11-28T14:03'), '14:03');
  // Hour axis (up to 31 days): the date makes each tick attributable.
  assert.equal(chartBucketLabel('hour', '2026-11-28T14:00'), '11-28 14:00');
  assert.equal(chartBucketLabel('hour', '2026-12-03T00:00'), '12-03 00:00');
  // Day axis (long windows): date only.
  assert.equal(chartBucketLabel('day', '2026-11-28T00:00'), '11-28');
  // Malformed input shows raw rather than a wrong slice.
  assert.equal(chartBucketLabel('hour', 'garbage'), 'garbage');
});
