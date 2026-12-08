// #210: the two pages #206 left behind name their periods too.
//
// #206 named the 10 s health poll (`HEALTH_POLL_MS`) but its sweep covered
// four pages; `Keys` and `AdminFederation`'s cheap group still hand-copied
// `10_000`, so the knob was only half-named — retuning the health poll meant
// editing the constant AND remembering those two. And the Federation page's
// stats leg (60 s) is a genuinely DIFFERENT knob: it was chosen against the
// 30 s default request timeout (#188), so it gets its own exported name whose
// comment records that relationship instead of being folded in.
//
// The teeth are #206's, applied to the two new pages: the pin parses the real
// `usePoll(...)` calls and reads the PERIOD SLOT, so a page that declares a
// local `const LOCAL = 10_000` and passes that dies even though the digits —
// and the text `HEALTH_POLL_MS` elsewhere in the file — are unchanged.
// `fedPollSplit188.test.ts` is updated in the same change: its harness now
// injects the real constants into the executed statements, and its cadence pin
// reads the period slots instead of matching digits anywhere in the file.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { HEALTH_POLL_MS, FED_STATS_POLL_MS } from './usePoll.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

/** The argument list of every `usePoll(` call in a body, paren-balanced
 *  (same extraction as `pollPeriod206.test.ts`). */
function pollArgs(body: string): string[] {
  const out: string[] = [];
  const needle = 'usePoll(';
  for (let at = body.indexOf(needle); at >= 0; at = body.indexOf(needle, at + needle.length)) {
    const open = at + needle.length;
    let depth = 1;
    let i = open;
    for (; i < body.length && depth > 0; i++) {
      if (body[i] === '(') depth += 1;
      else if (body[i] === ')') depth -= 1;
    }
    out.push(body.slice(open, i - 1));
  }
  return out;
}

/** Split one argument list on its top-level commas. */
function topArgs(args: string): string[] {
  const out: string[] = [];
  let depth = 0;
  let start = 0;
  for (let i = 0; i < args.length; i++) {
    const c = args[i];
    if (c === '(' || c === '[' || c === '{') depth += 1;
    else if (c === ')' || c === ']' || c === '}') depth -= 1;
    else if (c === ',' && depth === 0) {
      out.push(args.slice(start, i).trim());
      start = i + 1;
    }
  }
  out.push(args.slice(start).trim());
  return out;
}

/** Every period slot the page passes to `usePoll`, in source order. */
function periodsOf(page: string): string[] {
  return pollArgs(src(page))
    .map((a) => topArgs(a)[1] ?? '')
    .filter((p) => p.length > 0);
}

test('#210 the shared period is unchanged and the stats cadence is its own 60 s', () => {
  assert.equal(HEALTH_POLL_MS, 10_000, 'naming the last two pages must not retune the health poll');
  assert.equal(FED_STATS_POLL_MS, 60_000, 'the ledger cadence must stay at the shipped 60 s');
});

test('#210 the stats cadence has its own name, and its comment records the timeout it answers to', () => {
  // The value is not a preference: it sits ABOVE the 30 s default request
  // timeout so a slow aggregate has finished before its own next tick lands
  // (#188). The name and the comment are what stop a later retune from
  // folding it into HEALTH_POLL_MS or "tidying" it down to match.
  const hook = src('./usePoll.ts');
  const at = hook.indexOf('export const FED_STATS_POLL_MS');
  assert.ok(at > 0, 'the stats cadence no longer has its own exported constant (#210)');
  const docStart = hook.lastIndexOf('/**', at);
  assert.ok(docStart >= 0 && docStart < at, 'the stats cadence has no doc comment');
  const doc = hook.slice(docStart, at);
  assert.match(doc, /30\s*s|30-second|30 second/, 'the comment must name the 30 s request timeout it was chosen against');
  assert.match(doc, /timeout/i, 'the comment must say WHY the cadence relates to the timeout');
  assert.ok(
    !/HEALTH_POLL_MS\s*=/.test(doc),
    'the stats cadence was folded into HEALTH_POLL_MS — two knobs became one (#210)',
  );
});

test('#210 Keys polls at the shared health period', () => {
  const page = './pages/Keys.tsx';
  assert.match(
    src(page),
    /import\s*\{[^}]*\bHEALTH_POLL_MS\b[^}]*\}\s*from '\.\.\/usePoll'/,
    `${page} must import the shared period from the hook module`,
  );
  const periods = periodsOf(page);
  assert.deepEqual(periods, ['HEALTH_POLL_MS'], `${page} polls at ${JSON.stringify(periods)} — only the shared constant may sit in the period slot (#210)`);
});

test('#210 AdminFederation polls the cheap group at the shared period and the ledger at its own', () => {
  const page = './pages/AdminFederation.tsx';
  const body = src(page);
  assert.match(
    body,
    /import\s*\{[^}]*\bHEALTH_POLL_MS\b[^}]*\}\s*from '\.\.\/usePoll'/,
    `${page} must import the shared period from the hook module`,
  );
  assert.match(
    body,
    /import\s*\{[^}]*\bFED_STATS_POLL_MS\b[^}]*\}\s*from '\.\.\/usePoll'/,
    `${page} must import the named stats cadence from the hook module`,
  );
  const periods = periodsOf(page);
  assert.deepEqual(
    [...periods].sort(),
    ['FED_STATS_POLL_MS', 'HEALTH_POLL_MS'],
    `${page} polls at ${JSON.stringify(periods)} — the cheap group and the ledger each take a named cadence, and nothing hand-copied (#210)`,
  );
});