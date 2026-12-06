// Pins the group-PATCH toast contract (see groupPatch.ts): the toast must be
// honest about whichever part of the GroupPatch was actually sent. An
// expose_members-only PATCH used to fall through to the enabled branch and
// always read "disabled" (scan finding B89).
import test from 'node:test';
import assert from 'node:assert/strict';
import { groupPatchToast } from './groupPatch.ts';

test('expose_members flips get their own honest message', () => {
  assert.equal(
    groupPatchToast('Pool', { expose_members: true }),
    'Group “Pool” members exposed (public).',
  );
  assert.equal(
    groupPatchToast('Pool', { expose_members: false }),
    'Group “Pool” members hidden (internal).',
  );
});

test('enabled-only patches keep the enable/disable wording', () => {
  assert.equal(groupPatchToast('Pool', { enabled: true }), 'Group “Pool” enabled.');
  assert.equal(groupPatchToast('Pool', { enabled: false }), 'Group “Pool” disabled.');
});

test('name and members patches keep their existing wording', () => {
  assert.equal(groupPatchToast('Pool', { name: 'Fast' }), 'Group renamed to “Fast”.');
  assert.equal(
    groupPatchToast('Pool', { members: [{ model_id: 1, weight: 1 }] }),
    'Group “Pool” members updated.',
  );
});

test('precedence follows the field actually carried (name > members > price > expose > enabled)', () => {
  // A combined PATCH names the leading field; an expose_members flag next
  // to enabled must not be reported as an enable/disable (the old bug).
  assert.equal(groupPatchToast('Pool', { expose_members: true, enabled: true }), 'Group “Pool” members exposed (public).');
  assert.equal(groupPatchToast('Pool', { name: 'Fast', enabled: false }), 'Group renamed to “Fast”.');
  // #145: a members replacement carrying a price source leads with members.
  assert.equal(
    groupPatchToast('Pool', { members: [{ model_id: 1, weight: 1 }], price_model_id: 1 }),
    'Group “Pool” members updated.',
  );
});

test('price_model_id patches get their own honest message (#145)', () => {
  assert.equal(
    groupPatchToast('Pool', { price_model_id: 3 }),
    'Group “Pool” hub price set by member #3.',
  );
  assert.equal(groupPatchToast('Pool', { price_model_id: null }), 'Group “Pool” hub price cleared.');
});

test('a patch carrying no known field never claims a specific change', () => {
  // The enabled fallthrough must not fire for {} or a future-only field.
  assert.equal(groupPatchToast('Pool', {}), 'Group “Pool” updated.');
});
