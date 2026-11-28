/**
 * Trailing-edge debounce with cancel (ticket #41): text filters should fire
 * their query on a typing pause, not per keystroke. Lives outside the pages
 * so it is unit-testable without a DOM (debounce.test.ts).
 */
export interface Debounced<A extends unknown[]> {
  (...args: A): void;
  /** Drop a pending invocation (unmount cleanup: a timer outliving the
   *  component would fire a setState on a dead tree). */
  cancel: () => void;
}

export function debounce<A extends unknown[]>(fn: (...args: A) => void, ms: number): Debounced<A> {
  let timer: ReturnType<typeof setTimeout> | null = null;
  const wrapped = ((...args: A) => {
    if (timer !== null) clearTimeout(timer);
    timer = setTimeout(() => {
      timer = null;
      fn(...args);
    }, ms);
  }) as Debounced<A>;
  wrapped.cancel = () => {
    if (timer !== null) {
      clearTimeout(timer);
      timer = null;
    }
  };
  return wrapped;
}
