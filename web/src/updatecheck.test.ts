// Ticket #86 pins: the update-available banner policy. The pure rules live in
// updatecheck.ts and are unit-tested here; the JSX wiring and the localStorage
// dismissal the node runner cannot execute are source-pinned (same pattern as
// fedperf61.test.ts / notices.test.ts).
// Ticket #97 pins: the repo path lives once — in internal/updatecheck — and
// rides to the UI on /api/version; the web sources must not hardcode it.
// Ticket #98 pins: the update fields are declared once (api.ts) and the
// banner's UpdateInfo is Pick-derived from VersionInfo — no hand mirror.
// Ticket #99 pins: the ONE combined version banner — the escalation matrix
// (red outdated wins, GitHub release rides along) is the pure
// decideVersionBanner, and the shell renders exactly one version banner.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { shouldShowUpdateBanner, safeReleasesHref, decideVersionBanner, DISMISS_STORAGE_KEY } from './updatecheck.ts';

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
  assert.match(updatecheckSrc, /^import type \{ VersionInfo(, VersionWarn)? \} from '\.\/api\.ts';$/m);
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

// ---- combined banner decision (#99): the escalation matrix ----

// A connected peer running newer (the red side's trigger) and a newer GitHub
// release (the blue side's trigger), as /api/version would deliver them.
const peer = { name: 'spoke-a', kind: 'spoke' as const, version: 'v0.4.0', state: 'newer' as const };
const RED = { version: 'v0.3.9', outdated: true, warn_enabled: true, newer_than: [peer] };
const CALM = { version: 'v0.3.9', outdated: false, warn_enabled: true, newer_than: [] };
const UP = { update_available: true, latest_version: 'v0.4.0', releases_url: 'https://example.invalid/releases' };
const never = () => false;

test('#99 red wins when a connected peer runs newer', () => {
  const d = decideVersionBanner(RED, never);
  assert.equal(d?.tone, 'error');
  assert.deepEqual(d?.tone === 'error' && d.newerThan, [peer]); // wording names the peers
  assert.equal(d?.tone === 'error' && d.update, null); // no GitHub release in play
});

test('#99 blue shows alone when only GitHub has a newer release', () => {
  const d = decideVersionBanner({ ...CALM, ...UP }, never);
  assert.deepEqual(d, { tone: 'info', version: 'v0.4.0', releasesHref: 'https://example.invalid/releases' });
});

test('#99 both fire → ONE red banner carrying the releases link', () => {
  // The #99 escalation: never two banners — the red alert wins and the
  // GitHub fact rides along as its link.
  const d = decideVersionBanner({ ...RED, ...UP }, never);
  assert.equal(d?.tone, 'error');
  assert.deepEqual(d?.tone === 'error' && d.update, {
    version: 'v0.4.0',
    releasesHref: 'https://example.invalid/releases',
  });
});

test('#99 neither fires → nothing', () => {
  assert.equal(decideVersionBanner(CALM, never), null);
  assert.equal(decideVersionBanner(null, never), null);
  assert.equal(decideVersionBanner(undefined, never), null);
});

test('#99 admin mute (warn_enabled=false) falls back to the blue banner', () => {
  // version_warn off does not silence the GitHub notice — it only mutes red.
  const d = decideVersionBanner({ ...RED, warn_enabled: false, ...UP }, never);
  assert.equal(d?.tone, 'info');
  assert.equal(decideVersionBanner({ ...RED, warn_enabled: false }, never), null);
});

test('#99 outdated without a peer list is not red (#50 defense)', () => {
  // "older than —" is worse than no banner; the GitHub fact still rides blue.
  const d = decideVersionBanner({ ...RED, newer_than: [], ...UP }, never);
  assert.equal(d?.tone, 'info');
  assert.equal(decideVersionBanner({ ...RED, newer_than: [] }, never), null);
});

test('#99 dismissal re-arms per version and never silences the red banner', () => {
  const dismissed = (v: string) => v === 'v0.4.0';
  // The dismissed release stays hidden…
  assert.equal(decideVersionBanner({ ...CALM, ...UP }, dismissed), null);
  // …a newer release (different version) re-arms the banner…
  assert.equal(decideVersionBanner({ ...CALM, ...UP, latest_version: 'v0.4.1' }, dismissed)?.tone, 'info');
  // …red itself is never silenced (admin mute only, #99)…
  const d = decideVersionBanner({ ...RED, ...UP }, dismissed);
  assert.equal(d?.tone, 'error');
  // …but the GitHub ride-along respects the same per-version dismissal as
  // the blue arm (#99 ocr round): the dismissed version does NOT resurface
  // inside the red banner…
  assert.equal(d?.tone === 'error' && d.update, null);
  // …while an undismissed release still rides along with its link.
  const d2 = decideVersionBanner({ ...RED, ...UP, latest_version: 'v0.4.1' }, dismissed);
  assert.deepEqual(d2?.tone === 'error' && d2.update, {
    version: 'v0.4.1',
    releasesHref: 'https://example.invalid/releases',
  });
});

test("#99 the red banner's link obeys the same https-only guard", () => {
  // releases_url is runtime data on both paths: a non-https value must read
  // as "no link" (plain-text version fallback), never as a javascript: href.
  const d = decideVersionBanner({ ...RED, ...UP, releases_url: 'javascript:alert(1)' }, never);
  assert.equal(d?.tone, 'error');
  assert.deepEqual(d?.tone === 'error' && d.update, { version: 'v0.4.0', releasesHref: null });
});

