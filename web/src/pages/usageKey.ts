import type { UsageRow } from '../api';

/** Which label the Usage detail Key cell shows for one row: the key's own
 *  name, "deleted key", or the federation marker.
 *
 *  The origin is decided by whether the row ever had a LOCAL key
 *  (key_local) — never by the username. Spoke-origin rows on the hub carry
 *  the stamped hub-side identity (a real username) with the synthetic
 *  federation key (api_key_id 0), so an empty key_name on them means
 *  "federation", not "deleted key" (ticket #15). A deleted key is the
 *  remaining case: the row referenced a local key whose row is gone. */
export function keyOrigin(
  r: Pick<UsageRow, 'key_name' | 'key_local' | 'username'>,
): 'name' | 'deleted' | 'federation' {
  if (r.key_name) return 'name';
  return r.key_local ? 'deleted' : 'federation';
}

/** Cascading Key dropdown for the admin usage/history views (#44, owner
 *  refinement): the key options are the picked user's keys, so with no user
 *  picked the dropdown is disabled — and its filter must never be sent. */
export function keyDropdownDisabled(userId: number | ''): boolean {
  return userId === '';
}

/** The key selection to keep when the user dropdown changes (#44): reset to
 *  "all keys" when no user is picked or the user changed — a key belongs to
 *  exactly one user, so a key chosen under the old user can never belong to
 *  the newly selected one. A same-user change keeps the pick. */
export function keyAfterUserChange(
  nextUserId: number | '',
  prevUserId: number | '',
  keyId: string,
): string {
  if (nextUserId === '' || nextUserId !== prevUserId) return '';
  return keyId;
}
