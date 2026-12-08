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

// Ticket #144: the catalog grows the health badge and an honest Backend
// column. These pins guard the reviewed contracts: the Status column renders
// the SHARED badge component with the user page's absence rule (version skew
// dashes, never claims offline); the misleading "Owner" header is gone and
// the column reads "Backend"; the owner sub-line rides the shared
// ownerCellLabel (one implementation with the Backends page); the list polls
// so badges stay fresh; and the PATCH merge keeps the stamp instead of
// dropping the badge until the next poll.
test('the catalog carries a Status column with the shared badges (#144)', () => {
  assert.match(src, />\s*Status\s*<\/th>/, 'the models table must carry a Status header');
  assert.match(
    src,
    /<ModelStatusBadges online=\{m\.online\} draining=\{m\.draining === true\} \/>/,
    'the cell must render the shared badge component (#112), not a private copy',
  );
  assert.match(
    src,
    /m\.online === undefined \? \(\s*<span className="dim">—<\/span>/,
    'absence (version skew) must dash, never claim offline',
  );
});

test('the Owner header is gone; the column reads Backend with the shared owner label (#144)', () => {
  assert.doesNotMatch(src, />\s*Owner\s*<\/th>/, 'the misleading Owner header must be gone');
  assert.match(src, />\s*Backend\s*<\/th>/, 'the column must read Backend');
  assert.match(src, /ownerCellLabel\(/, 'the owner sub-line rides the shared label');
  assert.match(src, /ownerCellTitle\(/, 'the owner sub-line carries the fed-aware tooltip');
  assert.match(src, /backendById\.get\(m\.backend_id\)/, 'ownership joins through the backend row');
});

test('the page polls the model list so the badges stay fresh (#144)', () => {
  // #188 moved the scheduling into the shared hook (hidden tab skipped, one
  // request at a time); what this page must keep is the poll itself — the
  // badges read last-known health and freeze at mount without it (#112).
  assert.match(
    src,
    /usePoll\(\(\) => models\.reloadAsync\(\), HEALTH_POLL_MS\)/,
    'badges read last-known health — without a poll they freeze at mount (#112 lesson)',
  );
});

test('the PATCH merge keeps the health stamp (#144)', () => {
  assert.match(
    src,
    /\{ \.\.\.m, \.\.\.updated \}/,
    'the PATCH answer is the raw store row (no stamp) — the merge must keep online/draining',
  );
});
