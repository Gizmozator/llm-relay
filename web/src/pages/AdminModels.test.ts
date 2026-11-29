// Source-level pins for the Admin Models drawer Alias row (ticket #52).
// Same node --test pattern as MyServers.test.ts (no DOM harness): each pin
// guards a reviewed contract of the alias feature — the drawer row exists
// in BOTH states (editable input committing { alias }, read-only span under
// the fail-closed unknown-backend lock), the read-only state must NOT be
// keyed on the plain `locked` flag (that would lock the alias on federation
// rows, where the admin owns it), and the table surfaces a set alias next to
// the name. A loose edit that drops any of these re-breaks #52 silently.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('./AdminModels.tsx', import.meta.url), 'utf8');

test('the drawer carries an Alias row that PATCHes the alias', () => {
  assert.match(src, /<DrawerRow\s+label="Alias"/, 'the drawer must render the Alias row');
  assert.match(
    src,
    /ariaLabel=\{`Alias of \$\{m\.name\}`\}/,
    'the alias input must be labelled for AT',
  );
  assert.match(
    src,
    /onCommit=\{\(v\) => patch\(m\.id, \{ alias: v \}\)\}/,
    'committing the alias must PATCH { alias }',
  );
});

test('the alias edit gate is the unknown-backend lock, not the federation lock', () => {
  // `locked` also covers synthetic rows; the alias is exactly the field the
  // admin DOES own there, so the read-only branch must exclude synthetic.
  assert.match(
    src,
    /\{locked && !synthetic \?/,
    'the read-only alias display must render only under the fail-closed lock',
  );
  assert.match(
    src,
    /locked && !synthetic \? \(\s*<span className="mono">\{m\.alias \|\| '—'\}<\/span>/,
    'the read-only state shows the alias as plain text',
  );
});

test('the table surfaces a set alias next to the model name', () => {
  assert.match(
    src,
    /\{m\.alias && \(/,
    'the name cell must render the alias tag when one is set',
  );
  assert.match(src, /alias:\{m\.alias\}/, 'the tag shows the alias value');
});

// The owner surface (#36) got the alias too: OwnedModelTable's details row
// edits it on own rows (the server-side owner guard is the enforcement;
// this pin keeps the control from silently disappearing).
test('the owner details row edits the alias (#52)', () => {
  const owner = readFileSync(new URL('../components/OwnedModelTable.tsx', import.meta.url), 'utf8');
  assert.match(
    owner,
    /onCommit=\{\(v\) => patch\(m\.id, \{ alias: v \}\)\}/,
    'the details row must PATCH { alias } through the caller patch fn',
  );
  assert.match(owner, /ariaLabel=\{`Alias of \$\{m\.name\}`\}/, 'the owner alias input must be labelled');
});
