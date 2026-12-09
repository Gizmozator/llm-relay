// #279 pins: the chat page's drop-banner channel must JOIN two drop reasons
// instead of REPLACING the first. Both drop paths — the mid-stream
// MAX_LINE_CHARS overflow (#140) and the flush-tail unparseable fragment
// (#251) — can fire in ONE send (a >1M un-terminated run resets the buffer,
// terminated lines stream on, the stream ends on a bad tail), and both set
// the banner through UNCONDITIONAL setError: the second reason silently
// deleted the first. The policy this file pins is a SCOPED DEDUP-JOIN: the
// two class members live as exported constants of chat.ts, the join is a
// pure helper (combineDropReasons), and every other setError on the page
// (auth, stall, load) keeps overwrite semantics — appending across classes
// would compound unrelated stories, which is the hazard the scoping avoids.
//
// PINS, in the house's three disciplines:
// - BEHAVIOUR: the two guard blocks are brace-matched OUT of the shipped
//   page and EXECUTED (the refreshDiscipline248 extract-and-run shape)
//   against the REAL parser on crafted chunk sequences, with the page's
//   loop skeleton (push… → !done → flush-tail) mirrored. The defect arm
//   drives the ticket's exact double fault and fails pre-fix on the lost
//   reason — assertion RED, not a link error.
// - SEAM ACCESS: chat.ts is imported as a NAMESPACE (the chatUsage251
//   discipline): the file LOADS pre-fix, where the helper and the constants
//   do not exist yet and the pre-fix blocks never reference the bindings.
// - WIRING SHAPE: source pins per the chatPolicy246 precedent — the seam
//   must EXIST in chat.ts, the page must import it, and each guard must set
//   the banner through the join in functional form. A helper that exists
//   but is bypassed by a drop path is theater; these pins die on it.
//
// BLIND SPOTS (disclosed, #241 discipline):
// - The harness mirrors the page's send() SKELETON (push loop, the !done
//   guard around flush, content accumulation); it cannot execute the JSX.
//   The skeleton itself is pinned elsewhere (chatUsage251's tie-to-call on
//   the tail guard, the #140/#251 parser arms), and the extraction anchors
//   ARE the two guard statements: a moved or renamed guard kills every
//   arm here fail-closed instead of passing vacuously.
// - The fake banner channel reproduces React setState dispatch (function
//   argument applied to the current value, value argument replaces); it
//   cannot prove React's real batching — the functional form that makes
//   batching safe is pinned by shape below.
// - The needles assume each member text keeps its distinctive fragment; a
//   rewrite of either message must re-pin them deliberately.
// - The helper's own unit arms (empty passthrough, identity dedup, distinct
//   join) ride with the FIX commit — pre-fix the helper does not exist
//   (#229 forced-inversion shape, the chatPolicy246/#251 precedent).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import * as chat from './chat.ts';

const { createChatStreamParser, MAX_LINE_CHARS } = chat;
// Namespace access keeps this file loadable while the seam does not exist
// yet: the bindings resolve to undefined pre-fix, and the pre-fix blocks
// never reference them (assertion RED, never a link error).
const seam = chat as unknown as Record<string, unknown>;

const page = readFileSync(new URL('./pages/Chat.tsx', import.meta.url), 'utf8');
const leaf = readFileSync(new URL('./chat.ts', import.meta.url), 'utf8');

// Distinctive fragments of the two class members. They survive the seam
// moving the texts from the page into chat.ts constants.
const OVERFLOW_NEEDLE = 'more than 1M characters';
const TAIL_NEEDLE = 'never parsed';
const countOf = (haystack: string, needle: string): number =>
  haystack.split(needle).length - 1;

/**
 * One `if (<guard>) { … }` statement, brace-matched out of the page. The
 * guard strings are the extraction anchors: missing or unbalanced fails
 * loudly (renames fail closed, the chatPolicy246 discipline). Comments
 * inside the blocks must stay brace-free; the annotation checker refuses a
 * block that grew a TS type the harness does not strip.
 */
function dropBlock(guard: string): string {
  const header = `if (${guard}) {`;
  const at = page.indexOf(header);
  assert.notEqual(at, -1, `the page no longer carries the drop guard "${header}" — the harness anchors on it`);
  let depth = 0;
  for (let i = at + header.length - 1; i < page.length; i++) {
    if (page[i] === '{') depth += 1;
    else if (page[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        const src = page.slice(at, i + 1);
        assert.ok(
          !/:\s*(string|number|boolean|void|unknown)\b/.test(src),
          'the extracted drop block grew a TS annotation the harness does not strip — update this harness',
        );
        return src;
      }
    }
  }
  assert.fail(`the drop block for "${header}" is not brace-balanced`);
  return '';
}

