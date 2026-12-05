// Behaviour pins for the poll/PATCH race fix (#144 review). The reconcile is
// pure (pendingPatches.ts), so — same pattern as useLoad.test.ts — it is
// exercised directly, no DOM: a fresh list that raced a confirmed PATCH must
// not revert the edit, must not mask the row's health stamp or untouched
// fields, must retire once the server reflects the edit, and must EXPIRE past
// its TTL so a later server-side change always wins.
import test from 'node:test';
import assert from 'node:assert/strict';
import { mergePendingPatches, releasePendingKeys } from './pendingPatches.ts';
import type { PendingEdit } from './pendingPatches.ts';
import type { CatalogModel } from './api.ts';

// Fixed clock for the age-cap tests: the reconcile takes `now` and `ttlMs` as
// parameters, so expiry is deterministic — no Date.now() in the assertions.
const NOW = 5_000_000;
const TTL = 30_000;

// A CatalogModel carries many fields the reconcile never reads; the cast keeps
// the fixtures to the ones under test (test files are tsc-excluded anyway).
const model = (over: Partial<CatalogModel> = {}): CatalogModel =>
  ({ id: 1, name: 'm', enabled: true, price_in: 0, online: true, ...over }) as CatalogModel;

const pendingOf = (entries: [number, CatalogModel, (keyof CatalogModel)[]][], heldAt = NOW) =>
  new Map<number, PendingEdit>(
    entries.map(([id, row, keys]) => [id, { row, keys, heldAt }] as [number, PendingEdit]),
  );

test('a stale list re-applies ONLY the patched field', () => {
  // fresh = the server snapshot from before the edit (enabled still false);
  // row = the PATCH answer (enabled true). price_in differs to prove an
  // untouched field flows from the fresh list, online differs to prove the
  // health stamp is never taken from the PATCH answer.
  const fresh = model({ enabled: false, price_in: 5, online: true });
  const row = model({ enabled: true, price_in: 9, online: false });
  const { rows, retired } = mergePendingPatches([fresh], pendingOf([[1, row, ['enabled']]]), NOW, TTL);
  assert.equal(rows[0].enabled, true, 'the edit must survive the stale list');
  assert.equal(rows[0].price_in, 5, 'an untouched field flows from the fresh list');
  assert.equal(rows[0].online, true, 'the health stamp is never masked by the PATCH answer');
  assert.deepEqual(retired, [], 'not reflected yet — the entry stays');
});

test('a fresh list that reflects the edit retires it', () => {
  const row = model({ enabled: true });
  const fresh = model({ enabled: true });
  const { rows, retired } = mergePendingPatches([fresh], pendingOf([[1, row, ['enabled']]]), NOW, TTL);
  assert.equal(rows[0].enabled, true);
  assert.deepEqual(retired, [1], 'the server caught up — retire so later changes flow');
});

test('an entry past its TTL expires — the server wins, nothing pins forever', () => {
  // The race the cap exists for: after our PATCH the server changed the field
  // again (normalization, another admin), so the fresh list never matches.
  // Within the TTL the client value holds; past it the fresh list is
  // guaranteed post-PATCH and its value must flow through.
  const row = model({ enabled: true });
  const fresh = model({ enabled: false });
  const held = pendingOf([[1, row, ['enabled']]], NOW - TTL - 1);
  const { rows, retired } = mergePendingPatches([fresh], held, NOW, TTL);
  assert.equal(rows[0].enabled, false, 'past the TTL the fresh server value is authoritative');
  assert.deepEqual(retired, [1], 'the expired entry retires');
});

test('an entry just inside its TTL still holds the edit', () => {
  // The cap boundary: one ms short of expiry the race window is still open.
  const row = model({ enabled: true });
  const fresh = model({ enabled: false });
  const held = pendingOf([[1, row, ['enabled']]], NOW - TTL + 1);
  const { rows, retired } = mergePendingPatches([fresh], held, NOW, TTL);
  assert.equal(rows[0].enabled, true, 'inside the TTL the edit still wins');
  assert.deepEqual(retired, [], 'inside the TTL the entry stays');
});

test('array fields compare by content, not reference', () => {
  const row = model({ fed_user_ids: [7, 8] });
  const fresh = model({ fed_user_ids: [7, 8] }); // same content, new array instance
  const { retired } = mergePendingPatches([fresh], pendingOf([[1, row, ['fed_user_ids']]]), NOW, TTL);
  assert.deepEqual(retired, [1], 'a rebuilt array must still count as reflected');
});

test('a model deleted mid-edit drops its pending entry', () => {
  const pend = pendingOf([
    [1, model({ id: 1 }), ['enabled']],
    [2, model({ id: 2, enabled: true }), ['enabled']],
  ]);
  const fresh = model({ id: 2, enabled: false }); // model 1 is gone; 2 is stale
  const { rows, retired } = mergePendingPatches([fresh], pend, NOW, TTL);
  assert.equal(rows.length, 1);
  assert.equal(rows[0].enabled, true, 'the surviving row keeps its edit');
  assert.deepEqual(retired, [1], 'the deleted model id retires');
});

test('rows with no pending edit pass through by identity', () => {
  const fresh = model({ id: 3 });
  const pend = pendingOf([[1, model({ id: 1 }), ['enabled']]]);
  const { rows, retired } = mergePendingPatches([fresh], pend, NOW, TTL);
  assert.equal(rows[0], fresh, 'an untouched row keeps its identity');
  assert.deepEqual(retired, [1], 'the absent model id retires');
});

// releasePendingKeys (#144 review, ocr round 2 #9): a server-side action that
// rewrites a held field must release exactly that field so the fresh list's
// value flows through, leaving the entry's other held keys intact.
test('releasePendingKeys drops only the released keys, keeps the rest', () => {
  const held = pendingOf([
    [1, model({ enabled: true, input_modalities: ['text'] }), ['enabled', 'input_modalities']],
  ]);
  const next = releasePendingKeys(held, 1, ['input_modalities']);
  const e = next.get(1);
  assert.ok(e, 'the entry survives with its remaining keys');
  assert.deepEqual(e.keys, ['enabled'], 'the released key is gone, the held one stays');
});

test('releasePendingKeys removes the entry when its last key is released', () => {
  const held = pendingOf([[1, model({ enabled: true }), ['enabled']]]);
  const next = releasePendingKeys(held, 1, ['enabled']);
  assert.equal(next.has(1), false, 'last key released — the entry is removed');
});

test('releasePendingKeys is a no-op with no entry or no overlap', () => {
  const held = pendingOf([[1, model({ enabled: true }), ['enabled']]]);
  assert.equal(releasePendingKeys(held, 99, ['enabled']), held, 'unknown id — the same map');
  assert.equal(releasePendingKeys(held, 1, ['name']), held, 'no overlap — the same map');
});

test('releasePendingKeys never touches other ids', () => {
  const held = pendingOf([
    [1, model({ id: 1, enabled: true }), ['enabled']],
    [2, model({ id: 2, enabled: true }), ['enabled']],
  ]);
  const next = releasePendingKeys(held, 1, ['enabled']);
  assert.equal(next.has(1), false, 'the released entry is gone');
  assert.equal(next.has(2), true, 'the other entry is untouched');
});