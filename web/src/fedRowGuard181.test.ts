// Source pins for the #181 follow-up (end-of-run sweep). #181 made Rotate a
// two-step ConfirmButton, which stops an accidental single click — but the row
// already owned an in-flight guard (`withPending` / `pendingTags`, used by the
// enable Toggle) and neither ConfirmButton consulted it. So:
//
//  - arm → confirm → arm → confirm fired `rotate(p)` twice while the first
//    `adminRotatePeer` was still in flight. The rotated token is shown ONCE, so
//    the second response overwrote the first and an operator who had already
//    copied it was locked out with no way back. `remove(p)` had the same shape
//    (second delete → error toast over a peer that is already gone).
//  - the enable PATCH and a rotate/delete could be in flight for the same peer
//    at once: confirm Delete while a PATCH runs and the PATCH lands on a deleted
//    peer, toasting a spurious error after a successful delete.
//
// The fix routes both actions through the guard the component already has and
// disables every action on the row while any of them holds it — the shape the
// Keys page's servers cell already uses (#55/#180). Source-pinned, because the
// runner has no DOM: same seam as fedRotateConfirm181.test.ts.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const fed = src('./pages/AdminFederation.tsx');

// The Servers row's actions cell, anchored on the rotate call itself so the
// hub-connection cell above it (which also has an actions cell) cannot answer
// for it. Lazy: a missing shape must fail ONE test, not the whole file.
const actionsCell = (): string => {
  const at = fed.indexOf('rotate(p)');
  const start = fed.lastIndexOf('<td className="actions">', at);
  const end = fed.indexOf('</td>', at);
  assert.ok(at > 0 && start > 0 && end > at, 'the Servers row actions cell is still there to inspect');
  return fed.slice(start, end);
};

/** One ConfirmButton's own tag, addressed by its label. */
const buttonTag = (label: string): string => {
  const cell = actionsCell();
  const at = cell.indexOf(`label="${label}"`);
  assert.ok(at > 0, `the row still has a ${label} button`);
  const start = cell.lastIndexOf('<ConfirmButton', at);
  const end = cell.indexOf('/>', at);
  assert.ok(start > 0 && end > at, `the ${label} button tag is self-contained`);
  return cell.slice(start, end);
};

/** The row guard's own definition. */
const guardSrc = (): string => {
  const at = fed.indexOf('const peerBusy = ');
  assert.ok(at > 0, 'the row guard is still there to inspect');
  const end = fed.indexOf(';', at);
  assert.ok(end > at, 'the row guard still ends with a semicolon');
  return fed.slice(at, end);
};

test('#181 rotate runs inside the row guard — a second confirm cannot re-mint the token', () => {
  // The guard is what makes the double-confirm impossible rather than unlikely:
  // `disabled` blocks the arm and the confirm, and withPending's ref check is
  // synchronous, so even two clicks in one frame cannot start a second rotate
  // and overwrite the token that is shown only once.
  assert.match(
    buttonTag('Rotate token'),
    /onConfirm=\{\(\) => withPending\(`peer-\$\{p\.id\}-rotate`, \(\) => rotate\(p\)\)\}/,
    'rotate goes through withPending under its own namespaced tag',
  );
  assert.match(buttonTag('Rotate token'), /disabled=\{peerBusy\(p\.id\)\}/);
});

test('#181 delete runs inside the row guard — no second delete over a gone peer', () => {
  assert.match(
    buttonTag('Delete'),
    /onConfirm=\{\(\) => withPending\(`peer-\$\{p\.id\}-delete`, \(\) => remove\(p\)\)\}/,
    'delete goes through withPending under its own namespaced tag',
  );
  assert.match(buttonTag('Delete'), /disabled=\{peerBusy\(p\.id\)\}/);
});

test('#181 the in-flight tags stay namespaced per action and never collide with the toggle', () => {
  // `peer-${p.id}` belongs to the enable Toggle (hardening.test.ts pins it), so
  // the two actions needed their own tags — the same namespace as the arm keys
  // #181 introduced. A rotate that reused the toggle's tag would make the
  // toggle look dead while the token was being minted.
  const cell = actionsCell();
  assert.match(cell, /withPending\(`peer-\$\{p\.id\}-rotate`/, 'rotate holds its own tag');
  assert.match(cell, /withPending\(`peer-\$\{p\.id\}-delete`/, 'delete holds its own tag');
  assert.equal(
    (fed.match(/withPending\(`peer-/g) ?? []).length,
    3,
    'exactly the enable toggle + rotate + delete hold peer tags — nothing else may claim one',
  );
  assert.match(
    fed,
    /onChange=\{\(v\) => withPending\(`peer-\$\{p\.id\}`, \(\) => patch\(p\.id, v\)\)\}/,
    'the enable toggle keeps its own tag untouched',
  );
});

test('#181 one row guard covers every action on the row', () => {
  // The point of routing the actions through the guard is that they exclude each
  // other: a PATCH must not land on a peer a delete already removed, and a
  // rotate must not mint a token for a row that is being deleted. So the guard
  // reads all three tags, and every control on the row reads the guard.
  const guard = guardSrc();
  for (const tag of ['`peer-${id}`', '`peer-${id}-rotate`', '`peer-${id}-delete`']) {
    assert.ok(guard.includes(`pendingTags.has(${tag})`), `the guard reads the ${tag} tag`);
  }
  assert.equal(
    (fed.match(/disabled=\{peerBusy\(p\.id\)\}/g) ?? []).length,
    3,
    'the enable Toggle and both ConfirmButtons go inert together',
  );
});

test('#181 ConfirmButton.disabled really blocks the arm and the confirm', () => {
  // The whole fix leans on this prop reaching the DOM button: ConfirmButton has
  // no other gate, and an armed button that only looked disabled would still
  // fire on the second click.
  const ui = src('./components/ui.tsx');
  const fn = ui.slice(ui.indexOf('export function ConfirmButton'));
  assert.ok(fn.length > 0, 'ConfirmButton is still exported from ui.tsx');
  const button = fn.slice(fn.indexOf('<button'), fn.indexOf('onClick'));
  assert.match(button, /disabled=\{disabled\}/, 'the prop is wired to the button element');
});
