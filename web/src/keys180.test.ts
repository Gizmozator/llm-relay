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
  // The banner lives INSIDE the table branch: after the empty branch, before
  // the rows. Above the chain it would double-message with the bare-error
  // banner (the #115 single-message rule); below the rows it would not read.
  const banner = at(keys, 'Refresh failed — showing the last loaded keys', 'the stale-data banner');
  assert.ok(
    banner > at(keys, 'No API keys yet', 'the empty branch'),
    'the stale banner must not sit above the no-data branches',
  );
  assert.ok(
    banner < at(keys, 'view.rows.map', 'the key rows'),
    'the stale banner must be inside the branch that renders the rows',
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
  assert.ok(
    banner < at(keys, 'peers.data.map', 'the server-token rows'),
    'the peers stale banner must be inside the branch that renders the rows',
  );
  assert.match(
    keys,
    /Refresh failed — showing the last loaded server tokens: \{peers\.error\}\{' '\}\s*<button className="btn small" onClick=\{\(\) => peers\.reload\(\)\}>\s*Retry\s*<\/button>/,
  );
});
