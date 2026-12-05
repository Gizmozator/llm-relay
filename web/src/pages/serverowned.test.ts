// Source-level pins for the #47 wording: the owner selector's no-owner
// option is renamed "Server — free to downstream" (both modals), the help
// text states the family-free semantics from ONE shared paragraph, and the
// Owner column renders an unowned LOCAL backend as "Server" while a
// federated row keeps the neutral dash (its ownership lives with the
// provider). These are pure copy-contract tests (no DOM harness here — the
// same seam as Backends.test.ts): the semantics they pin are what makes the
// ownership model legible, and a silent revert to "No owner (usage
// uncredited)" is exactly the misconfiguration-reads-as-broken problem the
// ticket filed.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const modals = readFileSync(new URL('../components/BackendModals.tsx', import.meta.url), 'utf8');
const backends = readFileSync(new URL('./Backends.tsx', import.meta.url), 'utf8');
const modelCells = readFileSync(new URL('../components/ModelCells.tsx', import.meta.url), 'utf8');
const fairness = readFileSync(new URL('../components/FairnessPanel.tsx', import.meta.url), 'utf8');

test('owner selector offers "Server — free to downstream" in the owner modal', () => {
  // RemoteRenameModal lost its dead owner block (#141) — the admin drawer is
  // the remote owner surface now, so only BackendFormModal carries it here.
  const options = modals.match(/<option value="">Server — free to downstream<\/option>/g) ?? [];
  assert.equal(options.length, 1, 'BackendFormModal carries the option');
});

test('the old "No owner (usage uncredited)" label is gone', () => {
  assert.doesNotMatch(modals, /No owner \(usage uncredited\)/);
});

test('selector help text states the server-owned semantics (#47)', () => {
  // Every backend has an owner (a user or the server); server-owned is free
  // inside the family, and only boundary crossings are metered — the text
  // must NOT claim peered spokes are metered on a hub (they are the family).
  assert.match(modals, /Every backend has an owner/);
  assert.match(modals, /free inside this relay’s own federation\s+family/,
    '(\s+: the JSX wraps mid-phrase)');
  assert.match(modals, /Only traffic that crosses the\s+family boundary is metered and earns credit/);
  assert.doesNotMatch(modals, /from upstream or from peered orgs is metered normally/,
    'the pre-review wording contradicted itself on a hub (spokes ARE the peered orgs)');
});

test('the owner help paragraph exists ONCE (shared component, no drift)', () => {
  // The paragraph lives in one <OwnerHelp> component; two hand-copied <p>
  // blocks would drift (the usersFeedError precedent). RemoteRenameModal's
  // dead owner block — the second renderer — was deleted (#141).
  assert.equal((modals.match(/Every backend has an owner/g) ?? []).length, 1,
    'the help text must be defined exactly once (OwnerHelp)');
  assert.equal((modals.match(/<OwnerHelp subject=/g) ?? []).length, 1,
    'only the owner modal (BackendFormModal) renders the shared OwnerHelp');
});

test('Owner column renders an unowned LOCAL backend as "Server"', () => {
  // The claim is local-only: a fed row (hub://c<conn> on a spoke) has no
  // local owner but is NOT this box's capacity — it keeps the neutral dash.
  // The label lives in ModelCells since #144 (the admin catalog's Backend
  // cell renders the SAME claim) — the pin follows the one implementation.
  assert.match(modelCells, /return fed \? '—' : 'Server'/,
    'the Server label must be keyed on LOCAL backends only (fed rows keep the dash)');
  assert.match(backends, /title=\{ownerCellTitle\(b, fed\)\}/,
    'the Owner cell tooltip rides the same fed-aware helper');
  assert.doesNotMatch(backends, /owner_user_id != null\s*\?\s*userNames[\s\S]{0,120}:\s*'Server'/,
    'the cell must not fall back to "Server" without the fed guard');
});

test('fairness panel uses the server-owned framing (#47)', () => {
  // The rename must be complete: no "no fairness owner" phrasing left.
  assert.doesNotMatch(fairness, /no fairness owner/,
    'pre-#47 framing contradicts "every backend has an owner: a user, or the server itself"');
  assert.match(fairness, /server-owned backends/i);
});
