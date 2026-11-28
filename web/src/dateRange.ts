// Shared date-range filter rule for the Usage and History pages (scan2 ocr
// round) — the same pure-module pattern as pagination.ts / usageKey.ts:
// both pages gate every query and the filter-bar banner on this one rule,
// so the rule and its copy cannot drift between them.
export type DateRangeProblem = 'missing' | 'inverted';

/**
 * ISO dates compare lexicographically: From after To is an empty range.
 * A cleared bound is a problem too (scan2 #50/#71): empty bounds are
 * dropped from the query and the server silently substitutes its own
 * last-30-days default — the table would show a window the filter bar does
 * not display (and Usage could surface the server's raw 400 instead of the
 * banner). Both pages start with both bounds set, so requiring both costs
 * no reachable state.
 */
export function dateRangeProblem(from: string, to: string): DateRangeProblem | null {
  if (from === '' || to === '') return 'missing';
  if (from > to) return 'inverted';
  return null;
}

/** Filter-bar copy: names the problem and says no query runs. */
export function dateRangeBanner(problem: DateRangeProblem): string {
  return problem === 'missing'
    ? 'Both From and To must be set — an empty bound would silently fall back to the server’s default last-30-days window. No query runs until both dates are filled in.'
    : '“From” must be on or before “To” — no query runs until the range is valid.';
}
