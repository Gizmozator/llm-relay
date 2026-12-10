// #260 pins (CSS half): EVERY motion surface in the shipped stylesheets must
// answer the OS `prefers-reduced-motion: reduce` query — a user with a
// vestibular disorder who asked the OS to calm motion down used to get the
// full motion anyway (scan finding C.94, filing 38-reduced-motion.md; the
// scan's whole-file anchor `web/src/styles.css:1` is drift-benign).
//
// PROVENANCE + ANCHORS (re-verified on the live base @ 72be77a4, BEFORE
// pinning; the fix lands on top of #259's token convergence):
//   The reduce handling that existed was #141's, two rules wide:
//   - styles.css :1380-1388  @media (prefers-reduced-motion: reduce)
//                            .spinner slowed to 2.4s, .drawer animation:none
//   The UNGUARDED motion inventory the sweep below refuses to let grow:
//   - base.css (vendored, FROZEN bytes — sha256 pinned by vendoredcss156,
//     so every answer must come from a LATER sheet, never an edit here):
//       :184  html             scroll-behavior: smooth
//       :201  a                transition: color
//       :283  .btn              transition: all
//       :342  .glass-card      transition: transform/border/shadow/background
//       :385  .pulse-dot::after animation: pulse 2s infinite  (the worst
//                               vestibular offender: an infinite scale pulse)
//       :403  .chip, .cv-tag   transition: all
//   - styles.css (project sheet, imported LAST — the canonical home of the
//     answers; same specificity + later source order wins the cascade):
//       :1100 .switch span         transition: background
//       :1113 .switch span::before transition: transform, background
//   - LineChart.tsx's Chart.js create effect is the JS-expressible half,
//     pinned in reducedMotion260.test.ts (this file is CSS-only).
//
// PIN SHAPE (disclosed, cssTokens259/uiGaps258/chartA11y191 precedent):
// SOURCE-SHAPE — one brace-matched, comment-stripped frame walk per sheet
// over the CSS files main.tsx actually imports (the import list is DERIVED
// from main.tsx, so a NEW sheet is swept automatically; vendoredcss156
// pins the order). Two complementary arms:
//   1. a whole-tree DRIFT SWEEP: every animation-*/transition-*/scroll-behavior
//      declaration site outside a reduce block must have each selector
//      comma-part answered by a rule inside a
//      `@media (prefers-reduced-motion: reduce)` block. Fail-closed: a floor
//      count refuses a vacuous pass when the parser sees (almost) nothing,
//      unbalanced braces fail loudly, and the violation list names every
//      unguarded surface. This is the arm that future-proofs the kill-switch:
//      adding motion WITHOUT an answer goes red.
//   2. an EXPLICIT-VALUES arm: the answers are real suppressions, not mere
//      mentions — the infinite pulse is KILLED (animation: none), the
//      vendored + switch transitions are killed (transition: none), smooth
//      scrolling is stilled (scroll-behavior: auto) — and #141's two arms
//      (spinner SLOWED to 2.4s, drawer killed) survive untouched. A future
//      "simplification" that softens a kill into a delay tweak dies here
//      even though the sweep's part-coverage would still pass.
// The repo carries no DOM/CSS-engine harness (package.json has no CSS test
// tooling), so nothing computes the rendered motion; the pins prove the
// source shape and the cascade order that decides it.
//
// BLIND SPOTS (disclosed, #241 discipline):
// - No browser truth: an answer that lost the cascade to a LATER
//   same-specificity rule would pass these pins and not paint. Today the
//   answers all live in styles.css, the last sheet imported (main.tsx
//   :7-9), so nothing can outrank them; a future sheet imported AFTER
//   styles.css would have to re-answer, and the sweep's derived import list
//   covers it automatically.
// - Motion defined in JS (canvas loops, WAAPI, inline style transitions) is
//   outside a CSS parse; the only such site today is Chart.js's create-time
//   animation, pinned on the TSX side in reducedMotion260.test.ts.
// - Custom-property DEFINITIONS (--transition-fast: …) are inert values, not
//   motion; the sweep's property set (animation*, transition*,
//   scroll-behavior) is the defect class, not every style.
//
// NON-COVERAGE, verified not assumed:
// vendoredcss156 pins base.css's digest, the import order and the bundle's
// body min-heights — this ticket edits none of them (base.css stays frozen);
// cssTokens259 pins styles.css colour-token shape — the reduce block adds
// NO colour declarations, so its drift sweep is untouched (re-run green as
// the adjacency guard); chartA11y191/211 read styles.css only for
// .visually-hidden; drawerFocus104 pins the .drawer focus ring (the reduce
// block's .drawer arm kills the slide ANIMATION, never the ring).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const read = (path: string) => readFileSync(new URL(path, import.meta.url), 'utf8');

