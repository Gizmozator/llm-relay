// Strict numeric-input parsing (pure — no JSX, so `node --test` can pin it;
// ui.tsx re-exports parseNumInput and renders the editors on top of it).
// The rule every numeric editor here follows: free-typed text is either a
// strict number or invalid — never silently truncated to its numeric prefix.

/** Smallest normal IEEE-754 double (2^-1022 ≈ 2.2e-308): below it doubles
 *  go subnormal and lose significant digits — the real precision-loss
 *  boundary. JS has no Number.MIN_NORMAL, so the constant is spelled out
 *  (#141; the old 1e-300 cut rejected representable values above the true
 *  boundary while admitting others below it). */
const MIN_NORMAL = 2 ** -1022;

/**
 * Parse free-typed numeric input with ONE strict rule shared by every
 * numeric editor: ^\d+([.,]\d*)?$ | ^[.,]\d+$ — digits with at most ONE
 * decimal separator, dot OR comma (comma serves EU keyboards), including
 * the shorthands ".5" (→ 0.5) and "5." (→ 5); at least one digit required.
 * Anything else is invalid: no sign, no exponent, no hex, no thousands
 * separators. A dot is always the decimal separator; "1,000" is REJECTED
 * as ambiguous (comma + exactly three digits could be a thousands
 * separator) instead of silently becoming 1000 or 1 — type 1000 for one
 * thousand. Values a double cannot carry exactly are rejected too: more
 * than 15 significant digits UNLESS the digits round-trip exactly (a pasted
 * long id would commit as a rounded neighbour, while a weight seeded from
 * String(stored) is legitimately 16–17 digits long — see roundTripsExactly,
 * #50 + #160), and a non-zero decimal that underflows to 0 (a price would
 * silently become free) (#50). Returns null when the input does not match.
 */
export function parseNumInput(raw: string): number | null {
  const s = raw.trim();
  if (!/^(\d+([.,]\d*)?|[.,]\d+)$/.test(s)) return null;
  if (/^\d+,\d{3}$/.test(s)) return null; // "1,000": ambiguous with a thousands separator
  const n = Number(s.replace(',', '.'));
  // The regex admits arbitrarily long digit runs; a pasted 400-digit
  // number would otherwise commit as Infinity.
  if (!Number.isFinite(n)) return null;
  // A non-zero decimal that underflows must not commit — in a price field 0
  // silently means "free" (#50). Two shapes: it lands on a subnormal (still
  // non-zero), or it underflows all the way to exactly 0, which the first
  // check alone lets through — so a parsed 0 is only honest if the input
  // carried no significant digit at all (#50 ocr).
  // MIN_NORMAL (~2.2e-308) is the real subnormal boundary; the old 1e-300 cut
  // rejected exactly-representable values in [5e-324, 1e-300) as "underflowed"
  // while admitting 1e-31 (#141).
  if (n === 0 ? /[1-9]/.test(s) : Math.abs(n) < MIN_NORMAL) return null;
  // Beyond 15 significant digits a double cannot hold what was typed: the
  // committed number would differ from the digits on screen. Reject rather
  // than silently round (a pasted 21-digit id would "save" as a different
  // 21-digit id) (#50).
  // Split on the separator so integer and fractional zeros are handled
  // separately (#140): leading zeros are never significant, trailing zeros
  // are only insignificant AFTER the separator. Stripping them from the
  // whole digit string defeated this guard for any input with a separator:
  // "100000000000000000000000.0" reduced to sig "1" and committed as 1e23,
  // which a double cannot hold exactly ("1.0000000000000000" is exactly 1
  // and must still commit, #50 ocr).
  const [intPart, fracPart = ''] = s.split(/[.,]/);
  const sig = intPart.replace(/^0+/, '') + fracPart.replace(/0+$/, '');
  if (sig.length > 15 && !roundTripsExactly(intPart, fracPart, n)) return null;
  return n;
}

/**
 * Whether `n` is exactly the decimal the input carried, so a run of MORE THAN
 * 15 significant digits may still be committed without rounding. The 15-digit
 * cap above exists to stop silent rounding, not to cap length, and the group
 * member editor seeds weights from `String(stored)` — the shortest form that
 * round-trips a double, which can be 16 or 17 digits ("75.28718696522287").
 * Such a string converts back to the same digits and is honest; a pasted
 * 21-digit id converts to a rounded neighbour ("123456789012345680000") and
 * stays rejected (#50 intent, #160 fix).
 *
 * The test is a string comparison on purpose: `Number(String(n)) === n` holds
 * for every finite double and would prove nothing. It drops what `String()`
 * drops — leading integer zeros, trailing fractional zeros, a bare trailing
 * separator — since none of them change the value.
 *
 * Comma separator: normalised to a dot (the canon below always joins with
 * "."). `String()` only ever emits ".", and the parser already computes the
 * value from the dot form, so a comma is a keyboard convenience (#50), not a
 * second number: accepting "75.28718696522287" while refusing "75,28718696522287"
 * would re-create the #160 block for an EU keyboard and guard nothing, because
 * both parse to the identical double. "1,000" is still rejected earlier, as the
 * ambiguous thousands separator it is.
 *
 * A value whose `String()` form uses an exponent can never equal this dot-only
 * canon, so those inputs stay rejected at both ends: |n| ≥ 1e21 (e.g. #140's
 * "100000000000000000000000.0", which is 1e23) and |n| < 1e-6. The small end
 * means a bench-seeded weight below ~1e-6 whose fixed form carries more than 15
 * counted digits (e.g. 3.333333333333333e-7) is still refused here — the #160
 * symptom survives in that band, which is a weights-only concern and tracked
 * separately from this parser change.
 */
function roundTripsExactly(intPart: string, fracPart: string, n: number): boolean {
  const int = intPart.replace(/^0+/, '') || '0';
  const frac = fracPart.replace(/0+$/, '');
  return String(n) === int + (frac ? '.' + frac : '');
}

/** Strict number that must be > 0 (price-calculator inputs: power, speed,
 *  electricity). "12abc" and "1e3" are invalid, not silently 12 or 1000. */
export function posNumInput(raw: string): number | null {
  const n = parseNumInput(raw);
  return n !== null && n > 0 ? n : null;
}

/**
 * Strict parse of the price calculator's four editable price fields (in
 * currency/1M, order preserved): returns the numbers, or null when ANY
 * field is unparseable — "1,5" is 1.5 or invalid, never 1; "12abc" is
 * invalid, never 12. The strict parser is unsigned, so a negative never
 * parses and needs no separate guard.
 */
export function parsePriceFields(raws: string[]): number[] | null {
  const out: number[] = [];
  for (const r of raws) {
    const n = parseNumInput(r);
    if (n === null) return null;
    out.push(n);
  }
  return out;
}
