// Pure math for the federation performance page (ticket #45) — no JSX, so
// `node --test` can exercise it (same pattern as fedLedger.ts). The page
// renders exactly these numbers.
import type { FedPerfLatency, FedPerfStats } from './api';

/** Which latency column a chart plots. */
export type LatencyStat = 'min' | 'avg' | 'p95' | 'max';

/**
 * perfHeadline turns a peer's peak concurrent requests into the headline
 * pair: the share of the routing ceiling used (percent, one decimal) and
 * the headroom multiple (ceiling ÷ peak, one decimal; null when nothing
 * ran — the UI shows "∞×" for that). A missing or negative peak (older
 * spoke payload, API drift) degrades to the same "nothing ran" shape
 * instead of rendering "NaN% of ceiling" (attack scan).
 */
export function perfHeadline(
  peak: number,
  ceiling: number,
): { pct: number; headroom: number | null } {
  if (!(ceiling > 0)) return { pct: 0, headroom: null };
  if (!Number.isFinite(peak) || peak < 0) return { pct: 0, headroom: null };
  const pct = Math.round((peak / ceiling) * 1000) / 10;
  // Floor at the smallest displayable multiple (attack scan): a strong
  // over-cap excursion (peak ≫ ceiling) rounds to 0, and "0× headroom"
  // reads like a division artifact instead of "over cap" — the one signal
  // this card exists to surface.
  const headroom = peak > 0 ? Math.max(0.1, Math.round((ceiling / peak) * 10) / 10) : null;
  return { pct, headroom };
}

/**
 * latencySeries projects one aligned latency-bucket array onto a stat for
 * LineChart. Empty buckets (null) become NaN, which Chart.js draws as a gap
 * rather than a misleading 0-latency spike. A bucket that is present but
 * missing the requested stat (backend version skew) is a gap too — the
 * contract is "gaps are NaN", never `undefined` leaking into the dataset —
 * and a missing array projects to no points at all (attack scan).
 */
export function latencySeries(
  latency: (FedPerfLatency | null)[] | null | undefined,
  stat: LatencyStat,
): number[] {
  return (latency ?? []).map((l) => {
    const v = l === null ? NaN : l[stat];
    return Number.isFinite(v) ? v : NaN;
  });
}

/**
 * The bucket widths the perf endpoint reports (server-adaptive). Derived
 * from the wire type (attack scan): a new server-side width must fail to
 * compile here rather than silently mislabel the axis.
 */
export type BucketKind = Extract<FedPerfStats, { role: 'hub' }>['bucket'];

/**
 * chartBucketLabel renders one axis label ("YYYY-MM-DDTHH:MM", UTC-aligned
 * by construction — sliced, never Date-parsed, so no local-time drift) for
 * the payload's bucket width (ocr #45). Hour and day buckets carry the date:
 * a 30-day hour axis otherwise repeats "00:00, 12:00, 00:00…" and no spike
 * is attributable to a day.
 */
export function chartBucketLabel(bucket: BucketKind, axis: string): string {
  const [date, time] = axis.split('T');
  // Malformed input shows raw rather than guessing: both halves are
  // required, or a "T14:03" axis renders an empty day label (attack scan).
  if (!date || !time) return axis;
  switch (bucket) {
    case 'minute':
      return time; // "14:03" — one window is at most a day of these
    case 'day':
      return date.slice(5); // "11-28"
    case 'hour':
      return `${date.slice(5)} ${time}`; // "11-28 14:00"
    default:
      // Unreachable for typed callers (every BucketKind is an explicit
      // case above); a drifted server string shows raw instead of
      // borrowing another width's format.
      return axis;
  }
}

/** Fallback concurrency-axis ceiling when neither the channel cap nor any
 *  peer peak supplies a usable number (see concurrencyAxisMax). */
export const CONC_AXIS_FALLBACK = 16;

/**
 * concurrencyAxisMax sets the concurrency chart's y-axis maximum: floored
 * at the channel cap and raised for over-cap excursions (the reconstructed
 * count includes queue wait, so an excursion IS the signal). Guards the
 * degenerate inputs (attack scan): a zero cap with no peaks would set
 * y.max = 0 and collapse the chart to blank, and a non-numeric peak would
 * make the axis NaN — non-finite inputs are dropped and with nothing
 * usable the axis falls back to CONC_AXIS_FALLBACK.
 */
export function concurrencyAxisMax(ceiling: number, peaks: number[]): number {
  let max = Number.isFinite(ceiling) && ceiling > 0 ? ceiling : 0;
  for (const p of peaks) {
    if (Number.isFinite(p) && p > max) max = p;
  }
  return max > 0 ? max : CONC_AXIS_FALLBACK;
}
