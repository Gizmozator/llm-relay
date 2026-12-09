// #265 pins: LineChart's two effects must hand Chart.js the SAME drift rule.
// The create effect was always guarded (radii input normalised, datasets born
// with `data: []`), while the update effect guarded only its radii computation
// and assigned the RAW `s.values` / `values ?? []` prop into the datasets —
// so a drifted payload (missing/non-array series values, the #61/#141 case
// that already reached pointRadii and chartSummary once) could blank or throw
// the chart on the first refetch while the a11y summary kept defending itself:
// two failure modes for one defect, and the "same non-array guard as the
// create effect" comment claimed a parity that did not exist. The fix routes
// every values read through ONE helper, `toValues`.
//
// PIN SHAPE, per the ticket's sanctioned "source pin (house style)": Node
// cannot import a `.tsx` (chartA11y211.test.ts states that rule for THIS
// component in as many words), and the repo carries no DOM harness — package.json
// has no React test tooling and inventing one is out of the ticket's scope —
// so the wiring is pinned the way chartA11y191/chartA11y211/fedperf61 pin this
// file: read the source, strip comments (prose must not parse as code, the
// vendoredcss156 idiom), assert the shapes. ONE arm goes further on the
// chatDropJoin279 extract-and-run discipline: the helper DEFINITION is
// bracket-extracted and EXECUTED, so an inverted or vacuous normaliser dies on
// behaviour, not just on format. Pre-fix the definition does not exist and the
// extraction anchor fails loudly (assertion RED, never a link error).
//
// BLIND SPOTS (disclosed, #241 discipline):
// - No arm executes the React effects themselves: the pins prove the source
//   shapes, not a rendered chart. Chart.js behaviour on a non-array dataset is
//   upstream's business; what is pinned here is that NOTHING raw reaches it.
// - The extraction anchors assume the helper stays a one-line arrow with the
//   annotated signature; a rewrite must re-pin deliberately — the anchors fail
//   closed, they do not pass vacuously.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const raw = readFileSync(new URL('./components/LineChart.tsx', import.meta.url), 'utf8');
// Comments stripped so neither prose nor a stale comment can stand in for (or
// against) a real call site. This component carries no `//` or `/*` inside a
// string literal, so the blunt strip is safe here (it would NOT be on a file
// with URLs in strings).
const code = raw
  .replace(/\/\*[\s\S]*?\*\//g, '')
  .replace(/\/\/[^\n]*/g, '');

/** The shipped `toValues` definition, extracted and executed: the annotations
 *  are stripped mechanically and EVERY substitution is asserted to have fired —
 *  a rewritten signature fails the harness instead of quietly testing a
 *  reconstruction (chatDropJoin279's fail-closed discipline). */
function shippedToValues(): (v: unknown) => unknown {
  const def = code.match(/^const toValues = (.+)$/m);
  assert.ok(
    def,
    'LineChart.tsx defines no `const toValues = ...` normaliser — the #265 fix has not landed (fail-closed anchor)',
  );
  let body = def[1];
  const beforeSig = body;
  body = body.replace('(v: unknown): number[] =>', '(v) =>');
  assert.notEqual(body, beforeSig, 'the helper signature changed shape — update this harness');
  const beforeCast = body;
  body = body.replace(' as number[]', '');
  assert.notEqual(body, beforeCast, 'the helper cast changed shape — update this harness');
  const beforeSemi = body;
  body = body.replace(/;$/, '');
  assert.notEqual(body, beforeSemi, 'the helper no longer ends in `;` — update this harness');
  return new Function(`return (${body});`)() as (v: unknown) => unknown;
}

test('#265 the normaliser exists and turns every drift shape into an array', () => {
  const toValues = shippedToValues();
  assert.deepEqual(toValues([1, 2, 3]), [1, 2, 3], 'a healthy series must pass through untouched');
  assert.deepEqual(toValues([]), [], 'an empty series stays empty');
  for (const drift of [undefined, null, 'nope', 42, {}, { 0: 1 }]) {
    const out = toValues(drift);
    assert.ok(
      Array.isArray(out),
      `drift ${JSON.stringify(drift)} must normalise to an array, got ${typeof out}`,
    );
    assert.equal(
      out.length,
      0,
      `drift ${JSON.stringify(drift)} must normalise to EMPTY, not to a broken passthrough`,
    );
  }
});

test('#265 both effects compute radii through the ONE normaliser', () => {
  // create effect (:100 era):
  assert.match(code, /pointRadii\(\(series \?\? \[\]\)\.map\(\(s\) => toValues\(s\.values\)\)\)/);
  // update effect (:173 era):
  assert.match(code, /pointRadii\(src\.map\(\(s\) => toValues\(s\.values\)\)\)/);
  // The inline per-site guards are gone: the helper OWNS the rule, so a third
  // copy cannot diverge from it.
  assert.doesNotMatch(
    code,
    /Array\.isArray\(s\.values\)/,
    'an inline s.values guard survived next to the helper — one normaliser, not three',
  );
});

test('#265 no dataset write carries a raw values prop into Chart.js', () => {
  // rebuild path (dataset set changed):
  assert.match(code, /multiDataset\(s\.label, i, toValues\(s\.values\), r, h\)/);
  // in-place path (set matched):
  assert.match(code, /chart\.data\.datasets\[i\]\.data = toValues\(s\.values\);/);
  // single-series path:
  assert.match(code, /chart\.data\.datasets\[0\]\.data = toValues\(values\);/);
  // And the pre-#265 raw shapes are gone for good:
  assert.doesNotMatch(
    code,
    /chart\.data\.datasets = src\.map\(\(s, i\) => multiDataset\(s\.label, i, s\.values,/,
  );
  assert.doesNotMatch(code, /\.data = s\.values;/);
  assert.doesNotMatch(code, /\.data = values \?\? \[\];/);
});

test('#265 exactly five call sites ride the one normaliser', () => {
  // The five: create radii, update radii, dataset rebuild, in-place write,
  // single-series write. A sixth raw assignment appearing without the helper,
  // or the helper being unwrapped somewhere, moves this count — re-pin it
  // deliberately (the EnumSelect-count idiom from ModelCells #212).
  assert.equal((code.match(/toValues\(/g) ?? []).length, 5);
});
