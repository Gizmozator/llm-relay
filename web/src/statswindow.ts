// Stats-window model for the federation pages (pure — no JSX, so
// `node --test` can exercise the ISO-week math; ui.tsx re-exports it all
// and renders the select). Windows mirror the fedWindow contract in
// internal/api/federation.go: days XOR month XOR week XOR all.
// The `.ts` specifier is what lets node --test load this module directly.
import { DATE_LOCALE } from './format.ts';

export const STATS_DAY_CHOICES = [7, 30, 90, 365];

export type StatsWindow =
  | { kind: 'days'; days: number }
  | { kind: 'month'; ym: string } // "YYYY-MM" (UTC calendar month)
  | { kind: 'week'; yw: string } // "YYYY-Www" (UTC ISO week)
  | { kind: 'all' }; // the retained ledger (usage retention purges old rows)

/** The query pair the stats endpoints take (days XOR month XOR week XOR all).
 *  Every kind is an explicit case (#50): a fifth kind must fail to compile
 *  here rather than be silently sent as `all` (the widest window). */
export function windowToQuery(w: StatsWindow): {
  days?: number;
  month?: string;
  week?: string;
  all?: number;
} {
  switch (w.kind) {
    case 'days':
      return { days: w.days };
    case 'month':
      return { month: w.ym };
    case 'week':
      return { week: w.yw };
    case 'all':
      return { all: 1 };
  }
}

/** UTC "YYYY-MM" offset months from now (negative goes back). */
export function monthOffset(utcNow: Date, offset: number): string {
  const d = new Date(Date.UTC(utcNow.getUTCFullYear(), utcNow.getUTCMonth() + offset, 1));
  return `${d.getUTCFullYear()}-${String(d.getUTCMonth() + 1).padStart(2, '0')}`;
}

/** ISO-8601 "YYYY-Www" of the UTC date d (week 1 owns Jan 4; the week's
 *  Thursday pins the year, so year-boundary weeks label correctly). */
export function isoWeekOf(d: Date): string {
  const t = new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate()));
  t.setUTCDate(t.getUTCDate() - ((t.getUTCDay() + 6) % 7) + 3);
  const firstThursday = new Date(Date.UTC(t.getUTCFullYear(), 0, 4));
  firstThursday.setUTCDate(firstThursday.getUTCDate() - ((firstThursday.getUTCDay() + 6) % 7) + 3);
  const week = 1 + Math.round((t.getTime() - firstThursday.getTime()) / (7 * 86400000));
  return `${t.getUTCFullYear()}-W${String(week).padStart(2, '0')}`;
}

/** UTC "YYYY-Www" offset ISO weeks from now (negative goes back). */
export function weekOffset(utcNow: Date, offset: number): string {
  const d = new Date(utcNow.getTime() + offset * 7 * 86400000);
  return isoWeekOf(d);
}

/** Human label for the window, used in the panel headings. Exhaustive over
 *  the union (#50) — same reason as windowToQuery. */
export function windowLabel(w: StatsWindow): string {
  switch (w.kind) {
    case 'days':
      return `last ${w.days} days`;
    case 'week':
      return `ISO week ${w.yw}`;
    case 'all':
      return 'all time (retained ledger)';
    case 'month': {
      const [y, m] = w.ym.split('-').map(Number);
      return new Date(Date.UTC(y, m - 1, 1)).toLocaleDateString(DATE_LOCALE, {
        month: 'long',
        year: 'numeric',
        timeZone: 'UTC',
      });
    }
  }
}
