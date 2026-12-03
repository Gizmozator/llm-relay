// Source pin for #133 — the topbar's "Report a bug" control. Same idiom as
// versionBanner123.test.ts (no DOM harness: read the source, fail the suite
// when the invariant disappears). The URL has exactly ONE source (#97/#132):
// /api/version issues_url — so the shipped Layout must read it off the
// version state it already polls and name no repo path of its own. The
// bundle-wide sweep over every non-test source lives in rawentry132.test.ts;
// this file pins the topbar wiring itself.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('./Layout.tsx', import.meta.url), 'utf8');
const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8');

test('#133 the link is built from the version state through the https guard', () => {
  // `ver` is the one /api/version load that already feeds the version chip
  // and VersionBanner — no second fetch. safeHttpsUrl is the #97 rule: a
  // missing or non-https value reads as "no link", so the control can never
  // render a dead or javascript: href.
  assert.match(src, /import \{ safeHttpsUrl \} from '\.\/updatecheck'/);
  assert.match(src, /const issuesUrl = safeHttpsUrl\(ver\?\.issues_url\);/);
});

test('#133 no issues_url means no control at all (never a dead button)', () => {
  // The whole left slot is gated on the hardened value — an older server
  // that omits the field, or a fetch that has not landed, renders nothing.
  assert.match(src, /\{issuesUrl && \(\s*<div className="topbar-left">/);
});

test('#133 it is a plain anchor opening a new tab, not scripted navigation', () => {
  assert.match(src, /href=\{issuesUrl\}/);
  assert.match(src, /target="_blank"/);
  assert.match(src, /rel="noopener noreferrer"/);
  assert.match(src, /Report a bug/);
  // A plain anchor is the whole point: no popup blocker can eat it, so there
  // must be no scripted window.open anywhere in the shell.
  assert.ok(!src.includes('window.open'), 'the control must be an anchor, not window.open');
});

test('#133 the control sits in a left slot before the user block', () => {
  const left = src.indexOf('className="topbar-left"');
  const user = src.indexOf('className="topbar-user"');
  assert.ok(left !== -1, 'the left slot is rendered');
  assert.ok(user !== -1, 'the user block is still rendered');
  assert.ok(left < user, 'the left slot precedes .topbar-user in the bar');
});

test('#133 the split is an auto margin on the slot, not space-between', () => {
  // space-between would slide .topbar-user to the LEFT edge whenever the
  // slot is absent (no issues_url) — margin-right:auto keeps the bar's
  // existing flex-end behaviour intact in that case.
  const slot = css.match(/\.topbar-left \{[^}]*\}/);
  assert.ok(slot, '.topbar-left is styled');
  assert.match(slot![0], /margin-right: auto;/);
  const bar = css.match(/\.topbar \{[^}]*\}/);
  assert.ok(bar, '.topbar is styled');
  assert.match(bar![0], /justify-content: flex-end;/);
});

test('#133 the shipped Layout names no repo path — the URL rides /api/version', () => {
  assert.ok(!src.includes('github.com'), 'Layout must not hardcode an issues URL (#97/#132)');
  assert.ok(!src.includes('Gizmozator'), 'Layout must not name the repo (#132)');
});
