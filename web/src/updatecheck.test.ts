// Ticket #86 pins: the update-available banner policy. The pure rules live in
// updatecheck.ts and are unit-tested here; the JSX wiring and the localStorage
// dismissal the node runner cannot execute are source-pinned (same pattern as
// fedperf61.test.ts / notices.test.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { shouldShowUpdateBanner, updateDismissKey } from './updatecheck.ts';

// ---- pure policy (updatecheck.ts) ----

test('#86 dismiss key is namespaced per version', () => {
  assert.equal(updateDismissKey('v0.4.0'), 'update-dismissed:v0.4.0');
  // A different version is a different key → dismissing one does not hide the
  // next release (the banner re-arms on its own).
  assert.notEqual(updateDismissKey('v0.4.0'), updateDismissKey('v0.4.1'));
});

test('#86 banner shows only for a definite newer release', () => {
  const never = () => false;
  assert.equal(shouldShowUpdateBanner({ update_available: true, latest_version: 'v0.4.0' }, never), true);
});

test('#86 banner stays hidden for anything short of a newer release', () => {
  const never = () => false;
  assert.equal(shouldShowUpdateBanner(null, never), false);
  assert.equal(shouldShowUpdateBanner(undefined, never), false);
  assert.equal(shouldShowUpdateBanner({}, never), false); // older server: fields absent
  assert.equal(shouldShowUpdateBanner({ update_available: false, latest_version: 'v0.4.0' }, never), false);
  // A newer flag with no usable version string cannot be shown honestly.
  assert.equal(shouldShowUpdateBanner({ update_available: true, latest_version: null }, never), false);
  assert.equal(shouldShowUpdateBanner({ update_available: true, latest_version: '' }, never), false);
  assert.equal(shouldShowUpdateBanner({ update_available: true }, never), false);
});

test('#86 dismissal is per-version, not global', () => {
  const dismissed = (v: string) => v === 'v0.4.0';
  // The dismissed version stays hidden…
  assert.equal(shouldShowUpdateBanner({ update_available: true, latest_version: 'v0.4.0' }, dismissed), false);
  // …but a newer release (different version) still shows.
  assert.equal(shouldShowUpdateBanner({ update_available: true, latest_version: 'v0.4.1' }, dismissed), true);
});

// ---- JSX wiring + localStorage dismissal (source pins) ----

const layout = readFileSync(new URL('./Layout.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

test('#86 Layout wires the policy and the releases link', () => {
  assert.match(layout, /from '\.\/updatecheck'/);
  assert.match(layout, /shouldShowUpdateBanner\(ver,/);
  // The banner links to the releases page (the ticket's exact target).
  assert.match(layout, /https:\/\/github\.com\/Gizmozator\/llm-relay\/releases/);
  // The version string is what is shown and linked.
  assert.match(layout, /\{ver\.latest_version\}/);
  // A dismiss affordance exists and calls the handler.
  assert.match(layout, /onClick=\{dismissUpdate\}/);
});

test('#86 dismissal is persisted to localStorage keyed per version', () => {
  // Read on mount (to hide an already-dismissed release) and write on dismiss,
  // both keyed via updateDismissKey — the pure module owns the key shape.
  assert.match(layout, /localStorage\.getItem\(updateDismissKey\(v\)\)/);
  assert.match(layout, /localStorage\.setItem\(updateDismissKey\(v\), '1'\)/);
});

test('#86 the API type carries the update fields (optional for drift)', () => {
  assert.match(api, /update_available\?: boolean/);
  assert.match(api, /latest_version\?: string \| null/);
});
