// The chart summary (#191) is the one part of the a11y work with a truth
// condition, so it is tested as a pure function rather than pinned in the
// markup: a screen reader cannot check the picture, so every figure in the
// sentence must be a figure the chart itself drew. These tests call the real
// `chartSummary` with the arrays a page would hand LineChart and assert the
// window, the total and the peak are those arrays' — a summary built from a
// different window, a stale prop or a total that disagrees with the axis is
// worse than no summary at all.
import test from 'node:test';
import assert from 'node:assert/strict';
import { chartSummary, RECENT_POINTS } from './chartsummary.ts';
import type { ChartSummaryInput } from './chartsummary.ts';

/** Plain formatter, so the assertions read as numbers. */
const plain = (v: number) => String(v);

const sum = (xs: number[]) => xs.reduce((s, x) => s + x, 0);

/** 60 one-minute labels, "00:00" .. "59:00" — the live chart's shape. */
const minutes = (n: number) => Array.from({ length: n }, (_, i) => `${String(i).padStart(2, '0')}:00`);

test('the window it names is the first and last label of the plotted series', () => {
  const labels = minutes(60);
  const values = labels.map((_, i) => i);
  const { label } = chartSummary({ labels, values, label: 'Requests', format: plain });
  assert.ok(label.includes('00:00 to 59:00'), `window is not the plotted span: ${label}`);
  // A summary built from a shorter window than the chart draws (the mutation
  // this pin exists for) would name a label that is not the series' last.
  assert.ok(!label.includes('to 14:00'), 'the window was truncated, not taken from the series');
});

test('a single label is a window of one, not a range', () => {
  const { label } = chartSummary({ labels: ['Mon'], values: [3], label: 'Cost', format: plain });
  assert.ok(label.includes('Cost — Mon.'), label);
  assert.ok(!/Mon to /.test(label), label);
});

test('the total is the sum of the plotted values, in the chart\'s own formatter', () => {
  const values = [4, 8, 15, 16, 23, 42];
  const { label } = chartSummary({ labels: minutes(values.length), values, label: 'Requests', format: plain });
  assert.ok(label.includes(`Total ${sum(values)}.`), `total disagrees with the series: ${label}`);
  // Same numbers through the page's formatter, not a private formatting rule.
  const pct = chartSummary({ labels: minutes(values.length), values, label: 'Busy', format: (v) => `${v}%` });
  assert.ok(pct.label.includes(`Total ${sum(values)}%.`), pct.label);
});

test('the peak is a real point of the series and carries that point\'s label', () => {
  const labels = minutes(6);
  const values = [1, 5, 3, 9, 2, 4];
  const { label } = chartSummary({ labels, values, label: 'Requests', format: plain });
  assert.ok(label.includes('Peak 9 at 03:00.'), `peak is not the series' own maximum: ${label}`);
});

test('a tie names the earliest point, so the answer is deterministic', () => {
  const labels = minutes(4);
  const { label } = chartSummary({ labels, values: [7, 7, 7, 7], label: 'Requests', format: plain });
  assert.ok(label.includes('Peak 7 at 00:00.'), label);
});

test('a value the chart cannot plot is out of the total and can never be the peak', () => {
  // Chart.js draws a gap for a non-finite value, so a summary that counted it
  // (or peaked on it) would state a figure the axis never shows.
  const labels = minutes(5);
  const values = [10, Number.NaN, 20, Number.POSITIVE_INFINITY, 5];
  const { label } = chartSummary({ labels, values, label: 'Requests', format: plain });
  assert.ok(label.includes(`Total ${10 + 20 + 5}.`), `the total counted a gap: ${label}`);
  assert.ok(label.includes('Peak 20 at 02:00.'), `the peak landed on an unplotted point: ${label}`);
});

test('an empty series says there are no data points, not that the total is 0', () => {
  const { label, points } = chartSummary({ labels: [], values: [], label: 'Requests', format: plain });
  assert.ok(label.includes('No data points.'), label);
  assert.ok(!/Total/.test(label), `a measured zero was claimed for no data: ${label}`);
  assert.deepEqual(points, []);
});

