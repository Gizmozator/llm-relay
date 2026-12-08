// Ticket #180 — three defects on the Keys page: a failed refresh replaced the
// whole table, "Rotate token" invalidated a live credential on one click, and
// the spoke "Last seen" cell was a frozen relative time with no absolute
// reading. No DOM harness here (node --test only), so the invariants are
// source-pinned — the same seam as hardening.test.ts / staleNote115.test.ts.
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

// ── 1. a failed refresh keeps the rows ──────────────────────────────────────

test('#180 a failed keys refresh gates on error && !data, not on error alone', () => {
  // The bare-error branch may only replace the panel when there is nothing to
  // show. Testing `keys.error` first (the old order) threw away the retained
  // rows on one network blip — the inverse of Models/Users/AdminModels.
  assert.match(keys, /keys\.error && \(!keys\.data \|\| keys\.data\.length === 0\)/);
  assert.doesNotMatch(
    keys,
    /:\s*keys\.error\s*\?/,
    'the keys error branch must not be tested before the no-data check',
  );
});

test('#180 the retained keys table says the data is stale and offers a retry', () => {
  // The banner names the failure and carries the retry. WHERE it lives changed
  // when #188's poll landed: the note in the folded branch asked for exactly
  // this — one copy hoisted above the ternary chain, gated on retained data, so
  // it covers the folded branch and the table branch instead of one per branch.
  // The position rule is therefore "above the chain, exactly once"; the gate and
  // the mutual exclusion with the bare-error banner (the #115 single-message
  // rule this position used to guard alone) are pinned in
  // keysRefreshStale188.test.ts.
  const banner = at(keys, 'Refresh failed — showing the last loaded keys', 'the stale-data banner');
  assert.ok(
    banner < at(keys, '{keys.loading && !keys.data ? (', 'the key-list ternary chain'),
    'the stale banner is hoisted above the chain so the all-revoked branch is covered too (#188)',
  );
  assert.ok(
    banner < at(keys, 'view.rows.map', 'the key rows'),
    'the stale banner reads above the rows it calls stale',
  );
  assert.equal(
    keys.split('Refresh failed — showing the last loaded keys').length - 1,
    1,
    'exactly one copy — a leftover in-table note double-messages the hoisted one (#115)',
  );
  assert.match(
    keys,
    /Refresh failed — showing the last loaded keys: \{keys\.error\}\{' '\}\s*<button className="btn small" onClick=\{\(\) => keys\.reload\(\)\}>\s*Retry\s*<\/button>/,
    'the banner names the error and carries the Retry affordance (the AdminModels shape)',
  );
});

test('#180 the server-token table keeps its rows on a failed refresh too', () => {
  assert.match(keys, /peers\.error && \(!peers\.data \|\| peers\.data\.length === 0\)/);
  assert.doesNotMatch(
    keys,
    /:\s*peers\.error\s*\?/,
    'the peers error branch must not be tested before the no-data check',
  );
  const banner = at(
    keys,
    'Refresh failed — showing the last loaded server tokens',
    'the peers stale-data banner',
  );
  // The peers note stays inside its own branch: the token table has no folded
  // branch, so the one branch that can show stale rows carries its own note and
  // hoisting above the empty branch would fire with no rows to stale (#115).
  // The key table differs on purpose — #188 made its all-revoked branch
  // reachable, which is why that one is hoisted.
  assert.ok(
    banner > at(keys, 'No server tokens yet', 'the peers empty branch'),
    'the peers stale banner must not sit above the no-data branches',
  );
  assert.ok(
    banner < at(keys, 'peers.data.map', 'the server-token rows'),
    'the peers stale banner must be inside the branch that renders the rows',
  );
  assert.match(
    keys,
    /Refresh failed — showing the last loaded server tokens: \{peers\.error\}\{' '\}\s*<button className="btn small" onClick=\{\(\) => peers\.reload\(\)\}>\s*Retry\s*<\/button>/,
  );
});

// ── 2. rotating a live token is a two-step action ───────────────────────────

/** The Rotate ConfirmButton's own JSX block, from its tag to its close. */
const rotateBlock = (): string => {
  const i = at(keys, "'Rotating…'", 'the rotate in-flight label');
  const start = keys.lastIndexOf('<ConfirmButton', i);
  const end = keys.indexOf('/>', i);
  assert.ok(start >= 0 && end > i, 'rotate must be a ConfirmButton, not a one-click button');
  return keys.slice(start, end);
};

test('#180 Rotate token arms before it invalidates the live credential', () => {
  // A single click used to kill the token: the peer's tunnel dropped and could
  // not reconnect until its owner was handed the replacement. Nothing may call
  // rotatePeer outside the confirm path.
  assert.doesNotMatch(
    keys,
    /onClick=\{\(\) => rotatePeer\(/,
    'rotate must not fire from a plain onClick',
  );
  const block = rotateBlock();
  assert.match(
    block,
    /label=\{pending\[`peer-\$\{p\.id\}`\] === 'rotate' \? 'Rotating…' : 'Rotate token'\}/,
  );
  assert.match(block, /disabled=\{pending\[`peer-\$\{p\.id\}`\] !== undefined\}/);
  assert.match(block, /onConfirm=\{\(\) => rotatePeer\(p\.id, p\.name\)\}/);
  // Arm must not survive the row guard landing (the guard rides the arm's
  // identity — #181 through #197), and the namespace is per action so no other
  // button can inherit the arm.
  assert.match(block, /identity=\{confirmKey\('rotate', pending\[`peer-\$\{p\.id\}`\]\)\}/);
});

test('#180 the rotate confirm names the blast radius', () => {
  // The PeeringSection rotate is the reference: the title says what breaks and
  // who has to act, so the click is informed rather than merely confirmed.
  const block = rotateBlock();
  assert.match(block, /title="[^"]*invalidates the current token[^"]*"/);
  assert.match(block, /tunnel drops/);
  assert.match(block, /until its owner is given the new token/);
});

// ── 3. "Last seen" is readable as an absolute instant ───────────────────────

test('#180 the spoke Last seen cell carries the absolute instant as a tooltip', () => {
  // fmtAgo is computed once per render and this page did not poll when #180
  // landed, so "3 h ago" sat next to an online spoke for the whole session.
  // The relative text stays (it is the useful one); the tooltip gives the
  // exact moment — the AdminFederation servers table shape for the same
  // field. (#188 has since given this page a poll, so the relative text now
  // ages on its own; the tooltip is still what makes the instant readable.)
  assert.match(
    keys,
    /<td className="nowrap" title=\{p\.last_seen \? fmtDateTime\(p\.last_seen\) : undefined\}>\s*\{p\.last_seen \? fmtAgo\(p\.last_seen\) : 'never'\}\s*<\/td>/,
  );
});
