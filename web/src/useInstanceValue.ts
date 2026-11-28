import { useCallback, useEffect, useRef } from 'react';
import { useLocation } from 'react-router-dom';
import { useAuth } from './auth';

/**
 * The shared machinery behind the instance-scoped providers (fedrole,
 * userbackends), which were near-verbatim clones of each other (#50).
 *
 * Contract, identical for both:
 *  - the value loads once a session exists and is re-checked on navigation,
 *    so a change made out of band still lands on the next click without
 *    polling;
 *  - `invalidate()` (exposed to callers as `saved`) records that the app
 *    just wrote the value itself: every load dispatched BEFORE that write is
 *    pre-write truth and must not overwrite it, even if it resolves later
 *    (the cancelled flag only guards superseded effect runs, not that race);
 *  - with no session the value resets. A role or flag carried over from the
 *    previous login would otherwise be what the next session sees until its
 *    own load lands (#50).
 */
export function useInstanceValue<T>(opts: {
  load: () => Promise<T>;
  apply: (v: T) => void;
  reset: () => void;
  onError: (e: unknown) => void;
}): () => void {
  const { ready, user } = useAuth();
  const location = useLocation();
  // Monotonic write counter: bumped by invalidate() every time the server
  // confirms a value we just wrote. Loads record it at dispatch and drop
  // their response if a write landed in the meantime.
  const writeSeq = useRef(0);
  // Latest callbacks in refs: the effect below must key on the session and
  // the path only, not on inline closures that change every render.
  const cb = useRef(opts);
  useEffect(() => {
    cb.current = opts;
  });

  useEffect(() => {
    if (!ready || !user) {
      cb.current.reset();
      return;
    }
    let cancelled = false;
    const seen = writeSeq.current;
    cb.current.load().then(
      (v) => {
        if (!cancelled && writeSeq.current === seen) cb.current.apply(v);
      },
      (e: unknown) => {
        if (!cancelled && writeSeq.current === seen) cb.current.onError(e);
      },
    );
    return () => {
      cancelled = true;
    };
  }, [ready, user, location.pathname]);

  return useCallback(() => {
    writeSeq.current += 1;
  }, []);
}
