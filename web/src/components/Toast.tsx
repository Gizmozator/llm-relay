import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { dropItem, pushCapped, TOAST_TTL_MS } from '../toastStack';
import type { ToastItem, ToastKind } from '../toastStack';

interface ToastContextValue {
  push: (kind: ToastKind, text: string) => void;
  dismiss: (id: number) => void;
}

const ToastContext = createContext<ToastContextValue | null>(null);

export function ToastProvider({ children }: { children: ReactNode }) {
  // Single source of truth (#41 ocr round): the state is the stack, every
  // transition is a pure functional update. The old ref mirror of the stack
  // was written inside updaters (impure under StrictMode double-invoke) and
  // mixed direct/functional commits — a dismiss batched with a push could
  // resurrect the dropped toast. Evicted/expired timers are pruned by the
  // effect below instead of inline.
  const [toasts, setToasts] = useState<ToastItem[]>([]);
  const seq = useRef(0);
  const timers = useRef(new Map<number, number>());

  // Toast timers outliving the provider would fire setState on an
  // unmounted tree; drop them all on unmount.
  useEffect(
    () => () => {
      timers.current.forEach((t) => window.clearTimeout(t));
      timers.current.clear();
    },
    [],
  );

  const clearTimer = useCallback((id: number) => {
    const t = timers.current.get(id);
    if (t !== undefined) {
      window.clearTimeout(t);
      timers.current.delete(id);
    }
  }, []);

  // One drop routine for both paths (manual dismiss and expiry) so their
  // bookkeeping cannot drift (#41 ocr round).
  const drop = useCallback(
    (id: number) => {
      clearTimer(id);
      setToasts((cur) => dropItem(cur, id));
    },
    [clearTimer],
  );

  const dismiss = useCallback((id: number) => drop(id), [drop]);

  const push = useCallback((kind: ToastKind, text: string) => {
    const id = ++seq.current;
    // Capped FIFO (ticket #41): past the cap the oldest toast falls off.
    // Pure updater; the evicted toast's timer is pruned by the effect
    // watching the stack. The expiry timer is NOT armed here — the effect
    // below owns timers (#140): arming here raced the prune when a push
    // landed during an effect flush.
    setToasts((cur) => pushCapped(cur, { id, kind, text }).items);
  }, []);

  // Single timer owner (#140): prune the expiry timers of toasts that left
  // the stack (expired or evicted) AND arm timers for live toasts that have
  // none. Splitting ownership with push() was racy — a timer armed during an
  // effect flush could be pruned before its toast was committed, leaving it
  // on screen forever.
  useEffect(() => {
    const live = new Set(toasts.map((t) => t.id));
    for (const [id, t] of timers.current) {
      if (!live.has(id)) {
        window.clearTimeout(t);
        timers.current.delete(id);
      }
    }
    for (const t of toasts) {
      if (!timers.current.has(t.id)) {
        timers.current.set(t.id, window.setTimeout(() => drop(t.id), TOAST_TTL_MS));
      }
    }
  }, [toasts, drop]);

  // Stable context value (ticket #41): a fresh object literal every render
  // re-renders every useToast consumer whenever any toast arrives or goes.
  const value = useMemo(() => ({ push, dismiss }), [push, dismiss]);

  return (
    <ToastContext.Provider value={value}>
      {children}
      {/* Live region: toasts appear and vanish on a timer, so assistive tech
          must hear about the changes (#41 ocr round). */}
      <div className="toast-stack" role="status" aria-live="polite" aria-atomic="false">
        {toasts.map((t) => (
          <div key={t.id} className={`toast toast-${t.kind}`}>
            <span>{t.text}</span>
            {/* type="button": the provider can end up inside a <form>
                subtree's stacking context; an implicit submit there would
                be a disaster wearing a ×. */}
            <button type="button" className="toast-x" onClick={() => dismiss(t.id)} aria-label="Dismiss notification">
              ×
            </button>
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  );
}

export function useToast(): ToastContextValue {
  const ctx = useContext(ToastContext);
  if (!ctx) throw new Error('useToast must be used inside ToastProvider');
  return ctx;
}

/**
 * One helper for every "the write landed but the re-read failed" path
 * (#41 ocr round): the console keeps the real error (401 vs timeout vs
 * 500) for diagnosis, the toast stays one shared sentence that cannot
 * drift across its call sites (Settings since #41; the notices admin
 * delete joined in the #51 review — two hand-rolled copies drift).
 */
export function staleRefresh(toast: ReturnType<typeof useToast>, what: string, err: unknown): void {
  console.error(`${what} refresh failed:`, err);
  toast.push('error', `${what}, but the view could not refresh — the values shown may be stale.`);
}
