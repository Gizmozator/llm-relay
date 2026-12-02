// Ticket #116 source pins: the hub admin's door over borrowed (spoke-sourced)
// model rows. The server enforces the door (internal/api door + store
// UpdateFedBorrowedPatch); these pins keep the UI honest about it: only
// hub-side peer:// rows open, the share select never offers 'owner' there,
// the allowlist names PEERS (never users), and the Enabled switch is real
// on those rows. Same read-the-source pattern as adminModels.test.ts.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#116 the door opens only on hub-side peer:// rows', () => {
  const am = src('./pages/AdminModels.tsx');
  // The predicate is hub-role AND peer:// backend — a spoke-side hub://c or
  // peer://c… row never opens the door, and a hub whose backend list has not
  // landed fails closed (empty set → no door).
  assert.match(
    am,
    /const hubBorrowed = \(m: CatalogModel\) => fedIsHub === true && peerBackendIds\.has\(m\.backend_id\);/,
  );
  assert.match(am, /b\.base_url\.startsWith\('peer:\/\/'\)/);
  // Hub role comes from the live role feed, not a guess.
  assert.match(am, /const fedIsHub = fedRole\.data\?\.role === 'hub';/);
});

test('#116 the borrowed Share select never offers owner', () => {
  const am = src('./pages/AdminModels.tsx');
  // 'owner' is user-derived; the server refuses it on a borrowed row, so the
  // picker must not offer it.
  assert.match(am, /const BORROWED_SHARES = FED_VISIBILITIES\.filter\(\(v\) => v !== 'owner'\);/);
  const helper = am.slice(am.indexOf('function shareValue'), am.indexOf('// ---------- model details drawer'));
  assert.match(helper, /BORROWED_SHARES\.map/);
});

test('#116 the borrowed allowlist names peers and commits the paired patch', () => {
  const am = src('./pages/AdminModels.tsx');
  // The peer list is loaded only on a hub (a spoke has no peer rows to pick).
  assert.match(am, /fedIsHub \? api\.adminPeers\(\)\.then\(\(r\) => r\.peers\)/);
  // The picker row renders only on a borrowed row in allowlist mode, and
  // every commit re-sends the PAIRED patch (fed_visibility + fed_peer_ids —
  // the server rule is that allowlist never arrives without the mode).
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  assert.match(drawer, /hubBorrowed && m\.fed_visibility === 'allowlist'/);
  assert.match(drawer, /fed_visibility: 'allowlist', fed_peer_ids: ids/);
  // The user picker can never ride on a borrowed row: its row keeps the
  // !locked guard, and borrowed rows are locked for everything the door
  // does not open.
  assert.match(drawer, /m\.fed_visibility === 'allowlist' && !locked/);
});

test('#116 the Enabled switch is real on borrowed rows (table + drawer)', () => {
  const am = src('./pages/AdminModels.tsx');
  // Table: the read-only dim span is only for locks the door does NOT open.
  const table = am.slice(
    am.indexOf('table-scroll table-wrap'),
    am.indexOf('<h3>Model groups</h3>'),
  );
  assert.match(table, /isLocked\(m\) && !hubBorrowed\(m\)/);
  // Drawer: a borrowed row gets its own Enabled row (the drawer had none
  // before #116 — the table cell was the only switch).
  const drawer = am.slice(am.indexOf('function ModelDrawer'), am.indexOf('function GroupDrawer'));
  assert.match(drawer, /\{hubBorrowed && \(\s*\n\s*<DrawerRow\s*\n\s*label="Enabled"/);
  assert.match(drawer, /onChange=\{\(v\) => patch\(m\.id, \{ enabled: v \}\)\}/);
});

test('#116 api surface carries fed_peer_ids on both sides', () => {
  const api = src('./api.ts');
  // CatalogModel projection field + ModelPatch write field.
  assert.match(api, /fed_peer_ids: number\[\];/);
  assert.ok(
    (api.match(/fed_peer_ids: number\[\];/g) ?? []).length >= 2,
    'fed_peer_ids must appear on both CatalogModel and ModelPatch',
  );
});

test('#116 PeerAllowlistPicker commits whole lists and never invents ghosts', () => {
  const p = src('./components/PeerAllowlistPicker.tsx');
  // Every toggle replaces the list (the UserAllowlistPicker contract); peers
  // cascade-delete in the DB, so there are no ghost entries to render.
  assert.match(p, /onCommit\(on \? \[\.\.\.ids, id\] : ids\.filter\(\(x\) => x !== id\)\)/);
  assert.doesNotMatch(p, /ghost/);
  // A failed peer feed disables editing rather than committing an empty list
  // that would silently strip a real allowlist.
  assert.match(p, /peers unavailable/);
});