test('a series of only unplotted points is also "no data points"', () => {
  const { label } = chartSummary({
    labels: minutes(3),
    values: [Number.NaN, Number.NaN, Number.NaN],
    label: 'Requests',
    format: plain,
  });
  assert.ok(label.includes('No data points.'), label);
  assert.ok(!/Peak/.test(label), label);
});

test('the metric name follows the prop, so the label tracks the metric dropdown', () => {
  const args = { labels: minutes(3), values: [1, 2, 3] };
  const req = chartSummary({ ...args, label: 'Requests', format: plain });
  const out = chartSummary({ ...args, label: 'Out tokens', format: plain });
  assert.ok(req.label.startsWith('Requests —'), req.label);
  assert.ok(out.label.startsWith('Out tokens —'), out.label);
  assert.notEqual(req.label, out.label, 'switching the metric changed nothing in the name');
});

test('a peak whose index has no label is given no invented time', () => {
  // The chart plots a point with no category label; the summary must say the
  // value without making up when it happened.
  const { label } = chartSummary({ labels: ['a', 'b'], values: [1, 50], label: 'Requests', format: plain });
  assert.ok(label.includes('Peak 50 at b.'), label);
  const bare = chartSummary({ labels: ['a', ''], values: [1, 50], label: 'Requests', format: plain });
  assert.ok(bare.label.includes('Peak 50.'), bare.label);
  assert.ok(!/at /.test(bare.label), `an x value was invented: ${bare.label}`);
});

test('multi-series mode names the count and the one highest point, and no total', () => {
  const labels = minutes(4);
  const series = [
    { label: 'alpha', values: [1, 2, 3, 4] },
    { label: 'beta', values: [9, 1, 1, 1] },
  ];
  const { label, points } = chartSummary({ labels, series, format: plain });
  assert.ok(label.includes('2 series.'), label);
  assert.ok(label.includes('Highest: beta, 9 at 00:00.'), label);
  assert.ok(!/Total/.test(label), 'a total across series invented a figure the axis never shows');
  assert.deepEqual(points, [], 'a per-point list cannot say which line a number came from');
});

test('multi-series mode survives a series whose values array is missing (#141 drift)', () => {
  // The chart guards this already; the summary must agree with what is drawn
  // (nothing) instead of throwing or peaking on undefined.
  const broken = [{ label: 'x', values: undefined as unknown as number[] }];
  const { label } = chartSummary({ labels: minutes(2), series: broken, format: plain });
  assert.ok(label.includes('No data points.'), label);
  const mixed = chartSummary({
    labels: minutes(2),
    series: [{ label: 'x', values: undefined as unknown as number[] }, { label: 'y', values: [3, 4] }],
    format: plain,
  });
  assert.ok(mixed.label.includes('Highest: y, 4 at 01:00.'), mixed.label);
});

test('the hidden list is the last points of the series, labels aligned to the same indices', () => {
  const labels = minutes(20);
  const values = labels.map((_, i) => i);
  const { points } = chartSummary({ labels, values, label: 'Requests', format: plain });
  assert.equal(points.length, RECENT_POINTS, 'the list is not the agreed trailing window');
  const start = values.length - RECENT_POINTS;
  assert.deepEqual(
    points.map((p) => p.label),
    labels.slice(start),
    'a point was labelled with another index\'s x value',
  );
  assert.deepEqual(
    points.map((p) => p.text),
    values.slice(start).map(plain),
    'a point does not carry the value the chart drew there',
  );
});

test('the hidden list is capped at the series length and marks gaps like the tooltip', () => {
  const labels = minutes(2);
  const { points } = chartSummary({
    labels,
    values: [3, Number.NaN],
    label: 'Requests',
    format: plain,
  });
  assert.deepEqual(points, [
    { label: '00:00', text: '3' },
    { label: '01:00', text: '—' },
  ]);
});

test('a missing values array in single-series mode summarizes as nothing', () => {
  const input = { labels: minutes(3), values: undefined, label: 'Requests', format: plain } as ChartSummaryInput;
  assert.ok(chartSummary(input).label.includes('No data points.'));
});
