import { createContext, useCallback, useContext, useState } from 'react';
import type { ReactNode } from 'react';
import { api, errMsg } from './api';
import { useInstanceValue } from './useInstanceValue';

interface UserBackendsContextValue {
  /** Whether the self-service backend surface is on. False until the first
   *  load lands, and reset to false on logout — the same fail-closed default
   *  as the API gate. A LATER load that fails keeps the last known value
   *  (the entry does not blink off on a transient error); the harm case,
   *  walking into My backends while the toggle is off, is already handled by
   *  that page's own disabled state (#50: this sentence used to promise the
   *  value also fell back on a failed reload, which it never did). */
  enabled: boolean;
  /** Record the flag the server just persisted, from a settings save. */
  saved: (on: boolean) => void;
}

const UserBackendsContext = createContext<UserBackendsContextValue | null>(null);

/**
 * The user_backends toggle as shared state (ticket #35 review): the sidebar's
 * "My backends" entry gates on it, so an admin who flips it on the Settings
 * page must see the entry appear at once — not at the next reload. Same
 * machinery as FedRoleProvider (#50), both on useInstanceValue: one load
 * keyed on navigation, `saved` covers the in-app change, and a writeSeq
 * guard drops a load that raced a save.
 */
export function UserBackendsProvider({ children }: { children: ReactNode }) {
  const [enabled, setEnabled] = useState(false);

  const { invalidate } = useInstanceValue({
    load: () => api.info(),
    apply: (i) => setEnabled(i.user_backends === true),
    reset: () => setEnabled(false),
    onError: (e) => {
      // The sidebar has no banner surface worth dirtying; a failure keeps
      // the entry as it was (fail-closed on the first load, like the API
      // gate itself), but it must not fail silent.
      console.warn('info unavailable:', errMsg(e));
    },
  });

  const saved = useCallback(
    (on: boolean) => {
      // Invalidate every load dispatched before this save: its response is
      // pre-save truth and must not overwrite what we just persisted.
      invalidate();
      setEnabled(on);
    },
    [invalidate],
  );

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
