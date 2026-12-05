import { useCallback, useEffect, useRef, useState } from 'react';
import { errMsg } from './api';
import { isStale } from './stale';

export interface LoadState<T> {
  data: T | null;
  loading: boolean;
  error: string | null;
  /**
   * True when `data` is present but no longer current: a refetch is in
   * flight or the last refetch failed (ticket #41). The #115 contract: an
   * in-flight refetch renders NOTHING (silent background refresh — the old
   * "Refreshing…" blink jumped the layout for a blink on every poll); the
   * flag must be surfaced when the refresh FAILED over retained data — the
   * page's failed-refresh Banner or the shared StaleNote — so old rows
   * never read as fresh.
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
 *
 * `deps` must keep a FIXED length (a tuple whose shape never changes) —
 * React diffs it positionally, and a length change silently reorders the
 * comparison. Entries must also be primitives or referentially stable
 * values: the array is spread raw into the effect's dependency list, so a
 * freshly built object on every render re-fires the loader every render —
 * a request loop with no lint signal (the disable below covers this array).
 * `data` is deliberately kept across a dep change and after a
 * failed refetch: consumers must surface `stale` rather than pretend the
 * rows are fresh (the documented contract since #41; the pages that ignored
 * it were fixed in this batch).
 */
export function useLoad<T>(loader: () => Promise<T>, deps: readonly unknown[]): LoadState<T> {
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
  // deps declare what the loader reads). The effect uses this same ref, so
  // both load paths run identical code (#50).
  const loaderRef = useRef(loader);
  useEffect(() => {
    loaderRef.current = loader;
  });
  // Guards against a deps array that changes length between renders.
  const depsLenRef = useRef(deps.length);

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
    // A deps array that changes LENGTH between renders makes React's diff
    // meaningless (entries shift position); no call site does this, so the
    // one that starts it gets a loud hint instead of a mystery reload (#50).
    if (deps.length !== depsLenRef.current) {
      console.warn(
        `useLoad: deps length changed (${depsLenRef.current} → ${deps.length}). Keep a fixed-size deps array.`,
      );
      depsLenRef.current = deps.length;
    }
    setLoading(true);
    setError(null);
    // A synchronous throw from the loader (bad accessor, coding bug)
    // must surface as the load error, not an unhandled rejection.
    // The newest closure is used here, the same one reloadAsync uses
    // (#50): two different closures for the same declared contract (deps
    // declare what the loader reads) was a divergence waiting for a caller
    // that hides state from deps.
    let pending: Promise<T>;
    try {
      pending = loaderRef.current();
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
        } else if (!cancelled) {
          // Superseded: the newer load owns the state and reports its own
          // outcome, so nothing is hidden from the user — but a rejection
          // that vanishes is a debugging black hole (#50). Dev-only: a
          // failing backend plus a polling page supersedes a rejection on
          // every tick, which must not become production console spam (#141).
          if (import.meta.env.DEV) {
            console.warn('useLoad: a superseded load rejected:', errMsg(e));
          }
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
