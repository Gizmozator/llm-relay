// #180 follow-up (end-of-run sweep): converting the servers-row Rotate to a
// ConfirmButton gave it an in-flight label ('Rotating…') but left the sibling
// Delete with a static label="Delete". A disabled ConfirmButton renders its
// label verbatim (components/ui.tsx: {armed ? 'Confirm?' : label}, and the arm
// goes inert when the row guard lands because the guard rides the arm's
// identity — #181 through #197), so during a delete round-trip BOTH
// buttons sat greyed with idle labels and the operator could not tell which
// action held the row — even though the guard map already records it, and the
// row-guard comment says the map exists "for button labels". The Delete label
// must read the guard too, the same idiom as the rotate line.
//
// No DOM harness here (node --test only), so the invariant is source-pinned —
// the same seam as keys180.test.ts.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const keys = src('./pages/Keys.tsx');

/** The servers-row Delete ConfirmButton block (the one wired to deletePeer). */
const peerDeleteBlock = (): string => {
  const at = keys.indexOf('onConfirm={() => deletePeer(p.id)}');
  assert.ok(at > 0, 'the servers-row Delete button is still present to inspect');
  const start = keys.lastIndexOf('<ConfirmButton', at);
  const end = keys.indexOf('/>', at);
  assert.ok(start >= 0 && end > at, 'the Delete button is a self-contained ConfirmButton');
  return keys.slice(start, end);
};

test('#180 the servers-row Delete shows an in-flight label while the delete runs', () => {
  const block = peerDeleteBlock();
  assert.match(
    block,
    /label=\{pending\[`peer-\$\{p\.id\}`\] === 'delete' \? 'Deleting…' : 'Delete'\}/,
    'the Delete label must derive from the row guard, same idiom as Rotate',
  );
  assert.doesNotMatch(
    block,
    /label="Delete"/,
    'the Delete label must not be a static string that hides the in-flight state',
  );
});

test('#180 the guard-derived Delete label keeps the row guard and the arm identity', () => {
  // The label change must not disturb the two things that make the row safe:
  // one action per row (disabled) and a per-action arm identity (#55 / #148,
  // #197: the identity is what the arm is labelled with now).
  const block = peerDeleteBlock();
  assert.match(block, /disabled=\{pending\[`peer-\$\{p\.id\}`\] !== undefined\}/);
  assert.match(block, /identity=\{confirmKey\('delete', pending\[`peer-\$\{p\.id\}`\]\)\}/);
});
