// Source-level pins for #119 (declared modalities): the admin drawer's
// chip toggles + source label + re-detect action, the sync modal's
// detected-modality line + seed payload on add, the user Models page
// chips, and the api surface (PATCH fields, redetect call). Same pattern
// as adminModels.test.ts: read the source, fail the suite when an
// invariant disappears.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#119 the admin drawer declares modalities: chip toggles per direction', () => {
  const am = src('./pages/AdminModels.tsx');
  // The enum is the closed set, in one place.
  assert.match(am, /const MODALITIES = \['text', 'image', 'video', 'audio'\]/);
  // One chip-toggle row per direction, committed through the PATCH door.
  assert.match(am, /<ModalityChips[\s\S]*?kind="input"[\s\S]*?input_modalities: nextModality\(m\.input_modalities, mod\)/);
  assert.match(am, /<ModalityChips[\s\S]*?kind="output"[\s\S]*?output_modalities: nextModality\(m\.output_modalities, mod\)/);
  // Chips are pressed-state buttons (aria-pressed) — keyboard reachable.
  assert.match(am, /aria-pressed=\{on\}/);
  // The toggle keeps the OTHER declarations (whole-array commit).
  assert.match(am, /function nextModality\(cur: string\[\], mod: string\)/);
});

test('#119 the drawer shows the source label and the re-detect action', () => {
  const am = src('./pages/AdminModels.tsx');
  // Source label: 'manual' vs 'detected' (auto renders as detected).
  assert.match(am, /m\.modalities_source === 'manual' \? 'manual' : 'detected'/);
  // Re-detect button, disabled while one is in flight (no double-fire).
  assert.match(am, /disabled=\{redetecting !== null\}/);
  assert.match(am, /Re-detecting….*Re-detect from engine/s);
  // The page-level action calls the dedicated endpoint and reloads.
  assert.match(am, /api\.redetectModel\(m\.id\)/);
});

test('#119 the api surface carries modalities on both doors + redetect', () => {
  const api = src('./api.ts');
  // PATCH bodies (admin ModelPatch; UserModelPatch is derived from it).
  assert.match(api, /input_modalities: string\[\];/);
  assert.match(api, /output_modalities: string\[\];/);
  // Catalog rows carry the pair + the source stamp.
  assert.match(api, /modalities_source: string;/);
  // The re-detect endpoint call exists and rides POST.
  assert.match(api, /redetectModel: \(id: number\) => request<CatalogModel>\('POST', `\/api\/admin\/models\/\$\{id\}\/redetect`\)/);
  // The add calls carry the seed map (both admin and user surfaces).
  assert.equal((api.match(/modalities\?: Record<string, \{ input_modalities: string\[\]; output_modalities: string\[\] \}>/g) ?? []).length, 2);
});

test('#119 the sync modal shows detected modalities and sends the seeds', () => {
  const bm = src('./components/BackendModals.tsx');
  // The detected line renders only when the probe flagged detection.
  assert.match(bm, /\{m\.detected && \(/);
  assert.match(bm, /in \{m\.input_modalities\?\.join\(','\)\} · out \{m\.output_modalities\?\.join\(','\)\}/);
  // The add call carries the seed map built from the detected entries.
  assert.match(bm, /res = await addModels\(backend\.id, ids, seeds\)/);
  // Only CHECKED rows seed the map (#141) — the payload describes exactly
  // the rows being created.
  assert.match(bm, /if \(m\.detected && m\.input_modalities && m\.output_modalities && checked\.has\(m\.id\)\)/);
});

test('#130 unselected modality chips stay legible on the dark drawer in both themes', () => {
  const css = src('./styles.css');
  // The drawer surface (--panel) is dark navy in both themes, so the
  // unselected chip is pinned to the dashboard's always-dark palette
  // (--muted text + a visible --text outline) instead of base.css's
  // theme-flipping --text-main. Both halves must be present: legible text
  // AND a clickable-looking outline.
  assert.match(css, /\.modality-chip:not\(\.chip-highlight\) \{[^}]*color: var\(--muted\)/);
  assert.match(css, /\.modality-chip:not\(\.chip-highlight\) \{[^}]*border-color: color-mix\(in srgb, var\(--text\) 30%, transparent\)/);
  // The fix is scoped with :not(.chip-highlight): the selected (cyan) state is
  // left entirely to .chip-highlight, so no rule may re-colour a selected chip.
  assert.doesNotMatch(css, /\.modality-chip\.chip-highlight \{/);
});

test('#119 the user Models page shows modality chips beside the name', () => {
  const mp = src('./pages/Models.tsx');
  // The chip component exists and is rendered in the name cell.
  assert.match(mp, /function ModalityBadges\(\{ input, output \}/);
  assert.match(mp, /<ModalityBadges\s+input=\{m\.input_modalities\}\s+output=\{m\.output_modalities\}\s*\/>/);
  // Non-text only: text chips would be noise on every row. BOTH loops
  // (input and output) must carry the rule — pin the count, not one match.
  assert.equal((mp.match(/if \(mod !== 'text'\)/g) ?? []).length, 2);
});
