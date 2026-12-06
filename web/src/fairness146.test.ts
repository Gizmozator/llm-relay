// Source-level pins for the fairness panel's Total column (#146).
//
// The complaint was that one user showed two different amounts of money on
// two pages and nothing on the fairness panel said which was which: Net is a
// fairness score (served − consumed over cross-account traffic), the Usage
// page's figure is the money. The fix is that the panel states the money
// itself, so these pins hold the column in place:
//
//  1. The ledger table has exactly one Total header, and it sits BEFORE Net
//     (the money first, then the score beside it — the order is the point).
//  2. The Net header says out loud that it is not a balance.
//  3. The drawer carries a labeled "Total spent" section with its own
//     explanation, like every other figure in there (#60 rule).
//  4. Every payload variant feeds it (admin hub + spoke, personal hub +
//     spoke) — a column fed by three of four endpoints is a column that lies.
//  5. The Own/Local summary (accounts with no ledger row) carries it too.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const fp = readFileSync(new URL('./components/FairnessPanel.tsx', import.meta.url), 'utf8');
const admin = readFileSync(new URL('./pages/AdminFederation.tsx', import.meta.url), 'utf8');
const personal = readFileSync(new URL('./pages/Fairness.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');
const ledger = readFileSync(new URL('./pages/fedLedger.ts', import.meta.url), 'utf8');

test('the ledger table has one Total header, ahead of Net (#146)', () => {
  assert.equal((fp.match(/className="num" title=\{totalTitle\}>\s*Total\s*<\/th>/g) ?? []).length, 1,
    'exactly one Total header');
  const total = fp.indexOf('title={totalTitle}');
  const net = fp.indexOf('title="Fairness score, not a balance');
  assert.ok(total > 0 && net > total, 'Total must sit before Net so the score reads beside the money');
});

test('Net is labelled a score, not a balance (#146)', () => {
  assert.match(fp, /title="Fairness score, not a balance[^"]*"/,
    'the Net header tooltip must name what Net leaves out');
  assert.match(fp, /const totalTitle = '[\s\S]{0,200}Usage page/,
    'the Total header tooltip names the Usage page as its source');
});

test('the drawer explains Total under its own label (#60 rule)', () => {
  assert.match(fp, /<BreakdownSection\s+title="Total spent"/);
  assert.match(fp, /help=\{<TotalColumnFootnote \/>\}/);
  assert.match(fp, /<b>Total<\/b> is everything this account spent in the window/);
});

test('every fairness endpoint feeds the column (#146)', () => {
  // Four payload unions, four `spend` fields.
  assert.equal((api.match(/spend: FedSpendEntry\[\]/g) ?? []).length, 4,
    'admin hub + spoke and personal hub + spoke all carry spend');
  assert.match(api, /export interface FedSpendEntry \{/);
  // Three render sites (admin hub, admin spoke, personal).
  assert.equal((admin.match(/spend=\{stats\.data\.spend\}/g) ?? []).length, 2);
  assert.match(personal, /spend=\{d\.spend\}/);
});

test('the unattributable-accounts summary carries the total too (#146)', () => {
  assert.match(fp, /<th className="num"[^>]*>\s*Total\s*<\/th>/);
  assert.match(fp, /\{r\.spend \? fmtMoney\(r\.spend\.cost_micro, currency\) : '—'\}/);
  assert.match(ledger, /for \(const e of spend\) \{/,
    'contextSummaryRows folds the spend figure into the rows it builds');
  // ...and folds it in for accounts NO other list carries: dropping those was
  // how a spend-only account's money went missing from the panel entirely.
  assert.match(ledger, /else byId\.set\(e\.user_id, \{ user_id: e\.user_id, user: e\.user, own: null, local: null, spend: e\.counts \}\)/,
    'a spend-only entry must create its own summary row');
});

test('the ledger table and the drawer both read the row\'s own Total figure (#146)', () => {
  // Source-level pins (the repo has no DOM test runner): the mutations these
  // kill are the ones that survived the first pass — a Total cell replaced by
  // a constant '—', and a drawer handed `spend={null}`.
  assert.match(fp, /const s = spendBy\.get\(u\.user_id\);/,
    'the row cell must read the account\'s own spend entry');
  assert.match(fp, /\{fmtMoney\(s\.cost_micro, currency\)\}/,
    'the Total cell renders that figure — never a constant');
  assert.match(fp, /<span className="dim"> · \{fmtInt\(s\.requests\)} req<\/span>/,
    'the Total cell carries its request count beside the money');
  assert.match(fp, /spend=\{spendBy\.get\(openUser\.user_id\) \?\? null\}/,
    'the drawer gets the same figure the row shows');
  // And the drawer really renders it under its own label.
  assert.match(fp, /values=\{spend \? valuesOf\(spend\) : null\}/);
});

test('an uncomputable Total column says so instead of reading "spent nothing" (#146)', () => {
  // All four payloads carry the flag, all three render sites pass it, and the
  // panel names the reason when it is set — in BOTH states it can render.
  assert.equal((api.match(/spend_truncated: boolean/g) ?? []).length, 4,
    'admin hub + spoke and personal hub + spoke all carry spend_truncated');
  assert.equal((admin.match(/spendTruncated=\{stats\.data\.spend_truncated\}/g) ?? []).length, 2);
  assert.match(personal, /spendTruncated=\{d\.spend_truncated\}/);
  assert.equal((fp.match(/\{spendTruncated && <TotalUnavailableNote \/>/g) ?? []).length, 2,
    'the note renders in the ledger state and in the no-fed-activity state');
  assert.match(fp, /<b>Total<\/b> is unavailable for this window/);
});
