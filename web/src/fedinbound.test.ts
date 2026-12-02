// Ticket #107: the Servers section is bidirectional — inbound attribution is
// the pure join in fedinbound.ts (tested for real), and the UI wiring (two
// labeled groups, honest empty states, the →/← count column) is source-pinned
// (the fed90.test.ts pattern: no DOM harness here, node --test only).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fedInboundIndex, inboundFromHub, inboundFromPeer, relayedToPeers, relayedViaConn } from './fedinbound.ts';
import type { Backend, CatalogModel } from './api.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

const backend = (id: number, base_url: string) => ({ id, base_url }) as unknown as Backend;
const model = (id: number, backend_id: number) => ({ id, backend_id }) as unknown as CatalogModel;

// ---------- hub side: peer://<peer-id> is the join ----------

test('#107 inboundFromPeer: rows on the peer://<id> backend, exact id only', () => {
  const backends = [
    backend(10, 'peer://7'), // terom's materialized backend on the hub
    backend(11, 'peer://8'), // another spoke
    backend(12, 'peer://p7'), // a PEERING LINK — disjoint id space, never peer 7
    backend(13, 'http://ollama:11434/v1'), // local capacity
    backend(14, 'hub://c1'), // pre-#24 shape, not a peer row
  ];
  const models = [
    model(100, 10),
    model(101, 10),
    model(200, 11),
    model(300, 12),
    model(400, 13),
    model(500, 14),
  ];
  assert.deepEqual(
    inboundFromPeer(7, models, backends).map((m) => m.id),
    [100, 101],
  );
  // A peer id that owns no backend (never pushed a catalog) is an honest empty.
  assert.deepEqual(inboundFromPeer(99, models, backends), []);
  // The link row must never attribute to the numerically-equal peer.
  assert.equal(inboundFromPeer(7, models, backends).some((m) => m.id === 300), false);
});

// ---------- spoke side: hub://c<conn> and the relayed peer://c<conn>.* ----------

test('#107 inboundFromHub: the hub’s own catalog on hub://c<conn>, exact conn only', () => {
  const backends = [
    backend(20, 'hub://c1'), // hub A's own catalog
    backend(21, 'hub://c12'), // a second hub — c1 must not swallow c12
    backend(22, 'hub://federation'), // pre-#24 row, keys to no connection
    backend(23, 'peer://c1.5'), // relayed spoke — not the hub's own
    backend(24, 'http://llama:8080/v1'),
  ];
  const models = [model(100, 20), model(200, 21), model(300, 22), model(400, 23), model(500, 24)];
  assert.deepEqual(
    inboundFromHub(1, models, backends).map((m) => m.id),
    [100],
  );
  assert.deepEqual(
    inboundFromHub(12, models, backends).map((m) => m.id),
    [200],
  );
});

test('#107 relayedViaConn: other spokes and partner links ride peer://c<conn>.<origin>', () => {
  const backends = [
    backend(30, 'peer://c1.5'), // another spoke's catalog relayed by conn 1
    backend(31, 'peer://c1.p7'), // a peering partner's catalog relayed by conn 1
    backend(32, 'peer://c12.5'), // conn 12 — the trailing dot keeps c1 from matching
    backend(33, 'peer://5'), // hub-side shape, never a spoke relay row
    backend(34, 'hub://c1'), // the hub's own — not relayed
  ];
  const models = [model(100, 30), model(200, 31), model(300, 32), model(400, 33), model(500, 34)];
  assert.deepEqual(
    relayedViaConn(1, models, backends).map((m) => m.id),
    [100, 200],
  );
  assert.deepEqual(
    relayedViaConn(12, models, backends).map((m) => m.id),
    [300],
  );
});

test('#107 joins are empty-safe (no catalog, no backends)', () => {
  assert.deepEqual(inboundFromPeer(1, [], []), []);
  assert.deepEqual(inboundFromHub(1, [], []), []);
  assert.deepEqual(relayedViaConn(1, [], []), []);
});

// ---------- hub side: the relayed-to-them union (#109) ----------

test('#109 relayedToPeers: union of the other peers’ rows, source-attributed', () => {
  const backends = [
    backend(10, 'peer://7'), // terom's materialized backend on the hub
    backend(11, 'peer://8'), // Shayan-PC
    backend(12, 'peer://9'), // a third spoke
    backend(13, 'peer://p7'), // a PEERING LINK — not a spoke row, never relayed as one
    backend(14, 'http://ollama:11434/v1'), // local capacity
  ];
  const models = [
    model(100, 10),
    model(101, 10),
    model(200, 11),
    model(300, 12),
    model(400, 13),
    model(500, 14),
  ];
  // For Shayan (8) the hub relays terom's and the third spoke's rows — each
  // tagged with the peer it materializes from (the chip names that source).
  const rows = relayedToPeers([7, 9], models, backends);
  assert.deepEqual(
    rows.map((r) => r.model.id),
    [100, 101, 300],
  );
  assert.deepEqual(
    rows.map((r) => r.originPeerId),
    [7, 7, 9],
  );
  // Self-exclusion is the caller's contract (catalogCtl.others excludes
  // exactly the destination): terom's rows are never relayed TO terom.
  assert.equal(relayedToPeers([8, 9], models, backends).some((r) => r.originPeerId === 7), false);
  // Peering-link and local rows never ride a spoke union.
  assert.equal(
    rows.some((r) => r.model.id === 400 || r.model.id === 500),
    false,
  );
});

