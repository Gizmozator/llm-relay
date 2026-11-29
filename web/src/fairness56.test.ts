// Source-level pins for the #56 fairness naming + layout contract:
//
//  1. The old "Local" column (own-hardware usage) is renamed OWN, and every
//     sentence that claimed own usage "shows under Local" — or that server-
//     owned usage "is not listed" / "is on the Usage page" — is gone. The
//     real Local column now shows the server-owned consumption the ledger
//     exempts (#47), so the copy must say exactly that.
//  2. Each fairness entry is a two-row pair (identity spans both lines;
//     line 1 Served/Consumed, line 2 Own/Local + Net) so the fifteen
//     numeric columns stop overflowing one line.
//  3. The Federation page's role card and red-limit card share a .panel-row
//     grid that stacks on narrow screens.
//
// Pure copy/structure tests (no DOM harness — the same seam as
// serverowned.test.ts): a reintroduced stale string kills pin 1, a flattened
// table kills pin 2, a dropped grid kills pin 3.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const fp = readFileSync(new URL('./components/FairnessPanel.tsx', import.meta.url), 'utf8');
const fed = readFileSync(new URL('./pages/AdminFederation.tsx', import.meta.url), 'utf8');
const personal = readFileSync(new URL('./pages/Fairness.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');
const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8');

test('the OWN column label is present — once per table, as a header group', () => {
  assert.equal((fp.match(/className="num">Own<\/th>/g) ?? []).length, 1,
    'exactly one Own group header');
  assert.match(fp, /<th colSpan=\{2\} className="num">Own<\/th>/);
});

test('the honest Local column exists beside Own — one group, server-owned framing', () => {
  assert.equal((fp.match(/className="num">Local<\/th>/g) ?? []).length, 1,
    'exactly one Local group header');
  assert.match(fp, /<th colSpan=\{2\} className="num">Local<\/th>/);
  // The Local footnotes must describe SERVER-OWNED capacity, per role.
  assert.match(fp, /<b>Local<\/b> column is what the account consumed on the relay’s own\s+server-owned backends/);
  assert.match(fp, /<b>Local<\/b> column is what the account consumed on the hub’s server-owned\s+capacity/);
});

test('no sentence claims own usage "shows under Local" (the #56 rename is complete)', () => {
  // The exact stale strings the ticket quotes — each reintroduction dies here.
  assert.doesNotMatch(fp, /it shows under <b>Local<\/b>/,
    'old hub intro: own usage shows under OWN now');
  assert.doesNotMatch(fp, /own engines shows under <b>Local<\/b>/,
    'old spoke personal note: own-engine usage shows under OWN now');
  assert.doesNotMatch(fp, /hardware you own shows under <b>Local<\/b>/,
    'old hub personal note: own-hardware usage shows under OWN now');
  assert.doesNotMatch(fp, /<b>Local<\/b> column is what the account consumed on this box/,
    'the old spoke Local footnote described own engines — that is the Own column now');
  assert.doesNotMatch(fp, /consumed on locally-owned hardware/,
    'the old hub Local footnote wording');
  // The positive form must be there.
  assert.match(fp, /shows under <b>Own<\/b>/);
});

test('server-owned usage is no longer called unlisted or Usage-page-only', () => {
  // The quoted Served-card copy said server-owned backends "are not listed"
  // and the personal note sent that usage "to the Usage page" — the Local
  // column lists it now.
  assert.doesNotMatch(fp, /are not listed/);
  assert.doesNotMatch(fp, /server-owned backends is on the Usage page/);
  assert.doesNotMatch(fp, /is in the Local summary below/,
    'the summary is the Own/Local summary now');
  assert.doesNotMatch(fp, /ran on local hardware is shown below/,
    'the empty-state note must name both halves: own and the relay’s own');
});

test('the Own/Local summary carries both halves for accounts the table omits', () => {
  assert.match(fp, /function OwnLocalSummary/);
  assert.match(fp, /Own tokens \(incl\. cache\)/);
  assert.match(fp, /Local tokens \(incl\. cache\)/);
  assert.doesNotMatch(fp, /function LocalSummary/, 'the single-column summary is gone');
});

test('each fairness entry is a two-row pair: identity spans, Net rides line 2', () => {
  // The identity cell spans both lines; the pair classes exist and are used.
  assert.match(fp, /<td rowSpan=\{2\}>\{u\.user\}<\/td>/);
  assert.match(fp, /<tr className="fairness-main">/);
  assert.match(fp, /<tr className="fairness-sub">/);
  // Line 1 carries Served/Consumed (the ledger sides); line 2 carries the
  // Own/Local context and the Net delta — NetCells must render INSIDE the
  // sub row, not beside the identity cell on one line.
  assert.match(fp, /<tr className="fairness-sub">[\s\S]*?<NetCells/,
    'the Net delta belongs on the second line of the pair');
  // Header group order matches the cell flow: User | Served | Consumed |
  // Own | Local | Net — the sub row fills columns the main row leaves open.
  assert.match(
    fp,
    /className="num">Served<\/th>[\s\S]*?className="num">Consumed<\/th>[\s\S]*?className="num">Own<\/th>[\s\S]*?className="num">Local<\/th>[\s\S]*?className="num">Net \(/,
  );
  // The pair reads as ONE entry: no divider between the halves, a full
  // divider closing each entry (the model-table pairing precedent).
  assert.match(css, /tr\.fairness-main > td \{[\s\S]*?border-bottom: none/);
  assert.match(css, /tr\.fairness-sub > td \{[\s\S]*?border-bottom: 1px solid var\(--border\)/);
  assert.match(css, /\.fairness-table td\[rowspan\] \{[\s\S]*?vertical-align: top/);
});

test('role card and red-limit card share a two-column row that stacks on narrow', () => {
  // The wrapper exists and carries BOTH cards; the red limit is no longer a
  // standalone section further down the page.
  assert.match(fed, /<div className="panel-row">/);
  assert.match(fed, /<RedLimitPanel currency=\{currency\} \/>\s*\}\s*<\/div>/,
    'the red limit renders INSIDE the panel-row, as its last child');
  assert.match(fed, /Instance role/);
  assert.doesNotMatch(fed, /Section 2½/, 'the red limit left its standalone section');
  // The CSS: an auto-fit grid (stacks when two cards no longer fit), and the
  // settings-form width cap is lifted inside the row so the cards fill it.
  assert.match(css, /\.panel-row \{[\s\S]*?display: grid[\s\S]*?auto-fit/);
  assert.match(css, /\.panel-row > \.settings-form \{[\s\S]*?max-width: none/);
});

test('the wire carries own and local as separate fields', () => {
  // #56 renamed the payload field: `own` feeds the Own column, `local` now
  // carries the server-owned rollup — both unions must carry both.
  assert.match(api, /own: FedOwnUsageEntry\[\]/);
  assert.match(api, /local: FedLocalUsageEntry\[\]/);
  assert.equal((api.match(/own: FedOwnUsageEntry\[\]/g) ?? []).length, 4,
    'admin hub+spoke and personal hub+spoke all carry own');
  // Both call sites of the admin page and the personal page pass both props.
  assert.match(fed, /own=\{stats\.data\.own\}/);
  assert.match(personal, /own=\{d\.own\}/);
  assert.match(personal, /local=\{d\.local\}/);
});
