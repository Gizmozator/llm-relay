// hexToRgba (#294): the one colour derivation the chart lane needs — turn a
// palette hex accent into the CSS rgba() string a canvas fill wants, so the
// value never has to be hand-copied again. Before #294 LineChart.tsx carried
// its single-series area fill as a literal rgba() copy of PALETTE[0] at 12%
// alpha, beside a comment claiming a palette edit moved both line and fill;
// it moved neither-for-one — the fill silently desynced the moment anyone
// edited the palette's first entry.
//
// Pure leaf in the modelRows/addResult lineage: zero imports, deterministic,
// testable under plain `node --test` (no DOM harness exists in this repo —
// the reducedMotion.ts precedent). HONEST TYPING, fail loud: anything that
// is not exactly a six-digit #rrggbb string, or whose alpha is not finite,
// throws TypeError rather than emitting rgba(NaN, NaN, NaN, …) — a
// garbage-in/garbage-out conversion here would recreate the silent-desync
// class this module exists to kill. The alpha arm closed #301's gap: NaN
// and ±Infinity used to pass through, and String(NaN) renders "NaN" — an
// INVALID rgba() declaration browsers silently DROP, the silent-desync
// failure mode through the one channel this header had left unguarded.
// Finite alphas still pass through to the CSS text verbatim (String(alpha)):
// range clamping is the paint layer's contract — CSS and Chart.js both
// clamp out-of-range alpha themselves, and clamping here would invent
// semantics they already own.
//
// Output format is frozen two ways: by lineChartFill294.test.ts (parity +
// independent-parse arms) and by parity with the pre-#294 literal itself —
// `rgba(r, g, b, a)`, spaces after the commas, no leading zeros, alpha in
// shortest form ('rgba(56, 189, 248, 0.12)').

/** Convert a six-digit hex colour to a CSS rgba() string at the given alpha.
 *  Throws TypeError on anything that is not exactly #rrggbb (case-insensitive),
 *  or on a non-finite alpha — NaN / ±Infinity would render an invalid CSS
 *  declaration browsers silently drop (#301). Finite alphas pass through
 *  verbatim; range clamping belongs to the paint layer. */
export function hexToRgba(hex: string, alpha: number): string {
  const m = /^#([\da-f]{6})$/i.exec(hex);
  if (!m) {
    throw new TypeError(`hexToRgba: expected a six-digit #rrggbb colour, got ${JSON.stringify(hex)}`);
  }
  // #301: the alpha channel joins the hex argument under the fail-loud
  // contract. String(NaN) === "NaN" / String(±Infinity) render invalid
  // rgba() tokens the browser DROPS silently — the silent-desync class.
  // String(), not JSON.stringify(): the latter collapses non-finite numbers
  // to "null", destroying the got-value this contract exists to name.
  if (!Number.isFinite(alpha)) {
    throw new TypeError(`hexToRgba: expected a finite numeric alpha, got ${String(alpha)}`);
  }
  const n = parseInt(m[1], 16);
  const r = (n >> 16) & 0xff;
  const g = (n >> 8) & 0xff;
  const b = n & 0xff;
  return `rgba(${r}, ${g}, ${b}, ${alpha})`;
}
