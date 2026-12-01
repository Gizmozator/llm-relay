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
 *
 * The releases link is NOT a frontend constant (#97): the server derives it
 * once in internal/updatecheck from the same repo path its checker polls and
 * serves it as releases_url, so a repo move or fork is a one-line Go change
 * and the bundle never carries a second copy of the path.
 *
 * The update fields are declared ONCE (#98): VersionInfo in api.ts is the
 * source of truth for the /api/version shape and UpdateInfo is derived from
 * it with Pick, so the banner's view of the payload cannot drift from the
 * API type — renaming or retyping a field there either keeps working here
 * or fails the build, never silently. The import is `import type`: erased
 * at compile time, so this module still carries no runtime dependency and
 * `node --test` keeps loading it directly (api.ts is never executed).
 */
import type { VersionInfo } from './api.ts';

/** The subset of the /api/version payload the banner reads — derived from the
 *  full API shape (#98), optional fields and all: an older server omits
 *  them, which reads as "no update". releases_url is runtime data, so it
 *  reaches an href only through safeReleasesHref below. */
export type UpdateInfo = Pick<VersionInfo, 'update_available' | 'latest_version' | 'releases_url'>;

/** The banner's link target, hardened (#97 review round): releases_url is
 *  runtime data from /api/version, so a misconfigured or hostile upstream
 *  must never land a `javascript:` (or any non-https) value in an href. The
 *  URL passes only as an absolute https one; anything else — missing, null,
 *  relative, another protocol — reads as "no link", and the banner renders
 *  the version as plain text (the same fallback as a missing field). */
export function safeReleasesHref(url: string | null | undefined): string | null {
  return typeof url === 'string' && /^https:\/\//.test(url) ? url : null;
}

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
