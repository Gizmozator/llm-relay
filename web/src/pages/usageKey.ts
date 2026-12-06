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

/** Which label the Usage/History detail User cell shows for one row (#150):
 *  a local account (plain text) or a non-user ledger identity the server has
 *  already named — this box's federation identity, one federation per hub
 *  connection, or a peering partner org (badge).
 *
 *  Keyed on the raw user_id, never on the label text: ≥ 1 is a local account,
 *  live or deleted (the server says "(deleted user)" when the row is gone),
 *  and anything else is a ledger identity that was never a deletion. Guessing
 *  from an empty/blank name is exactly what made federation traffic read as
 *  "deleted" (#150, and the mirror of #15 for the Key column). */
export function userOrigin(r: Pick<UsageRow, 'user_id'>): 'local' | 'identity' {
  return r.user_id >= 1 ? 'local' : 'identity';
}

/** Whether the Key dropdown is inert — admin scope only (the personal scope
 *  always lists the caller's own keys): no user picked yet (options are
 *  per-user), or the loaded list is stale (#41's useLoad flag: a refetch is
 *  in flight or failed, so `data` may still be the previous user's rows).
 *  Acting on that stale list would filter by a key the new user does not
 *  own — silent zero rows with no error to explain them (#44 ocr round). */
export function keyDropdownDisabled(admin: boolean, userId: number | '', stale: boolean): boolean {
  return admin && (userId === '' || stale);
}

/** The key_id to actually send (#44 ocr round): the filter is only
 *  meaningful together with the user it belongs to, so on the admin scope
 *  with no user picked it must never reach the wire whatever the state
 *  says — the invariant lives at the query boundary, not in each caller. */
export function keyFilterValue(admin: boolean, userId: number | '', keyId: string): number | undefined {
  if (keyId === '') return undefined;
  if (admin && userId === '') return undefined;
  return Number(keyId);
}

/** The key selection to keep once a fresh key list arrived (#44 ocr round):
 *  a selected key the new list does not contain (user changed under the
 *  filter, key deleted) resets to "all keys" instead of silently filtering
 *  on an option the dropdown no longer offers. `null` = nothing loaded yet:
 *  keep the selection, there is nothing to contradict it. */
export function keyFilterAfterOptions(keyId: string, keys: { id: number }[] | null): string {
  if (keyId === '' || keys === null) return keyId;
  return keys.some((k) => String(k.id) === keyId) ? keyId : '';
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
