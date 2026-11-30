/**
 * Update-available banner policy (ticket #86), pure so it is unit-testable
 * without a DOM (updatecheck.test.ts). The banner shows when the server says a
 * NEWER release is known (update_available) and this browser has not dismissed
 * THAT version. Dismissal is keyed on the version string in localStorage, so
 * it nags once per release rather than on every page load — and a newer release
 * re-arms it on its own (a different key).
 *
 * The localStorage read/write lives in the caller (Layout.tsx, wrapped in
 * try/catch like NoticeStack), so this module stays import-free and testable.
 */

/** The subset of the /api/version payload the banner reads. Fields are optional
 *  for drift: an older server omits them, which reads as "no update". */
export interface UpdateInfo {
  update_available?: boolean;
  latest_version?: string | null;
}

/** localStorage key for a dismissed version. Namespaced so it cannot collide
 *  with other keys this app stores. */
export function updateDismissKey(version: string): string {
  return `update-dismissed:${version}`;
}

/** Whether to show the banner: the server flagged a newer release, a version
 *  string came with it, and this browser has not dismissed that exact version.
 *  `isDismissed` is injected (localStorage lives in the caller) so the rule is
 *  testable without a DOM. Anything short of a definite `update_available:
 *  true` plus a non-empty version shows nothing — a missing field (older
 *  server) or a null tag must never raise a banner. */
export function shouldShowUpdateBanner(
  info: UpdateInfo | null | undefined,
  isDismissed: (version: string) => boolean,
): boolean {
  if (!info || info.update_available !== true) return false;
  const v = info.latest_version;
  if (typeof v !== 'string' || v === '') return false;
  return !isDismissed(v);
}
