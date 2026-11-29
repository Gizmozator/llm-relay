import { test } from 'node:test';
import assert from 'node:assert/strict';
import { awaitsPartnerToken, linkStatus, toggleId } from './peering.ts';

test('linkStatus: live channel outranks the stored state', () => {
  assert.deepEqual(linkStatus({ state: 'connected', connected: true, enabled: true }), {
    label: 'online',
    cls: 'badge ok',
  });
  assert.equal(linkStatus({ state: 'connected', connected: false, enabled: true }).label, 'offline');
  assert.equal(linkStatus({ state: 'offline', connected: false, enabled: true }).label, 'offline');
  assert.equal(linkStatus({ state: 'pending', connected: false, enabled: true }).label, 'pending');
});

test('linkStatus: a disabled link reads disabled even with a live socket', () => {
  // The revoke lands on the next kick; until then the socket is live but
  // the grant is gone — the badge must not claim "online".
  assert.deepEqual(linkStatus({ state: 'connected', connected: true, enabled: false }), {
    label: 'disabled',
    cls: 'badge warn',
  });
});

test('toggleId adds, removes, keeps order stable', () => {
  assert.deepEqual(toggleId([], 3), [3]);
  assert.deepEqual(toggleId([1, 2], 3), [1, 2, 3]);
  assert.deepEqual(toggleId([1, 2, 3], 2), [1, 3]);
});

test('awaitsPartnerToken: only a dialer without the swapped token', () => {
  assert.equal(awaitsPartnerToken({ direction: 'dialer', peer_token_set: false }), true);
  assert.equal(awaitsPartnerToken({ direction: 'dialer', peer_token_set: true }), false);
  // A listener accepts without the partner token (it verifies proofs
  // against its own digest), so it never "awaits" one.
  assert.equal(awaitsPartnerToken({ direction: 'listener', peer_token_set: false }), false);
});
