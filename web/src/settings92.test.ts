// Ticket #92: the Settings panel rendered as a ~420px column, so every
// explanation paragraph under a field wrapped into a tall stack of short
// lines while the rest of the dashboard uses the full page width. The fix is
// a width modifier on the page's own form — the shared .settings-form cap
// stays for the Federation page (which already lifts it inside .panel-row),
// and the controls keep a sane measure while the text gets the room.
// No DOM harness here (node --test only), so the layout contract is pinned on
// the stylesheet and the page's class list (the fairness56.test.ts pattern).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const css = src('./styles.css');

test('#92 the Settings form opts out of the narrow column', () => {
  assert.match(
    src('./pages/Settings.tsx'),
    /className="panel form-stack settings-form settings-form-wide"/,
    'the page panel carries the wide modifier',
  );
  assert.match(css, /\.settings-form-wide \{[^}]*max-width: none/, 'the modifier lifts the cap');
});

test('#92 the modifier wins the cascade (same specificity, so it must come later)', () => {
  assert.ok(
    css.indexOf('.settings-form-wide') > css.indexOf('.settings-form {'),
    'a re-order above .settings-form would silently re-narrow the page',
  );
});

test('#92 the controls keep a sane width — the currency box must not stretch', () => {
  assert.match(css, /\.settings-form-wide \.input \{[^}]*max-width: 340px/);
  // The page's fields/selects all carry .input, so the cap reaches them.
  const page = src('./pages/Settings.tsx');
  assert.equal((page.match(/className="input"/g) ?? []).length >= 2, true);
});

test('#92 the shared cap stays for the page that still uses it', () => {
  // The Federation page's role card keeps the 320px column outside a
  // .panel-row, and its in-row override is untouched (fairness56.test.ts
  // pins that one).
  assert.match(css, /\.settings-form \{[^}]*max-width: 320px/);
  assert.match(css, /\.panel-row > \.settings-form \{[^}]*max-width: none/);
});
