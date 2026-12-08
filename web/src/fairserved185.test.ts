// Source-level pins for the spoke "Served to hub users" cap (#185).
//
// `FedServedBySource` groups by `fed_user` — a HUB-SUPPLIED string — so it was
// the last read grouping on a client-influenced dimension with no bucket cap.
// The store half is pinned in internal/store (the cap is 10 000 identities, a
// fixture no end-to-end test will build); these pins hold the half that can
// drift in the bundle: the payload field and the note that tells the operator
// the list is partial. A capped list with no note is the silent under-report
// the ticket is about — it reads as "everyone we served".
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const admin = readFileSync(new URL('./pages/AdminFederation.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

test('the spoke payload type carries the served-list cap flag (#185)', () => {
  // Exactly one union: the list is box-level, so only the spoke ADMIN payload
  // has it (the personal fairness payload carries no served_by_source at all).
  assert.equal((api.match(/served_by_source_truncated: boolean/g) ?? []).length, 1,
    'exactly one payload declares the flag');
  assert.match(api, /served_by_source: FedSourceEntry\[\]; served_by_source_truncated: boolean/,
    'the flag sits beside the list it qualifies');
});

test('the panel renders the truncated state, from the payload (#185)', () => {
  assert.match(admin, /\{stats\.data\.served_by_source_truncated && <ServedSourceTruncatedNote \/>\}/,
    'the note renders from the server verdict, never a constant');
  assert.ok(!/served_by_source_truncated && false/.test(admin), 'no hardcoded verdict');
  assert.match(admin, /function ServedSourceTruncatedNote\(\) \{/);
});

test('the note sits in the panel it qualifies and says what is and is not affected (#185)', () => {
  const panel = admin.slice(admin.indexOf('<h3>Served to hub users'), admin.indexOf('</section>', admin.indexOf('<h3>Served to hub users')));
  assert.ok(panel.length > 0, 'the spoke panel is found');
  assert.match(panel, /<CountsTable/, 'the table is there');
  assert.match(panel, /\{stats\.data\.served_by_source_truncated && <ServedSourceTruncatedNote \/>\}/,
    'the note is inside the same section as the table, after it');
  const flat = admin.replace(/\s+/g, ' ');
  assert.match(flat, /<b>This list is incomplete:<\/b> more hub users were served in this window than the panel lists in one pass/);
  // Honest about what the cap does NOT touch: the rows shown are complete, and
  // the fairness ledger is a different read.
  assert.match(flat, /Every row shown is exact — the cap drops whole identities, never part of one/);
  assert.match(flat, /The fairness ledger above is unaffected\./);
});
