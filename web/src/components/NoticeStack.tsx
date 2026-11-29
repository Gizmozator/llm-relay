import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import { api } from '../api';
import { fmtDateTime } from '../format';
import { useLoad } from '../useLoad';
import {
  addDismissed,
  DISMISS_STORAGE_KEY,
  nextExpiryDelay,
  parseDismissed,
  serializeDismissed,
  visibleNotices,
} from '../notices';

/** localStorage is wrapped: private-mode / quota throws must not take the
 *  shell down — a browser that cannot store dismissals simply re-shows
 *  them (the documented accepted degradation for per-browser dismissal). */
function readDismissed(): string[] {
  try {
    return parseDismissed(window.localStorage.getItem(DISMISS_STORAGE_KEY));
  } catch {
    return [];
  }
}

function writeDismissed(keys: string[]): void {
  try {
    window.localStorage.setItem(DISMISS_STORAGE_KEY, serializeDismissed(keys));
  } catch {
    /* dismissal still applies for this session */
  }
}

/** The stack's live region. It must exist in the DOM BEFORE any notice
 *  arrives (most screen readers only announce mutations of a region that
 *  already existed, so a region inserted together with its content is
 *  typically silent) — every return path renders it, empty ones render it
 *  empty. */
function StackRegion({ children }: { children?: ReactNode }) {
  return (
    <div className="notice-stack" role="region" aria-label="Announcements" aria-live="polite">
      {children}
    </div>
  );
}

/**
 * The notice banner stack (ticket #51): admin announcements (maintenance
 * windows, incidents, model changes) shown to every user on every page —
 * it lives in the shell's banner slot beside the version-warning banner,
 * so a tab open for days shows what is active at load time. Newest first,
 * max 3 + "+N more" collapse, severity-colored, dismiss × per banner
 * (persisted per browser). Hub notices reach spoke users through the
 * spoke's local cache, so this read works with the hub offline.
 */
export default function NoticeStack() {
  const { data, error } = useLoad(() => api.notices().then((r) => r.notices), []);
  const [dismissed, setDismissed] = useState<string[]>(readDismissed);
  const [expanded, setExpanded] = useState(false);
  // The clock the expiry filter reads. Render-time Date.now() alone never
  // re-renders, so an expiring notice would sit visible for hours on an
  // idle tab (#51 ocr); the effect below advances this state exactly when
  // the earliest active expiry passes, and re-arms for the next one.
  const [now, setNow] = useState(() => Date.now());

  // A failed notices read is not a user-facing banner (the stack is an
  // announcement surface, not a status one) — but it must not fail silent.
  useEffect(() => {
    if (error) console.warn('notices unavailable:', error);
  }, [error]);

  // Wake up at the earliest upcoming expires_at (nextExpiryDelay owns the
  // math and clamps under the setTimeout ceiling (~24.8 days) itself, so a
  // far expiry fires early, re-arms from the fresh `now`, and converges —
  // an unclamped overflow would wrap negative and spin).
  useEffect(() => {
    if (!data) return;
    const delay = nextExpiryDelay(data, now);
    if (delay === null) return;
    const t = setTimeout(() => setNow(Date.now()), delay);
    return () => clearTimeout(t);
  }, [data, now]);

  // Empty states still render the (empty) live region — see StackRegion.
  if (!data || data.length === 0) return <StackRegion />;
  const { shown, hiddenCount } = visibleNotices(
    data,
    dismissed,
    now,
    expanded ? data.length : undefined,
  );
  if (shown.length === 0) return <StackRegion />;

  const dismiss = (key: string) => {
    const next = addDismissed(dismissed, key);
    setDismissed(next);
    writeDismissed(next);
  };

  const collapseable = hiddenCount > 0 || expanded;
  return (
    <StackRegion>
      {shown.map((n) => (
        <div key={n.key} className={`banner notice-banner notice-sev-${n.severity}`}>
          <div className="notice-row">
            <div className="notice-main">
              <strong>{n.title}</strong>
              {n.source === 'hub' && (
                <span className="notice-src" title="Posted by the federation hub">
                  hub
                </span>
              )}
              {n.expires_at && (
                <span className="notice-expiry" title="Active until">
                  until {fmtDateTime(n.expires_at)}
                </span>
              )}
            </div>
            <button
              type="button"
              className="notice-dismiss"
              aria-label={`Dismiss: ${n.title}`}
              title="Dismiss (this browser only)"
              onClick={() => dismiss(n.key)}
            >
              ×
            </button>
          </div>
          {n.body && <div className="notice-body">{n.body}</div>}
        </div>
      ))}
      {collapseable && (
        <button type="button" className="notice-more" onClick={() => setExpanded((x) => !x)}>
          {expanded ? 'Show fewer' : `+${hiddenCount} more`}
        </button>
      )}
    </StackRegion>
  );
}
