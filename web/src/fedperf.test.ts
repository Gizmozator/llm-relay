// Node's built-in test runner over the fed-performance page math (ticket
// #45): `node --test "web/src/**/*.test.ts"`.
import test from 'node:test';
import assert from 'node:assert/strict';
import { perfHeadline, latencySeries, fmtBytes, fmtLatencyMs } from './fedperf.ts';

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

test('fmtBytes: 1024 steps, plain B below the first step', () => {
  assert.equal(fmtBytes(0), '0 B');
  assert.equal(fmtBytes(533), '533 B');
  assert.equal(fmtBytes(1024), '1.0 kB');
  assert.equal(fmtBytes(1536), '1.5 kB');
  assert.equal(fmtBytes(5 * 1024 * 1024), '5.0 MB');
  assert.equal(fmtBytes(NaN), '—');
});

test('fmtLatencyMs: ms under a second, s under a minute, min+s beyond', () => {
  assert.equal(fmtLatencyMs(0), '0 ms');
  assert.equal(fmtLatencyMs(999), '999 ms');
  assert.equal(fmtLatencyMs(1000), '1.0 s');
  assert.equal(fmtLatencyMs(45_500), '45.5 s');
  assert.equal(fmtLatencyMs(60_000), '1 min 0 s');
  assert.equal(fmtLatencyMs(125_000), '2 min 5 s');
  assert.equal(fmtLatencyMs(NaN), '—');
});
