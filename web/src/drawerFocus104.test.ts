// Ticket #104: Drawer parked focus on the head's × while a lazy body (Peering,
// Fed performance, Users→Invites) was still loading — a screen reader announced
// "Close" with no context and the Tab order started from the wrong place. The
// fix lives in Drawer itself: a body that is focus-empty at mount holds focus on
// the dialog container, and a MutationObserver moves it into the body when the
// first control lands (child-list OR a disabled/hidden attribute reveal),
// retiring only once the move verifiably landed. No DOM harness here
// (node --test only), so the wiring is source-pinned (the hardening.test.ts
// pattern).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// ---------- container focus while the lazy body loads ----------

test('#104 a focus-empty body at mount holds focus on the dialog container', () => {
  const d = src('./components/Drawer.tsx');
  // The body region is ref'd so the mount logic can tell a focus-empty body
  // (only the head × is focusable — lazy chunk in flight, or a control-less
  // readout) from one that already has its controls.
  assert.match(d, /const bodyRef = useRef<HTMLDivElement \| null>\(null\)/);
  assert.match(d, /<div className="drawer-body" ref=\{bodyRef\}>/);
  // Empty body at mount → focus the container (aria-labelledby announces the
  // drawer title), NOT the head's bare ×.
  assert.match(d, /if \(body && focusablesIn\(body\)\.length === 0\) \{/);
  assert.match(d, /box\.focus\(\);/);
  // The autoFocus-wins gate is untouched: an inner autoFocus still beats any
  // of this (the #41 rule).
  assert.match(d, /if \(box && !box\.contains\(document\.activeElement\)\) \{/);
});

test('#104 the observer moves focus into the body when the chunk lands', () => {
  const d = src('./components/Drawer.tsx');
  assert.match(d, /lazyObs = new MutationObserver\(/);
  assert.match(
    d,
    /observe\(body, \{\s*childList: true,\s*subtree: true,\s*attributes: true,\s*attributeFilter: \['disabled', 'hidden'\],\s*\}\)/,
  );
  // Never a thief: the move happens only while the container still holds the
  // focus — if the user clicked a table row or tabbed to × meanwhile, the
  // next mutation retires the observer instead of stealing focus back.
  assert.match(d, /if \(document\.activeElement !== box\) \{/);
  // The move target is the BODY's first focusable — not the head ×.
  assert.match(d, /const first = focusablesIn\(body\)\[0\];/);
  // The move is VERIFIED before retiring: focus() is a silent no-op on a
  // control that cannot take focus (CSS-hidden, inert ancestor), and
  // disconnecting before the landed check would drop the safety net with
  // focus still on the container — the very #104 symptom (ocr round).
  assert.match(
    d,
    /if \(first\) \{\s*first\.focus\(\);[\s\S]*?if \(document\.activeElement === first\) \{\s*lazyObs\?\.disconnect\(\);\s*\}/,
  );
  // Retires on the landed move, on the give-up, and in cleanup — a landed
  // move means later body re-renders (data tables filling in) can never
  // yank focus; an unlanded one keeps waiting for a mutation that moves.
  assert.equal((d.match(/lazyObs\?\.disconnect\(\)/g) ?? []).length, 3);
  const cleanup = d.slice(d.indexOf('return () => {'));
  assert.ok(
    cleanup.indexOf('lazyObs?.disconnect()') < cleanup.indexOf('openerRef.current?.focus?.()'),
    'cleanup must disconnect the observer before restoring focus',
  );
});

test('#104 a control revealed by a disabled/hidden flip resolves the wait', () => {
  // A resolved body may render its controls disabled while its data loads
  // (disabled={!data}); enabling flips an ATTRIBUTE only — no childList
  // mutation — so the watch must cover exactly the attributes focusablesIn
  // screens out, or focus would stay parked until some unrelated DOM change.
  const d = src('./components/Drawer.tsx');
  assert.match(d, /attributes: true/);
  assert.match(d, /attributeFilter: \['disabled', 'hidden'\]/);
});

test('#104 the container is a trap boundary while it holds focus', () => {
  const d = src('./components/Drawer.tsx');
  // While focus rests on the container (lazy body loading), Tab must enter
  // the dialog and Shift+Tab must wrap — not walk out into the page behind.
  assert.match(d, /active === firstEl \|\| active === box \|\| !inside/);
  assert.match(d, /active === lastEl \|\| active === box \|\| !inside/);
});

test('#104 the parked container focus is visible to sighted keyboard users', () => {
  // The container focus is announced (aria-labelledby) but must also be
  // SEEN: the repo idiom is a 2px --accent outline (cf. .btn:focus-visible).
  // Negative offset — the panel sits flush with the viewport edge, so the
  // ring has to live inside it.
  const css = src('./styles.css');
  assert.match(
    css,
    /\.drawer:focus-visible \{\n\s*outline: 2px solid var\(--accent\);\n\s*outline-offset: -2px;\n\s*\}/,
  );
});

// ---------- close-restore contract untouched ----------

test('#104 close still restores focus to the opener (the #41/#53 contract)', () => {
  const d = src('./components/Drawer.tsx');
  // Opener captured during render (useRef initializer), restored on unmount.
  assert.match(d, /const openerRef = useRef<HTMLElement \| null>\(document\.activeElement/);
  assert.match(d, /openerRef\.current\?\.focus\?\.\(\)/);
  // The row-switch re-capture is intact (opener follows the last trigger).
  assert.match(d, /target\?: string \| number/);
  assert.match(d, /\}, \[target\]\);/);
});

// ---------- non-lazy consumers unchanged ----------

test('#104 a body that already has controls keeps the exact pre-#104 mount focus', () => {
  const d = src('./components/Drawer.tsx');
  // The non-empty path is byte-identical to the old single line: first
  // focusable in the box (the head ×), container as the last resort.
  assert.match(d, /\(focusables\(\)\[0\] \?\? box\)\.focus\(\);/);
  // The observer lives ONLY on the focus-empty branch: a drawer whose body
  // has its controls at mount never watches its DOM at all.
  const mount = d.slice(d.indexOf('if (box && !box.contains'), d.indexOf('const onKey'));
  const emptyBranch = mount.slice(mount.indexOf('focusablesIn(body).length === 0'), mount.indexOf('} else {'));
  assert.match(emptyBranch, /new MutationObserver/, 'observer must be on the empty-body branch');
  assert.ok(
    !mount.slice(mount.indexOf('} else {')).includes('new MutationObserver'),
    'the non-empty branch must not observe the DOM',
  );
});

test('#104 the non-lazy consumers render inline bodies — no lazy branch there', () => {
  // No <Suspense> in any of these files, so none of their drawer bodies is
  // lazy. The honest branch trigger is "body focus-empty at mount", NOT
  // "lazy": editable bodies (Backends, AdminModels unlocked rows and groups)
  // have their controls at mount and run the pre-#104 line verbatim, while
  // control-less readouts take the container-parking branch too — the
  // FairnessPanel ledger is <p> + BreakdownSections (dl/dt/dd only) and a
  // fully locked ModelDrawer prints every row as a <span>. That is the
  // #104 improvement applied to them as well (the title announcement beats
  // a bare "Close"); no control ever arrives, so the observer never moves
  // focus and cleanup disconnects it.
  for (const f of ['./pages/AdminModels.tsx', './pages/Backends.tsx', './components/FairnessPanel.tsx']) {
    assert.doesNotMatch(src(f), /<Suspense/, `${f} has no lazy drawer body`);
  }
});

test('#104 the three lazy drawers keep the Suspense-over-Loading shape', () => {
  // The empty-body detection hinges on the fallback rendering nothing
  // focusable — Loading is a spinner and a label, and these are the three
  // consumers that lazy-load their drawer body.
  const ui = src('./components/ui.tsx');
  const loading = ui.slice(ui.indexOf('export function Loading'), ui.indexOf('export function Empty'));
  assert.ok(loading.length > 0, 'Loading found in ui.tsx');
  assert.doesNotMatch(loading, /<button|<input|<a |<select|<textarea|href=/);
  const fed = src('./pages/AdminFederation.tsx');
  assert.match(fed, /<Suspense fallback=\{<Loading label="Loading performance…" \/>}/);
  assert.match(fed, /<Suspense fallback=\{<Loading label="Loading peering…" \/>}/);
  assert.match(src('./pages/Users.tsx'), /<Suspense fallback=\{<Loading label="Loading invites…" \/>}/);
});
