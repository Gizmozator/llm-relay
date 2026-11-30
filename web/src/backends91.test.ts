// Ticket #91: the self-service surface is called "My backends" wherever the
// product names it — the admin nav says Backends, the API is
// /api/admin/backends and the setting is user_backends, so the user-side
// label was the last "servers" left. The rename is label-only on purpose:
// the route path (/servers) and the file names stay, because a label fix
// must not churn URLs or history. No DOM harness here (node --test only), so
// the labels are source-pinned (the hardening.test.ts pattern) and one pin
// sweeps the tree for the old wording.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { ROUTES } from './routes.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// Built at runtime so this file's own text cannot trip the tree sweep below.
const OLD_LABEL = 'My ' + 'servers';

test('#91 the nav entry reads "My backends" — same gate, same route', () => {
  const layout = src('./Layout.tsx');
  assert.match(
    layout,
    /\{ub\.enabled && \(\s*<NavLink to=\{ROUTES\.servers\} className=\{navClass\}>\s*My backends\s*<\/NavLink>\s*\)/,
    'the entry keeps the user_backends gate and the /servers route',
  );
  assert.doesNotMatch(layout, new RegExp(OLD_LABEL, 'i'));
});

test('#91 the page heading reads "My backends" in both states', () => {
  const page = src('./pages/MyServers.tsx');
  assert.equal(
    (page.match(/<h2>My backends<\/h2>/g) ?? []).length,
    2,
    'the live page and the toggle-off state share the heading',
  );
});

test('#91 the page calls its rows backends, like the admin Backends page', () => {
  const page = src('./pages/MyServers.tsx');
  for (const text of [
    '+ Add backend',
    'title="Add backend"',
    'title={`Edit backend — ${editTarget.name}`}',
    '<Empty label="You have no backends registered yet." />',
    'Self-service backend registration is disabled',
  ]) {
    assert.ok(page.includes(text), `the user surface must read: ${text}`);
  }
  // The admin page's own wording is the reference: same verbs, same noun.
  const admin = src('./pages/Backends.tsx');
  assert.ok(admin.includes('title="Add backend"'), 'the shared modal title matches the admin page');
});

test('#91 the Settings wording follows the new name; the Keys token section does not', () => {
  const settings = src('./pages/Settings.tsx');
  assert.match(settings, /label="Let users register their own backends"/);
  assert.match(settings, /label="Allow private targets for user backends"/);
  assert.match(settings, /Users get a “My backends” page/);
  // #91 review: the ticket pointed at the Keys section in error. That section
  // lists the caller's federation tokens (api.myPeers(), minted as type
  // "Server token") — connected spokes, not the user's own backends — so its
  // heading keeps the server wording and belongs to the token vocabulary.
  // Pinned so a future sweep does not "finish" the rename here.
  assert.match(src('./pages/Keys.tsx'), new RegExp(`<h3>${OLD_LABEL}</h3>`));
});

test('#91 the rename is label-only: the route path and the file names stay', () => {
  assert.equal(ROUTES.servers, '/servers', 'no URL churn for a label fix');
  // The page file keeps its name (same reason), so the import path is stable.
  assert.ok(readFileSync(new URL('./pages/MyServers.tsx', import.meta.url), 'utf8'));
});

// The one place the old wording is CORRECT: the Keys section that lists the
// caller's federation tokens (minted as type "Server token") is about servers,
// not the renamed page (#91 review). The sweep below allows exactly this many
// occurrences in this one file — a second one, or one anywhere else, is the
// old label back.
const ALLOWED_HITS: Record<string, number> = { 'pages/Keys.tsx': 1 };

test('#91 the old label survives nowhere except the federation-token section', () => {
  // The ticket's grep-clean target: the dashboard sources and the user guide.
  // docs/plans/ is history and is deliberately not swept.
  const roots: [URL, string[]][] = [
    [new URL('./', import.meta.url), ['.ts', '.tsx', '.css']],
    [new URL('../../docs/userguide/', import.meta.url), ['.md']],
  ];
  const needle = new RegExp(OLD_LABEL, 'gi');
  const hits: Record<string, number> = {};
  for (const [root, exts] of roots) {
    for (const rel of readdirSync(root, { recursive: true, encoding: 'utf8' })) {
      if (!exts.some((e) => rel.endsWith(e))) continue;
      const n = (readFileSync(new URL(rel, root), 'utf8').match(needle) ?? []).length;
      if (n > 0) hits[rel] = n;
    }
  }
  assert.deepEqual(hits, ALLOWED_HITS, 'the label is renamed everywhere it names the page');
});
