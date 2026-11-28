/**
 * The staleness rule behind useLoad's `stale` flag (ticket #41). A pure
 * leaf module (no imports) so node --test can pin it directly — useLoad
 * itself pulls in the API client, which needs a browser.
 *
 * Data only counts as fresh while no later load is pending and none has
 * failed. A first load that fails is not "stale" — there is nothing stale
 * to show, just an error.
 *
 * `hasData` is explicit (#50): `data !== null` alone would treat an
 * `undefined` payload (an endpoint that stopped sending the field) as data
 * worth marking stale, and `error !== null` would treat the empty string —
 * "no error" — as a failure.
 */
export function isStale<T>(s: {
  data: T | null | undefined;
  loading: boolean;
  error: string | null | undefined;
}): boolean {
  const hasData = s.data !== null && s.data !== undefined;
  // Same defence as hasData: an endpoint that stopped sending `error` must not
  // mark retained rows stale (#50 ocr).
  const hasError = s.error !== null && s.error !== undefined && s.error !== '';
  return hasData && (s.loading || hasError);
}