/** Comments stripped — prose must not parse as CSS (vendoredcss156 idiom). */
const strip = (css: string) => css.replace(/\/\*[\s\S]*?\*\//g, '');

/** The CSS files main.tsx imports, in import order (same derivation as
 *  vendoredcss156 — a fourth sheet would be swept automatically). */
function importedCss(): string[] {
  const main = read('./main.tsx');
  return [...main.matchAll(/^import '\.\/([^']+\.css)';$/gm)].map((m) => m[1]);
}

const REDUCE_MEDIA = /prefers-reduced-motion\s*:\s*reduce/i;
/** A motion declaration: animation-* / transition-* (hyphenated variants)
 *  or scroll-behavior. A custom-property definition (`--transition-fast: …`)
 *  does NOT match — the character before the name is '-', not a boundary. */
const MOTION_DECL = /(^|[;{\s])(animation|transition)(-[a-zA-Z]+)?\s*:|\bscroll-behavior\s*:/;

interface Rule {
  file: string;
  /** Normalised selector text (whitespace collapsed), e.g. `.chip, .cv-tag`. */
  sel: string;
  /** Comment-stripped declaration body, brace-matched. */
  body: string;
  /** True when the rule sits inside a matching @media frame. */
  reduce: boolean;
}

/** One forward pass per sheet: every non-at-rule frame with its body and the
 *  reduce-motion enclosure it sits in. Unclosed braces fail loudly. */
function walkSheet(file: string, code: string): Rule[] {
  const rules: Rule[] = [];
  const stack: { sel: string; start: number }[] = [];
  const mediaStack: string[] = []; // conditions of the @media frames open now
  let buf = '';
  for (let i = 0; i < code.length; i++) {
    const ch = code[i];
    if (ch === '{') {
      const sel = buf.trim().replace(/\s+/g, ' ');
      stack.push({ sel, start: i });
      if (/^@media\b/i.test(sel)) mediaStack.push(sel);
      buf = '';
    } else if (ch === '}') {
      const frame = stack.pop();
      assert.ok(frame, `${file}: unbalanced '}' at offset ${i} — fail closed`);
      if (/^@media\b/i.test(frame.sel)) mediaStack.pop();
      const reduce = mediaStack.some((m) => REDUCE_MEDIA.test(m));
      if (!frame.sel.startsWith('@')) {
        rules.push({ file, sel: frame.sel, body: code.slice(frame.start + 1, i).trim(), reduce });
      }
      buf = '';
    } else {
      buf += ch;
    }
  }
  assert.equal(stack.length, 0, `${file}: unclosed braces — fail closed`);
  return rules;
}

const sheets = importedCss();
const sheetRules = new Map<string, Rule[]>(sheets.map((f) => [f, walkSheet(f, strip(read(`./${f}`)))]));

/** part -> the answer bodies inside ANY reduce block, any imported sheet. */
function reduceAnswers(): Map<string, string[]> {
  const answers = new Map<string, string[]>();
  for (const [file, rules] of sheetRules) {
    for (const rule of rules) {
      if (!rule.reduce) continue;
      for (const part of rule.sel.split(',').map((p) => p.trim()).filter(Boolean)) {
        const list = answers.get(part) ?? [];
        list.push(`${file}: ${rule.body.replace(/\s+/g, ' ')}`);
        answers.set(part, list);
      }
    }
  }
  return answers;
}

// ---- arm 1: the drift sweep ------------------------------------------------

test('#260 every motion surface in the shipped CSS answers prefers-reduced-motion', () => {
  assert.ok(sheets.length >= 3, `main.tsx must import at least the three known sheets, found ${sheets.length}`);
  const answers = reduceAnswers();
  const unguarded: string[] = [];
  let sites = 0;
  for (const file of sheets) {
    for (const rule of sheetRules.get(file)!) {
      if (rule.reduce || !MOTION_DECL.test(rule.body)) continue;
      sites += 1;
      for (const part of rule.sel.split(',').map((p) => p.trim()).filter(Boolean)) {
        if (!answers.has(part)) unguarded.push(`${file} ${rule.sel} (part: ${part})`);
      }
    }
  }
  // Fail-closed floor: the parser must actually see the known inventory.
  // Pristine base @ 72be77a4 had exactly 10 sites (6 vendored + 4 project);
  // the fix adds answers, never sites, so the count is stable either side.
  assert.ok(sites >= 10, `the sweep only found ${sites} motion sites — the parser or the sheets broke (fail closed)`);
  assert.deepEqual(
    unguarded,
    [],
    `motion surfaces with NO prefers-reduced-motion answer — guard each one inside a @media (prefers-reduced-motion: reduce) block in styles.css (the last-imported sheet, so source order wins): ${unguarded.join(' | ')}`,
  );
});

// ---- arm 2: the answers are real suppressions ------------------------------

test('#260 the reduce answers kill the motion they name, and #141 survives', () => {
  const answers = reduceAnswers();
  /** The single answer body for a selector part, fail-closed. */
  const bodyOf = (part: string): string => {
    const bodies = answers.get(part);
    assert.ok(bodies && bodies.length > 0, `no reduce-block rule answers ${part} — fail closed`);
    assert.equal(bodies.length, 1, `${part} is answered ${bodies.length} times — ambiguous, re-pin deliberately`);
    return bodies[0];
  };
  // The infinite pulse: KILLED, not slowed — an endless scale pulse is the
  // canonical vestibular offender (WCAG 2.3.3 class).
  assert.match(bodyOf('.pulse-dot::after'), /animation:\s*none\s*;/, 'the pulse must be killed under reduce motion (#260)');
  // Every vendored + project transition surface: killed.
  for (const part of ['a', '.btn', '.glass-card', '.chip', '.cv-tag', '.switch span', '.switch span::before']) {
    assert.match(bodyOf(part), /transition:\s*none\s*;/, `${part} must have its transition killed under reduce motion (#260)`);
  }
  // Smooth scrolling is motion too: stilled.
  assert.match(bodyOf('html'), /scroll-behavior:\s*auto\s*;/, 'html scroll-behavior must be stilled under reduce motion (#260)');
  // #141's provenance arms survive the #260 extension: the spinner keeps a
  // SLOW turn (a deliberate exception — "working" still reads as working),
  // the drawer slide is killed.
  assert.match(bodyOf('.spinner'), /animation-duration:\s*2\.4s\s*;/, "#141's slowed spinner must survive (#260 must not 'simplify' it)");
  assert.match(bodyOf('.drawer'), /animation:\s*none\s*;/, "#141's killed drawer slide must survive (#260)");
});
