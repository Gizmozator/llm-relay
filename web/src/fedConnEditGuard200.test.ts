// Source + evaluation pins for #200 (sweep 6): the hub-connection row's Edit
// button was the one control in its cell with no `disabled` at all. The row
// guard (`connRowBusy`) already existed — the enable Toggle and the Delete both
// read it — so the sequence the guard exists to prevent stayed open one column
// to the left: arm + confirm Delete, then click Edit before the re-render lands.
// The modal opens seeded on the row the DELETE has already removed, and its
// submit PATCHes a connection that is gone and toasts a 404 over the delete's
// own success toast.
//
// The runner has no DOM, so the pin is the same shape fedConnGuard200.test.ts
// uses for the Delete: the button's real `disabled` expression is brace-matched
// out of the page and EVALUATED, and the row guard's real expression is
// evaluated over the delete's own in-flight tag. A `disabled` that is missing,
// constant, or wired to something other than the row guard dies here — and the
// chain "a delete in flight ⇒ Edit reads busy ⇒ Edit is disabled" is checked end
// to end rather than as three separate greps.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const fed = src('./pages/AdminFederation.tsx');

// The hub-connection row's actions cell, anchored on the delete call so the
// Servers cell below it (which also has an actions cell) cannot answer for it.
const connActionsCell = (): string => {
  const at = fed.indexOf('removeConn(c)');
  const start = fed.lastIndexOf('<td className="actions">', at);
  const end = fed.indexOf('</td>', at);
  assert.ok(at > 0 && start > 0 && end > at, 'the hub-connection actions cell is still there to inspect');
  return fed.slice(start, end);
};

/** The Edit button's opening tag (a plain <button>; ConfirmButton is not one). */
const editButtonTag = (): string => {
  const cell = connActionsCell();
  const m = />\s*Edit\s*</.exec(cell);
  assert.ok(m && m.index > 0, 'the hub-connection row still has an Edit button');
  const start = cell.lastIndexOf('<button', m.index);
  assert.ok(start > 0, 'the Edit button tag starts at a <button');
  // The opening tag ends at the first top-level `>` after it — the arrow in
  // `onClick={() => …}` is nested and must not end the tag.
  let depth = 0;
  let end = -1;
  for (let i = start + 1; i < cell.length; i++) {
    const ch = cell[i];
    if (ch === '{' || ch === '(') depth += 1;
    else if (ch === '}' || ch === ')') depth -= 1;
    else if (ch === '>' && depth === 0 && cell[i - 1] !== '=') {
      end = i;
      break;
    }
  }
  assert.ok(end > start, 'the Edit button tag is self-contained');
  return cell.slice(start, end);
};

/** One attribute's expression, brace-matched so `${…}` inside it cannot end it. */
const attrExpr = (tag: string, name: string): string => {
  const needle = `${name}={`;
  const at = tag.indexOf(needle);
  assert.ok(at >= 0, `the Edit button still carries a ${name} expression`);
  let depth = 0;
  for (let i = at + needle.length - 1; i < tag.length; i++) {
    if (tag[i] === '{') depth += 1;
    else if (tag[i] === '}') {
      depth -= 1;
      if (depth === 0) return tag.slice(at + needle.length, i);
    }
  }
  return assert.fail(`the ${name} expression is balanced`) as never;
};

/** The row guard's own expression, evaluated over a set of in-flight tags. */
const guardHolds = (pendingTags: Set<string>, id: number): boolean => {
  const at = fed.indexOf('const connRowBusy = (id: number) =>');
  assert.ok(at > 0, 'the hub-connection row guard is still there to inspect');
  const arrow = fed.indexOf('=>', at);
  const end = fed.indexOf(';', arrow);
  assert.ok(arrow > at && end > arrow, 'the row guard is still an arrow ending in a semicolon');
  return new Function('pendingTags', 'id', `return (${fed.slice(arrow + 2, end).trim()});`)(
    pendingTags,
    id,
  ) as boolean;
};

/** Evaluate the Edit button's `disabled` the way the row renders it. */
const editDisabled = (pendingTags: Set<string>): boolean =>
  new Function(
    'connRowBusy',
    'c',
    `return (${attrExpr(editButtonTag(), 'disabled')});`,
  )((id: number) => guardHolds(pendingTags, id), { id: 7 }) as boolean;

test('#200 Edit is disabled while its own row has an action in flight', () => {
  assert.equal(editDisabled(new Set()), false, 'an idle row must keep Edit usable');
  assert.equal(
    editDisabled(new Set(['conn-7-delete'])),
    true,
    'Edit is live while its row is being deleted — the modal opens on a row the DELETE already removed',
  );
  assert.equal(
    editDisabled(new Set(['conn-7'])),
    true,
    'and it is live while the row enable PATCH is in flight, for the same reason',
  );
});

test('#200 the delete tag is what the guard reads, so the window is the delete window', () => {
  // The chain the button depends on: the delete runs under `conn-<id>-delete`,
  // and the guard reads that tag. Break this and the disabled above is wired to
  // a tag the delete never takes.
  assert.match(
    connActionsCell(),
    /onConfirm=\{\(\) => withPending\(`conn-\$\{c\.id\}-delete`, \(\) => removeConn\(c\)\)\}/,
    'the delete still runs inside the row guard under its own tag',
  );
  assert.equal(guardHolds(new Set(['conn-7-delete']), 7), true);
  assert.equal(guardHolds(new Set(['conn-8-delete']), 7), false, 'another row does not lock this one');
});

test('#200 Edit still opens the modal seeded on its own row', () => {
  // The guard must not have cost the button its job: it opens the editor for
  // THIS connection, id included (that id is what a stale submit would PATCH).
  const onClick = attrExpr(editButtonTag(), 'onClick');
  assert.match(onClick, /setConnModal\(\{/, 'Edit still opens the connection modal');
  assert.match(onClick, /id:\s*c\.id/, 'the modal is seeded with the row id');
});

test('#200 every control in the row reads the guard, not just two of them', () => {
  // fedConnGuard200 pinned two; the Edit button was the third and the one that
  // was missed. Counting them is what stops the next control from being added
  // without it.
  assert.equal(
    (fed.match(/disabled=\{connRowBusy\(c\.id\)\}/g) ?? []).length,
    3,
    'the enable Toggle, Edit and Delete all go inert with the row',
  );
});

test('#200 the modal submit is deliberately outside the row guard, and says so', () => {
  // Decided, not implied: `saveConn` is NOT row-guarded, and the comment on the
  // row guard has to carry that, or the next reader adds a guard that cannot
  // work — the modal submits long after the row that opened it may be gone, and
  // the guard can only ever see this page's own actions.
  const guardAt = fed.indexOf('const connRowBusy = ');
  assert.ok(guardAt > 0, 'the row guard is still there');
  // The contiguous run of `//` lines directly above the declaration.
  const lines = fed.slice(0, guardAt).split('\n');
  const block: string[] = [];
  for (let i = lines.length - 2; i >= 0; i--) {
    const line = lines[i].trim();
    if (!line.startsWith('//')) break;
    block.unshift(line);
  }
  const comment = block.join('\n');
  assert.ok(comment.length > 40, 'the guard still carries a comment block');
  assert.match(comment, /saveConn/, 'the guard names the modal submit as out of its scope');
  assert.match(comment, /modal/i, 'and says why in the same breath');
  assert.doesNotMatch(
    fed.slice(fed.indexOf('const saveConn = '), fed.indexOf('const patchConn = ')),
    /withPending\(/,
    'the modal submit must not claim a row tag — it is not a row action',
  );
});
