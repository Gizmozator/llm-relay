/**
 * Update-available banner policy (ticket #86), pure so it is unit-testable
 * without a DOM (updatecheck.test.ts). The banner shows when the server says a
 * NEWER release is known (update_available) and this browser has not dismissed
 * THAT version. Dismissal lives under ONE prefixed key whose value is the
 * dismissed version: a newer release is a different version, so the banner
 * re-arms itself, and nothing accumulates across releases.
 *
 * The localStorage read/write lives in the caller (components/VersionBanner.tsx,
 * wrapped in try/catch like NoticeStack), so this module stays runtime-import-free
 * and testable.
 *
 * One combined banner (#99): the red "out of date" notice (a CONNECTED peer
 * runs newer) and this blue notice used to be able to stack in the banner
 * slot. decideVersionBanner below is the single escalation rule — red wins,
 * the GitHub release rides along as a link — so the two can never show at
 * once and the wording rules live in one pure, tested place.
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
import type { VersionInfo, VersionWarn } from './api.ts';

/** The subset of the /api/version payload the banner reads — derived from the
 *  full API shape (#98), optional fields and all: an older server omits
 *  them, which reads as "no update". releases_url is runtime data, so it
 *  reaches an href only through safeReleasesHref below. */
export type UpdateInfo = Pick<VersionInfo, 'update_available' | 'latest_version' | 'releases_url'>;

/** The ONE absolute-https-only guard for a URL that arrived as runtime data
 *  (#132): a misconfigured or hostile upstream must never land a `javascript:`
 *  (or any non-https) value in an href. Anything that is not an absolute https
 *  URL — missing, null, relative, another protocol, leading whitespace — reads
 *  as "no link". safeReleasesHref is the #97 name for it; the issues link
 *  (#132) needs the identical rule, and one implementation cannot drift from
 *  the other. */
export function safeHttpsUrl(url: string | null | undefined): string | null {
  return typeof url === 'string' && /^https:\/\//.test(url) ? url : null;
}

/** The banner's link target, hardened (#97 review round): releases_url is
 *  runtime data from /api/version, so a misconfigured or hostile upstream
 *  must never land a `javascript:` (or any non-https) value in an href. The
 *  URL passes only as an absolute https one; anything else — missing, null,
 *  relative, another protocol — reads as "no link", and the banner renders
 *  the version as plain text (the same fallback as a missing field). */
export function safeReleasesHref(url: string | null | undefined): string | null {
  return safeHttpsUrl(url);
}

/** localStorage key holding the dismissed version. The `llm-relay.` prefix
 *  matches the app's sibling dismissal store (notices.ts:
 *  'llm-relay.notices.dismissed') so a same-origin neighbour cannot collide
 *  with a generic key. One key, value = the version the user dismissed. */
export const DISMISS_STORAGE_KEY = 'llm-relay.update.dismissed';

/** The newer GitHub release the payload announces, or null when it does not:
 *  the flag must be a definite `update_available: true` and the version a
 *  non-empty string — a missing field (older server) or a null tag cannot be
 *  shown honestly. The releases link is hardened here (safeReleasesHref), so
 *  a raw releases_url never leaves this module toward an href. Shared by the
 *  blue-only gate and the combined decision (#99) so the two read the
 *  payload the same way and cannot drift. */
function newerRelease(info: UpdateInfo): { version: string; releasesHref: string | null } | null {
  if (info.update_available !== true) return null;
  const v = info.latest_version;
  if (typeof v !== 'string' || v === '') return null;
  return { version: v, releasesHref: safeReleasesHref(info.releases_url) };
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
  if (!info) return false;
  const rel = newerRelease(info);
  return rel !== null && !isDismissed(rel.version);
}

/** What the ONE combined version banner shows (#99). The two arms are the
 *  two notices escalated into one slot:
 *  - `tone: 'error'` — a CONNECTED peer runs newer and the warning is not
 *    muted: the red "out of date" wording wins and names the peers. The red
 *    notice itself is never user-dismissed (an admin mutes it in Settings),
 *    so `isDismissed` does not gate it. When GitHub also has a newer release
 *    `update` rides along so the one banner carries both facts — but the
 *    ride-along is the GitHub fact, so it respects the same per-version
 *    dismissal as the info arm: a release this browser dismissed stays
 *    hidden even inside the red banner (#99 ocr round).
 *  - `tone: 'info'` — no red condition, but GitHub has a newer release this
 *    browser has not dismissed: the calm #86 banner, dismissible per version.
 *  `null` means there is nothing to say. In both arms `releasesHref` is the
 *  https-guarded link or null (null renders the version as plain text). */
export type VersionBannerDecision =
  | {
      tone: 'error';
      /** Connected peers running newer than this server; non-empty by
       *  construction — an empty list never raises the red banner (#50). */
      newerThan: VersionWarn[];
      /** The newer GitHub release riding along, or null. */
      update: { version: string; releasesHref: string | null } | null;
    }
  | { tone: 'info'; version: string; releasesHref: string | null };

/** The single show/escalation rule behind the combined version banner
 *  (#99): red wins when the outdated condition holds (outdated && not muted
 *  && a non-empty peer list), the undismissed GitHub release becomes the
 *  link the red banner carries; otherwise the undismissed GitHub release
 *  shows as the calm info banner; otherwise nothing. The release is read
 *  once (`rel`) and both arms gate it on the same dismissal check, so the
 *  arms cannot disagree about whether a release exists or was dismissed.
 *  Pure — the caller (VersionBanner.tsx) injects the dismissal read so the
 *  whole matrix is testable without a DOM. */
export function decideVersionBanner(
  info: VersionInfo | null | undefined,
  isDismissed: (version: string) => boolean,
): VersionBannerDecision | null {
  if (!info) return null;
  const rel = newerRelease(info);
  const shown = rel !== null && !isDismissed(rel.version);
  // Defensive (#50): the server guarantees a non-empty list whenever it says
  // "outdated", but a banner reading "older than —" from a field that went
  // missing is worse than no banner at all.
  const newerThan = info.newer_than ?? [];
  if (info.outdated && info.warn_enabled && newerThan.length > 0) {
    // Red always speaks (admin mute only); the GitHub fact riding along
    // respects its own per-version dismissal like the info arm does.
    return { tone: 'error', newerThan, update: shown ? rel : null };
  }
  if (shown && rel !== null) {
    return { tone: 'info', version: rel.version, releasesHref: rel.releasesHref };
  }
  return null;
}
