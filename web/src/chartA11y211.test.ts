// Wiring pins for #211's half of the chart a11y work: the summary has to be
// told WHICH plot mode the canvas is drawing (the dataset count is not that
// fact — that is what made a one-entry `series` array announce a summed Total),
// and the hidden point list has to arrive named rather than as "list, 5 items".
// Source-asserted in #191's style: Node cannot import `.tsx`, so these read the
// component the way `chartA11y191.test.ts` does, and the numbers themselves are
// pinned for real in `chartsummary211.test.ts`.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const chart = readFileSync(new URL('./components/LineChart.tsx', import.meta.url), 'utf8');

test('#211 the summary is told the plot mode the chart picked', () => {
  // The flag LineChart already computes to choose its datasets, and the same
  // flag handed to the summary: two independent ways of deciding the mode is
  // how a one-line chart ended up on the summed branch.
  assert.match(chart, /const multi = Boolean\(series && series\.length > 0\);/);
  assert.match(chart, /const summary = chartSummary\(\{ labels, values, series, label, format, multi \}\);/);
  // And `multi` really is the fact the drawing side uses, not a second copy.
  assert.match(chart, /datasets: multi/, 'the datasets no longer branch on `multi`');
  assert.match(chart, /if \(multi\) \{/, 'the update effect no longer branches on `multi`');
});

test('#211 the hidden point list arrives named', () => {
  const ul = chart.match(/<ul\b[^>]*className="visually-hidden"[^>]*>/);
  assert.ok(ul, 'the hidden list is gone');
  assert.match(ul[0], /aria-label=\{summary\.listLabel\}/, 'the list is announced as an unnamed list');
  // The name comes from the pure module, so the count cannot be hard-coded here
  // and drift from RECENT_POINTS.
  assert.ok(!/listLabel\s*=\s*[`"']/.test(chart), 'the list name was hand-written in the component');
  assert.ok(!/\b5 points\b/.test(chart), 'a point count was hard-coded in the component');
});
