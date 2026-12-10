// #294 pins: the single-series chart fill must be DERIVED from the palette
// accent, never hand-copied. web/src/components/LineChart.tsx carried
// SINGLE_FILL as a literal rgba() copy of PALETTE[0] at 12% alpha
// ('rgba(56, 189, 248, 0.12)' = #38bdf8) beside a comment claiming
// "changing PALETTE[0] moves both" — true for SINGLE_COLOR (:37, which
// reads PALETTE[0] directly), FALSE for the fill: a palette edit silently
// desynced the single-series line colour from its area fill, and the
// comment actively misdescribed the very drift it acknowledged. The fix
// derives the fill through the pure leaf hexrgba.ts, so line and fill
// cannot desync by construction.
//
// PROVENANCE + ANCHORS (re-verified live at 256014f9):
//   - components/LineChart.tsx :29-32 PALETTE (first entry '#38bdf8'),
//     :34-36 the false comment, :37 SINGLE_COLOR = PALETTE[0] (derived),
//     :38 SINGLE_FILL = 'rgba(56, 189, 248, 0.12)' (THE hand-copy),
//     consumption :71 (singleDataset backgroundColor; borderColor :70).
//   - Sibling audit (ticket clause, chart lane only): '#38bdf8' occurs
//     exactly once outside the PALETTE definition — the :38 defect. The
//     remaining colour literals are axis CHROME, not palette-derived:
//     '#94a3b8' :131 (legend label), :148 (x ticks), :154 (y ticks) and
//     'rgba(148, 163, 184, 0.12)' :149 (x grid), :162 (y grid) — the
//     slate equals no PALETTE entry; the grid rgba is the ticks hex at
//     12% (a deliberate chrome pairing). CONVERTED-OR-JUSTIFIED verdict:
//     LEFT BYTE-IDENTICAL, justified — they are outside the palette lineage
//     the ticket scopes, and converting them would move the bundle beyond
//     this ticket's single-fill semantic delta (the dist containment gate).
//   - Chart.js consumers: LineChart.tsx is the ONLY chart.js importer in
//     web/src (grep verified); the pages that render <LineChart>
//     (Dashboard, Usage, AdminFedPerf) pass data/formatters only —
//     LineChartProps carries no colour field, so no consumer-side canvas
//     colour derivation exists. Audit surface complete.
//
// PIN SHAPE (disclosed + defended): the derived constants live in
// LineChart.tsx, a .tsx module — JSX + React, not importable under plain
// `node --test` (no DOM harness, package.json carries no test tooling;
// tsconfig even excludes *.test.ts from tsc). Exporting them would mean
// extracting the constants block into a new module — diff surface beyond
// this ticket's one-defect-line fence. So the pin is a two-arm hybrid,
// both halves house-sanctioned:
//   - TIE arm (source-shape, the uiGaps258/chartA11y191/#260 idiom):
//     comment-stripped LineChart.tsx must show the derivation call with
//     exact identifiers (whitespace-tolerant regex, the #288
//     substring-tolerance ergonomics: a deliberate reformat re-pins
//     instead of silently passing), refuse the hand-copy shape, and keep
//     the helper import + SINGLE_COLOR derivation exact. This arm carries
//     the NAMED red on pristine: the literal is present, the derivation
//     absent.
//   - BEHAVIOUR arms (direct-import of the pure leaf, the #260/#289/#291
//     strongest form): hexToRgba's parity value frozen against the exact
//     pre-#294 rendered literal, an INDEPENDENT channel parse cross-check
//     over fixtures (catches transposition/mask/format bugs in the leaf —
//     disclosed limit: it mirrors the obvious algorithm, so a shared
//     conceptual error would pass both; the parity arm anchors absolute
//     truth for the load-bearing pair), and the fail-loud contract:
//     malformed hex throws TypeError, never rgba(NaN, ...).
//   Together: the helper cannot be wrong (behaviour), the call-site cannot
//   re-hand-copy or re-point at another palette entry (tie), and the 12%
//   alpha contract is frozen at both ends. Blind spot disclosed: the tie
//   between the LIVE PALETTE[0] value and the fill is proven structurally
//   (the needle reads the PALETTE[0] symbol), not value-wise — the leaf
//   lives outside the .tsx, so a value-level tie would need the constants
//   extracted (refused above).
//
// RED STATE (recorded, two stages): stage 1 — this file ALONE on pristine
// 256014f9 (294-red-pin.log): the tie arm fails its named assertion; the
// three behaviour arms fail on the not-yet-existing leaf
// (ERR_MODULE_NOT_FOUND — #260's recorded red shape, upgraded here so the
// tie arm carries a named assertion per the orchestrator's bar). Stage 2
// — leaf landed, LineChart.tsx still pristine (294-red-tie.log,
// 294-red-fullsuite.log): behaviour arms green, the tie arm ALONE stays
// red until the fix lands. Stage 3 — fix tip: 4/4 green, full web suite
// 976 -> 980 with the four names below the only additions.
//
// Strip safety: the tie arm uses reducedMotion260.test.ts's exact recipe
// (/* … */ then whole-line // removal); verified inert for THIS file's
// needles at pin time — no needle text occurs inside a string literal, and
// the #294 comment blocks are whole-line // (stripped before matching).
//
// Adjacency (#260 fence honoured): the reducedMotion import (:5), the
// chartAnimation options spread, the brace-matched `new Chart(canvas, {`
// frame and `chart.update('none')` are all untouched by this lane — the
// #260 pin's own header reserves the constants block (:28-37 era) for
// #294 explicitly. cssTokens259 / reducedMotion260 / reducedMotionCss260 /
// strictEquality288 re-run green as adjacency guards at the fix tip.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

