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
  assert.match(fp, /const totalTitle = `[^`]*\$\{usageFigure\}/,
    'the Total header tooltip names the Usage page as its source, through the shared wording');
});

test('the drawer explains Total under its own label (#60 rule)', () => {
  assert.match(fp, /<BreakdownSection\s+title="Total spent"/);
  assert.match(fp, /help=\{totalHelp\}/, 'the drawer picks its explanation from the state it is in');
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
  assert.match(fp, /\{t \? fmtMoney\(t\.cost_micro, currency\) : '—'\}/,
    'the summary Total cell renders the state’s figure (a real 0 included)');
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
  assert.match(fp, /const sRaw = spendBy\.get\(u\.user_id\) \?\? null;/,
    'the row cell must read the account\'s own spend entry');
  assert.match(fp, /const s = totalCounts\(sRaw, totalState\(sRaw, spendTruncated, u\.user_id\)\);/,
    'and resolve it through the four honest Total states');
  assert.match(fp, /\{fmtMoney\(s\.cost_micro, currency\)\}/,
    'the Total cell renders that figure — never a constant');
  assert.match(fp, /<span className="dim"> · \{fmtInt\(s\.requests\)} req<\/span>/,
    'the Total cell carries its request count beside the money');
  assert.match(fp, /spend=\{spendBy\.get\(openUser\.user_id\) \?\? null\}/,
    'the drawer gets the same figure the row shows');
  // And the drawer really renders it under its own label.
  assert.match(fp, /values=\{tCounts \? valuesOf\(tCounts\) : null\}/);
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

// ---------------------------------------------------------------------------
// OCR round 4: the Total column's own edge cases. Every pin here is a finding
// that survived the first two passes — a state function that could not see the
// third list, an em-dash that meant three different things, and copy that
// described the served side backwards.
// ---------------------------------------------------------------------------

test('the panel state knows the spend list, not just two (#146 OCR M1)', () => {
  // fedLedgerState takes three counts and the panel hands it the third.
  assert.match(ledger, /export function fedLedgerState\(ledgerRows: number, localOnly: number, spendRows: number\)/);
  assert.match(ledger, /if \(spendRows > 0\) return 'spend-only';/);
  assert.match(fp, /fedLedgerState\(users\.length, localOnly\.length, spend\.length\)/);
  // And the new state renders: an empty ledger over real spend must not claim
  // "no usage at all" — it says nothing is attributable and shows the totals.
  assert.match(fp, /\{state === 'spend-only' && \(/);
  assert.match(fp, /<SpendOnlyNote \/>/);
  assert.match(fp, /These accounts spent in this window, but none of that spend is cross-account traffic/);
});

test('an em-dash Total is never "spent nothing" (#146 OCR M2)', () => {
  // Four states, and only the two that are not numbers may render an em-dash.
  assert.match(fp, /type TotalState = 'figure' \| 'zero' \| 'not-account' \| 'unknown';/);
  assert.match(fp, /if \(truncated\) return 'unknown';/);
  assert.match(fp, /return userId === 0 \? 'not-account' : 'zero';/);
  assert.match(fp, /const NO_SPEND: FedCounts = \{/, 'a zero spend is a figure, not a gap');
  // The drawer gets the truncation flag, so its em-dash can say why: the panel
  // note sits OUTSIDE the modal and cannot explain anything in there.
  assert.match(fp, /spendTruncated=\{spendTruncated\}/);
  assert.match(fp, /const tState = totalState\(spend, spendTruncated, user\.user_id\);/);
  // One truncation sentence, shared by the note and the drawer.
  assert.equal((fp.match(/<b>Total<\/b> is unavailable for this window/g) ?? []).length, 1,
    'the truncation sentence exists once');
  assert.match(fp, /tState === 'unknown' \?\s*\(\s*<TotalTruncatedText \/>/);
  // Valid nesting: BreakdownSection renders `help` inside a <p>, so the drawer
  // must be handed fragments — never the <p>-shaped panel note.
  assert.match(fp, /function TotalTruncatedText\(\) \{\s*return \(\s*</);
  assert.ok(!/help=\{totalHelp\}[\s\S]{0,80}<p className="dim footnote">/.test(fp),
    'the drawer help must not nest a <p> inside the drawer-help <p>');
  // And the "spent nothing" account gets its own honest line.
  assert.match(fp, /<b>Total<\/b> is 0: nothing in this window carries this account’s id/);
});

test('the copy stops claiming served rows move Total (#146 OCR M3)', () => {
  // Both strings used to say a served row is in Total and not in Net. It is in
  // neither for that account: Total buckets by the SPENDER's user_id, and
  // `served` is one half of Net by definition.
  assert.ok(!fp.includes('move Total and not Net'), 'the old footnote claim is gone');
  assert.ok(!fp.includes('served-side rows are in Total, not here'), 'the old Net tooltip claim is gone');
  assert.match(fp, /What your hardware <b>served<\/b> to others is their\s*\n?\s*spend, not yours: it moves Served and Net, never your Total/);
  assert.match(fp, /served-side rows ARE here — they are what others spent on this account’s hardware/);
});

test('the Usage-page claim is one shared wording (#146 OCR L6)', () => {
  assert.match(fp, /const usagePage = 'the Usage page';/);
  assert.match(fp, /const usageFigure = `\$\{usagePage\}’s own figure`;/);
  assert.equal((fp.match(/\$\{usageFigure\}|\{usageFigure\}/g) ?? []).length, 3,
    'header tooltip, summary header and footnote all quote the same clause');
  // The four hand-written copies (three apostrophe flavours) are gone.
  assert.ok(!fp.includes('the Usage page’s own figure'), 'only the constant builds that phrase');
  assert.ok(!fp.includes("the Usage page's figure"), 'no second copy with a straight apostrophe');
  assert.ok(!fp.includes('the same\n      figure the Usage page reports'), 'the footnote quotes the constant');
});

test('the "shown below" notes promise only what the rows carry (#146 OCR L7)', () => {
  assert.match(fp, /const hasOwnLocal = summary\.some\(\(r\) => r\.own !== null \|\| r\.local !== null\);/);
  assert.equal((fp.match(/hasSummary=\{hasOwnLocal\}/g) ?? []).length, 2,
    'both notes keyed on the flag use the derived one');
  assert.ok(!fp.includes('hasSummary={summary.length > 0}'),
    'a spend-only summary row must not make the note promise Own/Local figures');
});

test('a call site cannot forget the spend list (#146 OCR L5)', () => {
  assert.ok(!ledger.includes('counts: C }[] = []'), 'spend has no default: forgetting it is a compile error');
  assert.match(ledger, /spend: \{ user_id: number; user: string; counts: C \}\[\],/);
});
