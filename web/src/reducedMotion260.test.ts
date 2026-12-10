// #260 pins (JS half): the Chart.js create-time animation is the one
// JS-expressible motion surface in the dashboard — LineChart.tsx builds the
// chart with NO animation opt-out, so Chart.js animates the FIRST draw
// (the ~1 s line-grow) no matter what the OS asks for; the update path
// already passes 'none' (:206), the create path (:110-158) was the gap.
// Scan finding C.94 (filing 38-reduced-motion.md) merged the CSS and chart
// animation into this ticket; the CSS half is pinned in
// reducedMotionCss260.test.ts.
//
// PROVENANCE + ANCHORS (re-verified on the live base @ 72be77a4):
//   - components/LineChart.tsx :101-168 create effect (`new Chart(canvas, {`
//     :110, options literal :118-157 — no `animation` key anywhere),
//     :170-207 update effect (`chart.update('none')` :206 — the pre-existing
//     guard this ticket preserves, not replaces), :28-37 PALETTE/SINGLE_COLOR/
//     SINGLE_FILL constants — #294 (SINGLE_FILL derivation) will touch those
//     LATER; this ticket stays OUT of them (zero overlap, disclosed).
//   - No other Chart.js consumer exists in web/src (grep 'chart.js' ->
//     LineChart.tsx only), and no requestAnimationFrame/WAAPI/inline-style
//     motion exists anywhere in the TSX tree (grepped at pin time) — the
//     create effect is the whole JS surface.
//
// PIN SHAPE (disclosed): the motion DECISION is extracted into a pure leaf
// (web/src/reducedMotion.ts — the modelRows/addResult lineage: the repo has
// no DOM harness, package.json carries no test tooling beyond node --test,
// so the honest testable shape is a module importable under node). Two
// arms per half:
//   - BEHAVIOUR arms DIRECT-IMPORT the leaf and execute it (the strongest
//     sanctioned form, #289/#291 precedent): the option mapping, the exact OS
//     query spelling, and the platform read across three platform states
//     (no window at all / matchMedia answering true / answering false) plus
//     a window WITHOUT matchMedia — the safe default is false ("no
//     preference known"), never "reduce" and never a throw.
//   - WIRING arm on comment-stripped source (exact-spelling needles,
//     fail-closed brace-matched `new Chart(` frame): the create effect must
//     consult the leaf, and the pre-existing 'none' update guard must
//     survive. Strip safety verified for THIS file at 72be77a4: after
//     /*…*/ and whole-line // removal every needle occurs exactly once and
//     no needle text lives inside a string literal.
// On pristine main the leaf does not exist yet, so this file fails at import
// (ERR_MODULE_NOT_FOUND) — recorded as the RED state; the CSS-half pins
// fail on their own assertions in the same run, independently.
//
// BLIND SPOTS (disclosed, #241 discipline):
// - The preference is read when a chart is CREATED (per mount). Toggling the
//   OS setting mid-session applies on the next chart mount, not live — a
//   change-listener would be new surface beyond the ticket's S-size fence;
//   pages remount charts on navigation, so the bound is one visit.
// - No browser truth: the pins prove the mapping and the wiring, not painted
//   frames; `animation: false` is Chart.js's documented whole-chart opt-out.
//
// NON-COVERAGE, verified not assumed: chartA11y191/211 pin the canvas
// aria-label and summary list (rendered from chartSummary — untouched);
// lineChartDrift265 pins the toValues normaliser seam (:46, :109, :186-197 —
// untouched); cssTokens259 pins colours only; the #259 adjacency guard
// (cssTokens259.test.ts) is re-run green alongside this file.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { REDUCED_MOTION_QUERY, prefersReducedMotion, chartAnimation } from './reducedMotion.ts';

// ---- behaviour arms: the pure leaf -----------------------------------------

test('#260 chartAnimation maps the preference onto the Chart.js option fragment', () => {
  // Reduce asked -> the fragment kills EVERY chart animation (initial draw
  // included); not asked -> an empty fragment, so Chart.js's own default
  // stands and the spread adds no key.
  assert.deepEqual(chartAnimation(true), { animation: false });
  assert.deepEqual(chartAnimation(false), {});
});

