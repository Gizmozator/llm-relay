// Ticket #202 (sweep follow-up), site B: the drawer's Delete greys out for TWO
// reasons — the unacknowledged rotate token and this row's own in-flight DELETE
// — but the tooltip only explained the first. `disabled` gates the click and
// nothing else, so the tooltip is the ONLY explanation a greyed button gets:
// while `deleting` was the blocker the operator saw a dead "Delete backend"
// control with no reason, which breaks the drawer's own stated contract ("every
// locked field says WHY in its helper instead of silently disabling").
//
// #212 follow-up: that tooltip was on the disabled `<button>`, and Chromium/
// WebKit show no `title` tooltip on a disabled control — so it was invisible in
// exactly the greyed state it explained. The explanation now rides a wrapping
// `<span>` (the MyServers / #44 pattern); the button stays `disabled` so it is
// still inert, and the pins below check BOTH halves: the span carries the value
// and the button carries none.
//
// The runner has no DOM, so the tooltip is pinned the way the #202 wiring is:
// the derivation is extracted from the shipped source and EVALUATED over all
// four flag states, and the wrapping `<span>` is pinned to pass that value as
// `title`. The cross-check that ties the two halves together is test 3: a
// greyed Delete must always carry a reason, and a live one must never invent
// one.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const page = src('./pages/Backends.tsx');

/** The token-lock sentence, verbatim: it is the operator's unblock instruction
 *  and the existing pin, so the derivation must keep it word for word. */
const TOKEN_WHY = 'Copy the new connect token first — deleting destroys it';

/** A `<ConfirmButton … />` tag addressed by its label. */
const buttonTag = (label: string): string => {
  const at = page.indexOf(`label="${label}"`);
  assert.ok(at > 0, `the page still has a ${label} button`);
  const start = page.lastIndexOf('<ConfirmButton', at);
  const end = page.indexOf('/>', at);
  assert.ok(start > 0 && end > at, `the ${label} button tag is self-contained`);
  return page.slice(start, end);
};

/** Index of `needle`, failing with a named message instead of a bare -1. */
const at = (s: string, needle: string, what: string): number => {
  const i = s.indexOf(needle);
  assert.ok(i >= 0, `expected ${what} to be present: ${needle}`);
  return i;
};

/** Index just past the `{ … }` block that opens at `open`. */
const matchBrace = (s: string, open: number): number => {
  let depth = 0;
  for (let i = open; i < s.length; i++) {
    if (s[i] === '{') depth += 1;
    else if (s[i] === '}') {
      depth -= 1;
      if (depth === 0) return i + 1;
    }
  }
  return assert.fail('the block is balanced') as never;
};

/** The `title={…}` expression on the `<span>` that wraps the Delete button —
 *  the inner expression, brace-matched so `${…}` cannot end it early. */
const spanTitle = (): string => {
  const btn = at(page, 'label="Delete backend"', 'the Delete backend button');
  const span = page.lastIndexOf('<span title={', btn);
  assert.ok(span >= 0, 'the Delete button is wrapped in a <span title={…}>');
  const open = page.indexOf('{', span + '<span title='.length);
  return page.slice(open + 1, matchBrace(page, open) - 1);
};

/**
 * The drawer's tooltip derivation — `let deleteBlockedWhy` through the last
 * `if` branch — as plain JS. Sequential ifs are the contract, so the walk is
 * `if (…) { … }` then any number of `else if (…) { … }`, which is also what
 * makes it a third reason rather than a third level of nesting.
 */