test('#99 update_available without a usable version raises nothing', () => {
  assert.equal(decideVersionBanner({ ...CALM, update_available: true, latest_version: null }, never), null);
  const d = decideVersionBanner({ ...RED, update_available: true, latest_version: '' }, never);
  assert.equal(d?.tone, 'error'); // red stands on its own facts
  assert.equal(d?.tone === 'error' && d.update, null); // nothing linkable to append
});

test('#97 the https guard is applied where the decision is made', () => {
  // The guard moved out of Layout into the pure decision (#99): the raw
  // releases_url is hardened exactly once, in newerRelease.
  const uc = readFileSync(new URL('./updatecheck.ts', import.meta.url), 'utf8');
  assert.match(uc, /safeReleasesHref\(info\.releases_url\)/);
});

// ---- JSX wiring + localStorage dismissal (source pins) ----

const layout = readFileSync(new URL('./Layout.tsx', import.meta.url), 'utf8');
const banner = readFileSync(new URL('./components/VersionBanner.tsx', import.meta.url), 'utf8');
const api = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

test('#86/#99 the banner component wires the policy and the releases link', () => {
  assert.match(banner, /from '\.\.\/updatecheck'/);
  assert.match(banner, /decideVersionBanner\(ver,/);
  // The link comes from the server's response (#97) — the URL must not be
  // retyped in JSX, and no local constant stands behind it. The raw field
  // never reaches the component at all: only decide's https-guarded value
  // (pinned above) can become an href. #99 ocr round: the link contract
  // lives ONCE in VersionLink — exactly one anchor in the file, fed only by
  // the guarded releasesHref prop, with the plain-text fallback on null.
  assert.equal((banner.match(/<a /g) ?? []).length, 1);
  assert.match(banner, /href=\{releasesHref\}/);
  assert.match(banner, /releasesHref !== null \?/);
  assert.match(banner, /<VersionLink version=\{decision\.update\.version\} releasesHref=\{decision\.update\.releasesHref\} \/>/);
  assert.match(banner, /<VersionLink version=\{decision\.version\} releasesHref=\{decision\.releasesHref\} \/>/);
  assert.doesNotMatch(banner, /releases_url/);
  assert.doesNotMatch(banner, /github\.com\/Gizmozator\/llm-relay\/releases/);
  // The version string is what is shown and linked, on both arms.
  assert.match(banner, /\{decision\.update\.version\}/);
  assert.match(banner, /\{decision\.version\}/);
  // A dismiss affordance exists, calls the handler, and is exactly one —
  // type="button" because a bare <button> defaults to submit (#99 ocr round).
  assert.match(banner, /onClick=\{dismissUpdate\}/);
  assert.match(banner, /<button type="button"/);
  assert.equal((banner.match(/<button/g) ?? []).length, 1);
  // No dead style hooks (review round): every class the banner sets has a rule.
  assert.doesNotMatch(banner, /update-banner-text/);
});

test('#99 only the blue banner offers Dismiss; red is admin-muted only', () => {
  // The red branch returns before the info branch renders its button, so the
  // source slice from the error branch up to the info banner holds no button.
  const redAt = banner.indexOf("if (decision.tone === 'error')");
  const statusAt = banner.indexOf('role="status"');
  assert.ok(redAt > 0 && statusAt > redAt, 'the red branch must return before the info banner renders');
  assert.doesNotMatch(banner.slice(redAt, statusAt), /<button/);
  assert.match(banner, /role="alert"/); // red keeps its alert semantics
});

test('#99 Layout renders exactly one version banner', () => {
  // The two inline banners are gone from the shell: the slot holds the
  // notice stack and the single combined banner, and the escalation rules
  // cannot be re-implemented in Layout — they live in decide().
  assert.match(layout, /<VersionBanner ver=\{ver\} \/>/);
  assert.equal((layout.match(/<VersionBanner/g) ?? []).length, 1);
  assert.doesNotMatch(layout, /banner-error|banner-info|version-banner/);
  assert.doesNotMatch(layout, /This relay is out of date|A new version is available/);
  assert.doesNotMatch(layout, /shouldShowUpdateBanner|decideVersionBanner/);
});

test('#86 dismissal is read LAZILY so the first paint is already correct', () => {
  // The flash fix (review round): the stored version must be read in the
  // useState INITIALIZER, not in a post-paint effect — an effect renders the
  // banner for one frame before hiding a dismissed release. (#99 moved the
  // banner from Layout into components/VersionBanner.tsx; the rule is the
  // same and so is this pin.)
  assert.match(banner, /useState<string \| null>\(\(\) =>/);
  assert.doesNotMatch(banner, /useEffect\(\(\) => \{\s*const v = /);
  // Read on init (to hide an already-dismissed release) and write on dismiss,
  // both through the single prefixed key — via the shared safe wrapper
  // (storage.ts, #141), which owns the try/catch so the policy lives once.
  assert.match(banner, /readStored\(DISMISS_STORAGE_KEY\)/);
  assert.match(banner, /writeStored\(DISMISS_STORAGE_KEY, v\)/);
  assert.doesNotMatch(banner, /window\.localStorage/, 'the banner must not hand-roll storage access');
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
