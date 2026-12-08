// Ticket #188 (sweep follow-up): the Keys page now polls, so a failing
// `/api/keys` tick is reachable in EVERY branch of the key-list chain — including
// the all-revoked one. That branch used to render only
// "No active keys — all N of your keys are revoked." while the list it counts
// could no longer be verified, and `usePoll` swallows the rejection by design,
// so there was no toast either: the failure was invisible. The in-code note at
// that branch recorded exactly this debt and its payment shape — hoist one banner
// above the chain, gated on `keys.error && keys.data && keys.data.length > 0`,
// and delete the in-table copy so it cannot double-message. This file pins the
// debt as paid.
//
// The runner has no DOM (node --test, no JSX), so the proof is a decision table:
// the branch gates are read out of the shipped source and evaluated over every
// reachable state, which is what the render actually decides.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const keys = src('./pages/Keys.tsx');

/** Index of `needle`, failing with a named message instead of a bare -1. */
const at = (s: string, needle: string, what: string): number => {
  const i = s.indexOf(needle);
  assert.ok(i >= 0, `expected ${what} to be present: ${needle}`);
  return i;
};

/** The one refresh-failure sentence for the key list. */
const STALE = 'Refresh failed — showing the last loaded keys';

/** The chain's own gates, as the source writes them (#180's two-case split). */
const G_LOADING = 'keys.loading && !keys.data';
const G_BARE = 'keys.error && (!keys.data || keys.data.length === 0)';
const G_EMPTY = '!keys.data || keys.data.length === 0';
const G_FOLDED = 'view.allHidden';

/** Where the ternary chain starts. */
const chainStart = (): number => at(keys, `{${G_LOADING} ? (`, 'the key-list ternary chain');

/**
 * The stale-data banner as it is written: its gate (the `{ … && (` that opens
 * it) and whether it sits ABOVE the chain. Position is part of the behaviour —
 * a banner inside the table branch is not rendered for the folded branch, which
 * is the whole defect — so the model below refuses to count one that is not
 * hoisted.
 */
const staleNote = (): { gate: string; aboveChain: boolean } => {
  const banner = at(keys, STALE, 'the stale-data banner');
  const open = keys.lastIndexOf('&& (', banner);
  assert.ok(open > 0, 'the stale banner is rendered by a gated expression');
  const start = keys.lastIndexOf('{', open);
  assert.ok(start > 0, 'the gate is a JSX expression');
  return { gate: keys.slice(start + 1, open).trim(), aboveChain: banner < chainStart() };
};

interface State {
  loading: boolean;
  error: string | null;
  data: unknown[] | null;
  allHidden: boolean;
}

/** Evaluate one gate expression against a state (the page's own expressions). */
const gate = (expr: string, s: State): boolean =>
  new Function(
    'keys',
    'view',
    `return (${expr});`,
  )({ loading: s.loading, error: s.error, data: s.data }, { allHidden: s.allHidden }) as boolean;

interface Surfaces {
  stale: boolean;
  loading: boolean;
  bare: boolean;
  empty: boolean;
  folded: boolean;
  table: boolean;
}

/** What the panel shows for a state: the hoisted banner, plus one chain branch. */
const render = (s: State): Surfaces => {
  const note = staleNote();
  const out: Surfaces = {
    stale: note.aboveChain && gate(note.gate, s),
    loading: false,
    bare: false,
    empty: false,
    folded: false,
    table: false,
  };
  if (gate(G_LOADING, s)) out.loading = true;
  else if (gate(G_BARE, s)) out.bare = true;
  else if (gate(G_EMPTY, s)) out.empty = true;
  else if (gate(G_FOLDED, s)) out.folded = true;
  else out.table = true;
  return out;
};

const KEY = { id: 1 };
const STATES: State[] = [];
for (const loading of [false, true]) {
  for (const error of [null, 'boom']) {
    for (const data of [null, [], [KEY]]) {
      for (const allHidden of [false, true]) {
        STATES.push({ loading, error, data, allHidden });
      }
    }
  }
}
const label = (s: State): string =>
  `loading=${s.loading} error=${s.error} data=${s.data === null ? 'null' : `[${s.data.length}]`} allHidden=${s.allHidden}`;

