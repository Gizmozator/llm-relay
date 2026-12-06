// Source pin for #156 — `make css` must never be able to lose a local style
// patch again. The trap was that #141's `min-height: 100dvh` lived INSIDE the
// vendored web/src/base.css, so the next `make css` (which `make web` depends
// on) re-fetched upstream and overwrote it silently — and `make ci`'s web-fresh
// gate builds with `npm run build`, not `make web`, so nothing caught it.
//
// The rule now: base.css is byte-for-byte the fetched payload (upstream file +
// the provenance scrub the target itself applies) and carries no hand edits;
// this project's own tweaks live in base-overrides.css, imported after it.
// Same idiom as layout133.test.ts — no DOM harness, read the sources and fail
// the suite when the invariant disappears.
import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync, readdirSync } from 'node:fs';

const read = (path: string) => readFileSync(new URL(path, import.meta.url), 'utf8');

const base = read('./base.css');
const overrides = read('./base-overrides.css');
const main = read('./main.tsx');

// sha256 of the pristine vendored payload — exactly the bytes `make css`
// writes (upstream base.css at BASE_STYLES_TAG plus the provenance scrub).
// Any hand edit to base.css changes this digest. A deliberate upstream bump
// lands through `make css CSS_ACCEPT_DIFF=1`, and then this constant is
// updated to the new file's digest in the same commit:
//   sha256sum web/src/base.css
const PRISTINE_BASE_SHA256 = 'f9aad511ef241c3bfd7d4496ac2ec66a5478c23f5d114341eb99da9b6eb34e4d';

/** Every `body { … }` block in a stylesheet, in source order, with its
 *  declarations. Comments are stripped first (prose in them must not parse as
 *  CSS) and the selector is anchored so `.drawer-body {` never matches. */
function bodyBlocks(css: string): string[] {
  const code = css.replace(/\/\*[\s\S]*?\*\//g, '');
  return [...code.matchAll(/(?:^|[^-\w])body\s*\{([^}]*)\}/gm)].map((m) => m[1]);
}

/** The `min-height` declarations the `body` element sees, in cascade order,
 *  from the stylesheets in the order main.tsx imports them. */
function bodyMinHeights(files: string[]): string[] {
  const out: string[] = [];
  for (const file of files) {
    for (const block of bodyBlocks(read(file))) {
      for (const m of block.matchAll(/min-height:\s*([^;}\s]+)/g)) out.push(m[1].trim());
    }
  }
  return out;
}

/** The CSS files main.tsx imports, in import order. */
function importedCss(): string[] {
  return [...main.matchAll(/^import '\.\/([^']+\.css)';$/gm)].map((m) => m[1]);
}

test('#156 the vendored base.css is byte-for-byte the fetched payload', () => {
  // The whole point of the ticket: nothing hand-written may sit in this file,
  // because `make css` overwrites it with the upstream bytes.
  const digest = createHash('sha256').update(base).digest('hex');
  assert.equal(
    digest,
    PRISTINE_BASE_SHA256,
    'web/src/base.css has local edits — move them to web/src/base-overrides.css ' +
      '(or, if upstream changed on purpose: `make css CSS_ACCEPT_DIFF=1` and update this digest)',
  );
});

test('#156 base.css carries no leftover hand-edit markers', () => {
  // Cheap second line of defence next to the digest: the #141 patch was
  // commented as a local patch, so its wording must be gone from base.css.
  assert.ok(!/LOCAL PATCH/i.test(base), 'base.css still carries a LOCAL PATCH marker');
  assert.ok(!base.includes('dvh'), 'base.css must not carry the dvh override any more');
  const heights = bodyBlocks(base).flatMap((b) => [...b.matchAll(/min-height:\s*([^;}\s]+)/g)].map((m) => m[1].trim()));
  assert.deepEqual(heights, ['100vh'], 'upstream base.css sets body min-height once, as 100vh');
});

