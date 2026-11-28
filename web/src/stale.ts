/**
 * The staleness rule behind useLoad's `stale` flag (ticket #41). A pure
 * leaf module (no imports) so node --test can pin it directly — useLoad
 * itself pulls in the API client, which needs a browser.
 *
 * Data only counts as fresh while no later load is pending and none has
 * failed. A first load that fails is not "stale" — there is nothing stale
 * to show, just an error.
 */
export function isStale<T>(s: { data: T | null; loading: boolean; error: string | null }): boolean {
  return s.data !== null && (s.loading || s.error !== null);
}
