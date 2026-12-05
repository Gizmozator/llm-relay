// Pure helpers for the Peering page (ticket #46), kept out of the
// component so they are testable without a DOM.
import type { PeerLink } from './api';

/** The status badge for one link. `connected` (a channel is up right now)
 *  outranks the persisted state; a disabled link reads "disabled" whatever
 *  the channel says — the truth an operator acts on is the grant, not the
 *  socket. */
export function linkStatus(l: Pick<PeerLink, 'state' | 'connected' | 'enabled'>): {
  label: string;
  cls: string;
} {
  if (!l.enabled) return { label: 'disabled', cls: 'badge warn' };
  if (l.connected) return { label: 'online', cls: 'badge ok' };
  if (l.state === 'connected') return { label: 'offline', cls: 'badge err' };
  if (l.state === 'offline') return { label: 'offline', cls: 'badge err' };
  return { label: 'pending', cls: 'badge' };
}

/** Toggle one id in a share selection (editor checkbox handler). */
export function toggleId(ids: number[], id: number): number[] {
  return ids.includes(id) ? ids.filter((x) => x !== id) : [...ids, id];
}

/** Whether the UI should nag about the out-of-band handover: a dialer link
 *  cannot dial until the PARTNER's token has been swapped in (the create
 *  response's mint-once token is ours, not theirs, so it never satisfies
 *  this). A listener accepts without it, so it never awaits one. */
export function awaitsPartnerToken(l: Pick<PeerLink, 'direction' | 'peer_token_set'>): boolean {
  return l.direction === 'dialer' && !l.peer_token_set;
}
