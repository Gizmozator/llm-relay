// The Net figure must carry its sign in the DIGITS, not only in the colour
// (#182). A positive Net used to read "1.50 EUR" in green, a zero "0.0000 EUR"
// plain and a negative "-1.10 EUR" in red — so colour-blind operators,
// greyscale laptops, printed screenshots and any screenshot pasted into a
// ticket lost the one signal the column exists to carry.
//
// Three layers, all the seam the rest of the web suite already uses:
//  - `fmtNetMoney` (money) and `fmtNetInt` (counts) are pure formatters in
//    format.ts, so their output is asserted directly (the same seam as
//    format.test.ts);
//  - the two call sites (the table's Net cell, the drawer's Net section) live
//    in a .tsx the runner cannot import, so they are pinned at source — and
//    pinned to the SAME formatter, because table/drawer drift is exactly what
//    this fix exists to prevent (serverOwnedPhrase #141 is the precedent);
//  - the sign law itself is pinned to ONE home in format.ts with the same
//    anti-drift count style, so a third Net formatter cannot quietly
//    re-derive it and the two copies cannot drift apart again (#182 sweep).
//
// The colour is NOT removed: it stops being the only carrier of the sign.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fmtInt, fmtMoney, fmtNetInt, fmtNetMoney } from './format.ts';

const fp = readFileSync(new URL('./components/FairnessPanel.tsx', import.meta.url), 'utf8');
const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8');

// ---------------------------------------------------------------- fmtNetMoney

test('fmtNetMoney: a positive Net carries an explicit + (#182)', () => {
  assert.equal(fmtNetMoney(1_500_000, 'EUR'), '+1.50 EUR');
  assert.equal(fmtNetMoney(420_000, 'EUR'), '+0.4200 EUR');
});

test('fmtNetMoney: zero stays unsigned, a negative keeps its minus', () => {
  // Only a STRICTLY positive delta gains the sign: "+0.0000" would be the
  // same ambiguity in the other direction, and the minus is already there.
  assert.equal(fmtNetMoney(0, 'EUR'), '0.0000 EUR');
  assert.equal(fmtNetMoney(-1_100_000, 'EUR'), '-1.10 EUR');
});

test('fmtNetMoney: the em-dash contract survives — a dash never gains a sign', () => {
  assert.equal(fmtNetMoney(NaN, 'EUR'), '—');
  // Infinity IS > 0 but formats as the dash, so the finiteness guard is not
  // decoration: without it this line would print "+—".
  assert.equal(fmtNetMoney(Infinity, 'EUR'), '—');
  assert.equal(fmtNetMoney(-Infinity, 'EUR'), '—');
});

test('fmtNetMoney: a positive below display precision is still signed', () => {
  // 1 micro rounds to "0.0000 EUR", but the row really is a net provider and
  // "did this account give more than it took" is the question the column
  // answers — so the sign reports the value, not the rounded digits.
  assert.equal(fmtNetMoney(1, 'EUR'), '+0.0000 EUR');
});

test('fmtNetMoney: no currency means no unit, same as fmtMoney', () => {
  assert.equal(fmtNetMoney(1_500_000, ''), '+1.50');
  assert.equal(fmtNetMoney(-1_100_000, ''), '-1.10');
});

test('fmtMoney is untouched: ordinary money never gains a + (#182 law)', () => {
  // fmtMoney prices every ordinary money value in the dashboard (prices,
  // totals, the chat cost estimate). Making IT sign-positive would silently
  // put a + on all of them, so the sign lives in a Net-specific formatter and
  // fmtMoney's output must stay byte-identical for every other caller.
  assert.equal(fmtMoney(1_500_000, 'EUR'), '1.50 EUR');
  assert.equal(fmtMoney(420_000, 'EUR'), '0.4200 EUR');
  assert.equal(fmtMoney(0, 'EUR'), '0.0000 EUR');
  assert.equal(fmtMoney(-1_100_000, 'EUR'), '-1.10 EUR');
  assert.equal(fmtMoney(NaN, 'EUR'), '—');
  assert.equal(fmtMoney(Infinity, 'EUR'), '—');
});

// ------------------------------------------------------------------ fmtNetInt

test('fmtNetInt: a positive Net count carries an explicit + (#182)', () => {
  assert.equal(fmtNetInt(12), '+12');
  assert.equal(fmtNetInt(3400), '+3,400', 'the thousands separator rides, the sign goes in front');
});

test('fmtNetInt: zero stays unsigned, a negative keeps its minus', () => {
  // Same law as fmtNetMoney: only a strictly positive delta gains the sign.
  assert.equal(fmtNetInt(0), '0');
  assert.equal(fmtNetInt(-12), '-12');
  assert.equal(fmtNetInt(-3400), '-3,400');
});