test('#109 relayedToPeers is empty when no OTHER peer has inbound', () => {
  const backends = [backend(10, 'peer://7'), backend(11, 'http://ollama:11434/v1')];
  const models = [model(100, 10), model(200, 11)];
  // The only peer on the hub: nothing to relay to it, even though it shares.
  assert.deepEqual(relayedToPeers([], models, backends), []);
  // A peer id that never pushed a catalog contributes nothing.
  assert.deepEqual(relayedToPeers([99], models, backends), []);
  assert.deepEqual(relayedToPeers([7], [], []), []);
});

// ---------- the one-pass index (ocr round: per-row lookups must be map
// reads on a memoized index, not a full scan per row per render) ----------

test('#107 fedInboundIndex agrees with the per-lookup wrappers on every accessor', () => {
  const backends = [
    backend(10, 'peer://7'),
    backend(11, 'peer://p7'),
    backend(20, 'hub://c1'),
    backend(21, 'hub://c12'),
    backend(30, 'peer://c1.5'),
    backend(31, 'peer://c1.p7'),
    backend(32, 'peer://c12.5'),
    backend(33, 'peer://c1'), // no dot: never a relay row of conn 1
    backend(34, 'hub://federation'),
    backend(35, 'http://local:1/v1'),
    backend(36, 'peer://70'), // peer 70: a prefix join would bleed into peer 7
  ];
  const models = backends.map((b, i) => model(100 + i, b.id));
  const idx = fedInboundIndex(models, backends);
  for (const peerId of [7, 8, 99]) {
    assert.deepEqual(idx.fromPeer(peerId), inboundFromPeer(peerId, models, backends));
  }
  for (const connId of [1, 12, 99]) {
    assert.deepEqual(idx.fromHub(connId), inboundFromHub(connId, models, backends));
    assert.deepEqual(idx.relayedVia(connId), relayedViaConn(connId, models, backends));
  }
  // #109: the relayed-to-them union agrees with its wrapper too — same
  // buckets, same order, no second index.
  for (const ids of [[7], [7, 8], []]) {
    assert.deepEqual(idx.relayedTo(ids), relayedToPeers(ids, models, backends));
  }
  // Spot-check the shapes the equivalence would hide if BOTH sides drifted:
  assert.deepEqual(
    idx.fromPeer(7).map((m) => m.id),
    [100],
  );
  assert.deepEqual(
    idx.relayedVia(1).map((m) => m.id),
    [104, 105],
  );
  assert.deepEqual(idx.relayedVia(99), []);
  // peer 70 must not bleed into peer 7's union entry — exact ids only.
  assert.deepEqual(
    idx.relayedTo([7, 70]).map((r) => [r.model.id, r.originPeerId]),
    [
      [100, 7],
      [110, 70],
    ],
  );
  // A model whose backend is not in the list attributes to nothing.
  assert.deepEqual(fedInboundIndex([model(999, 42)], backends).fromPeer(42), []);
});

// ---------- the Servers / connections UI wiring (source pins) ----------

