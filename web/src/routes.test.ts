// Pins the route table (#50): one source for paths, and the admin menu and
// the guarded routes are the same list. The JSX side is pinned in
// hardening.test.ts (source-level, no DOM harness here).
import test from 'node:test';
import assert from 'node:assert/strict';
import { ADMIN_ROUTES, ROUTES, childPath } from './routes.ts';

test('every route path is absolute and unique', () => {
  const paths = Object.values(ROUTES);
  assert.equal(new Set(paths).size, paths.length, 'duplicate route path');
  assert.ok(paths.every((p) => p.startsWith('/')));
});

test('ADMIN_ROUTES is the admin section: unique, absolute, /admin/ only', () => {
  const paths = ADMIN_ROUTES.map((r) => r.path);
  // 9 after #88 merged Invites into Users and Fed performance + Peering into
  // Federation (they are redirects now); + Notices (#51) before that.
  assert.equal(paths.length, 9);
  assert.equal(new Set(paths).size, paths.length, 'duplicate admin path');
  assert.ok(paths.every((p) => p.startsWith('/admin/')));
  assert.ok(ADMIN_ROUTES.every((r) => r.label.length > 0));
});

test('childPath is the relative form <Route> children need', () => {
  assert.equal(childPath('/admin/backends'), 'admin/backends');
  assert.equal(childPath('/usage'), 'usage');
  assert.equal(childPath('/'), '');
});