/** The page's banner channel with React's setState dispatch: a function
 *  argument is applied to the CURRENT value (the functional form), anything
 *  else replaces it. Pre-fix the drop arms only ever use the replace arm. */
function makeBanner(): { read: () => string; setError: (v: unknown) => void } {
  let value = '';
  return {
    read: () => value,
    setError: (v: unknown) => {
      value = typeof v === 'function' ? (v as (prev: string) => string)(value) : String(v);
    },
  };
}

/** Drive the REAL parser through the page's send() skeleton: push chunks
 *  (running the shipped overflow guard on every result), and while !done
 *  flush and run the shipped tail guard. Returns what the banner channel
 *  ended holding, plus the streamed content and the done flag. */
function simulateSend(pushes: string[]): { banner: string; content: string; done: boolean } {
  const parse = createChatStreamParser();
  const banner = makeBanner();
  const evBlock = dropBlock('ev.dropped');
  const tailBlock = dropBlock('tail.dropped');
  const run = (src: string, ev: unknown, tail: unknown): void => {
    const env: Record<string, unknown> = {
      setError: banner.setError,
      combineDropReasons: seam['combineDropReasons'],
      DROP_OVERFLOW_REASON: seam['DROP_OVERFLOW_REASON'],
      DROP_TAIL_REASON: seam['DROP_TAIL_REASON'],
      ev,
      tail,
    };
    const names = Object.keys(env);
    const fn = new Function(...names, `"use strict";\n${src}\n`);
    fn(...names.map((n) => env[n]));
  };
  let content = '';
  let done = false;
  for (const chunk of pushes) {
    const ev = parse.push(chunk);
    if (ev.content) content += ev.content;
    run(evBlock, ev, undefined);
    if (ev.done) {
      done = true;
      break;
    }
  }
  if (!done) {
    const tail = parse.flush();
    if (tail.content) content += tail.content;
    run(tailBlock, undefined, tail);
    done = tail.done;
  }
  return { banner: banner.read(), content, done };
}

const JUNK = 'x'.repeat(MAX_LINE_CHARS + 1); // one un-terminated run over the cap
const GOOD = 'data: {"choices":[{"delta":{"content":"partial reply"}}]}\n';
const CUT = 'data: {"choices":[{"del'; // unterminated fragment that never parses

// ---- the defect arm: the ticket's exact double fault ----------------------

test('#279 double fault: an overflow drop followed by a flush-tail drop keeps BOTH reasons', () => {
  // A >1M-char un-terminated run mid-push raises the overflow drop (#140
  // path), the buffer resets, terminated lines still stream, and the stream
  // ends without [DONE] on an unparseable trailing fragment (#251 path).
  // Both handlers fire in ONE send; both must survive in the banner.
  const r = simulateSend([JUNK, GOOD + CUT]);
  assert.equal(r.done, false, 'the stream must end without [DONE] so the flush tail runs');
  assert.ok(r.content.includes('partial reply'), 'the terminated middle still streams');
  assert.ok(
    r.banner.includes(OVERFLOW_NEEDLE) && r.banner.includes(TAIL_NEEDLE),
    `reason A was LOST — the unconditional second setError replaced it; the banner holds only: ${r.banner}`,
  );
});

// ---- controls: single faults and repeats stay honest ----------------------

test('#279 single fault controls: each drop alone banners its own reason only', () => {
  const only = simulateSend([JUNK]); // overflow, clean EOF after: no tail drop
  assert.ok(only.banner.includes(OVERFLOW_NEEDLE), 'the overflow reason must show');
  assert.ok(!only.banner.includes(TAIL_NEEDLE), 'no tail drop happened — its reason must not appear');
  const cutOnly = simulateSend([CUT]); // tail drop only: no overflow
  assert.ok(cutOnly.banner.includes(TAIL_NEEDLE), 'the tail reason must show');
  assert.ok(!cutOnly.banner.includes(OVERFLOW_NEEDLE), 'no overflow happened — its reason must not appear');
});

test('#279 dedup: the same drop reason firing twice reads ONCE, never compounds', () => {
  // A pathological engine can raise the overflow drop repeatedly (every
  // >1M un-terminated run resets the buffer and re-arms the cap). The banner
  // must not print the same sentence N times — the join dedups identical
  // reasons. Pre-fix this passes by overwrite accident; a naive append
  // implementation kills it.
  const r = simulateSend([JUNK, JUNK, JUNK]);
  assert.equal(countOf(r.banner, OVERFLOW_NEEDLE), 1, `the overflow reason compounded: ${r.banner}`);
  assert.ok(!r.banner.includes(TAIL_NEEDLE), 'no tail drop happened');
});

