// Node's built-in test runner over the fed-performance page math (ticket
// #45): `node --test "web/src/**/*.test.ts"`.
import test from 'node:test';
import assert from 'node:assert/strict';
import {
  perfHeadline,
  latencySeries,
  numericSeries,
  chartBucketLabel,
  concurrencyAxisMax,
  CONC_AXIS_FALLBACK,
  nextShownWindow,
} from './fedperf.ts';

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

test('perfHeadline: a strong over-cap excursion floors at 0.1× (never "0×")', () => {
  // attack scan: ceiling ÷ peak rounds to 0 for any big excursion, and
  // "0× headroom" reads like a division artifact, not "over cap".
  assert.deepEqual(perfHeadline(1000, 1), { pct: 100000, headroom: 0.1 });
  assert.deepEqual(perfHeadline(100, 1), { pct: 10000, headroom: 0.1 });
  // honest values at or above the floor are untouched:
  assert.deepEqual(perfHeadline(20, 16), { pct: 125, headroom: 0.8 });
});

test('perfHeadline: missing or negative peak degrades to the no-traffic shape', () => {
  // attack scan: an older spoke payload without peak_concurrency must not
  // render "NaN% of ceiling".
  assert.deepEqual(perfHeadline(Number.NaN, 16), { pct: 0, headroom: null });
  assert.deepEqual(perfHeadline(undefined as unknown as number, 16), { pct: 0, headroom: null });
  assert.deepEqual(perfHeadline(-5, 16), { pct: 0, headroom: null });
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

test('latencySeries: a bucket missing the stat is a gap, not undefined (attack scan)', () => {
  // Backend version skew: the bucket object is present but the requested
  // stat is not — the documented contract is "gaps are NaN".
  const skewed = [{ p95: 3 }, {}, null] as never;
  assert.deepEqual(latencySeries(skewed, 'p95'), [3, NaN, NaN]);
  // A missing array projects to no points instead of throwing.
  assert.deepEqual(latencySeries(undefined, 'avg'), []);
  assert.deepEqual(latencySeries(null, 'avg'), []);
});

test('latencySeries: a nullish bucket ELEMENT (undefined) is a gap, not a throw (ocr round)', () => {
  // A hole in the array (sparse or undefined element, API drift) must not
  // throw on l[stat] during render and blank the page — gap like null.
  assert.deepEqual(latencySeries([undefined] as never, 'p95'), [NaN]);
  assert.deepEqual(latencySeries([null, undefined, { p95: 7 }] as never, 'p95'), [NaN, NaN, 7]);
});

test('nextShownWindow: the label flips only when a fresh payload LANDS (ocr round)', () => {
  const winA = { kind: 'days', days: 7 } as const;
  const winB = { kind: 'days', days: 30 } as const;
  const dataA = { role: 'hub' } as never;
  const dataB = { role: 'hub' } as never;
  const shown = { win: winA, data: dataA as unknown };
  // THE BUG CASE: selection changed but useLoad has not even started —
  // same (old) payload, stale still false → the label must NOT flip.
  assert.equal(nextShownWindow(shown, winB, dataA, false), null);
  // Load in flight: stale → no flip.
  assert.equal(nextShownWindow(shown, winB, dataA, true), null);
  // The new payload lands fresh → label flips WITH the figures.
  assert.deepEqual(nextShownWindow(shown, winB, dataB, false), { win: winB, data: dataB });
  // Failed refresh keeps the old window (figures never re-fetched).
  assert.equal(nextShownWindow(shown, winB, dataA, true), null);
  // Nothing loaded yet.
  assert.equal(nextShownWindow({ win: winA, data: null }, winA, null, false), null);
  // A fresh reload of the SAME window re-adopts (same label, new figures).
  const dataA2 = { role: 'hub' } as never;
  assert.deepEqual(nextShownWindow(shown, winA, dataA2, false), { win: winA, data: dataA2 });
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
  // Both halves are required (attack scan): "T14:03" must not render an
  // empty day label, and a date without a time shows raw too.
  assert.equal(chartBucketLabel('day', 'T14:03'), 'T14:03');
  assert.equal(chartBucketLabel('minute', '2026-11-28'), '2026-11-28');
});

test('concurrencyAxisMax: floors at the cap, raises for excursions, guards drift', () => {
  assert.equal(concurrencyAxisMax(16, [5, 12]), 16);
  assert.equal(concurrencyAxisMax(16, [20, 7]), 20); // the excursion is the signal
  assert.equal(concurrencyAxisMax(0, [9]), 9);
  // attack scan: cap unset with no peaks must not collapse the axis to 0,
  // and a non-numeric peak must not make it NaN.
  assert.equal(concurrencyAxisMax(0, []), CONC_AXIS_FALLBACK);
  assert.equal(concurrencyAxisMax(16, [Number.NaN, undefined as unknown as number]), 16);
  assert.equal(concurrencyAxisMax(Number.NaN, [Number.NaN]), CONC_AXIS_FALLBACK);
  assert.equal(concurrencyAxisMax(Number.POSITIVE_INFINITY, [1]), 1); // infinite cap dropped, peak kept
});

test('numericSeries: nulls and drift become NaN gaps (#54)', () => {
  assert.deepEqual(numericSeries([1.5, null, 3]), [1.5, NaN, 3]);
  assert.deepEqual(numericSeries([]), []);
  assert.deepEqual(numericSeries(null), []);
  assert.deepEqual(numericSeries(undefined), []);
  // API drift: undefined entries, strings, non-finite numbers — all gaps,
  // never a 0 that would fake a headroom reading.
  assert.deepEqual(numericSeries([undefined as unknown as number, 'x' as unknown as number, Number.NaN]), [NaN, NaN, NaN]);
  assert.deepEqual(numericSeries([Number.POSITIVE_INFINITY]), [NaN]);
});
