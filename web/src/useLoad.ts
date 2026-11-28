import { useCallback, useEffect, useRef, useState } from 'react';
import { errMsg } from './api';
import { isStale } from './stale';

export interface LoadState<T> {
  data: T | null;
  loading: boolean;
  error: string | null;
  /**
   * True when `data` is present but no longer current: a refetch is in
   * flight or the last refetch failed (ticket #41). Consumers that render
   * data-if-present must mark it visually as stale — the Fairness page
   * pattern ("Refreshing…" / "figures are from the last successful load")
   * — instead of letting old rows read as fresh.
   */
  stale: boolean;
  reload: () => void;
  /**
   * Awaitable reload: resolves after a successful refetch, rejects with the
   * load error. For mutation flows that must not toast plain success when
   * the refresh afterwards failed (ticket #41, the #6 carry-the-warning
   * pattern applied to client-side reloads).
   */
  reloadAsync: () => Promise<void>;
}

/**
 * Runs `loader` on mount and whenever `deps` change; exposes data/loading/error
 * and a manual `reload`.
 */
export function useLoad<T>(loader: () => Promise<T>, deps: unknown[]): LoadState<T> {
  const [data, setData] = useState<T | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [nonce, setNonce] = useState(0);

  const reload = useCallback(() => setNonce((n) => n + 1), []);

  // Request generation, bumped by BOTH the effect load and reloadAsync
  // (#41 ocr round): without a shared token a reloadAsync racing a dep
  // change let whichever promise settled last win — an older response
  // could overwrite the fresher one (exactly the "stale read as fresh"
  // case `stale` exists for) and the loser's finally flipped loading while
  // the winner was still pending. Only the newest generation commits.
  const genRef = useRef(0);

  // Latest loader for reloadAsync: the effect below only re-runs on deps
  // changes, but the ref always sees the newest closure (same contract —
  // deps declare what the loader reads).
  const loaderRef = useRef(loader);
  useEffect(() => {
    loaderRef.current = loader;
  });

  const reloadAsync = useCallback(async () => {
    const gen = ++genRef.current;
    setLoading(true);
    setError(null);
    try {
      const d = await loaderRef.current();
      if (gen === genRef.current) setData(d);
    } catch (e: unknown) {
      if (gen === genRef.current) setError(errMsg(e));
      throw e;
    } finally {
      if (gen === genRef.current) setLoading(false);
    }
  }, []);

  useEffect(() => {
    const gen = ++genRef.current;
    let cancelled = false;
    setLoading(true);
    setError(null);
    // A synchronous throw from the loader (bad accessor, coding bug)
    // must surface as the load error, not an unhandled rejection.
    let pending: Promise<T>;
    try {
      pending = loader();
    } catch (e: unknown) {
      if (gen === genRef.current) {
        setError(errMsg(e));
        setLoading(false);
      }
      return;
    }
    pending
      .then((d) => {
        if (!cancelled && gen === genRef.current) {
          setData(d);
          setLoading(false);
        }
      })
      .catch((e: unknown) => {
        if (!cancelled && gen === genRef.current) {
          setError(errMsg(e));
          setLoading(false);
        }
      });
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce]);

  return {
    data,
    loading,
    error,
    stale: isStale({ data, loading, error }),
    reload,
    reloadAsync,
  };
}