// ---- wiring shape (the chatPolicy246 pattern) -----------------------------

test('#279 wiring: the drop class lives in the pure leaf and both guards ride it', () => {
  // chat.ts owns the class: both member texts and the join policy. A helper
  // that exists while a drop path bypasses it is theater — each guard must
  // set the banner through the join, in the functional form (the shape that
  // makes React batching safe), and neither guard may spell a bare literal
  // message anymore: one spelling per member, in the leaf.
  assert.match(leaf, /export const DROP_OVERFLOW_REASON =/, 'the overflow reason must be an exported constant of chat.ts (#279)');
  assert.match(leaf, /export const DROP_TAIL_REASON =/, 'the tail reason must be an exported constant of chat.ts (#279)');
  assert.match(leaf, /export function combineDropReasons\(/, 'the join policy must be an exported pure leaf of chat.ts (#279)');
  assert.match(page, /import \{[^}]*\bcombineDropReasons\b[^}]*\} from '\.\.\/chat';/, 'Chat.tsx must import combineDropReasons (#279)');
  assert.match(page, /import \{[^}]*\bDROP_OVERFLOW_REASON\b[^}]*\} from '\.\.\/chat';/, 'Chat.tsx must import DROP_OVERFLOW_REASON (#279)');
  assert.match(page, /import \{[^}]*\bDROP_TAIL_REASON\b[^}]*\} from '\.\.\/chat';/, 'Chat.tsx must import DROP_TAIL_REASON (#279)');
  const guards: [string, string][] = [
    ['ev.dropped', 'DROP_OVERFLOW_REASON'],
    ['tail.dropped', 'DROP_TAIL_REASON'],
  ];
  for (const [guard, constant] of guards) {
    const block = dropBlock(guard);
    assert.match(
      block,
      /setError\(\(\s*\w+\s*\)\s*=>\s*combineDropReasons\(/,
      `the ${guard} drop must set the banner through combineDropReasons in functional form — a bare setError lets a second same-send drop REPLACE this reason (#279)`,
    );
    assert.ok(block.includes(constant), `the ${guard} drop must carry the ${constant} class member (#279)`);
    assert.doesNotMatch(
      block,
      /setError\(\s*['"`]/,
      `the ${guard} drop must not spell a bare literal message anymore — the texts live in chat.ts (#279)`,
    );
  }
  assert.ok(!page.includes(OVERFLOW_NEEDLE), 'the overflow message must not keep a second spelling in the page (#279)');
  assert.ok(!page.includes('never parsed as a chat event'), 'the tail message must not keep a second spelling in the page (#279)');
});

test('#279 scope: accumulation is per-send — send() clears the banner before streaming', () => {
  // The join is scoped to ONE stream. Without the reset at the top of
  // send(), a later send would compound onto an earlier send's reasons —
  // the cross-send leak the per-send setError('') exists to prevent.
  assert.ok(page.includes("setError('')"), 'send() must clear the banner at start (#279)');
});

// ---- the join policy itself (rides with the fix) --------------------------

test('#279 combineDropReasons: empty passthrough, dedup, distinct join', () => {
  const join = seam['combineDropReasons'] as ((prev: string, next: string) => string) | undefined;
  assert.equal(typeof join, 'function', 'the pure leaf must exist (#279)');
  assert.equal(join!('', 'tail story'), 'tail story', 'an empty previous banner passes the reason through');
  assert.equal(join!('overflow story', ''), 'overflow story', 'an empty incoming reason keeps the banner');
  assert.equal(join!('same', 'same'), 'same', 'the identical reason reads ONCE — no compounding');
  assert.equal(join!('  padded  ', ' same '), 'padded same', 'whitespace trims before comparing');
  assert.equal(join!('A story.', 'B story.'), 'A story. B story.', 'distinct reasons join in arrival order, single space');
  // The shipped member texts join into one readable banner, not a stack.
  const a = seam['DROP_OVERFLOW_REASON'] as string;
  const b = seam['DROP_TAIL_REASON'] as string;
  const joined = join!(a, b);
  assert.ok(joined.startsWith(a) && joined.includes(b), 'the double-fault banner carries both members whole');
  assert.ok(joined.includes(`${a} ${b}`), 'the join point is a single space between the two sentences');
  assert.equal(join!(joined, a), joined, 'a later repeat of a reason already inside the banner does not compound');
});