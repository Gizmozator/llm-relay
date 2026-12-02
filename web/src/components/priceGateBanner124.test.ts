// Source pins for #124 — the global pending-prices warning. No DOM harness
// (same idiom as versionBanner123.test.ts): read the sources, fail the suite
// when an invariant disappears. What is pinned: the banner shows on EVERY
// admin page through the Layout banner slot, hides at zero, links to the
// model catalog; the count rides the admin live poll (no dedicated endpoint,
// no new poll loop — Decision 4); and the reject door is GONE (Decision 3).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const read = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const banner = read('./PriceGateBanner.tsx');
const layout = read('../Layout.tsx');
const provider = read('../pricegate.tsx');
const api = read('../api.ts');
const adminModels = read('../pages/AdminModels.tsx');

test('#124 the banner hides at zero (and on unknown)', () => {
  assert.match(banner, /if \(!count \|\| count < 1\) return null;/,
    'a zero/unknown count must render nothing');
});

test('#124 the banner links to the model catalog', () => {
  assert.match(banner, /<Link to=\{ROUTES\.adminModels\}/,
    'the banner must route the admin to the accept doors');
});

test('#124 the banner rides the Layout banner slot (every admin page)', () => {
  // The slot is the shared banner-stack the shell renders on every page;
  // the banner must sit in it beside NoticeStack and VersionBanner.
  const slot = layout.match(/<div className="banner-slot">([\s\S]*?)<\/div>/);
  assert.ok(slot, 'the banner slot exists');
  assert.match(slot![1], /<PriceGateBanner count=\{priceGate\.count\} \/>/,
    'PriceGateBanner must render in the banner slot');
});

test('#124 the count rides the admin live poll — no new endpoint, no timer', () => {
  // Decision 4: the number comes from /api/admin/live (api.live(true, …))
  // and refreshes on navigation/accept — never on a poll loop of its own.
  assert.match(provider, /api\s*\n?\s*\.live\(true/, 'the provider must read the admin live endpoint');
  assert.match(provider, /price_pending_count/, 'the count field must be read');
  assert.doesNotMatch(provider, /setInterval|setTimeout/, 'no poll loop of its own (Decision 4)');
  assert.match(api, /price_pending_count\?: number/, 'LiveResponse carries the admin-only count');
});

test('#124 the reject door is gone from the API client and the catalog UI', () => {
  // Decision 3: reject is deleted, not hidden — "leave it gated" IS the no.
  assert.doesNotMatch(api, /rejectModelPrice/, 'no reject call in the API client');
  assert.doesNotMatch(adminModels, /rejectModelPrice/, 'the catalog has no reject action');
  assert.match(adminModels, /acceptModelPrice/, 'accept remains the admin decision');
});
