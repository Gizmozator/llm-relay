import { useState } from 'react';
import type { VersionInfo } from '../api';
import { decideVersionBanner, DISMISS_STORAGE_KEY } from '../updatecheck';

/** The newer version, linked when the server gave a safe (absolute https)
 *  releases URL — the link contract lives ONCE here so the two banner arms
 *  cannot drift (#99 ocr round): a guarded URL becomes an href, anything
 *  else renders the version as plain text (no dead '#' link, no javascript:
 *  target). The href only ever receives decide's safeReleasesHref value;
 *  the raw server field never reaches this component. */
function VersionLink({ version, releasesHref }: { version: string; releasesHref: string | null }) {
  return releasesHref !== null ? (
    <a href={releasesHref} target="_blank" rel="noreferrer">
      {version}
    </a>
  ) : (
    version
  );
}

/**
 * The single version banner (#99). Two notices used to be able to stack in
 * the shell's banner slot: the red "This relay is out of date" (a CONNECTED
 * peer runs newer than this server; an admin mutes it via Settings →
 * version_warn, users cannot dismiss it) and the calm blue "A new version is
 * available" (#86, dismissible per release). They now escalate into ONE
 * banner: red wins, and when GitHub also has a newer release its version and
 * https-only link ride along, so the red banner carries both facts — unless
 * this browser dismissed that release, in which case the GitHub fact stays
 * hidden inside the red banner too (decide gates the ride-along on the same
 * dismissal). All show/escalation rules live in decideVersionBanner (pure,
 * pinned in updatecheck.test.ts); this component renders its decision and
 * owns the per-version dismissal store — localStorage wrapped in try/catch
 * like NoticeStack, so a browser that cannot store simply re-shows the
 * banner.
 */
export default function VersionBanner({ ver }: { ver: VersionInfo | null }) {
  // The dismissed version is read LAZILY in the useState initializer (#86):
  // a post-paint effect would flash the banner for one frame before hiding a
  // dismissed release. A newer release is a different version, so the banner
  // re-arms itself. The store is consulted through decideVersionBanner for
  // the GitHub fact in BOTH arms; the red notice itself is never dismissed
  // (admin mute only), so it stands whatever the store says.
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
        {/* Each peer reads "<kind> <name> (<version>)" (#123): the kind
            (spoke|hub|remote) names the machine a bare-hex instance name
            (a Docker container ID) would otherwise read as a version hash —
            the same shape the AdminFederation note already uses. */}
        {decision.newerThan.map((w) => `${w.kind} ${w.name} (${w.version})`).join(', ')} —{' '}
        {n === 1 ? 'it' : 'they'} {n === 1 ? 'runs' : 'run'} a newer version. Update this server.
        {/* #99: when GitHub also has a newer release the red banner carries
            that fact too, so the two notices never stack — and decide has
            already dropped the ride-along when this browser dismissed that
            release, so a dismissed version never resurfaces here. */}
        {decision.update !== null && (
          <>
            {' '}A new version is available:{' '}
            <VersionLink version={decision.update.version} releasesHref={decision.update.releasesHref} />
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
        <VersionLink version={decision.version} releasesHref={decision.releasesHref} />
      </span>
      {/* type="button": a plain button element defaults to submit — the
          banner shares no form today, but the shell must never gain one by
          accident (#99 ocr round; NoticeStack's dismiss buttons set it too). */}
      <button type="button" className="btn small" onClick={dismissUpdate}>
        Dismiss
      </button>
    </div>
  );
}
