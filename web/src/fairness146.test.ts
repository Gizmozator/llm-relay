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
  assert.match(fp, /<b>Total<\/b> is every row that carries this account’s id/);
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
  assert.match(fp, /<th scope="col" className="num"[^>]*>\s*Total\s*<\/th>/);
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
  // Three render sites, not two: the ledger state, the no-fed-activity state,
  // and the spend-only state. The third is unreachable today (FedUserSpend
  // returns an EMPTY list whenever the cap bit is set, so spendTruncated and
  // 'spend-only' cannot co-occur) — it is there so the branch stays
  // self-defending if that store invariant ever changes.
  assert.equal((fp.match(/\{spendTruncated && <TotalUnavailableNote \/>/g) ?? []).length, 3,
    'the note renders in the ledger, no-fed-activity and spend-only states');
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
  assert.match(fp, /<SpendOnlyNote variant=\{variant\} \/>/);
  assert.match(fp, /These accounts spent in this window, but none of that spend is cross-account traffic/);
});

test('an em-dash Total is never "spent nothing" (#146 OCR M2)', () => {
  // Four states, and only the two that are not numbers may render an em-dash.
  assert.match(fp, /type TotalState = 'figure' \| 'zero' \| 'not-account' \| 'unknown';/);
  assert.match(fp, /if \(truncated\) return 'unknown';/);
  assert.match(fp, /return userOrigin\(\{ user_id: userId \}\) === 'identity' \? 'not-account' : 'zero';/);
  assert.match(fp, /const NO_SPEND: FedCounts = \{/, 'a zero spend is a figure, not a gap');
  // The drawer gets the truncation flag, so its em-dash can say why: the panel
  // note sits OUTSIDE the modal and cannot explain anything in there.
  assert.match(fp, /spendTruncated=\{spendTruncated\}/);
  assert.match(fp, /const tState = totalState\(spend, spendTruncated, user\.user_id\);/);
  // One truncation sentence, shared by the note and the drawer.
  assert.equal((fp.match(/<b>Total<\/b> is unavailable for this window/g) ?? []).length, 1,
    'the truncation sentence exists once');
  assert.match(fp, /case 'unknown':\s*\n\s*return <TotalTruncatedText \/>;/);
  // Valid nesting: BreakdownSection renders `help` inside a <p>, so the drawer
  // must be handed fragments — never the <p>-shaped panel note.
  assert.match(fp, /function TotalTruncatedText\(\) \{\s*return \(\s*</);
  assert.ok(!/help=\{totalHelp\}[\s\S]{0,80}<p className="dim footnote">/.test(fp),
    'the drawer help must not nest a <p> inside the drawer-help <p>');
  // And the "spent nothing" account gets its own honest line.
  assert.match(fp, /<b>Total<\/b> is 0: nothing in this window carries this account’s id/);
});

test('the copy stops claiming served rows move Total (#146 OCR M3)', () => {
  // Both drafts got the served side wrong, in opposite directions. Draft 1
  // claimed a served row moves the host's Total and not its Net; draft 2
  // claimed every served row belongs to the spender and NEVER to a Total. The
  // truth is the filter: Total is every row carrying this account's id, which
  // includes the served rows the hub mirrors in that account's own name and
  // excludes the credit the ledger derives from someone else's row.
  const flat = fp.replace(/\s+/g, ' ');
  const lower = flat.toLowerCase();
  for (const bad of [
    'move total and not net',
    'served-side rows are in total, not here',
    'served-side rows are not in it',
    // Shape negatives, not just the two drafts' exact wording: any sentence
    // that puts served traffic outside the host's Total, or gives it wholly to
    // the other side, says the false thing regardless of how it is phrased.
    // A paraphrase that only swapped "never" for "not" used to slip through.
    'not your total',
    'never your total',
    'their spend, not yours',
    'never the host',
    'not the host',
    'the spender’s money',
    'belongs to the spender',
  ]) {
    assert.ok(!lower.includes(bad), `the false served-row claim is gone (${bad})`);
  }
  // Positive pins chosen so ONLY the corrected claim can satisfy them: the
  // rule itself, the mirror credit it includes, and the derived credit it
  // excludes. A paraphrase of either wrong draft drops one of the three.
  assert.match(flat, /<b>Total<\/b> is every row that carries this account’s id — what it spent, plus the served credits this box books in its own name/,
    'Total is stated as the row filter it is, mirror credit included');
  assert.match(flat, /so it is always \{usageFigure\}/,
    'and that is exactly why the Usage page figure always matches');
  assert.match(flat, /the served credit the ledger <b>derives<\/b> from other accounts’ rows is in Net and in no Total/,
    'the derived credit is named as the thing Total leaves out');
  assert.match(flat, /part of served is credit derived from other accounts’ rows, so Served is not a figure of this account’s own spending/,
    'the Net header says the same thing');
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

// ---------------------------------------------------------------------------
// Final review: the fourth state had to learn who it is talking to, and
// "not an account" had to stop meaning only user_id 0.
// ---------------------------------------------------------------------------

test('the spend-only note speaks to the variant it renders (#146 final L1)', () => {
  // The personal view shows ONE user; "These accounts spent…" is the copy that
  // variant stopped having (#50 removed the last one of these).
  assert.match(fp, /function SpendOnlyNote\(\{ variant \}: \{ variant: FairnessVariant \}\)/);
  assert.match(fp, /if \(variant === 'personal'\) \{\s*return \(\s*<p className="dim">\s*You spent in this window/);
  assert.match(fp, /<SpendOnlyNote variant=\{variant\} \/>/);
  assert.match(fp, /These accounts spent in this window/, 'the multi-account copy is still there');
});

test('"not an account" is the whole identity band, not just user_id 0 (#146 final L2)', () => {
  // The ledger's box-level buckets (Federation, per hub connection, peering
  // partner) are derived from the synthetic backend a row rode, so one can be
  // on the table with no spend bucket. Rendering that as "0 · spent nothing of
  // its own" beside a non-zero Consumed is the em-dash lie again, in digits.
  assert.match(fp, /return userOrigin\(\{ user_id: userId \}\) === 'identity' \? 'not-account' : 'zero';/,
    'the band test is the Usage page\'s own predicate (#150), not a copied threshold');
  assert.ok(!fp.includes("userId === 0 ? 'not-account' : 'zero'"),
    'no re-hardcoded single-id check');
  assert.match(fp, /import \{ userOrigin \} from '\.\.\/pages\/usageKey';/);
  // The drawer line covers every band, not just user_id 0.
  assert.match(fp.replace(/\s+/g, ' '), /This row is a box-level ledger identity — this box’s own federation identity or one of its hub connections/);
  // And the reachability note says which states are exercised, so the next
  // reader does not pin behaviour that cannot happen.
  assert.match(fp, /only in principle — no store pass today emits a ledger row keyed by 0/);
});
