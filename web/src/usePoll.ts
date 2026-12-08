import { useEffect, useRef } from 'react';

/** Tuning knobs for {@link usePoll}; both are read once per (re)arm. */
export interface PollOptions {
  /**
   * Gate the whole poll. `false` arms NOTHING — no interval and no
   * `visibilitychange` listener — so a page with nothing to poll never
   * fires a request, not even the immediate tick that a tab focus would
   * otherwise trigger (#188: `AdminFederation` has no federation to poll
   * while the instance is standalone, and a hook cannot simply be left
   * uncalled for that role). Flipping it back to `true` re-arms.
   */
  enabled?: boolean;
  /**
   * Fire one tick the moment the poll is armed, instead of waiting out `ms`.
   *
   * Off by default, and off is the right answer for every page whose poll
   * function is a `useLoad` reload: `useLoad` already loads on mount, so an
   * immediate tick there is a SECOND request for the same data on every
   * mount (#188). Only a poll that IS the page's loader should ask for it —
   * today that is `Dashboard`, which keeps its own state rather than using
   * `useLoad` and whose first fetch lives inside the tick.
   */
  immediate?: boolean;
}

/**
 * The health-poll period the list pages share (#206).
 *
 * The pages that show a status badge read the server's LAST-KNOWN health, so
 * the badge is only as fresh as the poll that re-reads it; how often that
 * happens is a property of the poll, not of any one page. It lives next to
 * `usePoll` for the same reason the scheduling rules do: one knob retunes every
 * page that polls, and a page that hand-copies `10_000` silently opts out of
 * the retune (four of them had, until #206).
 *
 * A page whose cadence is genuinely its own keeps its own named value instead
 * of being swept in here: `Dashboard`'s 5 s live view is a different read with
 * a different reason (and its own caption on screen), and `MyServers` slows to
 * 60 s while its feature is disabled. Those are not copies of this number.
 */
export const HEALTH_POLL_MS = 10_000;

/**
 * The Federation page's LEDGER refresh cadence (#210) — deliberately NOT
 * {@link HEALTH_POLL_MS}, because this one was chosen against a timeout
 * rather than tuned for freshness: the stats leg runs the window's spend +
 * usage rollup under the server's 30 s default request timeout (#188), so
 * the cadence must stay ABOVE that timeout. At or under it, every tick would
 * find the previous aggregate still running when its own next tick arrives,
 * and a box slow enough to notice would never re-read the ledger at all.
 * The cheap status reads are a different read with a different knob; folding
 * the two together would make one retune silently break that relationship.
 */
export const FED_STATS_POLL_MS = 60_000;

/**
 * Poll `fn` every `ms` while the tab is visible (#188), with the three
 * behaviours `Dashboard` used to hand-roll and the other pages never had:
 *
 * - **Skipped while hidden.** A backgrounded tab is a laptop battery and a
 *   server burning work on a page nobody reads; the requests resume the
 *   moment the tab is foregrounded.
 * - **One tick the instant the tab becomes visible.** The interval keeps the
 *   old phase, so without this the operator waits out up to a full period
 *   after every alt-tab.
 * - **One tick at a time.** A slow reply must not let ticks pile up: the
 *   responses can land out of order and flash data that is older than what
 *   it replaced.
 *
 * `fn` may return a promise, and SHOULD when the work is real: the in-flight
 * guard can only hold while `fn` is still running, and a fire-and-forget
 * `useLoad` `reload()` returns immediately, which would make the guard a
 * no-op. Poll a `reloadAsync()` (or a `Promise.allSettled([...])` of them)
 * so the guard spans the round trip.
 *
 * **Rejections are swallowed here, on purpose.** `reloadAsync` rethrows by
 * contract (that is what lets a mutation flow warn about a failed refresh),
 * and a poll nobody is awaiting would turn every failing backend into an
 * unhandled rejection on every tick. Nothing is hidden from the user: the
 * rejection has already been recorded by `useLoad` as its `error`, which is
 * what drives each page's failed-refresh banner — this hook is only the
 * scheduler, and a scheduler that toasts is a scheduler that double-toasts.
 *
 * `ms` is reactive: a page whose cadence depends on state (`MyServers` polls
 * slowly while the feature is disabled) gets the new period as soon as it
 * changes. `fn` is deliberately NOT a dependency — pages pass a fresh arrow
 * on every render, so depending on it would re-arm the timer on every render
 * and it would never fire. The newest `fn` is kept in a ref and the next tick
 * runs that one, which is also how a poll sees state that changed since it
 * was armed.
 */
export function usePoll(fn: () => unknown, ms: number, opts: PollOptions = {}): void {
  const enabled = opts.enabled !== false;
  const immediate = opts.immediate === true;

  // The newest closure, updated on every render (same contract as useLoad's
  // loaderRef: the effect below does not re-run when fn changes, the ref
  // always sees the current one).
  const fnRef = useRef(fn);
  useEffect(() => {
    fnRef.current = fn;
  });

  useEffect(() => {
    // Gated before anything is armed, so a disabled poll has no listener left
    // to fire on a tab focus (#188 trap 3).
    if (!enabled) return;
    // `stopped` is the second lock, not the first: the cleanup below removes
    // both entry points, so nothing can reach `tick` once this effect is
    // gone. It stays because the guarantee is "this effect never ticks
    // again", and an effect that later grows a third entry point (a manual
    // refresh event, a focus ring) must not be able to fire on a dead effect
    // — the reason Dashboard carried the flag (#188).
    let stopped = false;
    let inflight = false;
    const tick = () => {
      if (stopped || inflight || document.hidden) return;
      inflight = true;
      // Both handlers are the same function, so a rejected fn is handled
      // (no unhandled rejection) and the guard releases either way — a
      // throw must never wedge `inflight` true and stop the poll forever.
      const done = () => {
        inflight = false;
      };
      try {
        Promise.resolve(fnRef.current()).then(done, done);
      } catch {
        done();
      }
    };
    if (immediate) tick();
    const id = setInterval(tick, ms);
    const onVisible = () => {
      if (!document.hidden) tick();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      stopped = true;
      clearInterval(id);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [enabled, ms, immediate]);
}