test('#188 a failed keys reload while every key is revoked renders a visible failure surface', () => {
  // The unreachable state the poll created: the poll's tick fails, useLoad keeps
  // the rows, every key is revoked so the chain lands on the folded branch, and
  // usePoll swallows the rejection — so the banner is the only report there is.
  const r = render({ loading: false, error: 'boom', data: [KEY], allHidden: true });
  assert.ok(r.folded, 'the folded count is still what the branch shows');
  assert.ok(
    r.stale,
    'a failed reload while all keys are revoked rendered nothing at all — the folded count asserted a number the page cannot verify',
  );
  // Same for the table branch: one banner covers both from above the chain.
  assert.ok(render({ loading: false, error: 'boom', data: [KEY], allHidden: false }).stale);
});

test('#188 the hoisted banner and the bare-error banner can never both render', () => {
  // The #115 single-message rule the old note said the data guard was buying:
  // the bare banner only renders with nothing to show, the hoisted one only
  // with something to show. Checked over every state, not asserted in prose.
  for (const s of STATES) {
    const r = render(s);
    assert.ok(
      !(r.stale && r.bare),
      `${label(s)}: both the hoisted refresh banner and the bare-error banner rendered`,
    );
    assert.ok(
      !(r.stale && r.empty),
      `${label(s)}: the refresh banner rendered over "No API keys yet"`,
    );
    assert.ok(
      !(r.stale && r.loading),
      `${label(s)}: the refresh banner rendered over the loading spinner`,
    );
    if (r.stale) {
      assert.ok(
        s.data !== null && s.data.length > 0,
        `${label(s)}: the refresh banner promises retained rows there are none of`,
      );
    }
  }
});

test('#188 the hoisted banner keeps the data guard that keeps it single', () => {
  // Shape pin behind the table above: the guard is `keys.error` AND a non-empty
  // retained list. Gating on `keys.error` alone is the mutation this catches.
  const g = staleNote().gate;
  assert.match(g, /^keys\.error && /, 'the banner is gated on the load error');
  assert.match(
    g,
    /keys\.data && keys\.data\.length > 0/,
    'the gate needs retained data — without it the bare-error banner is double-messaged (#115)',
  );
});

test('#188 the stale-data note exists exactly once, above the chain', () => {
  // The in-table copy has to go: hoisted + in-table is the same sentence twice
  // over one table. And it must be above the chain, or the folded branch never
  // sees it — which was the whole point of hoisting.
  assert.equal(
    keys.split(STALE).length - 1,
    1,
    'the refresh-failure note appears once — a leftover in-table copy double-messages',
  );
  const banner = at(keys, STALE, 'the stale-data banner');
  const chain = chainStart();
  assert.ok(banner < chain, 'the banner must sit above the ternary chain, not inside a branch');
  const section = keys.lastIndexOf('<section className="panel">', chain);
  assert.ok(
    banner > section,
    'the banner belongs to the key-list panel, above its chain — not to another section',
  );
  // Belt for a re-added in-table copy wearing different words: nothing inside
  // the chain, from the folded branch down to the rows, may raise a banner.
  const folded = at(keys, 'No active keys — all', 'the folded branch');
  assert.ok(
    !/<Banner>/.test(keys.slice(folded, at(keys, 'view.rows.map', 'the key rows'))),
    'a second banner inside the chain double-messages the hoisted one (#115)',
  );
});

test('#180 the hoisted banner still names the error and carries the retry', () => {
  // The #180 contract survives the move: the failure is named and re-tried from
  // where the operator reads it.
  const banner = at(keys, STALE, 'the stale-data banner');
  assert.match(
    keys.slice(banner, banner + 400),
    /Refresh failed — showing the last loaded keys: \{keys\.error\}\{' '\}\s*<button className="btn small" onClick=\{\(\) => keys\.reload\(\)\}>\s*Retry\s*<\/button>/,
  );
});

test('#180 the bare-error branch still owns the no-data case', () => {
  // What the hoisted banner must NOT take over: with nothing loaded, the chain's
  // first banner is the report, and the folded/empty branches stay clean.
  assert.match(keys, new RegExp(G_BARE.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')));
  assert.ok(
    !gate(G_BARE, { loading: false, error: 'boom', data: [KEY], allHidden: false }),
    'the bare banner must not fire while rows are retained',
  );
  const clean = render({ loading: false, error: null, data: [KEY], allHidden: true });
  assert.ok(clean.folded && !clean.stale, 'a healthy folded view says nothing about failures');
});
