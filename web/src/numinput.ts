// Strict numeric-input parsing (pure — no JSX, so `node --test` can pin it;
// ui.tsx re-exports parseNumInput and renders the editors on top of it).
// The rule every numeric editor here follows: free-typed text is either a
// strict number or invalid — never silently truncated to its numeric prefix.

/**
 * Parse free-typed numeric input with ONE strict rule shared by every
 * numeric editor: ^\d+([.,]\d*)?$ | ^[.,]\d+$ — digits with at most ONE
 * decimal separator, dot OR comma (comma serves EU keyboards), including
 * the shorthands ".5" (→ 0.5) and "5." (→ 5); at least one digit required.
 * Anything else is invalid: no sign, no exponent, no hex, no thousands
 * separators. A dot is always the decimal separator; "1,000" is REJECTED
 * as ambiguous (comma + exactly three digits could be a thousands
 * separator) instead of silently becoming 1000 or 1 — type 1000 for one
 * thousand. Returns null when the input does not match.
 */
export function parseNumInput(raw: string): number | null {
  const s = raw.trim();
  if (!/^(\d+([.,]\d*)?|[.,]\d+)$/.test(s)) return null;
  if (/^\d+,\d{3}$/.test(s)) return null; // "1,000": ambiguous with a thousands separator
  const n = Number(s.replace(',', '.'));
  // The regex admits arbitrarily long digit runs; a pasted 400-digit
  // number would otherwise commit as Infinity.
  return Number.isFinite(n) ? n : null;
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
