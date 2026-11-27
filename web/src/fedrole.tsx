import { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { useLocation } from 'react-router-dom';
import { api, errMsg } from './api';
import type { FedRole } from './api';
import { useAuth } from './auth';

interface FedRoleContextValue {
  /** Persisted instance role; null until the first load lands (or if it failed). */
  role: FedRole | null;
  /** The hub's federation name (ticket #22) for the topbar chip; "" when
   *  unset or the role is not hub. Rides the same load as `role`. */
  fedName: string;
  error: string | null;
  /** Record the role (and federation name) the server just persisted, from
   *  a settings save. */
  saved: (role: FedRole, fedName?: string) => void;
}

const FedRoleContext = createContext<FedRoleContextValue | null>(null);

/**
 * The instance's federation role as shared state. The role decides the menu
 * structure (the sidebar shows the setup guide only for a hub) and the panels
 * on the Federation page, so it belongs above the router outlet: an admin who
 * saves a new role must see the menu change at once, not at the next
 * navigation or reload. Readers get `role`; the page that writes the role on
 * the server calls `saved` with what the server echoed back.
 */
export function FedRoleProvider({ children }: { children: ReactNode }) {
  const { ready, user } = useAuth();
  const location = useLocation();
  const [role, setRole] = useState<FedRole | null>(null);
  const [fedName, setFedName] = useState('');
  const [error, setError] = useState<string | null>(null);
  // Monotonic write counter: bumped by saved() every time the server confirms
  // a role we just wrote. A navigation load that started BEFORE the save may
  // still resolve AFTER it (the cancelled flag only guards superseded effect
  // runs, not this race), and would silently revert the sidebar to the
  // pre-save role. Loads record the counter at dispatch and drop their
  // response if a save landed in the meantime.
  const writeSeq = useRef(0);

  // The endpoint is session-auth, so the load waits for a session (a fetch on
  // the login page would only 401). Keyed on the path as the per-page load it
  // replaces was, so a role changed out of band still lands on the next click;
  // `saved` covers the in-app change, so nothing needs polling.
  useEffect(() => {
    if (!ready || !user) return;
    let cancelled = false;
    const seen = writeSeq.current;
    api
      .fedRole()
      .then((r) => {
        // Drop a response that predates the latest saved() write (see writeSeq).
        if (!cancelled && writeSeq.current === seen) {
          setRole(r.role);
          setFedName(r.fed_name ?? '');
          setError(null);
        }
      })
      .catch((e: unknown) => {
        // The sidebar has no banner surface worth dirtying; a failure just
        // hides the hub-only entry, but it must not fail silent.
        if (!cancelled && writeSeq.current === seen) setError(errMsg(e));
      });
    return () => {
      cancelled = true;
    };
  }, [ready, user, location.pathname]);

  const saved = useCallback((next: FedRole, name?: string) => {
    // Invalidate every load dispatched before this save: its response is
    // pre-save truth and must not overwrite what we just persisted.
    writeSeq.current += 1;
    setRole(next);
    // Same defensive default as the load path: fed_name is runtime JSON and
    // an older backend can omit it.
    setFedName(name ?? '');
    setError(null);
  }, []);

  return (
    <FedRoleContext.Provider value={{ role, fedName, error, saved }}>
      {children}
    </FedRoleContext.Provider>
  );
}

export function useFedRole(): FedRoleContextValue {
  const ctx = useContext(FedRoleContext);
  if (!ctx) throw new Error('useFedRole must be used inside FedRoleProvider');
  return ctx;
}
