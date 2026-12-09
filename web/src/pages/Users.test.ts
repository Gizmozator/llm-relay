// Source-level pins for the Users page red-limit override (#58): the cell
// must stay a THREE-state control — inherit / explicit limit / exempt (∞) —
// and exempt must render as the word, never as the raw -1 sentinel the
// server stores. There is no DOM harness here (node --test only, see
// Backends.test.ts for the pattern), so these pins read the component
// source and fail the suite when an affordance silently disappears.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const page = readFileSync(new URL('./Users.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('../api.ts', import.meta.url), 'utf8');

/** Slice the source between two literal markers (fails loudly if moved). */
function between(src: string, start: string, end: string): string {
  const a = src.indexOf(start);
  assert.notEqual(a, -1, `start marker missing: ${start}`);
  const b = src.indexOf(end, a);
  assert.notEqual(b, -1, `end marker missing: ${end}`);
  return src.slice(a, b);
}

test('red-limit cell is a three-state select: inherit / limit / exempt (∞)', () => {
  const cell = between(page, 'function RedLimitCell(', '\nfunction ResetPasswordModal(');
  assert.match(cell, /<select\b/, 'the cell must be a select, not a free-text editor');
  assert.match(cell, /<option value="inherit">inherit<\/option>/);
  assert.match(cell, /<option value="limit">limit<\/option>/);
  assert.match(cell, /<option value="exempt">exempt \(∞\)<\/option>/,
    'exempt must be labeled with the ∞ marker (the ticket wording)');
});

test('exempt renders from the stored sentinel, not as a raw -1', () => {
  // Mode derivation: null = inherit, negative sentinel = exempt, ≥ 0 = limit.
  assert.match(
    page,
    /fed_red_limit === null \? 'inherit' : user\.fed_red_limit < 0 \? 'exempt' : 'limit'/,
    'the mode must derive exempt from the negative sentinel (never show "-1")',
  );
  // Admins are exempt server-side: the cell says the word, no dead editor.
  assert.match(page, /<span className="dim">exempt<\/span>/);
});

test('the three states patch through the documented wire shapes', () => {
  const cell = between(page, 'function RedLimitCell(', '\nfunction ResetPasswordModal(');
  // exempt → the explicit flag; inherit → flag false (clears); limit → a number.
  assert.match(cell, /fed_red_exempt: true/, 'exempt must PATCH fed_red_exempt:true');
  assert.match(cell, /fed_red_exempt: false/, 'inherit must PATCH fed_red_exempt:false');
  assert.match(cell, /fed_red_limit: 0/, 'switching to limit must commit a real limit (0 = strictest)');
  // The number editor only exists in limit mode (it is the explicit state).
  assert.match(cell, /val === 'limit' &&/, 'the limit editor shows only in limit mode');
});

test('every red-limit write extends the settle chain (#140/#245)', () => {
  const cell = between(page, 'function RedLimitCell(', '\nfunction ResetPasswordModal(');
  // Both writers to the shared column — the mode select AND the number editor
  // — must enqueue through the chaining helper. Pre-#245 the editor chained
  // onto modeSettled.current WITHOUT re-assigning it, so consecutive commits
  // ran concurrently and could land out of order (a mislanded write misstates
  // the borrowing cap). The bare chain-and-forget shape must be gone.
  const hops = cell.match(/chainPatch\(modeSettled/g) ?? [];
  assert.equal(hops.length, 2, 'the select AND the number editor must both route through chainPatch');
  assert.ok(
    !/modeSettled\.current\.then\(/.test(cell),
    'the never-extended chain shape must not come back (#245)',
  );
});

test('api.ts patch type carries the exempt flag', () => {
  assert.match(api, /fed_red_exempt\?: boolean/,
    'patchUser must accept fed_red_exempt (the #58 wire shape)');
});

test('the column header names all three states', () => {
  assert.match(page, /inherit \/ limit \/ exempt/,
    'the Red limit column sub-header must advertise the three states');
});
