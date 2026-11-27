// Source-level pins for the My servers page (ticket #35 review). No DOM
// harness here (node --test only — see Backends.test.ts for the pattern),
// and each pin below maps to a reviewed defect a loose edit would re-open:
// remote rows must route to the rename-only modal (a base_url edit on them
// can only 400), delete must be blocked where it can only 409, and the
// toggle-off 404 must land in the calm disabled state with the poll stopped.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('./MyServers.tsx', import.meta.url), 'utf8');

test('remote rows route Edit to the rename-only modal', () => {
  assert.match(
    src,
    /isRemoteBackendUrl\(b\.base_url\) \? setRemoteEditTarget\(b\) : setEditTarget\(b\)/,
    'Edit must branch on the remote:// scheme',
  );
  assert.match(src, /<RemoteRenameModal/, 'the rename-only modal must be rendered');
});

test('Delete is blocked while catalog models reference the backend', () => {
  assert.match(src, /disabled=\{b\.model_count > 0\}/, 'the 409 dead end must be pre-empted on the button');
});

test('a disabled surface (404) sets the calm state and stops the poll', () => {
  assert.match(src, /e\.status === 404/, 'the toggle-off 404 must be recognised, not shown as an error');
  assert.match(src, /if \(disabled\) return;/, 'the 10 s poll must not run against a disabled surface');
});

test('the user surface never sends admin-only fields', () => {
  // owner_user_id / draining are admin-only (the API refuses them): the page
  // must never grow a control that writes them.
  assert.doesNotMatch(src, /owner_user_id|draining/);
});
