// Source-level pins for the My backends page (ticket #35 review). No DOM
// harness here (node --test only — see Backends.test.ts for the pattern),
// and each pin below maps to a reviewed defect a loose edit would re-open:
// remote rows must route to the rename-only modal (a base_url edit on them
// can only 400), delete must be blocked where it can only 409, and the
// toggle-off 404 must land in the calm disabled state with the poll slowed
// (not stopped — a later success is the only recovery path, #140).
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
  // #202 moved the block into `deleteGuard` — the ONE value both the affordance
  // and the arm's identity read — so the 409 dead end is still pre-empted on the
  // button, alongside the row's own in-flight delete.
  assert.match(
    src,
    /const deleteGuard = \(b: Backend\) =>\s*\n?\s*deletingIds\.has\(b\.id\) \? 'busy' : b\.model_count > 0 \? 'blocked' : undefined/,
    'the model_count block survives, next to the in-flight block',
  );
  assert.match(
    src,
    /disabled=\{deleteGuard\(b\) !== undefined\}/,
    'the 409 dead end must be pre-empted on the button',
  );
  assert.match(
    src,
    /identity=\{confirmKey\('delete', deleteGuard\(b\)\)\}/,
    'and the same guard, not a separate expression, invalidates the arm',
  );
});

test('a disabled surface (404) sets the calm state and slows the poll', () => {
  assert.match(src, /e\.status === 404/, 'the toggle-off 404 must be recognised, not shown as an error');
  // #140: the poll must not hammer a disabled endpoint every 10 s, but it
  // must not stop either — the loader's setDisabled(false) is the only
  // recovery path the page has and it needs a poll to fire. The cadence
  // split (slow while disabled, full otherwise) is the invariant now.
  assert.match(src, /disabled \? 60_000 : HEALTH_POLL_MS/, 'the poll slows while disabled instead of stopping');
});

test('the user surface never sends admin-only fields', () => {
  // owner_user_id / draining are admin-only (the API refuses them): the page
  // must never grow a control that writes them.
  assert.doesNotMatch(src, /owner_user_id|draining/);
  // #36 review: the model PATCH bodies are assembled in OwnedModelTable and
  // the shared ModelCells it renders — the admin-only model fields the user
  // API refuses with 400 must not appear as patch keys there either (reads
  // like m.name for a label are fine; a `name:`/`group:`/`backend_id:` key
  // or a bench field in a file that renders on the user surface is the leak
  // this pins out). #52 moved `alias` out of the admin-only set: the owner
  // surface legitimately patches it on own rows now.
  for (const file of ['../components/OwnedModelTable.tsx', '../components/ModelCells.tsx']) {
    const patchSrc = readFileSync(new URL(file, import.meta.url), 'utf8');
    assert.doesNotMatch(
      patchSrc,
      /\b(name|group|backend_id|bench_tok_per_s|bench_pp_tok_per_s):/,
      `${file} must not build a patch with admin-only model fields`,
    );
  }
});
