/**
 * Dashboard notice banner policy (ticket #51), pure so it is unit-testable
 * without a DOM (notices.test.ts). The stack shows the ACTIVE, UNDISMISSED
 * notices newest-first, capped at NOTICE_VISIBLE_CAP with a "+N more"
 * collapse; dismissal is per-browser (localStorage), keyed on the notice's
 * stable `key` ("local:<id>" / "hub:<conn>:<id>") so a hub set-replace that
 * re-delivers the same notice does not resurrect a dismissed one.
 *
 * The server already applies the same filters (expired rows are never
 * served); these are the client-side defense for a tab that stays open for
 * days: a notice whose expires_at passes while the tab idles disappears
 * without a reload.
 */

/** The subset of a notice row the banner policy reads (api.Notice is
 *  structurally assignable to it — the pure module stays import-free). */
export interface NoticeItem {
  id: number;
  title: string;
  body: string;
  severity: 'info' | 'warn' | 'error';
  created_at: string;
  expires_at: string | null;
  source: 'local' | 'hub';
  key: string;
}

/** How many banners are shown before the "+N more" collapse. */
export const NOTICE_VISIBLE_CAP = 3;

/** localStorage key holding the dismissed notice keys. */
export const DISMISS_STORAGE_KEY = 'llm-relay.notices.dismissed';

/** Upper bound on stored dismissals: admins rotate notices forever, and an
 *  unbounded append would outlive every notice it ever dismissed. Oldest
 *  entries fall off (re-dismissing a key is free anyway). */
export const DISMISS_STORE_CAP = 100;

/** Newest first: created_at DESC, id DESC as the deterministic tiebreak
 *  (same rule the server read uses, so both orders agree). */
export function sortByNewest(items: NoticeItem[]): NoticeItem[] {
  return [...items].sort((a, b) => {
    if (a.created_at !== b.created_at) return a.created_at < b.created_at ? 1 : -1;
    return b.id - a.id;
  });
}

/** Drop notices whose expires_at has passed (null = never). ONE parse rule
 *  shared with nextExpiryDelay: Date.parse, numeric compare. A malformed
 *  stamp is treated as never-expiring — the server normalizes every stamp
 *  it serves (store writes canonical UTC RFC3339, the fed normalizer drops
 *  untrustworthy ones), so this is a can't-happen shape client-side; failing
 *  open keeps an announcement visible rather than silently hiding it, and
 *  matches nextExpiryDelay's skip, so the two functions can never disagree
 *  (the old lexicographic compare kept "soon" as active forever while no
 *  timer was ever armed for it, and kept a row ~1s past its expiry because
 *  'Z' > '.'). nowMs is injected for testability. */
export function filterActive(items: NoticeItem[], nowMs: number): NoticeItem[] {
  return items.filter((n) => {
    if (n.expires_at === null) return true;
    const t = Date.parse(n.expires_at);
    return Number.isNaN(t) || t > nowMs;
  });
}

/** Milliseconds until the EARLIEST future expiry among items — the
 *  wake-up the banner stack schedules so a notice whose expires_at passes
 *  while the tab idles disappears without a reload. Without such a caller
 *  the client-side expiry filter would only ever run at load (render-time
 *  Date.now() alone never re-renders). Already-expired items are ignored
 *  (filterActive drops them at the same pass); null when nothing carries a
 *  future expiry, i.e. no timer to arm. nowMs is injected for testability. */
export function nextExpiryDelay(items: NoticeItem[], nowMs: number): number | null {
  let earliest: number | null = null;
  for (const n of items) {
    if (n.expires_at === null) continue;
    const t = Date.parse(n.expires_at);
    if (Number.isNaN(t) || t <= nowMs) continue;
    if (earliest === null || t < earliest) earliest = t;
  }
  return earliest === null
    ? null
    : // Clamp to the setTimeout ceiling (~24.8 days): callers pass this
      // straight to setTimeout, and an overflowing delay wraps negative and
      // fires immediately — with the caller's now-advance re-arm that is a
      // render spin. Clamping here makes every caller safe by construction;
      // a far expiry simply fires early, re-arms from the fresh now, and
      // converges.
      Math.min(earliest - nowMs, 2 ** 31 - 1);
}

/** Drop the keys the browser has dismissed. */
export function filterDismissed(items: NoticeItem[], dismissed: Iterable<string>): NoticeItem[] {
  const set = new Set(dismissed);
  return items.filter((n) => !set.has(n.key));
}

export interface VisibleSplit {
  shown: NoticeItem[];
  hiddenCount: number;
}

/** Cap the stack: the first `cap` stay shown, the rest collapse behind the
 *  "+N more" affordance. A non-positive cap shows nothing (defensive: the
 *  caller asked to hide the stack). */
export function capVisible(items: NoticeItem[], cap = NOTICE_VISIBLE_CAP): VisibleSplit {
  const limit = Math.max(0, cap);
  return { shown: items.slice(0, limit), hiddenCount: Math.max(0, items.length - limit) };
}

/** The full pipeline: active → newest → undismissed → capped. */
export function visibleNotices(
  items: NoticeItem[],
  dismissed: Iterable<string>,
  nowMs: number,
  cap = NOTICE_VISIBLE_CAP,
): VisibleSplit {
  return capVisible(filterDismissed(sortByNewest(filterActive(items, nowMs)), dismissed), cap);
}

/** Parse the stored dismissal list: anything malformed (absent, not JSON,
 *  not an array, non-string entries) degrades to a clean list — a corrupt
 *  localStorage must never take the dashboard down. */
export function parseDismissed(raw: string | null): string[] {
  if (!raw) return [];
  try {
    const v: unknown = JSON.parse(raw);
    if (!Array.isArray(v)) return [];
    return v.filter((x): x is string => typeof x === 'string');
  } catch {
    return [];
  }
}

export function serializeDismissed(keys: string[]): string {
  return JSON.stringify(keys);
}

/** Record a dismissal: dedupe, append (newest last), trim the oldest over
 *  the store cap. A non-positive cap still keeps the new key (the caller
 *  asked to record a dismissal — silently dropping it would resurrect the
 *  banner on the next reload). */
export function addDismissed(keys: string[], key: string, cap = DISMISS_STORE_CAP): string[] {
  const limit = Math.max(1, cap);
  const next = keys.filter((k) => k !== key);
  next.push(key);
  return next.slice(Math.max(0, next.length - limit));
}

/** True when an edit form would CLEAR a stored expiry the admin never
 *  touched: the row carries a non-null expires_at that datetime-local
 *  cannot display (unparseable → seeded as an empty field), the field is
 *  still empty and untouched, so submitting would PATCH expires_at:null and
 *  silently delete an expiry nobody edited (one unrelated title fix turning
 *  an expiring notice into a permanent one). The modal refuses to submit
 *  over this until the admin explicitly picks a date or clears the field. */
export function expiryClearUnintended(stored: string | null, input: string, touched: boolean): boolean {
  return stored !== null && input === '' && !touched && Number.isNaN(Date.parse(stored));
}
