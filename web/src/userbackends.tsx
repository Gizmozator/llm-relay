import { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { useLocation } from 'react-router-dom';
import { api, errMsg } from './api';
import { useAuth } from './auth';

interface UserBackendsContextValue {
  /** Whether the self-service backend surface is on; false until the first
   *  load lands (and on failure — the same fail-closed default as the API). */
  enabled: boolean;
  /** Record the flag the server just persisted, from a settings save. */
  saved: (on: boolean) => void;
}

const UserBackendsContext = createContext<UserBackendsContextValue | null>(null);

/**
 * The user_backends toggle as shared state (ticket #35 review): the sidebar's
 * "My servers" entry gates on it, so an admin who flips it on the Settings
 * page must see the entry appear at once — not at the next reload. Same
 * shape as FedRoleProvider: one load keyed on navigation (an out-of-band
 * change still lands on the next click), `saved` covers the in-app change,
 * and a writeSeq guard drops a load that raced a save.
 */
export function UserBackendsProvider({ children }: { children: ReactNode }) {
  const { ready, user } = useAuth();
  const location = useLocation();
  const [enabled, setEnabled] = useState(false);
  // Monotonic write counter (see fedrole.tsx): a navigation load dispatched
  // before a saved() write must not overwrite the saved value when it lands
  // late.
  const writeSeq = useRef(0);

  useEffect(() => {
    if (!ready || !user) return;
    let cancelled = false;
    const seen = writeSeq.current;
    api
      .info()
      .then((i) => {
        if (!cancelled && writeSeq.current === seen) setEnabled(i.user_backends === true);
      })
      .catch((e: unknown) => {
        // The sidebar has no banner surface worth dirtying; a failure keeps
        // the entry hidden (fail-closed, like the API gate itself), but it
        // must not fail silent.
        if (!cancelled && writeSeq.current === seen) console.warn('info unavailable:', errMsg(e));
      });
    return () => {
      cancelled = true;
    };
  }, [ready, user, location.pathname]);

  const saved = useCallback((on: boolean) => {
    // Invalidate every load dispatched before this save: its response is
    // pre-save truth and must not overwrite what we just persisted.
    writeSeq.current += 1;
    setEnabled(on);
  }, []);

  return (
    <UserBackendsContext.Provider value={{ enabled, saved }}>
      {children}
    </UserBackendsContext.Provider>
  );
}

export function useUserBackends(): UserBackendsContextValue {
  const ctx = useContext(UserBackendsContext);
  if (!ctx) throw new Error('useUserBackends must be used inside UserBackendsProvider');
  return ctx;
}