test('#107 the hub expand shows both directions with honest empty states', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The join is the memoized index, keyed per admin peer id (ocr round: one
  // index build per catalog/backends change, map reads per row).
  assert.match(fed, /useMemo\(\s*\(\) => fedInboundIndex\(/, 'the index is built once per data change');
  assert.match(fed, /\[models\.data, backends\.data\],/, 'keyed on the two loads only');
  assert.match(fed, /inboundIndex\.fromPeer\(p\.id\)/, 'hub rows join on FedPeer.id');
  // Two labeled groups, outbound first (the pre-existing list keeps its role).
  assert.match(fed, />Shared to them:<\/span>/);
  assert.match(fed, />Shared by them:<\/span>/);
  // Honest empties — neither direction may silently vanish when it is empty.
  assert.match(fed, /Nothing shared to this peer\./);
  assert.match(fed, /Nothing shared by this peer\./);
});

test('#107 the Shared column shows both counts once the join data is in', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // '2 → / 1 ←' once models+backends loaded; the bare outbound count while
  // they are not — a failed load must not read as "shares nothing back".
  assert.match(fed, /\$\{p\.shared_models\} → \/ \$\{inbound\.length\} ←/);
  assert.match(fed, /const inboundKnown = !!models\.data && !!backends\.data;/);
  // The header tooltip names both arrows.
  assert.match(fed, /→ models this hub shares with the peer/);
  assert.match(fed, /← models the peer shares with this hub/);
});

test('#107 the spoke connections table expands with the hub’s own + relayed rows', () => {
  const fed = src('./pages/AdminFederation.tsx');
  assert.match(fed, /inboundIndex\.fromHub\(c\.id\)/, 'spoke rows join on HubConnection.id');
  assert.match(fed, /inboundIndex\.relayedVia\(c\.id\)/, 'relayed rows join on the same connection');
  assert.match(fed, />Shared by this hub:<\/span>/);
  assert.match(fed, /Nothing shared by this hub yet\./);
  assert.match(fed, />Relayed through this hub:<\/span>/);
  // The spoke's backends load is no longer hub-only — the join needs it there.
  const backendsLoad = fed.slice(fed.indexOf('const backends = useLoad'));
  assert.match(backendsLoad.slice(0, 240), /curRole === 'standalone'/);
});

test('#109 the hub expand shows the relayed-to-them group, source-named', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The union is a read on the SAME memoized index — still exactly one
  // index build site, and only the open row pays the union walk.
  assert.match(fed, /inboundIndex\.relayedTo\(/);
  assert.match(fed, /expanded === p\.id[\s\S]{0,40}inboundIndex\.relayedTo\(/, 'only the expanded row builds the union');
  assert.equal((fed.match(/fedInboundIndex\(/g) ?? []).length, 1, 'one index build site');
  // Self-exclusion mirrors catalogCtl.others: every peer except the row —
  // and only ONLINE sources: a dead spoke's relay set is cleared server-side
  // (manager.go cats.set(peerID, nil)), so its lingering disabled rows must
  // never be claimed as "relayed to them".
  assert.match(fed, /\.filter\(\(o\) => o\.id !== p\.id && o\.online\)/);
  // Shown only when non-empty; the label; the chip tooltip names the source.
  assert.match(fed, /relayedTo\.length > 0 && \(/);
  assert.match(fed, />Relayed to them:<\/span>/);
  assert.match(fed, /relayed from \$\{peerNameById\.get\(originPeerId\)/);
  // The Shared column stays the share-list →/← counts: relayed is NOT
  // folded in (the #107 pin above holds the exact count expression).
  assert.doesNotMatch(fed, /relayedTo\.length\} ←/);
});

test('#107 ocr: the loading/error guard exists once, no nested ternary', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // One shared placeholder helper, used by both expandable rows via `?? (` —
  // the duplicated nested ternary is gone from both spots.
  assert.match(fed, /function catalogPlaceholder\(/);
  const uses = fed.match(/catalogPlaceholder\(models, backends\) \?\? \(/g) ?? [];
  assert.equal(uses.length, 2, 'both the peer-registry and the connections sub-row use it');
  const banners = fed.match(/Could not load the model catalog — shared list unavailable/g) ?? [];
  assert.equal(banners.length, 1, 'the failure copy lives in exactly one place');
  assert.equal(
    (fed.match(/!models\.data \|\| !backends\.data \?\(/g) ?? []).length,
    0,
    'no in-place nested-ternary guard remains',
  );
});

test('#107 ocr: expand controls are announced, not bare glyphs', () => {
  const fed = src('./pages/AdminFederation.tsx');
  assert.match(fed, /aria-expanded=\{expanded === p\.id\}/);
  assert.match(fed, /aria-expanded=\{expandedConn === c\.id\}/);
  assert.match(fed, /aria-label=\{`Show shared models for \$\{p\.name\}`\}/);
  assert.match(fed, /aria-label=\{`Show models shared by \$\{connLabel\(c\)\}`\}/);
  // The spoke hint names both groups the panel renders (shared + relayed).
  assert.match(fed, /title="Show which models this hub shares with you and what it relays onward"/);
});

test('#107 chips: outbound names the sharing mode, inbound names the wire name', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The shared chip renderer: outbound keeps the fed_visibility tooltip,
  // inbound shows the alias (the name the provider serves at home) — and
  // only when the alias is truthy, so a missing alias never renders
  // "their name: undefined".
  assert.match(fed, /`federation: \$\{m\.fed_visibility\}`/);
  assert.match(fed, /m\.alias && m\.alias !== m\.name/);
  assert.match(fed, /`their name: \$\{m\.alias\}`/);
});

test('#113 the inbound chip renders a provider-offline row visibly', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // Strict === false: absent (old provider payload, or a local row) must
  // stay silent-online; only an explicit offline stamp renders.
  assert.match(fed, /m\.fed_provider_online === false/);
  assert.match(fed, /\{providerOffline && <span className="dim"> \(offline\)<\/span>\}/);
  assert.match(fed, /the provider reports this engine offline/);
  // ocr #113: the note COMPOSES with the base tooltip, never replaces it
  // (merged form: #109's title-override base + #113's offline note).
  assert.match(fed, /`\$\{base\} — \$\{offlineNote\}`/);
  // The payload field is optional: undefined = no claim = assume online.
  assert.match(src('./api.ts'), /fed_provider_online\?: boolean/);
});