test('#156 the dvh override lives in base-overrides.css on a bare body selector', () => {
  // Bare `body` (specificity 0,0,1) is deliberate: it matches base.css's own
  // selector, so plain source order decides and the override needs no !important.
  const blocks = [...overrides.matchAll(/(^|[^-\w])(body)\s*\{([^}]*)\}/gm)];
  assert.equal(blocks.length, 1, 'base-overrides.css has exactly one body rule');
  assert.match(blocks[0][3], /min-height:\s*100dvh;/);
  // The vh fallback must be named: engines without dvh keep base.css's 100vh.
  assert.match(overrides, /100vh/);
});

test('#156 main.tsx imports the override after base.css and before styles.css', () => {
  const order = importedCss();
  assert.deepEqual(order, ['base.css', 'base-overrides.css', 'styles.css']);
});

test('#156 the cascade still resolves body min-height to 100dvh', () => {
  // Simulate the cascade the browser sees: same-specificity `body` rules, so
  // the LAST declaration in import order wins. Before the fix that was the
  // dvh line inside base.css; now it is base-overrides.css — same outcome.
  const heights = bodyMinHeights(importedCss());
  assert.ok(heights.includes('100vh'), 'the vh fallback is still shipped');
  assert.equal(heights.at(-1), '100dvh', 'the winning body min-height must be 100dvh');
});

test('#156 the shipped bundle carries the override after the vh fallback', () => {
  // End-to-end check on the artifact that actually ships (web/dist is
  // committed and go:embed'ed): the minifier may merge the two body rules, so
  // what must hold either way is that the last body min-height is dvh.
  const dir = new URL('../dist/assets/', import.meta.url);
  const cssFiles = readdirSync(dir).filter((f) => f.endsWith('.css'));
  assert.equal(cssFiles.length, 1, `expected one bundled stylesheet, found ${cssFiles.length}`);
  const bundle = readFileSync(new URL(cssFiles[0], dir), 'utf8');
  const heights = [...bodyBlocks(bundle).flatMap((b) => [...b.matchAll(/min-height:\s*([^;}\s]+)/g)].map((m) => m[1].trim()))];
  assert.ok(heights.length > 0, 'the bundle sets a body min-height at all');
  // Order AND presence, not just "the last one is dvh": the vh fallback is the
  // half that a minifier once ate (#156), and a browser without dvh support only
  // gets 100vh if that declaration is still there and still comes FIRST.
  assert.deepEqual(heights, ['100vh', '100dvh'], 'the shipped bundle keeps the vh fallback before the dvh override');
});

test('#156 the css target compares before it writes (the guard is not optional)', () => {
  // The digest pin above only proves base.css is pristine RIGHT NOW. If someone
  // deletes the compare-before-write guard, base.css still matches upstream and
  // every other test here still passes — while the next `make web` silently
  // reverts whatever a future edit puts in base.css. So the trap's new form is
  // "the guard went away", and that is what this pins (same readFileSync idiom as
  // layout133.test.ts: a Makefile target cannot be executed by this suite).
  const mk = read('../../Makefile');
  const cssRecipe = mk.slice(mk.indexOf('\ncss:'), mk.indexOf('\nweb:'));
  assert.ok(cssRecipe.length > 0, 'the css target disappeared from the Makefile');

  const cmp = cssRecipe.indexOf('cmp -s web/src/base.css');
  const mv = cssRecipe.indexOf('mv web/src/base.css.new web/src/base.css');
  assert.ok(cmp > 0, 'css must compare the fetched file against the committed copy before writing');
  assert.ok(mv > cmp, 'css must only write base.css after that comparison — never blindly');
  assert.ok(cssRecipe.includes('REFUSING'), 'a differing fetch must refuse, not overwrite');
  assert.ok(cssRecipe.includes('CSS_ACCEPT_DIFF'), 'a deliberate upstream bump needs a named escape hatch');
  // `CSS_ACCEPT_DIFF=0` must not mean "yes": a falsy-looking value that accepts
  // the write is the same silent-overwrite bug wearing a different hat.
  assert.match(cssRecipe, /\[ '\$\(CSS_ACCEPT_DIFF\)' \]\[ -\] '0'|\$\(CSS_ACCEPT_DIFF\)' != '0'/,
    'CSS_ACCEPT_DIFF=0 must not accept the write');
});
