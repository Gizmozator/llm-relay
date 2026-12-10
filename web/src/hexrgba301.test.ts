// #301 pins: hexToRgba's ALPHA channel joins its hex argument under the
// module's fail-loud contract. The hexrgba.ts header promises "HONEST
// TYPING, fail loud … rather than emitting rgba(NaN, NaN, NaN, …)" — but
// pre-#301 the promise guarded ONLY the hex argument: alpha interpolated
// verbatim, and the header's alpha disclosure ("CSS and Chart.js both
// clamp out-of-range alpha themselves") is INCOMPLETE for non-finite
// values — String(NaN) renders "NaN" and String(±Infinity) renders
// "Infinity", making the WHOLE rgba() declaration invalid CSS, which
// browsers SILENTLY DROP. That is the silent-desync failure class the
// module exists to kill, arriving through the one unguarded channel: a
// future call site computing alpha (0.12-style literal today at
// LineChart.tsx's SINGLE_FILL — zero trigger surface now, exposure is
// future) can hand hexToRgba a NaN and watch the fill vanish with no
// error anywhere.
//
// PROVENANCE + ANCHORS (re-verified live at 11b090d051b1):
//   - hexrgba.ts :11-14 the fail-loud promise (hex-only guard), :15-18
//     the alpha disclosure, :27-31 the hex regex throw (the idiom mirrored:
//     `hexToRgba: expected …, got <value>`), :36 the verbatim `${alpha}`
//     interpolation — the unguarded channel.
//   - Sole caller: components/LineChart.tsx :44 SINGLE_FILL =
//     hexToRgba(PALETTE[0], 0.12) — module-scope literal, finite, safe.
//     Provenance: #294 lane (7b5ae804 + f7289e54), noted in #294's
//     sweep-13 audit.
//
// PIN SHAPE (disclosed): direct-import of the pure leaf under plain
// `node --test` — no DOM harness exists (the lineChartFill294/reducedMotion
// precedent; lineChartFill294.test.ts :137's dynamic-import idiom kept so
// each arm stands alone). THREE tests:
//   - the NaN leg and the ±Infinity leg are the named REDS on pristine
//     11b090d0 (301-red.log): both die on "missing expected exception"
//     while the wire probe recorded the pre-fix garbage returns verbatim —
//     'rgba(255, 255, 255, NaN)' and 'rgba(255, 255, 255, Infinity)'.
//     Each leg asserts the throw NAMES the module and the got-value: the
//     got-value is String(alpha), NOT JSON.stringify(alpha) — the latter
//     collapses NaN/Infinity to "null" and would destroy the very value
//     the contract exists to name (the hex idiom's JSON.stringify is safe
//     for strings only; disclosed deviation).
//   - the finite-verbatim control arm is GREEN PRE-FIX BY DESIGN (the
//     addResultDrift291 control precedent): a scope fence proving the fix
//     refuses non-finite alphas and NEVER clamps — finite-but-out-of-range
//     alpha (1.5, -0.5) must keep rendering verbatim, because the header
//     discloses range clamping as the paint layer's contract. A later
//     "helpful" clamp dies here.
import test from 'node:test';
import assert from 'node:assert/strict';

const WHITE = '#ffffff';

// Shared discriminator: TypeError, message names the module AND the
// got-value as it renders (String(alpha)), never a collapsed "null".
function expectAlphaRefusal(alpha: number, gotText: string): (err: unknown) => boolean {
  return (err: unknown) => {
    assert.ok(err instanceof TypeError, `expected a TypeError, got ${String(err)}`);
    const msg = err instanceof Error ? err.message : String(err);
    assert.ok(msg.includes('hexToRgba'), `the throw must name the module, got: ${msg}`);
    assert.ok(msg.includes(gotText), `the throw must name the got-value (${gotText}), got: ${msg}`);
    assert.ok(!msg.includes('null'), `the got-value must not collapse to null (JSON.stringify shape), got: ${msg}`);
    return true;
  };
}

test('#301 hexToRgba fails loud on NaN alpha instead of painting an invalid rgba(…, NaN)', async () => {
  const { hexToRgba } = await import('./hexrgba.ts');
  // Pre-fix this RETURNS 'rgba(255, 255, 255, NaN)' — invalid CSS the
  // browser silently drops: the silent-desync class through the back door.
  assert.throws(
    () => hexToRgba(WHITE, Number.NaN),
    expectAlphaRefusal(Number.NaN, 'NaN'),
    'hexToRgba(#ffffff, NaN) must throw TypeError, not emit a declaration browsers drop',
  );
});

test('#301 hexToRgba fails loud on ±Infinity alpha — same invalid-declaration class', async () => {
  const { hexToRgba } = await import('./hexrgba.ts');
  // Both signs: String(Number.POSITIVE_INFINITY) === 'Infinity' and
  // String(Number.NEGATIVE_INFINITY) === '-Infinity' are equally invalid
  // rgba() alpha tokens.
  assert.throws(
    () => hexToRgba(WHITE, Number.POSITIVE_INFINITY),
    expectAlphaRefusal(Number.POSITIVE_INFINITY, 'Infinity'),
    'hexToRgba(#ffffff, +Infinity) must throw TypeError',
  );
  assert.throws(
    () => hexToRgba(WHITE, Number.NEGATIVE_INFINITY),
    expectAlphaRefusal(Number.NEGATIVE_INFINITY, '-Infinity'),
    'hexToRgba(#ffffff, -Infinity) must throw TypeError',
  );
});

test('#301 hexToRgba leaves finite alphas verbatim — the guard refuses, never clamps', async () => {
  const { hexToRgba } = await import('./hexrgba.ts');
  // GREEN PRE-FIX BY DESIGN (scope fence): the #301 guard's contract is
  // finiteness ONLY. Range clamping stays the paint layer's per the module
  // header's disclosure — finite-but-out-of-range alpha renders verbatim,
  // and a future clamp added "for safety" reddens this arm.
  assert.equal(hexToRgba(WHITE, 0.12), 'rgba(255, 255, 255, 0.12)', 'the in-range contract rides untouched');
  assert.equal(hexToRgba(WHITE, 0), 'rgba(255, 255, 255, 0)', 'zero alpha is finite and legal');
  assert.equal(hexToRgba(WHITE, 1), 'rgba(255, 255, 255, 1)', 'full alpha is finite and legal');
  assert.equal(hexToRgba(WHITE, 1.5), 'rgba(255, 255, 255, 1.5)', 'finite >1 alpha passes through unclamped (paint layer owns the clamp)');
  assert.equal(hexToRgba(WHITE, -0.5), 'rgba(255, 255, 255, -0.5)', 'finite <0 alpha passes through unclamped');
});
