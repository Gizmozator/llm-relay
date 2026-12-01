// Ticket #86 pins: the update-available banner policy. The pure rules live in
// updatecheck.ts and are unit-tested here; the JSX wiring and the localStorage
// dismissal the node runner cannot execute are source-pinned (same pattern as
// fedperf61.test.ts / notices.test.ts).
// Ticket #97 pins: the repo path lives once — in internal/updatecheck — and
// rides to the UI on /api/version; the web sources must not hardcode it.
// Ticket #98 pins: the update fields are declared once (api.ts) and the
// banner's UpdateInfo is Pick-derived from VersionInfo — no hand mirror.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { shouldShowUpdateBanner, safeReleasesHref, DISMISS_STORAGE_KEY } from './updatecheck.ts';

// ---- pure policy (updatecheck.ts) ----

test('#97/#98 the update fields are declared once (api.ts); updatecheck derives them', () => {
  // #98: UpdateInfo is Pick<VersionInfo, …>, not a hand mirror — the three
  // fields live exactly once, in api.ts's VersionInfo (pinned by the API-type
  // test below), so the banner's view of the payload cannot drift from the
  // API shape: a rename or retype there fails the build here, never silently.
  const updatecheckSrc = readFileSync(new URL('./updatecheck.ts', import.meta.url), 'utf8');
  assert.match(
    updatecheckSrc,
    /export type UpdateInfo = Pick<VersionInfo, 'update_available' \| 'latest_version' \| 'releases_url'>/,
  );
  // No hand-declared mirror of any of the three fields may survive alongside.
  for (const field of ['update_available', 'latest_version', 'releases_url']) {
    assert.ok(
      !new RegExp(`^[ \\t]*${field}\\??:`, 'm').test(updatecheckSrc),
      `updatecheck.ts must not hand-declare ${field} (#98) — it is Pick-derived`,
    );
  }
  // The derivation is type-only: nothing from api.ts reaches runtime, so the
  // module stays import-free for `node --test` (this very file proves it).
  assert.match(updatecheckSrc, /^import type \{ VersionInfo \} from '\.\/api\.ts';$/m);
  assert.doesNotMatch(updatecheckSrc, /^import \{/m);
  // The releases URL is served on /api/version (derived once in Go), so the
  // module exports no RELEASES_URL of its own — an older server omitting the
  // field renders the version without a link, never a dead '#'.
  assert.doesNotMatch(updatecheckSrc, /RELEASES_URL/);
});

test('#86 the dismiss key carries the app prefix, one key holding the version', () => {
  // Same prefix family as notices.ts ('llm-relay.notices.dismissed') so a
  // same-origin neighbour cannot collide with a generic key.
  assert.equal(DISMISS_STORAGE_KEY, 'llm-relay.update.dismissed');
});

test('#97 the link accepts only an absolute https URL (href hardening)', () => {
  // releases_url is runtime data from /api/version: a misconfigured or
  // hostile upstream must never plant a javascript: (or any non-https)
  // value in an href. Anything that is not an absolute https URL reads as
  // "no link" — the banner then renders the version as plain text.
  assert.equal(
    safeReleasesHref('https://github.com/acme/llm-relay/releases'),
    'https://github.com/acme/llm-relay/releases',
  );
  assert.equal(safeReleasesHref('javascript:alert(1)'), null);
  assert.equal(safeReleasesHref('JavaScript:alert(1)'), null);
  assert.equal(safeReleasesHref('http://example.invalid/releases'), null);
  assert.equal(safeReleasesHref(' https://example.invalid/x'), null); // leading space: not absolute
  assert.equal(safeReleasesHref('github.com/x/y'), null);
  assert.equal(safeReleasesHref('//github.com/x/y'), null);
  assert.equal(safeReleasesHref(''), null);
  assert.equal(safeReleasesHref(null), null);
  assert.equal(safeReleasesHref(undefined), null);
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
  // The link comes from the server's response (#97) — the URL must not be
  // retyped in JSX, and no local constant stands behind it. The raw field
  // never reaches an href directly: only the https-guarded value does.
  assert.match(layout, /href=\{releasesHref\}/);
  assert.match(layout, /safeReleasesHref\(ver\?\.releases_url\)/);
  assert.doesNotMatch(layout, /href=\{ver\.releases_url\}/);
  assert.doesNotMatch(layout, /github\.com\/Gizmozator\/llm-relay\/releases/);
  // The version string is what is shown and linked.
  assert.match(layout, /\{ver\.latest_version\}/);
  // A dismiss affordance exists and calls the handler.
  assert.match(layout, /onClick=\{dismissUpdate\}/);
  // No dead style hooks (review round): every class the banner sets has a rule.
  assert.doesNotMatch(layout, /update-banner-text/);
});

test('#86 dismissal is read LAZILY so the first paint is already correct', () => {
  // The flash fix (review round): the stored version must be read in the
  // useState INITIALIZER, not in a post-paint effect — an effect renders the
  // banner for one frame before hiding a dismissed release.
  assert.match(layout, /useState<string \| null>\(\(\) =>/);
  assert.doesNotMatch(layout, /useEffect\(\(\) => \{\s*const v = ver\?\.latest_version/);
  // Read on init (to hide an already-dismissed release) and write on dismiss,
  // both through the single prefixed key.
  assert.match(layout, /localStorage\.getItem\(DISMISS_STORAGE_KEY\)/);
  assert.match(layout, /localStorage\.setItem\(DISMISS_STORAGE_KEY, v\)/);
});

test('#86 the API type carries the update fields (optional for drift)', () => {
  assert.match(api, /update_available\?: boolean/);
  assert.match(api, /latest_version\?: string \| null/);
  assert.match(api, /releases_url\?: string \| null/);
});

// ---- single source of truth for the repo path (#97) ----

const checkerGo = readFileSync(new URL('../../internal/updatecheck/checker.go', import.meta.url), 'utf8');

test('#97 the repo path lives once — in the Go checker source', () => {
  // repoPath is defined exactly once in checker.go, and the checker's API
  // endpoint and the releases page both derive from it (the Go pin
  // TestReleasesURLsShareRepoPath guards the derivation). The literal value
  // is pinned here and in the Go api pin (TestVersionReleasesURLSingleSource):
  // moving the repo turns both red together — they cannot drift apart.
  const defs = checkerGo.match(/repoPath\s*=\s*"[^"]*"/g) ?? [];
  assert.equal(defs.length, 1, 'repoPath must be defined exactly once in checker.go');
  assert.match(checkerGo, /repoPath\s*=\s*"Gizmozator\/llm-relay"/);
});

test('#97 the web sources carry no hardcoded repo path', () => {
  // Source sweep (same idiom as the #86 pins above): the link target rides
  // /api/version releases_url, so no web source may name the repo — a fork
  // changes one Go constant and the rebuilt bundle follows.
  for (const [name, src] of [
    ['updatecheck.ts', readFileSync(new URL('./updatecheck.ts', import.meta.url), 'utf8')],
    ['Layout.tsx', layout],
    ['api.ts', api],
  ] as const) {
    assert.ok(!src.includes('Gizmozator'), `${name} must not hardcode the repo path — it comes from /api/version releases_url (#97)`);
  }
});
