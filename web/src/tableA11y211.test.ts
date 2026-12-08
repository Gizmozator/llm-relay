// The three table rules #211 found #191 had left unfinished, pinned in the
// existing source-assert style (Node cannot import `.tsx`):
//
//   1. an action column says what it is — a blank `<th>` makes a reader announce
//      "column 7, blank" before every button, and a hidden label fixes it
//      without moving a pixel;
//   2. a header's `title` sits on the element a keyboard can focus, because an
//      ancestor's `title` is not part of a descendant's accessible name;
//   3. a hidden caption says what its table actually holds, in the words the
//      visible subtitle already uses.
//
// Scope note: the three files below are the ones #211 names. Other tables still
// carry a blank header cell and are deliberately not touched here.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const SRC = new URL('.', import.meta.url).pathname;
const read = (rel: string) => readFileSync(`${SRC}${rel}`, 'utf8');

/** The three headers #211 names, and the name each column's contents earns:
 *  the probe list's first column is a checkbox per row, the other two hold the
 *  row's buttons. Naming a Share/Edit/Rotate column "Details" would be its own
 *  wrong-but-confident label, so the name follows what the cells contain (and
 *  the class the cells already carry: `className="actions"`). */
const ACTION_HEADERS: [string, string][] = [
  ['components/BackendModals.tsx', 'Select'],
  ['components/InvitesSection.tsx', 'Actions'],
  ['components/PeeringSection.tsx', 'Actions'],
];

test('#211 the three unnamed action columns name themselves, invisibly', () => {
  for (const [file, name] of ACTION_HEADERS) {
    const text = read(file);
    assert.ok(
      !/<th scope="col"><\/th>/.test(text),
      `${file} still has a header cell that announces nothing`,
    );
    // Hidden, not visible text: a visible word would widen the column and
    // change what the page looks like, which this ticket must not do.
    assert.ok(
      text.includes(`<th scope="col"><span className="visually-hidden">${name}</span></th>`),
      `${file}'s action column is not named "${name}" by a hidden label`,
    );
  }
});

test('#211 SortHeader puts its title on the focusable button, not the <th>', () => {
  const header = read('components/SortHeader.tsx');
  const th = header.match(/<th\s[^>]*>/);
  assert.ok(th, 'SortHeader renders no <th>');
  // A <th> is not focusable, and an ancestor's `title` is not part of a
  // descendant's accessible name — so a title here is a diagnostic
  // (History's "Currency unknown — model summary failed: …") that a
  // keyboard-only user can never surface.
  assert.ok(!/title=/.test(th[0]), `title on the <th> is unreachable from the keyboard: ${th[0]}`);
  // The line that opens the button element must carry the title. Read line-wise
  // (from the header cell down, so the file's prose cannot be mistaken for the
  // element) because the tag's own `=>` is not a tag end.
  const buttonLine = header
    .slice(header.indexOf('<th scope="col"'))
    .split('\n')
    .find((line) => line.includes('<button'));
  assert.ok(buttonLine, 'SortHeader renders no <button>');
  assert.match(buttonLine, /title=\{title\}/, 'the title is not on the element the keyboard reaches');
  // #191's pins on the same element still hold.
  assert.match(th[0], /scope="col"/);
  assert.match(th[0], /aria-sort=\{announced\}/);
});

test('#211 the running-streams caption says what the table holds', () => {
  const dash = read('pages/Dashboard.tsx');
  // The visible subtitle is the wording of record: a row is a running stream
  // AND one finished fold per session, and the table renders both.
  const sub = dash.match(/<h3>Active connections<\/h3>\s*<span className="dim">([^<]+)<\/span>/);
  assert.ok(sub, 'the visible subtitle is gone — the caption is meant to mirror it');
  const cap = dash.match(/<caption className="visually-hidden">(Active connections[^<]*)<\/caption>/);
  assert.ok(cap, 'the Active connections caption is gone');
  for (const clause of sub[1].split('·').map((s) => s.trim())) {
    assert.ok(cap[1].includes(clause), `the caption drops "${clause}" the subtitle promises the table holds`);
  }
  assert.ok(cap[1].startsWith('Active connections — '), `the caption does not name its table: ${cap[1]}`);
});

test('#218 the Active-connections subtitle is ONE literal both sites read', () => {
  // #211 made the hidden caption mirror the visible subtitle; two copies of
  // the phrase can still drift apart by edit. One constant, read twice: the
  // phrase appears exactly once in the file — inside the constant's own
  // definition — and both render sites interpolate it.
  const dash = read('pages/Dashboard.tsx');
  const sites = dash.match(/one row per running stream/g) ?? [];
  assert.equal(sites.length, 1, `the subtitle phrase exists in ${sites.length} places — the constant and a copy have drifted`);
  assert.match(dash, /const CONN_SUBTITLE = 'one row per running stream · finished fold per session';/);
  assert.ok(dash.includes('<span className="dim">{CONN_SUBTITLE}</span>'), 'the visible subtitle no longer reads the constant');
  assert.ok(dash.includes('Active connections — {CONN_SUBTITLE}'), 'the caption no longer reads the constant');
});

test('#218 SortHeader describes its title to AT: a referenced hidden element, name untouched', () => {
  // STRUCTURE ONLY — this box has no screen reader, so nothing here can say
  // what NVDA/JAWS actually voice, and this pin does not claim to. What it
  // pins: the diagnostic exists as an element, the button REFERENCES it by
  // id, the id is unique per instance, and the element sits OUTSIDE the
  // button — inside it, the text would join the accessible NAME, which the
  // ticket forbids changing (the diagnostic is a description, not a label).
  const header = read('components/SortHeader.tsx');
  const buttonLine = header
    .slice(header.indexOf('<th scope="col"'))
    .split('\n')
    .find((line) => line.includes('<button'));
  assert.ok(buttonLine, 'SortHeader renders no <button>');
  // The reference rides the button itself, on the same line the #211 pin
  // reads (title stays for pointer users — hover is what a description
  // cannot give; that is a decision, not an oversight).
  assert.match(buttonLine, /aria-describedby=\{title \? tipId : undefined\}/, 'the button does not reference a description id (#218)');
  assert.match(buttonLine, /title=\{title\}/, 'the #211 pointer affordance must not be traded away for the description');
  // The described element: visually-hidden (the #211 action-label convention),
  // carrying the title verbatim, keyed to the same per-instance id.
  assert.match(header, /<span id=\{tipId\} className="visually-hidden">\{title\}<\/span>/, 'the hidden description element carrying the title is gone');
  assert.match(header, /const tipId = `\$\{useId\(\)\}-th-tip`;/, 'the description id is not per-instance — History stacks ~ten SortHeaders and two elements answering one id describe whichever the UA picks first');
  // Outside the button: the description follows the close tag, so the NAME
  // source ({label} + the aria-hidden arrow) is all the button contains.
  const btnClose = header.indexOf('</button>');
  const descAt = header.indexOf('<span id={tipId}');
  assert.ok(btnClose > 0 && descAt > btnClose, 'the description element must sit outside the button, or its text joins the accessible name');
});
