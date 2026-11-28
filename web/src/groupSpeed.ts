// Pure display math for the group speed columns (scan2 #43) — no JSX, so
// `node --test` can exercise it (same pattern as groupPatch.ts). The server
// folds benchmark 0 into the member min/max (store ComputeGroupRanges), so
// a half-benchmarked group would render "0.0–X tok/s" and an all-
// unbenchmarked one "0.0 tok/s" — fake speed, since model rows dash the
// same zero (never-benchmarked is not "0 tok/s").
import type { MemberRange } from './api';

/**
 * groupSpeedLabel renders a group's TG/PP speed cell:
 * - nothing benchmarked (max 0) → em dash, like a model row dashes its 0;
 * - partly benchmarked (min 0) → the measured top alone, no fake 0 floor;
 * - fully benchmarked → the min–max span, one number when all agree.
 * `count` mirrors the existing rule: 0 members counted → dash.
 */
export function groupSpeedLabel(
  r: MemberRange | undefined,
  count: number | undefined,
  fmt: (n: number) => string,
): string {
  if (!r || count === 0) return '—';
  if (r.max === 0) return '—';
  if (r.min === 0) return fmt(r.max);
  return r.min === r.max ? fmt(r.min) : `${fmt(r.min)}–${fmt(r.max)}`;
}
