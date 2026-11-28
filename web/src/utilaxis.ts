// Pure axis math for the Dashboard utilization chart (scan2 #49) — no JSX,
// so `node --test` can exercise it (same pattern as fedperf.ts). The axis
// used to top out at the widest concurrency_limit × 100 % of the LIMITED
// models only, while unlimited models (limit 0) and busy time reconstructed
// above a lowered limit legitimately plot higher and were silently clipped
// by the scale. AdminFedPerf fixed the same pattern with max(cap, peak).
export interface UtilAxisInput {
  concurrency_limit: number;
  values: number[];
}

/**
 * utilAxisMax returns the y-axis ceiling for the utilization chart: the
 * widest limit (× 100 %) raised to the highest plotted value when traffic
 * exceeds every limit line. undefined = no model has a limit → let Chart.js
 * auto-scale, as before.
 */
export function utilAxisMax(util: UtilAxisInput[]): number | undefined {
  const caps = util.map((u) => u.concurrency_limit * 100).filter((v) => v > 0);
  if (caps.length === 0) return undefined;
  const cap = Math.max(...caps);
  let peak = 0;
  for (const u of util) {
    for (const v of u.values) {
      if (Number.isFinite(v) && v > peak) peak = v;
    }
  }
  return Math.max(cap, peak);
}
