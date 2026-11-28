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

/** fmtBytes renders an estimated byte count (1024 steps, one decimal). */
export function fmtBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '—';
  const units = ['B', 'kB', 'MB', 'GB', 'TB'];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return i === 0 ? `${Math.round(v)} ${units[i]}` : `${v.toFixed(1)} ${units[i]}`;
}

/** fmtLatencyMs renders a millisecond duration compactly (chart axis safe). */
export function fmtLatencyMs(ms: number): string {
  if (!Number.isFinite(ms)) return '—';
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`;
  const m = Math.floor(ms / 60_000);
  const s = Math.round((ms % 60_000) / 1000);
  return `${m} min ${s} s`;
}
