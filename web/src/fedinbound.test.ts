// Ticket #107: the Servers section is bidirectional — inbound attribution is
// the pure join in fedinbound.ts (tested for real), and the UI wiring (two
// labeled groups, honest empty states, the →/← count column) is source-pinned
// (the fed90.test.ts pattern: no DOM harness here, node --test only).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { inboundFromHub, inboundFromPeer, relayedViaConn } from './fedinbound.ts';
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

// ---------- the Servers / connections UI wiring (source pins) ----------

test('#107 the hub expand shows both directions with honest empty states', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The join is the tested helper, keyed by the admin peer id.
  assert.match(fed, /inboundFromPeer\(\s*p\.id,/, 'hub rows join on FedPeer.id');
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
  assert.match(fed, /inboundFromHub\(c\.id,/, 'spoke rows join on HubConnection.id');
  assert.match(fed, /relayedViaConn\(c\.id,/, 'relayed rows join on the same connection');
  assert.match(fed, />Shared by this hub:<\/span>/);
  assert.match(fed, /Nothing shared by this hub yet\./);
  assert.match(fed, />Relayed through this hub:<\/span>/);
  // The spoke's backends load is no longer hub-only — the join needs it there.
  const backendsLoad = fed.slice(fed.indexOf('const backends = useLoad'));
  assert.match(backendsLoad.slice(0, 240), /curRole === 'standalone'/);
});

test('#107 chips: outbound names the sharing mode, inbound names the wire name', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The shared chip renderer: outbound keeps the fed_visibility tooltip,
  // inbound shows the alias (the name the provider serves at home).
  assert.match(fed, /`federation: \$\{m\.fed_visibility\}`/);
  assert.match(fed, /`their name: \$\{m\.alias\}`/);
});