// ---- tie arm: the call-site derives, never hand-copies --------------------

test('#294 LineChart derives its single-series fill from PALETTE[0] — never a hand-copy', () => {
  const raw = readFileSync(new URL('./components/LineChart.tsx', import.meta.url), 'utf8');
  const code = raw
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/^[ \t]*\/\/.*$/gm, '');

  // (a) The hand-copy shape is refused. On pristine this is the named red:
  //     the literal IS present until the fix lands.
  const literal = code.match(/const\s+SINGLE_FILL\s*=\s*['"`]rgba\(/g) ?? [];
  assert.equal(
    literal.length,
    0,
    `SINGLE_FILL must not be a hand-copied rgba() literal (#294) — found ${literal.length}; ` +
      'the fill must derive from PALETTE[0] through hexToRgba',
  );

  // (b) The derivation is present, exactly once, with the 12% alpha contract
  //     frozen at the call-site (exact identifiers, whitespace-tolerant).
  const derived = code.match(/const\s+SINGLE_FILL\s*=\s*hexToRgba\(\s*PALETTE\[0\]\s*,\s*0\.12\s*\)\s*;/g) ?? [];
  assert.equal(
    derived.length,
    1,
    `SINGLE_FILL must be derived as hexToRgba(PALETTE[0], 0.12) exactly once (#294) — ` +
      `found ${derived.length} (pristine shape: a hand-copied literal; a re-point at ` +
      'PALETTE[1..] or a changed alpha dies here too)',
  );

  // (c) The helper is imported exactly once, from the pure leaf.
  const imp = code.match(/import\s*\{\s*hexToRgba\s*\}\s*from\s*'\.\.\/hexrgba'\s*;/g) ?? [];
  assert.equal(imp.length, 1, `LineChart must import { hexToRgba } from '../hexrgba' exactly once (#294) — found ${imp.length}`);

  // (d) The adjacent invariant survives: the LINE colour still reads the
  //     palette accent directly (#260's anchor :37 — derive, never copy).
  const color = code.match(/const\s+SINGLE_COLOR\s*=\s*PALETTE\[0\]\s*;/g) ?? [];
  assert.equal(color.length, 1, `SINGLE_COLOR must remain PALETTE[0] exactly once (#294 rides, does not replace) — found ${color.length}`);
});

// ---- behaviour arms: the pure leaf (dynamic import so the tie arm's named
// ---- red survives on pristine, where the leaf does not exist yet) ---------

test('#294 the fill derivation preserves the pre-#294 rendered value byte-for-byte', async () => {
  // PARITY arm (ticket clause): the derived fill for the current palette's
  // accent must equal the exact literal it replaces. This freezes the
  // helper's output on the load-bearing pair as CHARACTERISATION of a
  // fixed input — a future palette edit moves SINGLE_FILL automatically
  // (that is the fix's promise) and does NOT redden this arm.
  const { hexToRgba } = await import('./hexrgba.ts');
  assert.equal(hexToRgba('#38bdf8', 0.12), 'rgba(56, 189, 248, 0.12)', 'the derivation must be behaviour-preserving: the pre-#294 literal, byte-for-byte');
});

test('#294 hexToRgba agrees with an independent channel parse across fixtures', async () => {
  const { hexToRgba } = await import('./hexrgba.ts');
  // Test-local parser: a DIFFERENT code path (slice+parseInt per channel)
  // than the leaf's shift+mask — catches transposed channels, wrong masks
  // and format drift in the leaf. Generic colour fixtures only (privacy:
  // no identity rides any constant).
  const expectedRgba = (hex: string, alpha: number): string => {
    const m = /^#([\da-f]{6})$/i.exec(hex);
    assert.ok(m, `fixture must be six-digit #rrggbb: ${hex}`);
    const channels = [0, 2, 4].map((i) => parseInt(m[1].slice(i, i + 2), 16));
    return `rgba(${channels[0]}, ${channels[1]}, ${channels[2]}, ${alpha})`;
  };
  const hues = [
    '#38bdf8', '#818cf8', '#34d399', '#fbbf24', // the palette's first four (generic hues)
    '#fb7185', '#a78bfa', '#22d3ee', '#f472b6',
    '#000000', '#ffffff', '#0a141e', '#00ff00', '#123456', // edges: black, white, dark, pure green
  ];
  const alphas = [0, 0.12, 0.25, 0.5, 1];
  for (const hex of hues) {
    for (const alpha of alphas) {
      assert.equal(hexToRgba(hex, alpha), expectedRgba(hex, alpha), `hexToRgba(${hex}, ${alpha}) diverges from the independent parse`);
    }
  }
});

test('#294 hexToRgba fails loud on malformed hex instead of emitting NaN channels', async () => {
  const { hexToRgba } = await import('./hexrgba.ts');
  // A garbage-out conversion here would recreate the silent-desync class
  // the module exists to kill: every malformed shape throws TypeError.
  const bad = ['38bdf8', '#38bdf', '#38bdf88', '#gggggg', '', '#38bdf8 ', 'rgb(56,189,248)'];
  for (const hex of bad) {
    assert.throws(() => hexToRgba(hex, 0.12), TypeError, `hexToRgba(${JSON.stringify(hex)}) must throw TypeError, not paint NaN channels`);
  }
});