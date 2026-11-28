// Source-level pins for the #47 wording: the owner selector's no-owner
// option is renamed "Server — free to downstream" (both modals), the help
// text states the family-free semantics, and the Owner column renders the
// unowned backend as "Server" instead of a blank dash. These are pure
// copy-contract tests (no DOM harness here — the same seam as
// Backends.test.ts): the semantics they pin are what makes the ownership
// model legible, and a silent revert to "No owner (usage uncredited)" is
// exactly the misconfiguration-reads-as-broken problem the ticket filed.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const modals = readFileSync(new URL('../components/BackendModals.tsx', import.meta.url), 'utf8');
const backends = readFileSync(new URL('./Backends.tsx', import.meta.url), 'utf8');

test('owner selector offers "Server — free to downstream" in both modals', () => {
  const options = modals.match(/<option value="">Server — free to downstream<\/option>/g) ?? [];
  assert.equal(options.length, 2, 'BackendFormModal and RemoteRenameModal both carry the option');
});

test('the old "No owner (usage uncredited)" label is gone', () => {
  assert.doesNotMatch(modals, /No owner \(usage uncredited\)/);
});

test('selector help text states the server-owned semantics (#47)', () => {
  // Every backend has an owner (a user or the server); server-owned is free
  // within the family and metered at the boundary.
  assert.match(modals, /Every backend has an owner/);
  assert.match(modals, /free for this relay’s own users and, on a hub, for every spoke/);
  assert.match(modals, /metered normally and earns fairness credit/);
});

test('Owner column renders an unowned backend as "Server"', () => {
  assert.match(backends, /:\s*'Server'/, 'null owner_user_id renders the Server label');
  assert.doesNotMatch(backends, /owner_user_id != null[\s\S]{0,120}:\s*'—'/,
    'the Owner cell must not fall back to the em-dash blank');
});
