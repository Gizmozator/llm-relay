// Ordered PATCHes to one shared column (#140's law, completed by #245), kept
// out of Users.tsx so `node --test` can run it: the red-limit cell's mode
// select and its number editor write the SAME column (fed_red_limit and the
// exempt sentinel ride it), and those writes must land in the order the admin
// made them no matter how fast they are issued. Pre-#245 the number editor
// chained onto the settle ref WITHOUT extending it, so consecutive commits ran
// concurrently and could land out of order — a mislanded write misstates a
// user's borrowing cap until corrected.

/** Structural view of the useRef holding the chain tail — no React import,
 *  so this leaf module loads directly under node --test. */
export interface PatchChain {
  current: Promise<unknown>;
}

/**
 * Queue `write` behind everything already queued, and extend the chain by
 * this write's settle. Returns the write's OWN promise, verdict untouched:
 * resolve(false) or a rejection is the inline editors' draft-revert signal
 * (EditableNumber's contract), so the chain must never soften it.
 *
 * REJECTION POLICY (deliberate, #245): the chain LINK swallows failures, the
 * returned promise does not. The page's patch() resolves false instead of
 * rejecting today, but the ordering MECHANISM must not depend on every
 * current-or-future writer upholding that invariant: one poisoned link would
 * make every later .then skip its write — a silent permanent stall, exactly
 * the trap the ticket's literal snippet (`modeSettled.current = mine`, with
 * .then propagating rejections) walks into. A failed write is still surfaced
 * where it belongs — patch() toasts, and the commit's caller sees the
 * rejection on the returned promise and reverts its draft — only the queue
 * stays alive. The terminal observer keeps even a fire-and-forget caller
 * from leaking an unhandled rejection.
 */
export function chainPatch<T>(chain: PatchChain, write: () => Promise<T>): Promise<T> {
  const mine = chain.current.then(write);
  void mine.catch(() => {}); // observed even if the caller ignores the result
  chain.current = mine.then(() => undefined, () => undefined);
  return mine;
}
