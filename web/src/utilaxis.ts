// Pure axis math for the Dashboard utilization chart (scan2 #49) — no JSX,
// so `node --test` can exercise it (same pattern as fedperf.ts). The axis
// used to top out at the widest concurrency_limit × 100 % of the LIMITED
// models only, while unlimited models (limit 0) and busy time reconstructed
// above a lowered limit legitimately plot higher and were silently clipped
// by the scale. AdminFedPerf fixed the same pattern with max(cap, peak).
export interface UtilAxisInput {
  concurrency_limit: number;
  values?: number[];
}

export interface UtilAxis {
  /** y-axis ceiling; undefined = no model has a limit → Chart.js auto-scales. */
  max: number | undefined;
  /** True when the ceiling is the observed peak, not a limit line — the
   *  caption must say "above every limit line" instead of dividing the
   *  number by 100 and guessing (scan2 ocr round). */
  isPeak: boolean;
}

/**
 * utilAxisMax returns the utilization chart's y-axis ceiling: the widest
 * limit (× 100 %) raised to the highest plotted value when traffic exceeds
 * every limit line. A missing values array (older/partial payload) counts
 * as no traffic, never a crash.
 */
export function utilAxisMax(util: UtilAxisInput[]): UtilAxis {
  const caps = util.map((u) => (u.concurrency_limit ?? 0) * 100).filter((v) => v > 0);
  if (caps.length === 0) return { max: undefined, isPeak: false };
  const cap = Math.max(...caps);
  let peak = 0;
  for (const u of util) {
    for (const v of u.values ?? []) {
      if (Number.isFinite(v) && v > peak) peak = v;
    }
  }
  return { max: Math.max(cap, peak), isPeak: peak > cap };
}
