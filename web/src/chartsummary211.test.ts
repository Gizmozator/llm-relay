// The #211 follow-up on #191. Every test here is a case where the announced
// sentence disagreed with what the canvas drew, so each one asserts the exact
// string a screen reader would hear — not that "a string exists". Run against
// the real pure function with the prop shapes the live call sites hand
// LineChart (AdminFedPerf's one-series CPU/RAM panels, Dashboard's
// "Utilization by model"), because a summary built from a fact the chart did
// not use is the whole failure mode: a one-entry `series` array took the
// single-series branch and was summed into a `Total` the axis never shows.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { chartSummary, RECENT_POINTS } from './chartsummary.ts';
import type { ChartSeries, ChartSummaryInput } from './chartsummary.ts';

/** Plain formatter, so the assertions read as numbers. */
const plain = (v: number) => String(v);
/** The CPU panel's formatter: a percent of one core. */
const pct = (v: number) => `${v}%`;

/** 60 one-minute labels, "00:00" .. "59:00" — the live chart's shape. */
const minutes = (n: number) => Array.from({ length: n }, (_, i) => `${String(i).padStart(2, '0')}:00`);

const sum = (xs: number[]) => xs.reduce((s, x) => s + x, 0);

test('a one-entry series is one line, not a total: the CPU panel announces its peak', () => {
  // AdminFedPerf hands LineChart exactly ONE series and no `label`, so #191's
  // summary branched on the dataset count, summed a percent-of-one-core chart,
  // and dropped the legend name the panel draws. `multi` is what LineChart
  // passes (it is the flag that picked the datasets).
  const labels = minutes(56);
  const values = labels.map((_, i) => (i === 41 ? 92 : 80));
  const { label, points } = chartSummary({
    labels,
    series: [{ label: 'CPU %', values }],
    format: pct,
    multi: true,
  });
  assert.ok(!/Total/.test(label), `a percent chart was summed: ${label}`);
  assert.ok(!label.includes(String(sum(values))), `the announced figure was the sum ${sum(values)}: ${label}`);
  assert.ok(label.startsWith('CPU % — 00:00 to 55:00.'), `the series' own legend name is not the metric: ${label}`);
  assert.ok(label.includes('Peak 92% at 41:00.'), `the peak is not the line's own maximum: ${label}`);
  // One line, so a trailing list is unambiguous and stays.
  assert.equal(points.length, RECENT_POINTS);
});

test('the same shape without the flag is the same sentence (the fallback is LineChart\'s rule)', () => {
  const labels = minutes(4);
  const withFlag = chartSummary({ labels, series: [{ label: 'RAM', values: [1, 2, 3, 4] }], format: plain, multi: true });
  const without = chartSummary({ labels, series: [{ label: 'RAM', values: [1, 2, 3, 4] }], format: plain });
  assert.equal(withFlag.label, 'RAM — 00:00 to 03:00. Peak 4 at 03:00.');
  assert.equal(without.label, withFlag.label, 'the default mode is not the rule the chart uses');
});

test('"Utilization by model" with one busy model names the model and never sums it', () => {
  // Dashboard passes `label=""` plus the model series; one busy model used to
  // announce the sum of its per-minute busy percentages (480 % of a 100 % axis).
  const labels = minutes(6);
  const series = [{ label: 'llama-3.1-8b', values: [80, 100, 100, 100, 60, 40] }];
  const { label } = chartSummary({ labels, values: [], label: '', series, format: pct, multi: true });
  assert.equal(label, 'llama-3.1-8b — 00:00 to 05:00. Peak 100% at 01:00.');
  assert.ok(!/Total/.test(label), label);
});

test('a one-entry series with no legend name is named nothing, not "undefined"', () => {
  // Same non-array guard family as #141: this runs in the render body, and a
  // payload that lost a label must summarize as an unnamed line.
  const { label } = chartSummary({
    labels: minutes(2),
    series: [{ values: [4, 7] } as unknown as ChartSeries],
    format: plain,
    multi: true,
  });
  assert.ok(!/undefined/.test(label), `a missing label leaked into the sentence: ${label}`);
  assert.equal(label, 'Line chart — 00:00 to 01:00. Peak 7 at 01:00.');
});

