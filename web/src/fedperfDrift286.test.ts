// #286 pins: the fedperf series helpers must survive the SAME drift law that
// motivated #265 — a wire field that arrives as a truthy non-array (string,
// number, boolean, object, array-like) must project to NO points, never throw.
// Pre-fix, latencySeries and numericSeries guarded with `(x ?? [])`: the ??
// operator covers NULLISH only, so every non-nullish non-array rode straight
// into `.map` and threw a TypeError DURING RENDER — the helpers are invoked
// while building the series JSX props (AdminFedPerf.tsx :326-327/:352, the
// CPU/RAM headroom panels :467/:481) and linkLatencyCaption runs in the
// component body (:239) over the same drifted `link_latency` field. The
// failure is contained by the ErrorBoundary stack (main.tsx:40 top-level +
// per-route boundaries) — the visible fallback replaces the whole FedPerf
// view until reload, not a blank page — but the panels that ride LineChart's
// toValues normaliser (post-#265) survived ANY drift, while the helper-
// projected panels died BEFORE data ever reached LineChart, despite these
// helpers' own doc comments promising "never a throw" and "a missing array
// projects to no points at all". The fix routes every wire-seam read in
// fedperf.ts through ONE exported normaliser, `toBucketArray`
// (`Array.isArray(x) ? x : []`), the same rule LineChart's toValues uses.
//
// PIN SHAPE — REAL BEHAVIOUR, direct import (the strongest sanctioned form):
// unlike LineChart.tsx (chartA11y211's stated no-import rule), fedperf.ts is
// a pure .ts module — its only import is `import type` from './api', erased
// at runtime — and fedperf.test.ts already imports it under `node --test`
// (12/12 green on this tree), so the helpers are imported HERE and executed
// against every drift shape: the defect arms die on the ACTUAL render-phase
// TypeError, not on a source-format needle. The one structural claim a
// behaviour pin cannot make — that ONE shared normaliser owns the seam rather
// than three inline guards — rides the comment-stripped source shape (the
// vendoredcss156/lineChartDrift265 idiom) with a fail-closed anchor: pre-fix
// the definition does not exist and the needle dies loudly, never vacuously.
// fedperf.ts carries no `//` or `/*` inside a string literal, so the blunt
// comment strip is safe here.
//
// ADJUDICATION PINNED (ticket context paragraph): the gap-mapping semantics
// are KEPT — normalise THEN map. A nullish bucket inside a REAL array stays a
// NaN gap (the documented a11y behaviour: sparse points render as gaps, never
// misleading 0 spikes), and drift projects to ZERO points — a drifted field is
// never parsed into numbers and never padded with NaN, because inventing
// buckets the wire never sent would be fabricating data. The raw-field panels
// keep their post-#265 posture; the asymmetry is now semantic (projected
// panels gap-map, raw panels hand values through), never a crash difference.
//
// BLIND SPOTS (disclosed, #241 discipline):
// - No React is executed: the pins prove the helpers' behaviour, not a rendered
//   chart. ErrorBoundary containment of a render throw is cited from main.tsx,
//   not asserted here.
// - The shape arm freezes the shipped spelling (function name, call count of
//   exactly 3, zero `?? []` in the module); a deliberate restructure must re-pin.
// - The caption arm pins the adjudicated degradation: a drifted link_latency
//   reads as "no sample proven", so the restart caption renders instead of the
//   chart dying — reload heals; a slightly imperfect caption beats a dead view.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { latencySeries, numericSeries, linkLatencyCaption } from './fedperf.ts';

/** Cast any drifted wire shape into the helper's declared parameter type: the
 *  compile-time contract is a lie under API drift, which is the whole point. */
function drifted<T>(v: unknown): T {
  return v as unknown as T;
}

// The drift set: the ticket's named class (truthy non-arrays — string, number,
// object, array-like) PLUS the falsy non-nullish shapes (0, '', false) that ??
// also misses — every one of them pre-fix rode into `.map`/`.some` verbatim.
const DRIFT: unknown[] = ['nope', '', 42, 0, false, {}, { 0: 1 }, { length: 2, 0: 'a', 1: 'b' }];

const BUCKET = { min: 1, avg: 2, p95: 3, max: 4, n: 5 };

test('#286 latencySeries: non-array drift projects to NO points, never throws', () => {
  // Pre-fix, every iteration below dies with the ACTUAL render-phase TypeError
  // ("(latency ?? []).map is not a function") — the defect, captured live.
  for (const d of DRIFT) {
    const out = latencySeries(drifted(d), 'avg');
    assert.deepEqual(out, [], `drift ${JSON.stringify(d)} must project to no points, got ${JSON.stringify(out)}`);
  }
  // The nullish control was ALREADY green pre-fix (?? covers those) and must
  // stay green: the seam fix widens the guard, it never narrows it.
  assert.deepEqual(latencySeries(null, 'avg'), []);
  assert.deepEqual(latencySeries(undefined, 'avg'), []);
  // Healthy arrays pass through the seam UNCHANGED — same projection as before.
  assert.deepEqual(latencySeries([null, BUCKET], 'avg'), [NaN, 2]);
  assert.deepEqual(latencySeries([], 'avg'), []);
});

