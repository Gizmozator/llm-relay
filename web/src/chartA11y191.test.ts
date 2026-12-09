// Wiring pins for the chart half of #191. The summary's NUMBERS are pinned by
// exercising the real pure function (chartsummary191.test.ts); what this file
// guards is that LineChart actually feeds it the data it draws, and that the
// parts which must be invisible really are. A summary computed from a different
// window than the canvas paints is worse than no summary — it tells a
// screen-reader user something false about a chart they cannot see — so the
// pin is not "an aria-label exists" but "the aria-label and the chart read the
// same props".
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const chart = readFileSync(new URL('./components/LineChart.tsx', import.meta.url), 'utf8');
const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8');

/** One CSS rule's body, by selector (comments stripped so prose cannot parse
 *  as a declaration). */
function rule(css: string, selector: string): string {
  const code = css.replace(/\/\*[\s\S]*?\*\//g, '');
  const m = code.match(new RegExp('\\.' + selector + '\\s*\\{([^}]*)\\}'));
  return m ? m[1] : '';
}

test('#191 the canvas carries a role and the generated name', () => {
  const tag = chart.match(/<canvas[^>]*>/);
  assert.ok(tag, 'no <canvas> in LineChart.tsx');
  assert.match(tag[0], /role="img"/);
  // role="img" without a name would announce "image" and nothing else.
  assert.match(tag[0], /aria-label=\{summary\.label\}/);
  assert.match(tag[0], /ref=\{canvasRef\}/);
});

test('#191 the summary is built from the props the chart draws, not a copy', () => {
  // The one call, with the bare prop names — no slice, no recomputed window,
  // no value read back out of the Chart.js instance. `multi` is the flag the
  // create/update effects already use to pick the datasets (#211): the summary
  // gets the chart's own plot mode rather than re-deriving it from the arrays.
  assert.match(chart, /const summary = chartSummary\(\{ labels, values, series, label, format, multi \}\);/);
  assert.ok(!/chartSummary\([^)]*slice/.test(chart), 'the summary was handed a different window');
  assert.ok(!/chartSummary\([^)]*chartRef/.test(chart), 'the summary reads the chart instance');
  // And those same props are what the update effect hands Chart.js —
  // normalised through toValues since #265, which applies the IDENTICAL
  // rule chartSummary folds with (Array.isArray, non-array -> []), so both
  // halves read the same props AND drift the same way: they cannot disagree
  // about a drifted payload. If either side starts transforming differently,
  // the two halves can disagree again — re-pin here deliberately.
  assert.match(chart, /chart\.data\.labels = labels;/);
  assert.match(chart, /chart\.data\.datasets\[0\]\.data = toValues\(values\);/);
  assert.match(chart, /chart\.data\.datasets\[i\]\.data = toValues\(s\.values\);/);
});

test('#191 the point list is a sibling of the canvas, not its child', () => {
  // role="img" makes the canvas a leaf: content inside it is skipped by AT,
  // so the list has to sit beside it.
  const canvas = chart.indexOf('<canvas ref={canvasRef}');
  // Matched as a tag, not a fixed string: the list gained an `aria-label` in
  // #211, and what this pin guards is the position, not the attribute order.
  const list = chart.search(/<ul\b[^>]*className="visually-hidden"/);
  assert.ok(canvas > 0 && list > canvas, 'the hidden list is not after the canvas');
  assert.ok(/<canvas[^>]*\/>/.test(chart.slice(canvas, list)), 'the canvas is not closed before the list');
  assert.match(chart, /summary\.points\.length > 0 &&/);
});

test('#191 styles.css carries a visually-hidden that hides without hiding from AT', () => {
  const body = rule(css, 'visually-hidden');
  assert.notEqual(body, '', 'the .visually-hidden rule is gone from web/src/styles.css');
  assert.match(body, /position:\s*absolute/, 'an in-flow hidden box would move the layout');
  assert.match(body, /clip-path:/);
  assert.match(body, /overflow:\s*hidden/);
  // The two properties that would remove the text from the accessibility tree
  // — i.e. silently undo the ticket while every markup pin stays green.
  assert.ok(!/display:\s*none/.test(body), 'display:none hides it from screen readers too');
  assert.ok(!/visibility:\s*hidden/.test(body), 'visibility:hidden hides it from screen readers too');
  // A negative margin inside .table-scroll (overflow-x: auto) risks a
  // scrollbar: the box must not reach outside its container.
  assert.ok(!/margin:\s*-/.test(body), 'a negative margin can trigger a scrollbar in .table-scroll');
});