const reasonBlock = (): string => {
  const start = at(page, 'let deleteBlockedWhy', 'the derived delete-blocked reason');
  const firstIf = page.indexOf('if (', start);
  assert.ok(firstIf > start, 'the reason is derived with ifs, not a nested ternary');
  let end = matchBrace(page, page.indexOf('{', firstIf));
  while (/^\s*else if \(/.test(page.slice(end))) {
    end = matchBrace(page, page.indexOf('{', page.indexOf('(', end)));
  }
  const out = page
    .slice(start, end)
    .split(': string | undefined')
    .join('');
  assert.ok(
    !/:\s*(string|number|unknown|Backend)\b/.test(out),
    'the derivation is no longer plain JS after stripping its annotation — teach the strip',
  );
  return out;
};

/** The shipped tooltip, evaluated for one flag state. */
const reasonFor = (tokenPending: boolean, deleting: boolean): string | undefined =>
  new Function(
    'tokenPending',
    'deleting',
    `${reasonBlock()}\nreturn deleteBlockedWhy;`,
  )(tokenPending, deleting) as string | undefined;

/** The drawer's one "this Delete cannot run" value, evaluated. */
const blockedFor = (tokenPending: boolean, deleting: boolean): boolean => {
  const at = page.indexOf('const deleteBlocked = ');
  assert.ok(at > 0, 'the drawer still derives one delete-blocked value');
  const end = page.indexOf(';', at);
  return new Function(
    'tokenPending',
    'deleting',
    `return (${page.slice(at + 'const deleteBlocked = '.length, end)});`,
  )(tokenPending, deleting) as boolean;
};

const STATES: [string, boolean, boolean][] = [
  ['idle', false, false],
  ['token pending', true, false],
  ['delete in flight', false, true],
  ['both', true, true],
];

test('#202 Backends: the drawer Delete explains the in-flight reason, not only the token lock', () => {
  // The whole finding: `deleting` greys the button, and until now the tooltip
  // said nothing, so the control read as broken rather than as busy.
  // …and the tooltip is actually wired to the button's wrapper, not just derived.
  // #212: it must NOT sit on the disabled button itself — Chromium/WebKit show no
  // title tooltip there, so the explanation would be invisible when it is needed.
  const tag = buttonTag('Delete backend');
  assert.doesNotMatch(tag, /\btitle=/, 'the disabled button must not carry the tooltip — browsers never show it there');
  assert.equal(
    spanTitle(),
    'deleteBlockedWhy',
    `the wrapping span must carry the one derived value, found: ${spanTitle()}`,
  );
  const why = reasonFor(false, true);
  assert.ok(why, 'an in-flight delete must explain itself, not grey out silently');
  assert.match(why, /in flight/i, `the in-flight reason must say so: ${why}`);
  assert.notEqual(why, TOKEN_WHY, 'the in-flight case is a different reason than the token lock');
});

test('#202 Backends: the token sentence is kept verbatim and wins when both reasons hold', () => {
  assert.equal(reasonFor(true, false), TOKEN_WHY, 'the #55 lock keeps its wording');
  // Both true: the token sentence is the actionable one — copying the token is
  // what unblocks the operator either way, and the delete landing destroys the
  // token, so the in-flight sentence would point at a step that is already lost.
  assert.equal(reasonFor(true, true), TOKEN_WHY);
});

test('#202 Backends: every greyed Delete carries a reason and a live one carries none', () => {
  // The drawer's contract, as a decision table: the tooltip covers EXACTLY the
  // states `disabled` covers, so no greyed state is left unexplained and a live
  // button never claims to be locked.
  for (const [name, tokenPending, deleting] of STATES) {
    const why = reasonFor(tokenPending, deleting);
    assert.equal(
      why !== undefined && why.length > 0,
      blockedFor(tokenPending, deleting),
      `${name}: the tooltip and the disabled flag disagree`,
    );
  }
  assert.equal(reasonFor(false, false), undefined, 'an ordinary Delete gets no lock tooltip');
});

test('#202 Backends: the tooltip is one derived value, not a ternary stacked on the flag', () => {
  // Shape pin: a nested ternary in the JSX is how the second reason got lost.
  // The derivation is ifs over one value, so a third reason is one more branch.
  assert.doesNotMatch(spanTitle(), /\?/, 'the title must not re-derive the reason');
  const block = reasonBlock();
  assert.match(block, /if \(tokenPending\)/);
  assert.match(block, /else if \(deleting\)/, 'the in-flight reason is its own branch');
  assert.ok(
    at(block, 'if (tokenPending)', 'the token branch') < at(block, 'else if (deleting)', 'the in-flight branch'),
    'the token branch is tested first — it is the both-true winner',
  );
});