test('fmtNetInt: the em-dash contract survives — a dash never gains a sign', () => {
  assert.equal(fmtNetInt(NaN), '—');
  // Infinity IS > 0 but formats as the dash, so without the finiteness guard
  // this line would print "+—".
  assert.equal(fmtNetInt(Infinity), '—');
  assert.equal(fmtNetInt(-Infinity), '—');
});

test('fmtInt is untouched: ordinary counts never gain a + (#182 law)', () => {
  // fmtInt prints every counter in the dashboard (requests, tokens, totals).
  // Making IT sign-positive would silently put a + on all of them, so the sign
  // lives in a Net-specific formatter and fmtInt stays byte-identical for every
  // other caller — the same law fmtMoney has.
  assert.equal(fmtInt(12), '12');
  assert.equal(fmtInt(1234567), '1,234,567');
  assert.equal(fmtInt(0), '0');
  assert.equal(fmtInt(-12), '-12');
  assert.equal(fmtInt(NaN), '—');
  assert.equal(fmtInt(Infinity), '—');
});

// ------------------------------------------------------- the law has one home

const fmtSrc = readFileSync(new URL('./format.ts', import.meta.url), 'utf8');

/** One exported function's source text, signature to its closing brace. */
const fnSrc = (name: string): string => {
  const at = fmtSrc.indexOf(`export function ${name}(`);
  assert.ok(at >= 0, `${name} is still exported from format.ts`);
  const end = fmtSrc.indexOf('\n}', at);
  assert.ok(end > at, `${name} still closes with a brace at column 0`);
  return fmtSrc.slice(at, end + 2);
};

/** The same text with comment lines dropped: byte-identical CODE, so a doc
 *  tweak cannot trip the byte pins while a changed line still can. */
const codeSrc = (name: string): string =>
  fnSrc(name)
    .split('\n')
    .filter((l) => !l.trim().startsWith('//'))
    .join('\n');

