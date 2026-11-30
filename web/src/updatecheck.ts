/**
 * Update-available banner policy (ticket #86), pure so it is unit-testable
 * without a DOM (updatecheck.test.ts). The banner shows when the server says a
 * NEWER release is known (update_available) and this browser has not dismissed
 * THAT version. Dismissal lives under ONE prefixed key whose value is the
 * dismissed version: a newer release is a different version, so the banner
 * re-arms itself, and nothing accumulates across releases.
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

/** Releases page of the public mirror — the banner's link target. The single
 *  frontend source for the path (the server owns its own endpoint constant in
 *  internal/updatecheck); Layout must reference this, never retype the URL. */
export const RELEASES_URL = 'https://github.com/Gizmozator/llm-relay/releases';

/** localStorage key holding the dismissed version. The `llm-relay.` prefix
 *  matches the app's sibling dismissal store (notices.ts:
 *  'llm-relay.notices.dismissed') so a same-origin neighbour cannot collide
 *  with a generic key. One key, value = the version the user dismissed. */
export const DISMISS_STORAGE_KEY = 'llm-relay.update.dismissed';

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
