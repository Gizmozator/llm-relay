// Unit tests for the Settings PUT builder (ticket #35 review, findings #4
// and #5): unchanged fields must not ride the request (stale-false overwrite
// race against a second admin), and user_backends_allow_private must never
// be armable while the user_backends master toggle is off.
import test from 'node:test';
import assert from 'node:assert/strict';
import { buildSettingsPut } from './settingsPut.ts';
import type { Settings } from './api';

function loaded(over: Partial<Settings> = {}): Settings {
  return {
    currency: 'EUR',
    retention_days: 0,
    version_warn: true,
    user_backends: false,
    user_backends_allow_private: false,
    ...over,
  };
}

test('no edits: only the required currency rides', () => {
  const body = buildSettingsPut(loaded(), { currency: 'EUR' });
  assert.deepEqual(body, { currency: 'EUR' });
});

test('unchanged optional fields are omitted (second-admin overwrite race)', () => {
  // The admin only moves version_warn; retention and the user_backends pair
  // may have changed under them on another tab — none of those may ride.
  const body = buildSettingsPut(loaded({ retention_days: 90, user_backends: true }), {
    currency: 'EUR',
    retentionDays: 90, // select re-set to the same value → not a change
    versionWarn: false,
    userBackends: true,
    userBackendsAllowPrivate: false,
  });
  assert.deepEqual(body, { currency: 'EUR', version_warn: false });
  assert.equal('retention_days' in body, false);
  assert.equal('user_backends' in body, false);
  assert.equal('user_backends_allow_private' in body, false);
});

test('changed fields ride with their new values', () => {
  const body = buildSettingsPut(loaded(), {
    currency: 'USD',
    retentionDays: 365,
    versionWarn: false,
  });
  assert.deepEqual(body, {
    currency: 'USD',
    retention_days: 365,
    version_warn: false,
  });
});

test('allow-private cannot be armed while the master is off (the pre-disable race)', () => {
  // A client that somehow submits allow_private=true with the master off
  // gets it dropped — the SSRF guard cannot be pre-disabled from a page
  // whose master toggle is off.
  const body = buildSettingsPut(loaded(), {
    currency: 'EUR',
    userBackends: false,
    userBackendsAllowPrivate: true,
  });
  assert.equal('user_backends_allow_private' in body, false);
});

test('stale master-off snapshot does not pin allow_private (scan2 #58)', () => {
  // A loaded the page while user_backends was off; B turned it on and armed
  // allow_private. A now saves an unrelated field: the body must not pin
  // allow_private false off A's stale snapshot — that silently reverted B's
  // relaxation under a plain "Settings saved." toast.
  const body = buildSettingsPut(loaded(), { currency: 'EUR', retentionDays: 90 });
  assert.deepEqual(body, { currency: 'EUR', retention_days: 90 });
});

test('legacy armed flag with untouched master: left alone, not pinned', () => {
  // The flip side of #58: the builder no longer re-pins on every save. An
  // armed flag while the master is off is inert (the SSRF check only runs
  // for user backends, which the master gates), and clearing it from a
  // possibly-stale page is exactly the overwrite the fix removes. Turning
  // the master off in a save still disarms it — see the next test.
  const body = buildSettingsPut(loaded({ user_backends_allow_private: true }), { currency: 'EUR' });
  assert.equal('user_backends_allow_private' in body, false);
});

test('turning the master off also forces allow_private off in the same save', () => {
  const body = buildSettingsPut(
    loaded({ user_backends: true, user_backends_allow_private: true }),
    { currency: 'EUR', userBackends: false },
  );
  assert.equal(body.user_backends, false);
  assert.equal(body.user_backends_allow_private, false);
});

test('master on: allow_private rides only when actually changed', () => {
  const on = loaded({ user_backends: true });
  const changed = buildSettingsPut(on, { currency: 'EUR', userBackends: true, userBackendsAllowPrivate: true });
  assert.deepEqual(changed, { currency: 'EUR', user_backends_allow_private: true });
  const untouched = buildSettingsPut({ ...on, user_backends_allow_private: true }, { currency: 'EUR' });
  assert.equal('user_backends_allow_private' in untouched, false);
});

test('master turned on in the same save: allow_private may ride', () => {
  const body = buildSettingsPut(loaded(), {
    currency: 'EUR',
    userBackends: true,
    userBackendsAllowPrivate: true,
  });
  assert.equal(body.user_backends, true);
  assert.equal(body.user_backends_allow_private, true);
});

test('residual race (documented): a stale master-on page can still arm', () => {
  // The client cannot know the server's CURRENT master from a stale page:
  // an untouched master-on snapshot lets the arming ride, so a page that
  // missed B turning the master off can still pre-arm the relaxation.
  // Closing this fully needs a server-side cross-field check (see the
  // settingsPut.ts header); the builder is best-effort and this test pins
  // the documented client-side limit, not an endorsement.
  const body = buildSettingsPut(loaded({ user_backends: true }), {
    currency: 'EUR',
    userBackendsAllowPrivate: true,
  });
  assert.equal(body.user_backends_allow_private, true);
  assert.equal('user_backends' in body, false);
});
