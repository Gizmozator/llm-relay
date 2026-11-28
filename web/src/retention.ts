// Usage-retention window model (pure — no JSX, so `node --test` can pin it).
// The API accepts 0 (keep forever) or any whole number of days in 30..3650
// (internal/store/retention.go), but the Settings select offers a fixed
// short list. A value set out of band (API, config) to something outside the
// list — e.g. 60 — must still be VISIBLE in the select: a controlled select
// with no matching <option> renders blank and hides the real window from
// the admin, who then re-submits that hidden value while saving another
// field. So the current value joins the option list as a labelled custom
// entry whenever it is not one of the presets.

export const RETENTION_PRESETS = [0, 30, 90, 180, 365, 730];

export interface RetentionOption {
  value: number;
  label: string;
}

/** The select's options for the given server value: the presets, plus the
 *  current value as a "(custom)" entry when it is not a preset, inserted in
 *  ascending day order (0 = keep forever always leads). */
export function retentionOptions(current: number): RetentionOption[] {
  const opts: RetentionOption[] = RETENTION_PRESETS.map((v) => ({
    value: v,
    label: v === 0 ? 'Keep forever (default)' : `${v} days`,
  }));
  if (RETENTION_PRESETS.includes(current)) return opts;
  // A value that is not a countable number of days (NaN from a missing
  // field, a negative from an out-of-band write) gets no custom option: a
  // "NaN days (custom)" entry the select can never match would be a second
  // lie on top of the first (#50). The presets alone render, and the value
  // simply does not match — visibly blank rather than fabricated.
  if (!Number.isFinite(current) || current <= 0) return opts;
  const custom: RetentionOption = { value: current, label: `${current} days (custom)` };
  const after = opts.findIndex((o) => o.value > current);
  if (after === -1) opts.push(custom);
  else opts.splice(after, 0, custom);
  return opts;
}
