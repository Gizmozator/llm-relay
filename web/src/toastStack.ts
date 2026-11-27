/**
 * Toast stack policy (ticket #41), pure so it is unit-testable without a
 * DOM (toastStack.test.ts). The stack is a capped FIFO: an error storm must
 * not bury the page under an unbounded column of toasts — the newest ones
 * are the interesting ones, so the oldest fall off.
 */
export type ToastKind = 'success' | 'error';

export interface ToastItem {
  id: number;
  kind: ToastKind;
  text: string;
}

export const TOAST_CAP = 5;

/** How long a toast lives. Lives next to the cap so the two policy numbers
 *  are tuned and tested together (#41 ocr round). */
export const TOAST_TTL_MS = 5000;

export interface PushResult {
  items: ToastItem[];
  /** Items the cap evicted: the provider clears their expiry timers. */
  evicted: ToastItem[];
}

export function pushCapped(items: ToastItem[], item: ToastItem, cap = TOAST_CAP): PushResult {
  // The policy is total: a non-positive cap must not evict the item it was
  // just asked to add (the newest toast always survives).
  const limit = Math.max(1, cap);
  const next = [...items, item];
  if (next.length <= limit) return { items: next, evicted: [] };
  const cut = next.length - limit;
  return { items: next.slice(cut), evicted: next.slice(0, cut) };
}

export function dropItem(items: ToastItem[], id: number): ToastItem[] {
  return items.filter((x) => x.id !== id);
}
