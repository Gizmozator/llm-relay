// Node's built-in test runner over the pure fairness-panel decision (Node
// ≥ 23.6 strips the types natively): run with `node --test "web/src/**/*.test.ts"`.
// Kept out of the vite bundle and the tsc pass (no @types/node here); the
// logic it pins is exactly what AdminFederation.tsx renders (ticket #13).
import test from 'node:test';
import assert from 'node:assert/strict';
import { contextSummaryRows, fedLedgerState, localOnlyLabel } from './fedLedger.ts';

test('ledger rows win: the table renders whatever else is around', () => {
  assert.equal(fedLedgerState(3, 0, 0), 'rows');
  // A user with both fed and local usage is in the table; local-only
  // accounts become a footnote, not a different state.
  assert.equal(fedLedgerState(1, 2, 5), 'rows');
});

test('no federation rows but local usage: explain, do not blank (the #13 case)', () => {
  assert.equal(fedLedgerState(0, 1, 0), 'no-fed-activity');
  assert.equal(fedLedgerState(0, 5, 5), 'no-fed-activity');
});

test('no ledger rows, no local-only accounts, but real spend: say so (#146)', () => {
  // The state the two-list function could not express: an account whose window
  // rows are federation-stamped yet exempt from the fold lands in neither list,
  // while the Total column counts them. With two arguments this was 'no-usage'
  // — the panel rendering "no usage at all" over an account that paid.
  assert.equal(fedLedgerState(0, 0, 1), 'spend-only');
  assert.equal(fedLedgerState(0, 0, 9), 'spend-only');
});

test('no ledger rows, no local-only accounts, no spend: there is simply no data', () => {
  assert.equal(fedLedgerState(0, 0, 0), 'no-usage');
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
  assert.deepEqual(contextSummaryRows(own, local, [1], []), [
    { user_id: 2, user: 'bob', own: { p: 2 }, local: { p: 20 }, spend: null },
    { user_id: 3, user: 'carol', own: null, local: { p: 30 }, spend: null },
  ]);
  // Empty ledger (the no-fed-activity state): every account is summarized,
  // so own-hardware and server-owned usage is never silently dropped.
  assert.equal(contextSummaryRows(own, local, [], []).length, 3);
  // Every account already has a table row: nothing extra to show.
  assert.deepEqual(contextSummaryRows(own, local, [1, 2, 3], []), []);
});

test('the Total column reaches the summarized accounts too (#146)', () => {
  const own = [{ user_id: 2, user: 'bob', counts: { p: 2 } }];
  const local: { user_id: number; user: string; counts: { p: number } }[] = [];
  const spend = [
    { user_id: 1, user: 'alice', counts: { p: 99 } }, // has a ledger row: not summarized
    { user_id: 2, user: 'bob', counts: { p: 25 } },
  ];
  assert.deepEqual(contextSummaryRows(own, local, [1], spend), [
    { user_id: 2, user: 'bob', own: { p: 2 }, local: null, spend: { p: 25 } },
  ]);
  // An account with no spend figure at all keeps an honest null.
  assert.equal(contextSummaryRows(own, local, [], [])[0].spend, null);
});

test('a spend-only account still gets a row — its money is never silently dropped (#146)', () => {
  // The ledger folded nothing for it, it has no Own row and no Local row, yet
  // it spent money. Rendering only the accounts the OTHER lists know about
  // loses exactly the figure the reader came to check.
  assert.deepEqual(contextSummaryRows([], [], [], [{ user_id: 42, user: 'ghost', counts: { p: 500 } }]), [
    { user_id: 42, user: 'ghost', own: null, local: null, spend: { p: 500 } },
  ]);
  // An account with a ledger row is still not summarized, even when only the
  // spend list mentions it: the table row carries its Total.
  assert.deepEqual(contextSummaryRows([], [], [7], [{ user_id: 7, user: 'rowed', counts: { p: 1 } }]), []);
  // Spend merges into a Local-only row without losing either half.
  assert.deepEqual(
    contextSummaryRows([], [{ user_id: 8, user: 'carol', counts: { p: 8 } }], [], [
      { user_id: 8, user: 'carol', counts: { p: 80 } },
    ]),
    [{ user_id: 8, user: 'carol', own: null, local: { p: 8 }, spend: { p: 80 } }],
  );
});
