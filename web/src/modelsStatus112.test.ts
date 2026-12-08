// Ticket #112: the user-facing Models page shows the dashboard's health
// badge per row. No DOM harness here (node --test only), so the wiring is
// source-pinned (the backends91.test.ts pattern): the badge lives ONCE in
// the shared cells, both pages import it instead of hand-copying, the
// Models page renders a Status column from the /api/models payload — and
// never joins the live endpoint client-side (one source of truth for the
// badge, server-folded per #113).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#112 the badge lives once in the shared cells', () => {
  const cells = src('./components/ModelCells.tsx');
  assert.match(cells, /export function ModelStatusBadges\(/);
  assert.match(cells, /<span className="badge ok">online<\/span>/);
  assert.match(cells, /<span className="badge err">offline<\/span>/);
  // draining rides online, never alone — the dashboard's exact rule.
  assert.match(cells, /\{online && draining && \(/);
  assert.match(cells, /export function PoolStatusCell\(/);
});

test('#112 the dashboard imports the shared badge instead of hand-rolling it', () => {
  const dash = src('./pages/Dashboard.tsx');
  assert.match(
    dash,
    /import \{ ModelStatusBadges, POOL_HINT, PoolStatusCell \} from '\.\.\/components\/ModelCells';/,
  );
  // The online badge markup specifically (the page has an unrelated
  // "streaming response" badge ok — the status badge must not come back).
  assert.ok(!dash.includes('badge ok">online'), 'the badge markup must not be hand-copied back');
  assert.match(
    dash,
    /m\.pool \? <PoolStatusCell \/> : <ModelStatusBadges online=\{m\.online\} draining=\{m\.draining\} \/>/,
  );
});

test('#112 the Models page renders the shared badge in a Status column', () => {
  const page = src('./pages/Models.tsx');
  assert.match(
    page,
    /import \{ PRICE_FIELDS, ModelStatusBadges, PoolStatusCell \} from '\.\.\/components\/ModelCells';/,
  );
  assert.match(page, /<th scope="col">Status<\/th>/);
  assert.match(page, /<PoolStatusCell \/>/);
  // ocr #112: tri-state — a row WITHOUT the field (version skew) dashes;
  // only an explicit verdict renders a badge.
  assert.match(page, /m\.online === undefined \?/);
  assert.match(page, /<ModelStatusBadges online=\{m\.online\} draining=\{m\.draining === true\} \/>/);
  assert.ok(!page.includes('badge ok">online'), 'no hand-copied badge markup');
});

test('#112 the verdict rides /api/models — no live-endpoint join', () => {
  const page = src('./pages/Models.tsx');
  assert.ok(!page.includes('api.live('), 'the health fields come from the server-side fold on /api/models');
  const api = src('./api.ts');
  // PublicModel (the /api/models row type) carries the fields — not just
  // LiveModel (the live endpoint's row type).
  const pub = api.slice(
    api.indexOf('export interface PublicModel'),
    api.indexOf('export interface Settings'),
  );
  assert.ok(pub.length > 0, 'PublicModel interface found');
  assert.match(pub, /online\?: boolean;/);
  assert.match(pub, /draining\?: boolean;/);
});
