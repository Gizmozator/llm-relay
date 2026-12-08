// Source-level pins for the fairness naming + layout contract (#56 naming,
// #60 layout):
//
//  1. The old "Local" column (own-hardware usage) is renamed OWN, and every
//     sentence that claimed own usage "shows under Local" — or that server-
//     owned usage "is not listed" / "is on the Usage page" — is gone. The
//     real Local column now shows the server-owned consumption the ledger
//     exempts (#47), so the copy must say exactly that.
//  2. (#60) Each fairness entry is ONE compact row — USER | NET | SERVED |
//     CONSUMED | OWN | LOCAL — and the full labeled breakdown lives in the
//     row's explained side drawer (the #53/#55 design language). The #56
//     two-row pair is gone: its second row sat under the first row's
//     headers, which is exactly what this table must never do again — every
//     figure sits under ITS OWN label, in the table or in the drawer.
//  3. The Federation page's role card and red-limit card share a .panel-row
//     grid that stacks on narrow screens.
//
// Pure copy/structure tests (no DOM harness — the same seam as
// serverowned.test.ts): a reintroduced stale string kills pin 1, a flattened
// or re-split table kills pin 2, a dropped grid kills pin 3.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const fp = readFileSync(new URL('./components/FairnessPanel.tsx', import.meta.url), 'utf8');
const fed = readFileSync(new URL('./pages/AdminFederation.tsx', import.meta.url), 'utf8');
const personal = readFileSync(new URL('./pages/Fairness.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');
const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8');

test('the OWN column label is present — once per table, as a header', () => {
  assert.equal((fp.match(/className="num"[^>]*>\s*Own\s*<\/th>/g) ?? []).length, 1,
    'exactly one Own header');
  // #191: the header also carries scope="col", so a row announces "Own, …".
  assert.match(fp, /<th scope="col" className="num"[^>]*>\s*Own\s*<\/th>/);
});

test('the honest Local column exists beside Own — one header, server-owned framing', () => {
  assert.equal((fp.match(/className="num"[^>]*>\s*Local\s*<\/th>/g) ?? []).length, 1,
    'exactly one Local header');
  assert.match(fp, /<th scope="col" className="num"[^>]*>\s*Local\s*<\/th>/);
  // The Local explanations must describe SERVER-OWNED capacity, per role.
  // #141: the role-dependent phrase lives in ONE helper (serverOwnedPhrase)
  // quoted by the header tooltip, the drawer section and the personal note —
  // the three hand-written copies used to be able to drift.
  assert.match(fp, /function serverOwnedPhrase\(side: FairnessRole\)[\s\S]{0,160}hub’s server-owned capacity[\s\S]{0,120}relay’s own server-owned backends/,
    'the role-dependent server-owned phrase lives in one helper');
  assert.match(fp, /<b>Local<\/b> shows what the account consumed on \{serverOwnedPhrase\(role\)\}/,
    'the drawer Local section quotes the shared phrase');
  // #60 review: the drawer copy speaks as the section itself — the table-era
  // "The Own/Local column is…" framing must not come back.
  assert.doesNotMatch(fp, /The <b>(Own|Local)<\/b> column is/,
    'drawer copy speaks as the section, not as a table column');
  // The Local header tooltip is honest per role too (the drawer copy already
  // was): on a spoke the server-owned capacity is the hub's, not this box's.
  assert.match(fp, /Tokens \(cache included\) and cost on \$\{serverOwnedPhrase\(side\)\}/,
    'the Local header tooltip follows the role');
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

test('#60 each fairness entry is ONE compact row — the two-row pair is gone', () => {
  // One <tr> per user, whole-row click opens the drawer, the name link is
  // the keyboard/AT trigger (the Models #53 / Backends #55 affordance).
  assert.match(fp, /<tr key=\{u\.user_id\} className="row-click" onClick=\{\(\) => setOpenId\(u\.user_id\)\}>/,
    'one row-click row per user');
  // The name is a plain button with NO handler of its own (#141): its click
  // — and Enter/Space, which dispatch a bubbling click — reaches the row
  // handler above; two handlers for one action only invite drift.
  assert.match(fp, /<button type="button" className="model-name-link"/,
    'the name is a button that opens the drawer (via the row handler)');
  // The #56 pair must stay dead: no split rows, no spanning identity cell,
  // no Net delta riding a row of its own.
  assert.doesNotMatch(fp, /fairness-main|fairness-sub/, 'the two-row pair classes are gone');
  assert.doesNotMatch(fp, /rowSpan=\{2\}/, 'no identity cell spans two rows');
  assert.doesNotMatch(fp, /NetCells/, 'the four-cell Net row component is gone');
  assert.doesNotMatch(css, /tr\.fairness-main|tr\.fairness-sub/, 'their CSS went with them');
  // Dead markup stays dead (#60 review): the table class lost its last rule,
  // and drawer <dd> values must not carry td/th-scoped num/money classes.
  assert.doesNotMatch(fp, /fairness-table/, 'the table class lost its last rule — dead markup stays dead');
  assert.doesNotMatch(fp, /`num\$\{money/, 'drawer values carry no dead td-scoped num/money classes');
  // Header order matches the cell flow: User | Net | Served | Consumed |
  // Own | Local — one header row, every column labels its own cell.
  assert.match(
    fp,
    /<th scope="col">User<\/th>[\s\S]*?className="num"[^>]*>\s*Net\s*<\/th>[\s\S]*?className="num"[^>]*>\s*Served\s*<\/th>[\s\S]*?className="num"[^>]*>\s*Consumed\s*<\/th>[\s\S]*?className="num"[^>]*>\s*Own\s*<\/th>[\s\S]*?className="num"[^>]*>\s*Local\s*<\/th>/,
  );
  // Net is the cost delta, colored by sign (green provider / red consumer)
  // AND printing that sign in the digits (#182) — the colour is reinforcement.
  assert.match(fp, /const net = u\.served\.cost_micro - u\.consumed\.cost_micro/);
  assert.match(fp, /<td className=\{`num money \$\{netClass\(net\)\}`\}>\{fmtNetMoney\(net, currency\)\}<\/td>/);
  // Owner decision: Own/Local ALWAYS show — em-dashes when not attributable.
  assert.match(fp, /\{o \? `\$\{fmtInt\(totalTokens\(o\)\)\} tok` : '—'\}/);
  assert.match(fp, /\{l \? `\$\{fmtInt\(totalTokens\(l\)\)\} tok` : '—'\}/);
});

test('#60 the row opens the explained drawer — every figure under its own label', () => {
  // Same Drawer contract as Models (#53) / Backends (#55): keyed by user_id
  // so it renders the LIVE row, target swap keeps the opener-ref rule, and
  // a vanished row closes it.
  assert.match(fp, /const \[openId, setOpenId\] = useState<number \| null>\(null\)/);
  assert.match(fp, /users\.find\(\(u\) => u\.user_id === openId\)/, 'the drawer must look the row up live');
  assert.match(fp, /<Drawer title=\{user\.user\} target=\{user\.user_id\} onClose=\{onClose\}/);
  // The five labeled sections, in the ticket's order.
  assert.match(
    fp,
    /title="Served"[\s\S]*?title="Consumed"[\s\S]*?title="Own"[\s\S]*?title="Local"[\s\S]*?title="Net \(served − consumed\)"/,
  );
  // Each section carries its OWN REQ / In new / Out / Cost labels — the
  // whole point of the fix: no figure may ride a header that belongs to
  // another figure.
  assert.match(fp, /<dt>Req<\/dt>[\s\S]*?<dt>In new<\/dt>[\s\S]*?<dt>Out<\/dt>[\s\S]*?<dt>Cost<\/dt>/);
  // The Net section colors by sign; an unattributable Own/Local keeps dashes.
  // (Bound to the Net section: a bare /signed/ would match a doc comment or
  // the prop declaration — mutation-proved vacuous, #60 review round.)
  assert.match(fp, /values=\{diffValues\(served, consumed\)\}[\s\S]{0,40}signed/,
    'the signed flag rides the Net (served − consumed) section');
  assert.match(fp, /values=\{own \? valuesOf\(own\) : null\}/);
  assert.match(fp, /values=\{local \? valuesOf\(local\) : null\}/);
  // A vanished row clears openId too (openUser is derived from it, so the
  // explicit close already cleared both; this covers the implicit close).
  assert.match(fp, /if \(openId !== null && !users\.some\(\(u\) => u\.user_id === openId\)\) setOpenId\(null\);/,
    'a row that disappears mid-open clears the stale openId');
  // The Own/Local explanations moved from footnotes-under-the-table into the
  // drawer sections beside the figures they explain.
  assert.match(fp, /help=\{<OwnColumnFootnote role=\{side\} \/>\}/);
  assert.match(fp, /help=\{<LocalColumnFootnote role=\{side\} \/>\}/);
  // The drawer's breakdown blocks are styled (labeled dl grid; Net colors
  // reach <dd> values, not just table <td>s).
  assert.match(css, /\.fairness-breakdown dl \{[\s\S]*?display: grid/);
  // Anchored inside the rule (#182 review): an unbounded [\s\S]*? escaped the
  // net-pos rule and matched an unrelated `color: var(--green)` elsewhere, so
  // the pin proved existence, not the colour.
  assert.match(css, /\.fairness-breakdown \.net-pos \{\s*color: var\(--green\);\s*\}/);
  assert.match(css, /\.fairness-breakdown \.net-neg \{\s*color: var\(--red\);\s*\}/);
  // #60 review dedupe: the drawer rides the EXISTING utilities — the num
  // selector list and the net-color rules were extended, not copied again.
  assert.match(css, /th\.num,[\s\S]*?td\.num,[\s\S]*?\.fairness-breakdown dd \{[\s\S]*?text-align: right/,
    'drawer values ride the shared num utility — no fourth alignment copy');
  assert.match(css, /td\.net-pos,\s*\.fairness-breakdown \.net-pos \{\s*color: var\(--green\);\s*\}/,
    'one net-color rule serves table and drawer');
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