test('a chart of several lines does not borrow one of them as its name', () => {
  // The panel is "Utilization by model", not "llama-3.1-8b": leading a
  // three-line sentence with whichever line happens to be first would name one
  // line as if it were the whole chart — the same class of false statement as
  // the summed Total, in the other direction.
  const labels = minutes(4);
  const series = [
    { label: 'llama-3.1-8b', values: [80, 100, 60, 40] },
    { label: 'qwen3-32b', values: [10, 20, 30, 40] },
    { label: '└─ member', values: [5, 5, 5, 5] },
  ];
  const { label } = chartSummary({ labels, values: [], label: '', series, format: pct, multi: true });
  assert.ok(label.startsWith('Line chart — 00:00 to 03:00. 3 series.'), label);
  assert.ok(!/llama/.test(label.split('3 series.')[0]), `one line was named as the chart: ${label}`);
  assert.ok(label.includes('Highest: llama-3.1-8b, 100% at 01:00.'), label);
});

test('the mode the caller names wins over what the arrays look like', () => {
  // LineChart draws `values` when it has no series to draw, and says so; the
  // summary follows that fact instead of re-deriving it from the arrays.
  const empty = chartSummary({
    labels: minutes(3),
    values: [1, 2, 3],
    series: [],
    label: 'Requests',
    format: plain,
    multi: true,
  });
  assert.ok(empty.label.includes('Total 6.'), `a chart drawing \`values\` lost its total: ${empty.label}`);
  // And a caller that says "single" is not put in series mode by a stray array.
  const single = chartSummary({
    labels: minutes(3),
    values: [1, 2, 3],
    series: [{ label: 'x', values: [9, 9, 9] }],
    label: 'Requests',
    format: plain,
    multi: false,
  });
  assert.ok(single.label.includes('Total 6.'), `the caller drew \`values\`, not the series: ${single.label}`);
  assert.ok(!/series\./.test(single.label), single.label);
});

test('a payload with no labels array summarizes as an unlabelled line instead of throwing', () => {
  // `values` already has this guard (#141) for the same reason: chartSummary is
  // called in LineChart's render body, so a throw takes the whole panel down —
  // it does not degrade to "no data points".
  const broken = {
    labels: undefined,
    values: [1, 2, 3],
    label: 'Requests',
    format: plain,
  } as unknown as ChartSummaryInput;
  assert.doesNotThrow(() => chartSummary(broken));
  // No invented window: with no labels there is no first and last to name.
  assert.equal(chartSummary(broken).label, 'Requests. Total 6. Peak 3.');
  const notAnArray = chartSummary({
    labels: {},
    series: [{ label: 'CPU %', values: [5] }],
    format: pct,
    multi: true,
  } as unknown as ChartSummaryInput);
  assert.equal(notAnArray.label, 'CPU %. Peak 5%.');
  assert.deepEqual(notAnArray.points, [{ label: '', text: '5%' }], 'a point was given a label the payload never had');
});

test('a series with nothing plottable says so and lists nothing', () => {
  // The sentence says "No data points." — a five-item list of "—" rows right
  // after it contradicts the sentence it follows.
  const labels = minutes(7);
  const { label, points, listLabel } = chartSummary({
    labels,
    values: [Number.NaN, Number.POSITIVE_INFINITY, Number.NaN, Number.NEGATIVE_INFINITY, Number.NaN, Number.NaN, Number.NaN],
    label: 'Requests',
    format: plain,
  });
  assert.ok(label.includes('No data points.'), label);
  assert.deepEqual(points, [], 'the list read gap markers for a chart that drew no points');
  assert.equal(listLabel, '', 'a list that does not exist was given a name');
});