test('the Net sign law is written in exactly one place (#182 sweep)', () => {
  // `Number.isFinite(x) && x > 0` used to sit in both fmtNetMoney and fmtNetInt
  // while both doc comments declared it as ONE shared contract — with nothing
  // enforcing that. A third Net formatter (a percentage, a latency delta) or a
  // change to the law (say, also signing a value that rounds to zero) would
  // have to be applied by hand, and the table/drawer drift #182 exists to
  // prevent would reappear one formatter over. So the law has one home now, and
  // the count is pinned the way the call sites above are.
  const LAW = /Number\.isFinite\([A-Za-z_$][\w$]*\) && [A-Za-z_$][\w$]* > 0/g;
  assert.equal((fmtSrc.match(LAW) ?? []).length, 1, 'the finiteness-and-sign law appears once, in the helper');
  assert.equal(
    (fmtSrc.match(/netSign\(/g) ?? []).length,
    3,
    'one definition plus exactly one use per Net formatter — a third Net formatter must reuse it too',
  );
  // Neither app-wide formatter picked the law up on the way past.
  assert.doesNotMatch(fnSrc('fmtMoney'), /netSign|&& [A-Za-z_$][\w$]* > 0/, 'fmtMoney stays unsigned');
  assert.doesNotMatch(fnSrc('fmtInt'), /netSign|&& [A-Za-z_$][\w$]* > 0/, 'fmtInt stays unsigned');
});

test('each Net formatter is a one-liner over the shared law (#182 sweep)', () => {
  assert.match(
    fnSrc('fmtNetMoney'),
    /return `\$\{netSign\(micro\)\}\$\{fmtMoney\(micro, currency\)\}`;/,
    'the Net money formatter only prefixes fmtMoney',
  );
  assert.match(
    fnSrc('fmtNetInt'),
    /return `\$\{netSign\(n\)\}\$\{fmtInt\(n\)\}`;/,
    'the Net count formatter only prefixes fmtInt',
  );
});

test('a Net figure is the plain figure with a prefix — the digits never move (#182)', () => {
  // The refactor must be invisible in the output: every Net string is the plain
  // string with at most a `+` in front, and the prefix is exactly the law.
  for (const v of [1_500_000, 420_000, 1, 0, -1, -1_100_000, NaN, Infinity, -Infinity]) {
    const plain = fmtMoney(v, 'EUR');
    const want = (Number.isFinite(v) && v > 0 ? '+' : '') + plain;
    assert.equal(fmtNetMoney(v, 'EUR'), want, `money ${v}`);
  }
  for (const v of [12, 3400, 0, -12, -3400, NaN, Infinity, -Infinity]) {
    const plain = fmtInt(v);
    const want = (Number.isFinite(v) && v > 0 ? '+' : '') + plain;
    assert.equal(fmtNetInt(v), want, `count ${v}`);
  }
});

test('fmtMoney and fmtInt are byte-for-byte the app-wide formatters (#182 law)', () => {
  // Hoisting the law must not have touched the two formatters every other page
  // uses: their executable text is pinned here, braces and all, so a tidy-up
  // that slips a sign into either one fails here rather than in a screenshot
  // three pages away. (The outputs are pinned above too — this is the stricter
  // half: it also catches a changed rounding rule that the value table misses.)
  assert.equal(
    codeSrc('fmtMoney'),
    [
      'export function fmtMoney(micro: number, currency: string): string {',
      "  if (!Number.isFinite(micro)) return '—';",
      '  const v = micro / 1e6;',
      '  const digits = Math.abs(v) >= 1 ? 2 : 4;',
      '  const s = v.toLocaleString(NUM_LOCALE, {',
      '    minimumFractionDigits: digits,',
      '    maximumFractionDigits: digits,',
      '  });',
      '  return currency ? `${s} ${currency}` : s;',
      '}',
    ].join('\n'),
  );
  assert.equal(
    codeSrc('fmtInt'),
    [
      'export function fmtInt(n: number): string {',
      "  if (!Number.isFinite(n)) return '—';",
      '  return n.toLocaleString(NUM_LOCALE);',
      '}',
    ].join('\n'),
  );
});

// ----------------------------------------------------------------- call sites

test('the table Net cell prints the sign through the shared formatter', () => {
  assert.match(
    fp,
    /<td className=\{`num money \$\{netClass\(net\)\}`\}>\{fmtNetMoney\(net, currency\)\}<\/td>/,
    'the Net column keeps its sign class AND prints the sign',
  );
});

test('the drawer Net section reads its money through the SAME formatter', () => {
  // The signed branch is the drawer half of the pair; a formatter of its own
  // here is the drift the ticket names.
  assert.match(
    fp,
    /if \(money\) text = signed \? fmtNetMoney\(n, currency\) : fmtMoney\(n, currency\);/,
    'a signed section uses fmtNetMoney, an unsigned one stays plain fmtMoney',
  );
  // And the signed flag really does ride the Net section (not some other one).
  assert.match(fp, /values=\{diffValues\(served, consumed\)\}[\s\S]{0,40}signed/);
});

test('the drawer signs ALL FOUR of its Net values, not only the money (#182)', () => {
  // The section colours every value by sign and diffValues subtracts every
  // component, so Req / In new / Out really do go negative. Signing only the
  // money left three coloured figures reading as plain magnitudes beside a
  // signed sibling: "Req 12 · In new 3,400 · Out 900 · Cost +1.50 EUR".
  assert.match(
    fp,
    /else text = signed \? fmtNetInt\(n\) : fmtInt\(n\);/,
    'a signed section routes its counts through fmtNetInt, an unsigned one stays fmtInt',
  );
  // fmtNetInt serves that one branch and nothing else — no other page may
  // start printing a "+" on an ordinary count.
  assert.equal((fp.match(/fmtNetInt\(/g) ?? []).length, 1, 'only the drawer count branch');
});

test('one formatter serves both Net call sites — nothing else may sign money', () => {
  // Exactly two uses: the table cell and the drawer's signed branch. A third
  // hand-rolled `+${...}` (or a plain fmtMoney left in a Net call site) dies
  // here rather than by eye.
  assert.equal((fp.match(/fmtNetMoney\(/g) ?? []).length, 2, 'table cell + drawer branch');
  assert.doesNotMatch(fp, /\+\$\{/, 'no hand-written plus prefix beside a template hole');
});

test('the colour stays — the sign drops the DEPENDENCY, not the reinforcement', () => {
  assert.match(fp, /function netClass\(n: number\): string/, 'the sign class helper is still there');
  assert.match(fp, /const cls = signed && n !== null \? netClass\(n\) : undefined;/,
    'the drawer still colors signed values');
  // Anchored to the rule body, not just "somewhere after the selector". An
  // unbounded [\s\S]*? let the match leave the net-pos rule and land on any
  // other `color: var(--green)` further down the sheet, so the pin only proved
  // a rule named net-pos exists: replacing its colour with `inherit` passed
  // the whole suite (#182 review). The declaration must sit inside the rule.
  assert.match(css, /td\.net-pos,\s*\.fairness-breakdown \.net-pos \{\s*color: var\(--green\);\s*\}/);
  assert.match(css, /td\.net-neg,\s*\.fairness-breakdown \.net-neg \{\s*color: var\(--red\);\s*\}/);
});
