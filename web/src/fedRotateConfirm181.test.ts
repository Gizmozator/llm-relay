// Source pins for #181 — rotating a peer's token on the admin Federation page
// is a credential kill: the peer's tunnel drops immediately and it cannot
// reconnect until its owner pastes the new token. A single click must not do
// that (the same class the Keys page and the peering drawer already guard), so
// the button is a two-step ConfirmButton that names the blast radius. Same
// idiom as staleNote115.test.ts: read the source, fail the suite when the
// invariant disappears.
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

// The rotate button's own tag (the one carrying label="Rotate token").
const rotateTag = (): string => {
  const cell = actionsCell();
  const label = cell.indexOf('label="Rotate token"');
  assert.ok(label > 0, 'the row still has a Rotate token button');
  const start = cell.lastIndexOf('<ConfirmButton', label);
  const end = cell.indexOf('/>', label);
  assert.ok(start > 0 && end > label, 'the rotate button tag is self-contained');
  return cell.slice(start, end);
};

test('#181 rotating a server token needs a second click', () => {
  assert.match(
    actionsCell(),
    /<ConfirmButton[\s\S]*?label="Rotate token"/,
    'Rotate token is a two-step ConfirmButton, like the peering equivalent',
  );
  assert.doesNotMatch(
    actionsCell(),
    /<button[\s\S]*?rotate\(/,
    'a plain one-click button must not sit beside the confirming Delete',
  );
});

test('#181 the arm explains what rotating costs the peer', () => {
  // The point of the title is the blast radius, not the mechanics: an operator
  // who reads it must know the peer drops now and stays out until its owner
  // acts. Same shape as the peering Rotate's title.
  const title = /title="([^"]*)"/.exec(rotateTag())?.[1] ?? '';
  assert.ok(title.length > 0, 'the rotate button carries a hover title');
  assert.match(title, /tunnel|channel/i, 'names the live channel it drops');
  assert.match(title, /reconnect/i, 'names that the peer is locked out');
  assert.match(title, /new token/i, 'names what ends the lockout');
});

test('#181 the two arms are namespaced per action and die when the guard lands', () => {
  // ConfirmButton keeps its arm in its own fiber, and a fiber is reused by key
  // or by index, so since #197 the arm carries the identity it was armed for.
  // The Servers rows are keyed by peer id (<Fragment key={p.id}>), so a poll
  // cannot hand one row's arm to another row, and the action prefix keeps the two
  // arms in one cell disjoint — the #148 shape from the Keys page (Revoke and
  // Delete share one cell and the live→revoked swap handed an armed Revoke to the
  // Delete button). The guard state rides the identity too: `disabled` gates the
  // click but leaves an existing arm armed, so an identity that ignored the
  // guard let one click fire the action after the guard lifted. The property
  // itself (identities differ per guard state, evaluated) is pinned in
  // fedArmGuard181.test.ts; this pin keeps the shape visible next to the gate it
  // protects.
  const cell = actionsCell();
  assert.match(
    cell,
    /identity=\{confirmKey\('rotate', peerBusy\(p\.id\) \? 'busy' : undefined\)\}/,
    'the rotate arm identity carries its own action and the row guard',
  );
  assert.match(
    cell,
    /identity=\{confirmKey\('delete', peerBusy\(p\.id\) \? 'busy' : undefined\)\}/,
    'the delete arm identity is namespaced so the two arms stay disjoint',
  );
});

test('#181 confirming still does exactly what the old click did', () => {
  // The gate is the only change: same handler, same mint-once modal.
  assert.match(fed, /const rotate = async \(p: FedPeer\) => \{/);
  assert.match(fed, /api\.adminRotatePeer\(p\.id\)/);
  assert.match(fed, /setRotateToken\(\{ name: p\.name, token: r\.token \}\)/);
});

test('#181 both admin rotate doors now ask', () => {
  // The peering drawer already did this; the federation registry was the one
  // left behind. If either regresses to one click, say so.
  //
  // The pattern has to require the COMPONENT, not the words: `label="Rotate"`
  // and a `title` are what a plain one-click `<button>` can copy verbatim, and a
  // relaxed `label="Rotate"\s+title="` stayed green when the drawer's Rotate was
  // demoted to exactly that. `[^>]*` cannot step out of the tag, so the label
  // and the title must belong to this `<ConfirmButton>` — and the bound keeps a
  // far-away ConfirmButton from answering for a nearby button.
  const peering = src('./components/PeeringSection.tsx');
  assert.match(
    peering,
    /<ConfirmButton\b[^>]*\blabel="Rotate"[^>]*\btitle="[^"]{10,}"/,
    'peering Rotate is still a ConfirmButton that confirms and explains itself',
  );
  assert.match(
    rotateTag(),
    /^<ConfirmButton[\s\S]*\btitle="/,
    'federation Rotate confirms and explains itself',
  );
});
