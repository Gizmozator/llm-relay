/**
 * The gate behind "toast each distinct load error once, while it lasts"
 * (#50 ocr). Pure so the mute behaviour is testable: the whole point is which
 * messages are suppressed, and a page-level `useRef` set is invisible to
 * `node --test`.
 *
 * The rule is a SET SYNC, not a clear-on-healthy: a page can have six feeds,
 * one of them failing for the whole session. If the set is only emptied when
 * everything is green, a secondary feed that recovers and fails again with the
 * same message is muted forever — the exact bug this replaced.
 */
export interface ErrorFeed {
  /** The set to keep for the next render. */
  seen: Set<string>;
  /** The messages to report now — each one new since the previous render. */
  fresh: string[];
}

export function diffErrorFeed(prev: Set<string>, current: readonly string[]): ErrorFeed {
  // Empty ⇒ nothing to remember; a later failure must toast again.
  if (current.length === 0) return { seen: new Set(), fresh: [] };
  const next = new Set(current);
  const fresh: string[] = [];
  for (const e of current) if (!prev.has(e)) fresh.push(e);
  return { seen: next, fresh };
}

/** Collect the error strings of several loads, dropping the healthy ones and
 *  collapsing duplicates (a total outage makes six identical messages; one
 *  toast says that honestly). */
export function collectErrors(...errors: (string | null | undefined)[]): string[] {
  return Array.from(new Set(errors.filter((e): e is string => Boolean(e))));
}