test('#286 numericSeries: the same seam rule — drift projects to NO points, never throws', () => {
  for (const d of DRIFT) {
    const out = numericSeries(drifted(d));
    assert.deepEqual(out, [], `drift ${JSON.stringify(d)} must project to no points, got ${JSON.stringify(out)}`);
  }
  assert.deepEqual(numericSeries(null), []);
  assert.deepEqual(numericSeries(undefined), []);
  assert.deepEqual(numericSeries([1.5, null, 3]), [1.5, NaN, 3]);
  assert.deepEqual(numericSeries([]), []);
});

test('#286 gap semantics survive the seam (adjudication): NaN gaps stay, drift is never fabricated', () => {
  // KEPT semantics: inside a REAL array a nullish/undefined bucket is a NaN
  // gap and a missing stat is a gap too — the documented a11y behaviour.
  assert.deepEqual(latencySeries([null, BUCKET, undefined], 'avg'), [NaN, 2, NaN]);
  assert.deepEqual(numericSeries([1.5, null, Number.POSITIVE_INFINITY]), [1.5, NaN, NaN]);
  // Drift is ZERO points — never parsed, never NaN-padded: a numeric string is
  // not a series, and an array-like of buckets is not an array. Inventing
  // buckets the wire never sent would be fabricating data the chart must not
  // see (and a per-element NaN padding would fake a full-length axis).
  assert.deepEqual(numericSeries(drifted('123')), []);
  assert.deepEqual(latencySeries(drifted({ 0: { avg: 9 } }), 'avg'), []);
  for (const d of DRIFT) {
    assert.equal(latencySeries(drifted(d), 'avg').length, 0, `drift ${JSON.stringify(d)} must not pad points`);
    assert.equal(numericSeries(drifted(d)).length, 0, `drift ${JSON.stringify(d)} must not pad points`);
  }
});

test('#286 linkLatencyCaption: drifted link_latency degrades to the caption instead of a render throw', () => {
  const now = Date.now();
  // The component-body call (AdminFedPerf.tsx:239) over a drifted field is the
  // pre-fix render-phase throw; post-fix it degrades honestly: the drift reads
  // as "no sample proven", so the restart caption renders and the view lives.
  const cap = linkLatencyCaption([{ link_live: true, link_latency: drifted('nope') }], '', now);
  assert.ok(cap, 'drifted link_latency must yield the caption, not a throw and not null');
  // Controls green PRE-FIX BY DESIGN — each returns before the fragile read,
  // proving the death was exactly the hasSample line and nothing else moved:
  // a past window says no at the first gate ...
  assert.equal(linkLatencyCaption([{ link_live: true, link_latency: drifted('nope') }], '2020-01-01T00:00:00Z', now), null);
  // ... and a peer without a live tunnel never reaches the read either.
  assert.equal(linkLatencyCaption([{ link_live: false, link_latency: drifted('nope') }], '', now), null);
  // A REAL sample on a live peer still suppresses the caption (healthy path).
  assert.equal(linkLatencyCaption([{ link_live: true, link_latency: [BUCKET] }], '', now), null);
});

test('#286 ONE shared normaliser owns every wire-seam read — no ?? [] left in fedperf.ts', () => {
  const raw = readFileSync(new URL('./fedperf.ts', import.meta.url), 'utf8');
  const code = raw
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '');
  // Fail-closed anchor: pre-fix the definition does not exist and this dies
  // loudly (assertion RED, never a vacuous pass, per the lineChartDrift265
  // discipline).
  assert.match(
    code,
    /export function toBucketArray/,
    'fedperf.ts exports no `toBucketArray` normaliser — the #286 fix has not landed (fail-closed anchor)',
  );
  // Exactly three call sites: latencySeries, numericSeries, linkLatencyCaption.
  // A fourth raw `?? []` read re-appearing, or the helper being bypassed
  // somewhere, moves this count — re-pin deliberately (the #265 count idiom).
  assert.equal(
    (code.match(/toBucketArray\(/g) ?? []).length,
    3,
    'expected exactly three toBucketArray call sites (both series helpers + the caption gate)',
  );
  // The nullish-only operator is the DEFECT (#286): it must be gone from the
  // whole module, comments included, so no seam can regress to it silently.
  assert.doesNotMatch(code, /\?\? \[\]/, 'a `?? []` seam survived in fedperf.ts — the nullish-only guard is the defect');
});