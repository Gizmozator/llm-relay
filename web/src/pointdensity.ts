// Sparse-series visibility rule (ticket #61): the fedperf rings are in-memory,
// so a hub restart leaves only a handful of samples, and a line-only plot
// (pointRadius 0) draws NOTHING for a single point — the chart reads as broken
// while healthy data accumulates. Rule: a multi-series chart shows visible
// points while its DENSEST series still has fewer than SPARSE_MAX_POINTS
// finite samples; dense charts keep the clean line-only look.
export const SPARSE_MAX_POINTS = 30;

/**
 * pointRadii picks [pointRadius, pointHoverRadius] for a multi-series line
 * chart: points appear (2.5, hover 4) while the densest series is sparse,
 * else the line-only look (0, hover 3). NaN is a gap (the fedperf series
 * contract), so gaps never count as samples; an all-gap chart has nothing to
 * draw either way and keeps the line-only radii.
 */
export function pointRadii(series: number[][]): [number, number] {
  if (!Array.isArray(series)) return [0, 3]; // bad input (API drift): dense look, never a throw
  let densest = 0;
  for (const values of series) {
    let n = 0;
    for (const v of values) if (Number.isFinite(v)) n++;
    if (n > densest) densest = n;
  }
  return densest > 0 && densest < SPARSE_MAX_POINTS ? [2.5, 4] : [0, 3];
}
