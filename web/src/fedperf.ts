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
 * toBucketArray is this module's wire-seam normaliser (#286): every payload
 * array read folds through here FIRST, so a field that drifted into a
 * non-array (string, number, boolean, object, array-like — the #141 drift-law
 * class that motivated #265) projects to NO points instead of throwing a
 * render-phase TypeError on `.map`/`.some`. Same rule as LineChart's
 * toValues; the nullish-only `?? []` guard it replaces covered null and
 * undefined alone and was the defect. Adjudicated semantics (#286):
 * normalise THEN map — the series helpers keep their nullish-to-NaN gap
 * contract INSIDE real arrays, and a drifted field projects to zero points,
 * never parsed into invented buckets.
 */
export function toBucketArray<T>(values: readonly T[] | null | undefined): T[] {
  return Array.isArray(values) ? (values as T[]) : [];
}

/**
 * latencySeries projects one aligned latency-bucket array onto a stat for
 * LineChart. Empty buckets (null) become NaN, which Chart.js draws as a gap
 * rather than a misleading 0-latency spike. A bucket that is present but
 * missing the requested stat (backend version skew) is a gap too — the
 * contract is "gaps are NaN", never `undefined` leaking into the dataset —
 * and a missing OR non-array field (API drift, #286) projects to no points
 * at all instead of throwing during render (attack scan).
 */
export function latencySeries(
  latency: (FedPerfLatency | null)[] | null | undefined,
  stat: LatencyStat,
): number[] {
  return toBucketArray(latency).map((l) => {
    // Nullish bucket (null per contract, undefined on API drift): a gap,
    // never a throw during render (ocr round).
    const v = l === null || l === undefined ? NaN : l[stat];
    return Number.isFinite(v) ? v : NaN;
  });
}

/**
 * numericSeries projects a plain nullable numeric series (the #54 host
 * headroom arrays: CPU %, RAM bytes) for LineChart. Same gap contract as
 * latencySeries: a null bucket (no sample) or a non-finite value on API
 * drift becomes NaN — a gap on the chart, never a misleading 0 — and a
 * missing or non-array field (#286) projects to no points at all.
 */
export function numericSeries(values: (number | null)[] | null | undefined): number[] {
  return toBucketArray(values).map((v) => (typeof v === 'number' && Number.isFinite(v) ? v : NaN));
}

/**
 * windowIncludesPresent is the #61 caption gate: the pong ring is a
 * right-now store, so "history begins after the last restart" is only a
 * true statement about a window that reaches the present. Rolling windows
 * (days=…, all=1) report an empty `until` (the server measures since→now);
 * calendar months and weeks end at a concrete instant — a past one must not
 * claim a fresh restart just because the ring is out of its reach. Anything
 * unprovable (missing or unparseable `until`) says no.
 */
export function windowIncludesPresent(
  until: string | null | undefined,
  now: number = Date.now(),
): boolean {
  if (until === '') return true; // rolling window: ends at now
  const end = until ? Date.parse(until) : NaN;
  return Number.isFinite(end) && end > now;
}

/**
 * linkLatencyCaption is the link-latency chart's empty-state rule (#61),
 * mirroring the host chart's `reason` caption: when the window reaches the
 * present AND at least one peer's tunnel is live (`link_live`) but NO peer
 * has a single pong sample in the window, the ring was wiped by a restart
 * and samples are on their way — caption the chart instead of drawing an
 * invisible empty plot. A past window, any sample anywhere, no live tunnel
 * (or an older server that omits `link_live`) → nothing to promise: null
 * (render the chart as before).
 */
export function linkLatencyCaption(
  peers: { link_live?: boolean; link_latency: (FedPerfLatency | null)[] | null | undefined }[],
  until: string | null | undefined,
  now: number = Date.now(),
): string | null {
  if (!windowIncludesPresent(until, now)) return null;
  if (!peers.some((p) => p.link_live === true)) return null;
  // A bucket that EXISTS counts as a sample — presence proves the ring was
  // recording; whether its stats are finite is the chart's problem, not the
  // caption's (chosen semantics, review #61). A drifted non-array field
  // (#286) reads as NO sample proven: the caption degrades, the view lives.
  const hasSample = peers.some((p) =>
    toBucketArray(p.link_latency).some((b) => b !== null && b !== undefined),
  );
  if (hasSample) return null;
  // "20 s" mirrors the fed.Options.PingInterval default (internal/fed) —
  // grep "20 s" when the interval changes.
  return 'Link latency history begins after the last restart — new pings are sampled every 20 s (reload to update).';
}

/**
 * nextShownWindow is the pure rule behind the perf page's window label:
 * which window the figures ON SCREEN belong to. useLoad keeps the previous
 * payload while a new window loads, and its loading flag flips one commit
 * AFTER the selection changes — so neither the live selection nor `!stale`
 * alone proves the figures are fresh (ocr round: the label used to jump to
 * the new window in the very commit the selection changed). A payload only
 * ever changes identity when a load LANDS (useLoad discards superseded
 * generations), so a fresh payload whose object is not yet the shown one
 * was produced by the current selection: adopt the pair together. Anything
 * else keeps the shown pair — the label flips with the data, never before.
 */
export function nextShownWindow<W, D>(
  shown: { win: W; data: D | null },
  win: W,
  data: D | null,
  stale: boolean,
): { win: W; data: D } | null {
  if (data === null || stale) return null; // nothing fresh to adopt
  if (data === shown.data) return null; // same payload — label already correct
  return { win, data }; // fresh payload landed: flip label with the figures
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