test('#260 the OS query is spelled exactly like the media feature', () => {
  // A typo'd query silently disables the whole feature — the classic
  // prefers-reduced-motion failure mode. Freeze the spelling.
  assert.equal(REDUCED_MOTION_QUERY, '(prefers-reduced-motion: reduce)');
});

test('#260 prefersReducedMotion reads the platform and defaults to false when it cannot answer', () => {
  const g = globalThis as { window?: unknown };
  const hadWindow = 'window' in g;
  const original = g.window;
  try {
    // 1. node / SSR-shaped platform: no window at all -> false, no throw.
    delete g.window;
    assert.equal(prefersReducedMotion(), false, 'a platform without window must answer false, not throw');
    // 2. a window WITHOUT matchMedia (stubborn old engine) -> false.
    g.window = {};
    assert.equal(prefersReducedMotion(), false, 'a window without matchMedia must answer false');
    // 3. matchMedia answering true -> true, and the query it was asked with
    //    is the frozen OS feature (recorded, not assumed).
    const queries: string[] = [];
    g.window = { matchMedia: (q: string) => { queries.push(q); return { matches: true, media: q }; } };
    assert.equal(prefersReducedMotion(), true);
    assert.deepEqual(queries, [REDUCED_MOTION_QUERY], 'the platform must be asked THE reduced-motion query, exactly once');
    // 4. matchMedia answering false -> false (no preference).
    g.window = { matchMedia: (q: string) => { queries.push(q); return { matches: false, media: q }; } };
    assert.equal(prefersReducedMotion(), false);
    assert.equal(queries.length, 2, 'each call asks the platform exactly once');
  } finally {
    if (hadWindow) g.window = original;
    else delete g.window;
  }
});

// ---- wiring arm: LineChart consults the leaf -------------------------------

test('#260 LineChart consults the preference when it builds the chart, and keeps the none-update', () => {
  const raw = readFileSync(new URL('./components/LineChart.tsx', import.meta.url), 'utf8');
  // Strip /* … */ comments, then whole-line // comments. Verified inert for
  // this file at 72be77a4: no needle text occurs inside a string literal.
  const code = raw
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/^[ \t]*\/\/.*$/gm, '');

  // The import: exact spelling, exactly once.
  const importNeedle = "import { chartAnimation, prefersReducedMotion } from '../reducedMotion';";
  const imports = code.split(importNeedle).length - 1;
  assert.equal(imports, 1, `LineChart must import { chartAnimation, prefersReducedMotion } exactly once (found ${imports})`);

  // Brace-match the `new Chart(canvas, { … })` create frame: the options
  // literal must spread the fragment, computed from the platform read.
  const at = code.indexOf('new Chart(canvas,');
  assert.ok(at >= 0, 'the create effect no longer builds via new Chart(canvas, …) — re-pin deliberately');
  assert.equal(code.indexOf('new Chart(canvas,', at + 1), -1, 'more than one new Chart(canvas, …) site — re-pin deliberately');
  const open = code.indexOf('{', at);
  assert.ok(open > at, 'no options literal follows new Chart(canvas,');
  let depth = 0;
  let close = -1;
  for (let i = open; i < code.length; i++) {
    if (code[i] === '{') depth += 1;
    else if (code[i] === '}') {
      depth -= 1;
      if (depth === 0) { close = i; break; }
    }
  }
  assert.ok(close > open, 'the create frame is not brace-balanced — fail closed');
  const frame = code.slice(open, close + 1);
  assert.ok(frame.includes('prefersReducedMotion()'), 'the create effect must read the platform preference (#260)');
  assert.ok(frame.includes('...chartAnimation('), 'the create effect must spread the animation fragment into its options (#260)');

  // The pre-existing guard survives: data refreshes never animated.
  assert.ok(code.includes("chart.update('none')"), "the update path's 'none' mode must survive (#260 preserves, not replaces)");
});
