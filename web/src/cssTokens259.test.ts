// #259 pins: the duplicated status/chip colour language converges onto CSS
// custom properties — every semantic hue the badge/tag/chip/notice/banner/
// toast/btn-danger language PAINTS with is defined in ONE place (:root) and
// every call site references the token, so a palette change cannot miss a
// rule (the drift the hardcoded families carried).
//
// PROVENANCE + ANCHORS (re-verified on the live base @ d0aea3b3 BEFORE
// pinning; the scan anchored all three merged findings — C.95/C.96/C.214,
// filing 37-css-tokens.md — at styles.css:1160, and the cluster is exactly
// there, undrifted at the family level):
//   - .fed-chip-hub    :1160-1164  (#2563eb x2 + #eff6ff)   [C.95]
//   - .fed-chip-spoke  :1165-1171  (#15803d x2 + #f0fdf4)   [C.96]
//   - .fed-chip-name   :1175-1188  (#4f46e5 x2 + #eef2ff)   [C.214]
// The filing's fix sentence extends the cluster to the whole variant
// language: "extract shared tokens for badge/chip/notice variants, migrate
// ALL call sites, keep the AA-verified text/background pairs". The painted
// palette-hue literals outside :root are therefore ALL migrated here —
// badges (:906-973), tags (:1030-1037), btn.danger (:457-464), banners
// (:1128-1138), notice severities (:1234-1248), toasts (:1812-1820),
// error boundary (:1823-1844), price-gate (:1579-1582), danger-zone
// (:1728-1733), vanished (:1957-1961), sidebar active (:104-107) and the
// card-accent gradient (:237-240) — under one principle: no palette-hue or
// status-tint value is painted as a literal outside the token block.
//
// ADJUDICATION (recorded so it is not re-litigated): the scanner offered two
// resolutions — document the light-pill skin as intentional, or recolor to
// the dark rgba system. The filing chose the third path this file pins:
// KEEP the AA-verified pairs byte-for-byte ("keep the AA-verified
// text/background pairs") and converge the DEFINITION SITES onto tokens.
// The light-pill skin is intentional (docs-style role colouring — the role
// diagram in docs/userguide/federation.md draws hub blue / spoke green) and
// the #140 AA verdicts are re-verified at convergence: hub 4.75:1 (the ratio
// the #140 pass left unstated for this sibling — recorded here now),
// spoke 4.79:1 (green-700; green-600 #16a34a measures 3.15:1 and FAILED —
// the frozen-values pin refuses that "simplification"), name 5.62:1
// (indigo-600; indigo-500 #6366f1 measured 3.99:1, rejected). A recolor to
// dark-translucent pills would be a visible redesign needing its own AA
// pass — out of this convergence ticket's scope, reported as an option.
//
// TOKEN MECHANISM: translucent tints derive from the palette hue via
// color-mix(in srgb, var(--hue) N%, transparent) — the #130 idiom this file
// already ships (modalities119.test.ts pins it for .modality-chip). Mixing
// with `transparent` interpolates premultiplied, so the result is exactly
// the hue at N/100 alpha — computed-value-identical to the rgba() literal it
// replaces; ZERO visual change is the design intent of the whole ticket.
//
// PIN SHAPE (disclosed, uiGaps258/chartA11y191 precedent): SOURCE-SHAPE.
// Colour-token convergence is a structural refactor class — the defect is
// how the stylesheet is WRITTEN (literals vs tokens), not a runtime
// behaviour — and the repo carries no DOM/CSS-engine harness (package.json
// has no CSS test tooling). The needles freeze the shipped spelling: an
// equivalent rewrite (different spacing, a different-but-correct derivation)
// must re-pin deliberately. All anchors fail CLOSED (absent / duplicated /
// unbalanced rule -> loud assertion, never a vacuous pass).
//
// BLIND SPOTS (disclosed, #241 discipline):
// - Nothing computes the painted colour: the pins prove the source shape
//   (token references + frozen values), not rendered pixels. The
//   color-mix ≡ rgba equivalence is argued above and holds by spec for
//   mixing with transparent; a browser check is the only true pixel proof
//   and the repo has no harness for one.
// - A later cascade override could still neutralise a converged rule; none
//   exists today — no other rule in any imported stylesheet sets these
//   selectors' colour properties (grepped at pin time).
// - The frozen-value pin covers the SIX chip tokens (the AA-verified
//   cluster); the seven derived tokens (--violet/--teal/--amber-bright +
//   the four text tones) are pinned by reference and by the drift sweep,
//   not by per-value constants — their pre-convergence literals ARE the
//   constants, and the sweep refuses any of them re-appearing outside
//   :root, which is the property that matters.
//
// NON-COVERAGE, verified not assumed (each reader of styles.css opened):
// vendoredcss156 pins base.css's digest + the import order + the bundle's
// body min-heights (this ticket touches none of them); chartA11y191 and
// tableA11y191 read styles.css ONLY for .visually-hidden; drawerFocus104
// pins the .drawer ring only; uiGaps258's C.14 arms pin the
// .notice-dismiss/.notice-more :focus-visible rings (untouched here);
// modalities119's #130 arm pins the .modality-chip:not(.chip-highlight)
// color-mix rules (untouched — and the standing precedent for the idiom
// used below); fairness56/182 pin the net-pos/net-neg colour rules
// (untouched); adminModels pins .drawer-fields/.drawer-scrim/.drawer-overlay
// incl. the narrow-width rgba(0, 0, 0, 0.55) scrim (a NEUTRAL overlay this
// ticket deliberately does not touch); nav88/layout133/settings92/
// catalogCountWrap212/setupguide102 pin layout rules (untouched).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const cssRaw = readFileSync(new URL('./styles.css', import.meta.url), 'utf8');
const code = cssRaw.replace(/\/\*[\s\S]*?\*\//g, '');

function esc(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

/** Body of the single top-level `<selector> { … }` rule, comments stripped
 *  and brace-matched. Absent / duplicated / unbalanced -> loud failure. */
function ruleBody(selector: string): string {
  const sites = [...code.matchAll(new RegExp(`^[ \\t]*${esc(selector)}[ \\t]*\\{`, 'gm'))];
  assert.equal(
    sites.length,
    1,
    `expected exactly one ${selector} rule in styles.css, found ${sites.length} — the anchor moved or duplicated (fail closed)`,
  );
  const open = sites[0].index! + sites[0][0].length - 1; // at the '{'
  let depth = 0;
  for (let i = open; i < code.length; i++) {
    if (code[i] === '{') depth += 1;
    else if (code[i] === '}') {
      depth -= 1;
      if (depth === 0) return code.slice(open + 1, i);
    }
  }
  assert.fail(`the ${selector} rule is not brace-balanced — fail closed`);
  return '';
}

/** The single :root { … } token block as [start, end) offsets into `code`. */
function rootSpan(): [number, number] {
  const sites = [...code.matchAll(/^[ \t]*:root[ \t]*\{/gm)];
  assert.equal(sites.length, 1, `expected exactly one :root block, found ${sites.length}`);
  const open = sites[0].index! + sites[0][0].length - 1;
  let depth = 0;
  for (let i = open; i < code.length; i++) {
    if (code[i] === '{') depth += 1;
    else if (code[i] === '}') {
      depth -= 1;
      if (depth === 0) return [open, i + 1];
    }
  }
  assert.fail('the :root block is not brace-balanced');
  return [0, 0];
}

/** The canonical tint derivation the converged rules ship. */
const mix = (hue: string, pct: number) => `color-mix(in srgb, var(${hue}) ${pct}%, transparent)`;

/** Assert a rule body carries every required declaration and (unless
 *  `allowLiterals`) NO hardcoded colour literal — the convergence contract
 *  per rule. */
function assertConverged(selector: string, required: string[], allowLiterals = false): void {
  const body = ruleBody(selector);
  assert.notEqual(body, '', `${selector} has no rule body`);
  for (const decl of required) {
    assert.ok(
      body.includes(decl),
      `${selector} must ship \`${decl}\` — the converged token form (#259)`,
    );
  }
  if (!allowLiterals) {
    assert.ok(
      !/#[0-9a-fA-F]{3,8}\b/.test(body),
      `${selector} still carries a hardcoded hex literal — the token convergence regressed (#259)`,
    );
    assert.ok(
      !body.includes('rgba('),
      `${selector} still carries a hardcoded rgba() literal — derive it from the palette hue via color-mix (#259)`,
    );
  }
}

// ---- the scan cluster: three federation chips -----------------------------

test('#259 the hub chip paints from --chip-hub tokens, never a hardcoded tint', () => {
  assertConverged('.fed-chip-hub', [
    'color: var(--chip-hub);',
    'border-color: var(--chip-hub);',
    'background: var(--chip-hub-bg);',
  ]);
});

test('#259 the spoke chip paints from --chip-spoke tokens, never a hardcoded tint', () => {
  assertConverged('.fed-chip-spoke', [
    'color: var(--chip-spoke);',
    'border-color: var(--chip-spoke);',
    'background: var(--chip-spoke-bg);',
  ]);
});

test('#259 the federation-name chip paints from --chip-name tokens, never a hardcoded tint', () => {
  assertConverged('.fed-chip-name', [
    'color: var(--chip-name);',
    'border-color: var(--chip-name);',
    'background: var(--chip-name-bg);',
  ]);
});

// ---- the frozen AA values (#140 verdicts) ---------------------------------

// [token, value] — the six chip tokens' pre-convergence literals, which are
// the AA-verified pairs #140 adjudicated. The spoke green is green-700:
// green-600 (#16a34a) measures 3.15:1 on the pill and FAILED AA for the
// small chip text; this pin refuses that regression by construction.
const CHIP_TOKENS: ReadonlyArray<readonly [string, string]> = [
  ['--chip-hub', '#2563eb'],
  ['--chip-hub-bg', '#eff6ff'],
  ['--chip-spoke', '#15803d'],
  ['--chip-spoke-bg', '#f0fdf4'],
  ['--chip-name', '#4f46e5'],
  ['--chip-name-bg', '#eef2ff'],
];

test('#259 the six chip tokens exist once in :root and carry the AA-verified #140 values', () => {
  const [rootStart, rootEnd] = rootSpan();
  for (const [name, value] of CHIP_TOKENS) {
    const defs = [...code.matchAll(new RegExp(`${esc(name)}\\s*:\\s*([^;}]+)[;}]`, 'g'))];
    assert.equal(
      defs.length,
      1,
      `${name} must be defined exactly once (the token block), found ${defs.length} — an undefined token computes to nothing at paint time`,
    );
    const at = defs[0].index!;
    assert.ok(
      at >= rootStart && at < rootEnd,
      `${name} must be defined inside the :root token block, not inline in a rule (#259)`,
    );
    assert.equal(
      defs[0][1].trim().toLowerCase(),
      value,
      `${name} carries ${defs[0][1].trim()} — the frozen value is ${value} (the #140 AA verdict; do not "simplify" it)`,
    );
  }
});

// ---- the variant language: badges ------------------------------------------

test('#259 badge variants derive edge and tint from palette-hue tokens, no rgba literals', () => {
  const badges: ReadonlyArray<readonly [string, string, number, number]> = [
    ['.badge.ok', '--green', 45, 10],
    ['.badge.err', '--red', 45, 10],
    ['.badge.warn', '--amber', 45, 10],
    ['.badge.new', '--accent', 45, 10],
    ['.badge.group', '--accent-dim', 45, 10],
    ['.badge.fed', '--violet', 45, 10],
    ['.badge.remote', '--teal', 45, 10],
    ['.badge.modality', '--amber-bright', 40, 8],
  ];
  for (const [selector, hue, edge, tint] of badges) {
    assertConverged(selector, [
      `border-color: ${mix(hue, edge)};`,
      `background: ${mix(hue, tint)};`,
    ]);
  }
  // .badge.na keeps its token border but its slate wash derives from --muted.
  assertConverged('.badge.na', [
    'color: var(--muted);',
    'border-color: var(--border);',
    `background: ${mix('--muted', 8)};`,
  ]);
  // The semantic fg mapping IS the convergence claim: each variant's text
  // rides its hue token, so the palette line is the only place a colour lives.
  const fg: ReadonlyArray<readonly [string, string]> = [
    ['.badge.ok', 'var(--green)'],
    ['.badge.err', 'var(--red)'],
    ['.badge.warn', 'var(--amber)'],
    ['.badge.new', 'var(--accent)'],
    ['.badge.group', 'var(--accent-dim)'],
    ['.badge.fed', 'var(--violet)'],
    ['.badge.remote', 'var(--teal)'],
    ['.badge.modality', 'var(--amber-bright)'],
  ];
  for (const [selector, decl] of fg) {
    assert.ok(
      ruleBody(selector).includes(`color: ${decl};`),
      `${selector} must paint its text with ${decl} (#259)`,
    );
  }
});

// ---- tags, buttons and panels share the badges' hue tokens ---------------

test('#259 tag, button and panel severity skins share the badges\' hue tokens', () => {
  assertConverged('.tag.warn', ['color: var(--amber);', `border-color: ${mix('--amber', 50)};`]);
  assertConverged('.tag.err', ['color: var(--red);', `border-color: ${mix('--red', 50)};`]);
  assertConverged('.btn.danger', ['color: var(--red);', `border-color: ${mix('--red', 40)};`]);
  assertConverged('.btn.danger:hover:not(:disabled)', [`background: ${mix('--red', 12)};`]);
  assertConverged('.price-gate', [
    `border: 1px solid ${mix('--amber', 45)};`,
    `background: ${mix('--amber', 6)};`,
  ]);
  assertConverged('.danger-zone', [`border: 1px solid ${mix('--red', 40)};`]);
  assertConverged('.vanished', [
    `border: 1px solid ${mix('--amber', 40)};`,
    `background: ${mix('--amber', 7)};`,
  ]);
});

// ---- banners, notices, toasts, boundary: the shared tone tokens ----------

test('#259 banner, notice, toast and boundary severities consume the shared tone tokens', () => {
  assertConverged('.banner-error', [
    `background: ${mix('--red', 10)};`,
    `border-color: ${mix('--red', 40)};`,
    'color: var(--error-text);',
  ]);
  assertConverged('.banner-info', [
    `background: ${mix('--accent', 8)};`,
    `border-color: ${mix('--accent', 35)};`,
    'color: var(--info-text);',
  ]);
  assertConverged('.notice-sev-info', [
    `background: ${mix('--accent', 8)};`,
    `border-color: ${mix('--accent', 35)};`,
    'color: var(--info-text);',
  ]);
  assertConverged('.notice-sev-warn', [
    `background: ${mix('--amber', 10)};`,
    `border-color: ${mix('--amber', 45)};`,
    'color: var(--warn-text);',
  ]);
  assertConverged('.notice-sev-error', [
    `background: ${mix('--red', 10)};`,
    `border-color: ${mix('--red', 40)};`,
    'color: var(--error-text);',
  ]);
  assertConverged('.toast-success', [
    `border-color: ${mix('--green', 50)};`,
    'color: var(--success-text);',
  ]);
  assertConverged('.toast-error', [
    `border-color: ${mix('--red', 55)};`,
    'color: var(--error-text);',
  ]);
  assertConverged('.error-boundary', [`border: 1px solid ${mix('--red', 55)};`]);
  // The detail block's sunken surface (rgba(15, 23, 42, 0.6)) is a NEUTRAL
  // tone with no semantic token and stays as-is — the disclosed exception;
  // only its severity TEXT colour converges.
  assertConverged('.error-boundary-detail', ['color: var(--error-text);'], true);
});

// ---- the accents that ride palette hues ------------------------------------

test('#259 the sidebar active state and the card accent gradient ride palette hue tokens', () => {
  assertConverged('.sidebar nav a.active', [`background: ${mix('--accent', 14)};`]);
  assertConverged('.card-accent', [
    `background: linear-gradient(160deg, ${mix('--accent-dim', 16)}, var(--panel) 60%);`,
  ]);
});

// ---- the drift sweep: no token value survives as a literal outside :root --

// The 13 converged token values (six chip + three hues + four text tones)
// and the nine palette-hue rgb triples the translucent tints used to spell
// out. Outside the :root block NOT ONE may appear — in hex or rgba form —
// or the definition has forked and the drift is back (#259).
const TOKEN_VALUES = [
  '#2563eb', '#eff6ff', '#15803d', '#f0fdf4', '#4f46e5', '#eef2ff',
  '#c084fc', '#2dd4bf', '#fbbf24',
  '#7dd3fc', '#fcd34d', '#fda4af', '#6ee7b7',
];
const HUE_TRIPLES = [
  '16, 185, 129', // --green
  '244, 63, 94', // --red
  '245, 158, 11', // --amber
  '56, 189, 248', // --accent
  '129, 140, 248', // --accent-dim
  '148, 163, 184', // --muted
  '192, 132, 252', // --violet
  '45, 212, 191', // --teal
  '251, 191, 36', // --amber-bright
];

test('#259 no converged token value survives as a hardcoded literal outside :root', () => {
  const [rootStart, rootEnd] = rootSpan();
  const outside = code.slice(0, rootStart) + code.slice(rootEnd);
  const lower = outside.toLowerCase();
  const hexViolations = TOKEN_VALUES.filter((v) => lower.includes(v));
  assert.deepEqual(
    hexViolations,
    [],
    `hardcoded token values outside :root — the definition forked and the #259 drift is back: ${hexViolations.join(', ')}`,
  );
  const rgbaViolations = HUE_TRIPLES.filter((t) => {
    const pattern = t.split(',').map((part) => esc(part.trim())).join('\\s*,\\s*');
    return new RegExp(`rgba\\(\\s*${pattern}\\s*,`, 'i').test(outside);
  });
  assert.deepEqual(
    rgbaViolations,
    [],
    `hardcoded rgba() palette-hue literals outside :root — derive them via color-mix from the hue token (#259): ${rgbaViolations.join(' | ')}`,
  );
});
