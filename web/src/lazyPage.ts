// One lazy-with-one-retry rule (#50), extracted from App so its callers
// cannot drift (#88 fix round): a chunk fetch can fail — a tab left open
// across a redeploy asks for a hashed file that no longer exists — and
// React.lazy CACHES the rejection, so the ErrorBoundary's "Try again" would
// rethrow the same failure forever. One retry per page means a blip costs a
// moment instead of a dead route. App wires every routed page through it;
// the Federation page's fed-performance drawer body is the second caller.
import { lazy } from 'react';
import type { ComponentType } from 'react';

export function lazyPage<T extends ComponentType<any>>(load: () => Promise<{ default: T }>) {
  return lazy(() => load().catch(() => load()));
}