test('the hidden list says what its numbers are and how many of them', () => {
  // A bare <ul> announces "list, 5 items" and nothing else: no metric, no
  // hint that these are the tail of the line the canvas just summarized.
  const labels = minutes(20);
  const values = labels.map((_, i) => i);
  const { points, listLabel } = chartSummary({ labels, values, label: 'Requests', format: plain });
  assert.equal(points.length, RECENT_POINTS);
  assert.equal(listLabel, `Requests — last ${points.length} of ${values.length} points`);
  // The count is the list's own, never a literal that can drift from
  // RECENT_POINTS, and the metric leads so the list reads on its own.
  assert.ok(listLabel.includes(String(points.length)), listLabel);
  assert.ok(listLabel.startsWith('Requests —'), listLabel);
});

test('a series shorter than the window is named as the whole series', () => {
  const { points, listLabel } = chartSummary({ labels: minutes(3), values: [1, 2, 3], label: 'Cost', format: plain });
  assert.equal(points.length, 3);
  assert.equal(listLabel, 'Cost — all 3 points', 'the name counted a window the series never had');
});

test('no list means no list name', () => {
  assert.equal(chartSummary({ labels: [], values: [], label: 'Requests', format: plain }).listLabel, '');
  const multi = chartSummary({
    labels: minutes(2),
    series: [
      { label: 'a', values: [1, 2] },
      { label: 'b', values: [2, 1] },
    ],
    format: plain,
    multi: true,
  });
  assert.deepEqual(multi.points, []);
  assert.equal(multi.listLabel, '');
});

// ── #218: the head precedence lives in ONE place ────────────────────────────

/** The head of a sentence built empty: every shape below plots nothing, so
 *  each label is `<head>. No data points.` and the head is the whole answer. */
const headOf = (label: string): string => {
  const tail = '. No data points.';
  assert.ok(label.endsWith(tail), `expected the no-data shape, got: ${label}`);
  return label.slice(0, label.length - tail.length);
};

test('#218 the three sentence shapes lead with one head: metric first, then the lone line, then the fallback', () => {
  // The fallback was written at three sites and a wording change could drift
  // between the branches. All three shapes now call one helper; the
  // agreement is asserted rather than trusted.
  const labels: string[] = [];
  const shapes = (metric: string) => ({
    single: chartSummary({ labels, values: [], label: metric, format: plain }).label,
    one: chartSummary({ labels, series: [{ label: 'CPU %', values: [] }], label: metric, multi: true, format: plain }).label,
    many: chartSummary({ labels, series: [{ label: 'a', values: [] }, { label: 'b', values: [] }], label: metric, multi: true, format: plain }).label,
  });
  // A named metric leads EVERY shape — the tiers cannot disagree about who
  // wins when the caller brought a name.
  const cost = shapes('Cost');
  assert.equal(headOf(cost.single), 'Cost', cost.single);
  assert.equal(headOf(cost.one), 'Cost', cost.one);
  assert.equal(headOf(cost.many), 'Cost', cost.many);
  // No metric: the one-line shape speaks its own legend name (#211), the
  // other two fall back to the neutral head — one string, spelled once.
  const blank = shapes('');
  assert.equal(headOf(blank.one), 'CPU %', blank.one);
  assert.equal(headOf(blank.single), 'Line chart', blank.single);
  assert.equal(headOf(blank.many), 'Line chart', blank.many);
});

test('#218 the neutral fallback is spelled exactly once in the source', () => {
  // Fail-first on the pre-dedup shape: the literal sat at three sites, and a
  // re-copy is exactly the drift the helper exists to prevent. The agreement
  // test above cannot see that drift while all copies agree — this pin can.
  const src = readFileSync(new URL('./chartsummary.ts', import.meta.url), 'utf8');
  const hits = src.match(/'Line chart'/g) ?? [];
  assert.equal(hits.length, 1, `the fallback appears ${hits.length}× in chartsummary.ts — it has been re-copied`);
});
