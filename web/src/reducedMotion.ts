// prefers-reduced-motion support (#260): the OS-level "calm the motion
// down" preference, in one place. Users with vestibular disorders set this at
// the OS level and expect every surface to honour it; before #260 the
// dashboard animated charts and transitions regardless.
//
// The decision logic lives HERE, away from the platform read and away from
// React, so it is testable under plain `node --test` (the modelRows /
// chartsummary lineage: no DOM harness exists in this repo). The CSS half of
// the honouring — the reduce block in styles.css that stills every animated
// surface — is pinned by reducedMotionCss260.test.ts; the wiring of this
// module into the chart builder is pinned by reducedMotion260.test.ts.
//
// BOUNDARY (disclosed): the read happens per call — for charts, once per
// create-effect (per mount). Toggling the OS setting mid-session therefore
// applies on the next chart mount, not live; pages remount their charts on
// navigation, so the staleness bound is one visit. A change-listener would be
// new surface beyond this ticket's size fence.

/** The exact media feature the platform is asked with. A typo here would
 *  silently disable the whole feature — the pins freeze the spelling. */
export const REDUCED_MOTION_QUERY = '(prefers-reduced-motion: reduce)';

/** True when the user's OS asks for reduced motion. False whenever the
 *  platform cannot answer (node tests, SSR, engines without matchMedia):
 *  the safe default is "no preference known", never "reduce" and never a
 *  throw — a chart must still build on a platform that cannot answer. */
export function prefersReducedMotion(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
    return false;
  }
  return window.matchMedia(REDUCED_MOTION_QUERY).matches;
}

/** The Chart.js options fragment for a freshly built chart: reduce asked ->
 *  `animation: false`, Chart.js's documented whole-chart opt-out (the
 *  ~1 s first-draw line-grow included); not asked -> an EMPTY fragment, so
 *  the spread adds no key and Chart.js's own default stands. Data refreshes
 *  were never animated — the update path passes `update('none')` already. */
export function chartAnimation(reducedMotion: boolean): { animation?: false } {
  return reducedMotion ? { animation: false } : {};
}
