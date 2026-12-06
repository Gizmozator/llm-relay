// Resolved-window labels (#154).
//
// The server tells a panel which interval it actually bounded: the federation
// stats payloads carry `since`/`until` (UTC instants, `until` EXCLUSIVE and
// "" when the window is open-ended), and the Usage summary carries the same
// `since`/`until` pair plus the local `from`/`to` dates they came from and the
// `tz_offset` they were read at. These helpers only FORMAT those values — a
// component never rebuilds a window from a `days=` parameter, which is the
// duplicated-predicate drift #95/#106 already ban (the browser cannot see the
// instant the query ran at, so a client-side copy is always a guess).
//
// The two anchors differ ON PURPOSE and the wording says so: the fairness
// ledger is UTC-anchored because it is an accounting artifact reconciled
// across boxes (anchoring it to a viewer's clock would make one ledger read
// differently per viewer), while the Usage page counts the viewer's local
// calendar days. Same "last 30 days" label, different instants — so each page
// states its own anchor instead of both being identically vague.
//
// The `.ts` specifier is what lets `node --test` load this module directly.
import { DATE_LOCALE } from './format.ts';

/** The all-time window's lower bound, exactly as the server sends it
 *  (`store.FedRedAllSince`): lexicographically before any stored ts. */
export const ALL_TIME_SINCE = '0000-01-01T00:00:00Z';

/** The one-sentence explanation of WHY the two pages can disagree, shown where
 *  a reader is about to compare them (#154). One sentence, not an essay. */
export const ANCHOR_NOTE =
  'The fairness ledger is bounded in UTC, the Usage page in your local calendar days — the same “last 30 days” can cover different requests.';

/** The resolved half-open interval a payload came with. `until` is EXCLUSIVE
 *  and "" when the window has no upper bound (rolling / all-time). */
export interface ResolvedWindow {
  since: string;
  until: string;
}

/** "7 Nov 2026" from a UTC RFC3339 instant. */
export function fmtUtcDay(iso: string): string {
  const d = new Date(iso);
  if (isNaN(d.getTime())) return iso;
  return d.toLocaleDateString(DATE_LOCALE, {
    day: 'numeric',
    month: 'short',
    year: 'numeric',
    timeZone: 'UTC',
  });
}

/** "7 Nov 2026, 14:23" from a UTC RFC3339 instant (h23: midnight is 00:00). */
export function fmtUtcMinute(iso: string): string {
  const d = new Date(iso);
  if (isNaN(d.getTime())) return iso;
  const day = d.toLocaleDateString(DATE_LOCALE, {
    day: 'numeric',
    month: 'short',
    year: 'numeric',
    timeZone: 'UTC',
  });
  const time = d.toLocaleTimeString(DATE_LOCALE, {
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
    timeZone: 'UTC',
  });
  return `${day}, ${time}`;
}

/** "UTC", "UTC+2", "UTC+5:30", "UTC-5:30" for minutes east of UTC. */
export function tzOffsetLabel(minutes: number): string {
  if (!Number.isFinite(minutes) || minutes === 0) return 'UTC';
  const sign = minutes < 0 ? '-' : '+';
  const abs = Math.abs(minutes);
  const h = Math.floor(abs / 60);
  const m = abs % 60;
  return m === 0 ? `UTC${sign}${h}` : `UTC${sign}${h}:${String(m).padStart(2, '0')}`;
}

/** True when a UTC RFC3339 instant is exactly midnight (a calendar bound). */
function isUtcMidnight(iso: string): boolean {
  return /T00:00:00Z$/.test(iso);
}

/** "YYYY-MM-DD" of a UTC RFC3339 instant, without a Date round-trip. */
function utcDatePart(iso: string): string {
  return iso.slice(0, 10);
}

/** The day BEFORE a "YYYY-MM-DD" (plain calendar arithmetic, no clock). */
function previousDay(day: string): string {
  const d = new Date(`${day}T00:00:00Z`);
  if (isNaN(d.getTime())) return day;
  d.setUTCDate(d.getUTCDate() - 1);
  return d.toISOString().slice(0, 10);
}

/**
 * Compact inclusive day range over two "YYYY-MM-DD" calendar dates:
 * "7 Nov 2026", "7–13 Nov 2026", "7 Nov – 6 Dec 2026", "30 Nov 2025 – 6 Jan 2026".
 * A reversed pair is answered with the two dates in the order given — the
 * server refuses an inverted range, so this is a formatting fallback, not a
 * second validation rule.
 */
export function dayRange(startDay: string, endDayInclusive: string): string {
  const start = new Date(`${startDay}T00:00:00Z`);
  const end = new Date(`${endDayInclusive}T00:00:00Z`);
  if (isNaN(start.getTime()) || isNaN(end.getTime())) {
    return startDay === endDayInclusive ? fmtUtcDay(`${startDay}T00:00:00Z`) : `${startDay} → ${endDayInclusive}`;
  }
  const sameYear = start.getUTCFullYear() === end.getUTCFullYear();
  const sameMonth = sameYear && start.getUTCMonth() === end.getUTCMonth();
  const sameDay = sameMonth && start.getUTCDate() === end.getUTCDate();
  const year = (d: Date) => String(d.getUTCFullYear());
  const dayMonth = (d: Date) =>
    d.toLocaleDateString(DATE_LOCALE, { day: 'numeric', month: 'short', timeZone: 'UTC' });
  if (sameDay) return `${dayMonth(start)} ${year(start)}`;
  if (sameMonth) return `${start.getUTCDate()}–${dayMonth(end)} ${year(end)}`;
  if (sameYear) return `${dayMonth(start)} – ${dayMonth(end)} ${year(end)}`;
  return `${dayMonth(start)} ${year(start)} – ${dayMonth(end)} ${year(end)}`;
}

/**
 * The fairness ledger's window, stated as the concrete interval it bounds:
 * UTC-anchored, so the label says UTC out loud.
 *
 *  - all-time (`since` is the sentinel) → "all retained history (UTC)"
 *  - open upper bound (rolling `days=N`) → "6 Nov 2026, 14:23 → now (UTC)"
 *  - calendar preset (week/month, both bounds midnight) → "30 Nov – 6 Dec 2026 (UTC)",
 *    the exclusive `until` shown as the last day it INCLUDES
 *  - anything else → the two instants, `until` still exclusive
 */
export function utcWindowLabel(w: ResolvedWindow): string {
  if (!w.since && !w.until) return 'all retained history (UTC)';
  if (w.since === ALL_TIME_SINCE) return 'all retained history (UTC)';
  if (!w.until) return `${fmtUtcMinute(w.since)} → now (UTC)`;
  if (isUtcMidnight(w.since) && isUtcMidnight(w.until)) {
    return `${dayRange(utcDatePart(w.since), previousDay(utcDatePart(w.until)))} (UTC)`;
  }
  return `${fmtUtcMinute(w.since)} → ${fmtUtcMinute(w.until)} (UTC)`;
}

/**
 * The Usage page's window, stated as the concrete interval it bounds: local
 * calendar days on the viewer's clock, so the label names the offset it was
 * read at. `from`/`to` are inclusive local dates as the server resolved them.
 */
export function localDayWindowLabel(from: string, to: string, tzOffset: number): string {
  return `${dayRange(from, to)} · your local days (${tzOffsetLabel(tzOffset)})`;
}
