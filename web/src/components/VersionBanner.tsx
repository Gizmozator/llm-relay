import { useState } from 'react';
import type { VersionInfo } from '../api';
import { decideVersionBanner, DISMISS_STORAGE_KEY } from '../updatecheck';

/**
 * The single version banner (#99). Two notices used to be able to stack in
 * the shell's banner slot: the red "This relay is out of date" (a CONNECTED
 * peer runs newer than this server; an admin mutes it via Settings →
 * version_warn, users cannot dismiss it) and the calm blue "A new version is
 * available" (#86, dismissible per release). They now escalate into ONE
 * banner: red wins, and when GitHub also has a newer release its version and
 * https-only link ride along, so the red banner carries both facts. All
 * show/escalation rules live in decideVersionBanner (pure, pinned in
 * updatecheck.test.ts); this component renders its decision and owns the
 * per-version dismissal store — localStorage wrapped in try/catch like
 * NoticeStack, so a browser that cannot store simply re-shows the banner.
 */
export default function VersionBanner({ ver }: { ver: VersionInfo | null }) {
  // The dismissed version is read LAZILY in the useState initializer (#86):
  // a post-paint effect would flash the banner for one frame before hiding a
  // dismissed release. A newer release is a different version, so the banner
  // re-arms itself; the red banner ignores this store entirely (admin mute
  // only), which is why dismissal lives BELOW the decision's tone check.
  const [dismissedUpdate, setDismissedUpdate] = useState<string | null>(() => {
    try {
      return window.localStorage.getItem(DISMISS_STORAGE_KEY);
    } catch {
      return null; // private-mode / quota throws: the banner just always shows
    }
  });
  const decision = decideVersionBanner(ver, (v) => v === dismissedUpdate);
  if (!decision || !ver) return null;

  if (decision.tone === 'error') {
    const n = decision.newerThan.length;
    return (
      <div className="banner banner-error version-banner" role="alert">
        <strong>This relay is out of date.</strong> {ver.version} is older than{' '}
        {decision.newerThan.map((w) => `${w.name} (${w.version})`).join(', ')} —{' '}
        {n === 1 ? 'it' : 'they'} {n === 1 ? 'runs' : 'run'} a newer version. Update this server.
        {/* #99: when GitHub also has a newer release the red banner carries
            that fact too, so the two notices never stack. The href is only
            ever decide's https-guarded value (the raw server field never
            reaches this component); without a safe URL the version renders
            as plain text — the same fallback the blue banner uses. */}
        {decision.update !== null && (
          <>
            {' '}A new version is available:{' '}
            {decision.update.releasesHref !== null ? (
              <a href={decision.update.releasesHref} target="_blank" rel="noreferrer">
                {decision.update.version}
              </a>
            ) : (
              decision.update.version
            )}
          </>
        )}
      </div>
    );
  }

  // Info arm (#86): calm banner, dismissible per version. The dismissal
  // writes the version under the single prefixed key and mirrors it in state
  // so the banner hides without a reload.
  const dismissUpdate = () => {
    const v = decision.version;
    try {
      window.localStorage.setItem(DISMISS_STORAGE_KEY, v);
    } catch {
      /* dismissal is best-effort: a throw still hides it for this session */
    }
    setDismissedUpdate(v);
  };
  return (
    <div className="banner banner-info version-banner update-banner" role="status">
      <span>
        A new version is available:{' '}
        {/* The link target rides the same /api/version response that raised
            the banner (#97) — the bundle holds no repo path, and only an
            absolute https URL became an href (safeReleasesHref, applied in
            decideVersionBanner). */}
        {decision.releasesHref !== null ? (
          <a href={decision.releasesHref} target="_blank" rel="noreferrer">
            {decision.version}
          </a>
        ) : (
          decision.version
        )}
      </span>
      <button className="btn small" onClick={dismissUpdate}>
        Dismiss
      </button>
    </div>
  );
}
