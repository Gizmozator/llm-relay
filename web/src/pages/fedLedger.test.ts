// Node's built-in test runner over the pure fairness-panel decision (Node
// ≥ 23.6 strips the types natively): run with `node --test "web/src/**/*.test.ts"`.
// Kept out of the vite bundle and the tsc pass (no @types/node here); the
// logic it pins is exactly what AdminFederation.tsx renders (ticket #13).
import test from 'node:test';
import assert from 'node:assert/strict';
import { contextSummaryRows, fedLedgerState, localOnlyLabel } from './fedLedger.ts';

test('ledger rows win: the table renders whatever else is around', () => {
  assert.equal(fedLedgerState(3, 0), 'rows');
  // A user with both fed and local usage is in the table; local-only
  // accounts become a footnote, not a different state.
  assert.equal(fedLedgerState(1, 2), 'rows');
});

test('no federation rows but local usage: explain, do not blank (the #13 case)', () => {
  assert.equal(fedLedgerState(0, 1), 'no-fed-activity');
  assert.equal(fedLedgerState(0, 5), 'no-fed-activity');
});

test('no federation rows and no local usage: there is simply no data', () => {
  assert.equal(fedLedgerState(0, 0), 'no-usage');
});

test('local-only label carries the account and its request count', () => {
  assert.equal(localOnlyLabel({ user: 'alice', counts: { requests: 12 } }), 'alice (12 req)');
});

test('Own/Local summary covers exactly the accounts the table does not show (#29/#56)', () => {
  const own = [
    { user_id: 1, user: 'alice', counts: { p: 1 } },
    { user_id: 2, user: 'bob', counts: { p: 2 } },
  ];
  const local = [
    { user_id: 2, user: 'bob', counts: { p: 20 } },
    { user_id: 3, user: 'carol', counts: { p: 30 } },
  ];
  // A ledger row exists for alice: only bob (present in BOTH lists — merged
  // into one row carrying both halves) and carol (Local only) need the
  // summary.
  assert.deepEqual(contextSummaryRows(own, local, [1]), [
    { user_id: 2, user: 'bob', own: { p: 2 }, local: { p: 20 }, spend: null },
    { user_id: 3, user: 'carol', own: null, local: { p: 30 }, spend: null },
  ]);
  // Empty ledger (the no-fed-activity state): every account is summarized,
  // so own-hardware and server-owned usage is never silently dropped.
  assert.equal(contextSummaryRows(own, local, []).length, 3);
  // Every account already has a table row: nothing extra to show.
  assert.deepEqual(contextSummaryRows(own, local, [1, 2, 3]), []);
});

test('the Total column reaches the summarized accounts too (#146)', () => {
  const own = [{ user_id: 2, user: 'bob', counts: { p: 2 } }];
  const local: { user_id: number; user: string; counts: { p: number } }[] = [];
  const spend = [
    { user_id: 1, counts: { p: 99 } }, // has a ledger row: not summarized
    { user_id: 2, counts: { p: 25 } },
  ];
  assert.deepEqual(contextSummaryRows(own, local, [1], spend), [
    { user_id: 2, user: 'bob', own: { p: 2 }, local: null, spend: { p: 25 } },
  ]);
  // An account with no spend figure at all keeps an honest null.
  assert.equal(contextSummaryRows(own, local, [], [])[0].spend, null);
});
