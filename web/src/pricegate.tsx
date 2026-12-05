import { createContext, useContext, useState } from 'react';
import type { ReactNode } from 'react';
import { api, errMsg } from './api';
import { useAuth } from './auth';
import { useInstanceValue } from './useInstanceValue';

interface PriceGateContextValue {
  /** Materialized rows awaiting price acceptance — the global banner's
   *  number. null = unknown (not an admin, nothing loaded yet, or every
   *  load failed): the banner hides on null, exactly as on 0. */
  count: number | null;
  /** Re-read the count — the catalog page calls it after an accept so the
   *  banner drops without waiting for the next navigation. */
  refresh: () => void;
}

const PriceGateContext = createContext<PriceGateContextValue | null>(null);

/**
 * The pending-price count as shared state (#124). The count rides the admin
 * live poll (Decision 4: no dedicated endpoint, no new poll loop) — this
 * provider reads the SAME /api/admin/live the dashboard polls, once per
 * session and again on every navigation (the useInstanceValue cadence:
 * out-of-band changes land on the next click without any timer), plus on
 * explicit refresh() after the admin accepts. Non-admin sessions never
 * call the admin endpoint; the count stays null and the banner hides.
 *
 * The cadence is useInstanceValue's own (#141): the admin gate is its
 * `enabled` option and refresh() is its reload, so this provider no longer
 * re-implements the load loop inline.
 */
export function PriceGateProvider({ children }: { children: ReactNode }) {
  const { user } = useAuth();
  const [count, setCount] = useState<number | null>(null);
  const { refresh } = useInstanceValue<number | null>({
    enabled: user?.role === 'admin',
    // window=5: the smallest window the endpoint accepts — the banner wants
    // one number, not the dashboard's charts.
    load: () =>
      api.live(true, 5).then((r) =>
        typeof r.price_pending_count === 'number' ? r.price_pending_count : null,
      ),
    apply: setCount,
    reset: () => setCount(null),
    onError: (e: unknown) => {
      // A failed read keeps the last known count (a transient blip must
      // not silently drop a true warning); loud, like the version load.
      console.warn('pending-price count unavailable:', errMsg(e));
    },
  });
  return <PriceGateContext.Provider value={{ count, refresh }}>{children}</PriceGateContext.Provider>;
}

export function usePriceGate(): PriceGateContextValue {
  const ctx = useContext(PriceGateContext);
  if (!ctx) throw new Error('usePriceGate must be used inside PriceGateProvider');
  return ctx;
}
