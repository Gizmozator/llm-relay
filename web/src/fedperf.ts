// Pure math for the federation performance page (ticket #45) — no JSX, so
// `node --test` can exercise it (same pattern as fedLedger.ts). The page
// renders exactly these numbers.
import type { FedPerfLatency } from './api';

/** Which latency column a chart plots. */
export type LatencyStat = 'min' | 'avg' | 'p95' | 'max';

/**
 * perfHeadline turns a peer's peak concurrent requests into the headline
 * pair: the share of the routing ceiling used (percent, one decimal) and
 * the headroom multiple (ceiling ÷ peak, one decimal; null when nothing
 * ran — the UI shows "∞×" for that).
 */
export function perfHeadline(
  peak: number,
  ceiling: number,
): { pct: number; headroom: number | null } {
  if (!(ceiling > 0)) return { pct: 0, headroom: null };
  const pct = Math.round((peak / ceiling) * 1000) / 10;
  const headroom = peak > 0 ? Math.round((ceiling / peak) * 10) / 10 : null;
  return { pct, headroom };
}

/**
 * latencySeries projects one aligned latency-bucket array onto a stat for
 * LineChart. Empty buckets (null) become NaN, which Chart.js draws as a gap
 * rather than a misleading 0-latency spike.
 */
export function latencySeries(
  latency: (FedPerfLatency | null)[],
  stat: LatencyStat,
): number[] {
  return latency.map((l) => (l === null ? NaN : l[stat]));
}

/** The bucket widths the perf endpoint reports (server-adaptive). */
export type BucketKind = 'minute' | 'hour' | 'day';

/**
 * chartBucketLabel renders one axis label ("YYYY-MM-DDTHH:MM", UTC-aligned
 * by construction — sliced, never Date-parsed, so no local-time drift) for
 * the payload's bucket width (ocr #45). Hour and day buckets carry the date:
 * a 30-day hour axis otherwise repeats "00:00, 12:00, 00:00…" and no spike
 * is attributable to a day.
 */
export function chartBucketLabel(bucket: BucketKind, axis: string): string {
  const [date, time] = axis.split('T');
  if (!time) return axis; // malformed input: show it raw rather than guess
  switch (bucket) {
    case 'minute':
      return time; // "14:03" — one window is at most a day of these
    case 'day':
      return date.slice(5); // "11-28"
    default:
      return `${date.slice(5)} ${time}`; // "11-28 14:00"
  }
}
