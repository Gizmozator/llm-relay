import { createContext, useCallback, useContext, useState } from 'react';
import type { ReactNode } from 'react';
import { api, errMsg, FED_ROLES } from './api';
import type { FedRole } from './api';
import { useInstanceValue } from './useInstanceValue';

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
 *
 * The load/writeSeq/reset machinery is shared with UserBackendsProvider
 * (#50) — see useInstanceValue.ts for the contract both follow.
 */
export function FedRoleProvider({ children }: { children: ReactNode }) {
  const [role, setRole] = useState<FedRole | null>(null);
  const [fedName, setFedName] = useState('');
  const [error, setError] = useState<string | null>(null);

  const { invalidate } = useInstanceValue({
    load: () => api.fedRole(),
    apply: (r) => {
      // request() resolves null for a 200 whose body is not JSON (a proxy
      // page, an API change), and the declared type does not describe it.
      // Reading r.role would throw a TypeError; useInstanceValue now routes
      // that to onError, but the honest message is a load failure with its
      // own words, not "Cannot read properties of null" (#50 ocr).
      if (!r || typeof r !== 'object' || !FED_ROLES.includes(r.role)) {
        setError('Could not read the federation role.');
        return;
      }
      setRole(r.role);
      // Defensive default: fed_name is runtime JSON and an older backend
      // can omit it.
      setFedName(r.fed_name ?? '');
      setError(null);
    },
    reset: () => {
      setRole(null);
      setFedName('');
      setError(null);
    },
    onError: (e) => {
      // The sidebar has no banner surface worth dirtying; a failure just
      // hides the hub-only entry, but it must not fail silent.
      setError(errMsg(e));
    },
  });

  const saved = useCallback(
    (next: FedRole, name?: string) => {
      // Invalidate every load dispatched before this save: its response is
      // pre-save truth and must not overwrite what we just persisted.
      invalidate();
      setRole(next);
      setFedName(name ?? '');
      setError(null);
    },
    [invalidate],
  );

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
