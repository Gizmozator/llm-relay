// Ticket #102: the SetupGuide "No relay on that machine yet?" block must be
// a section header with the two options as h4 headings beneath it. The old
// shape fused the question and Option A into one h3 while Option B sat in a
// panel of its own. No DOM harness here (node --test only), so the JSX is
// source-pinned (the hardening.test.ts pattern).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('./pages/SetupGuide.tsx', import.meta.url), 'utf8');

const H3 = '<h3>No relay on that machine yet?</h3>';
const H4A = '<h4>Option A — full relay server</h4>';
const H4B = '<h4>Option B — bare engine box (remote backend, no dashboard)</h4>';

test('#102 the fused question+Option-A heading is gone', () => {
  assert.ok(
    !src.includes('No relay on that machine yet? Option A'),
    'the question and Option A must not share one heading',
  );
});

test('#102 the section header and both option headings exist at the right levels', () => {
  assert.ok(src.includes(H3), `expected the section header ${H3}`);
  assert.ok(src.includes(H4A), `expected the option heading ${H4A}`);
  assert.ok(src.includes(H4B), `expected the option heading ${H4B}`);
  // Option B is no longer an h3 of its own.
  assert.ok(!src.includes('<h3>Option B'), 'Option B must sit under the section header, not beside it');
});

test('#102 both options sit in the section opened by the header, in order', () => {
  const h3 = src.indexOf(H3);
  const h4a = src.indexOf(H4A);
  const h4b = src.indexOf(H4B);
  assert.ok(h3 > 0 && h4a > h3 && h4b > h4a, 'order: section header, then Option A, then Option B');
  // One section, not two panels with the header orphaned in the first:
  // nothing may close the panel between the header and the last option.
  assert.ok(!src.slice(h3, h4b).includes('</section>'), 'both options stay inside the section opened by the header');
});

test('#102 the option headings are styled to read as headings', () => {
  // The global heading rule sets no font-size, so an unscoped h4 falls back
  // to body size (14px) and stops reading as a heading — the panel needs
  // its own rule (ocr round).
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8');
  const rule = css.match(/\.panel h4\s*\{[^}]*\}/);
  assert.ok(rule, 'styles.css must carry a .panel h4 rule');
  assert.match(rule[0], /font-size:/, 'the .panel h4 rule must set a font-size');
});
