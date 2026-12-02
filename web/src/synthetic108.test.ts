// Truth-table pins for isSyntheticBackendUrl (ticket #108). The predicate had
// no tests and was narrower than the store's SQL rule: it matched only the
// hub-side borrowed form peer://<id> plus two literal hub:// strings, so
// spoke-side hub://c<conn> rows — and the relayed/peering peer:// forms —
// missed the synthetic treatment (#105) that the server already applies to
// them. The contract is now the canonical-form mirror of syntheticWhereB in
// internal/store/fedmaterialize.go: `base_url LIKE 'peer://%' OR
// base_url LIKE 'hub://%'` — a bare scheme prefix, no shape checks (the one
// case-folding divergence is documented at the predicate in api.ts). Segment
// parsing (connection ids, the relay trailing-dot rule) is the #107
// relayConn parser's job and must not leak in here.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { isSyntheticBackendUrl } from './api.ts';

// Every base_url shape the Go store writes (constructors named per row,
// internal/store/fedmaterialize.go) — all must read synthetic.
const SYNTHETIC: [string, string][] = [
  ['peer://7', 'hub-side borrowed spoke row (PeerBackendURL)'],
  ['hub://c3', 'spoke-side hub catalog (HubBackendURL)'],
  ['peer://c3.7', 'spoke-side relayed spoke catalog (PeerBackendURLVia)'],
  ['peer://p4', 'hub-side peering link catalog (PeerBackendURLLink)'],
  ['peer://c3.p4', 'spoke-side relayed partner catalog (PeerBackendURLViaLink)'],
  ['hub://federation', 'pre-#24 spoke hub backend (FedHubBaseURL)'],
  ['hub://', 'bare scheme still matches the LIKE prefix'],
  ['peer://', 'bare scheme still matches the LIKE prefix'],
  // Prefix semantics, not validity: syntheticWhereB is a LIKE, so even a
  // malformed authority stays synthetic server-side — it must never read as
  // a local backend. The trailing dot is relayConn attribution, not this
  // predicate (peer://c1 is not a relay row of conn 1, but it is synthetic).
  ['peer://c1', 'malformed relay form — LIKE prefix still matches'],
  ['peer://c1.2/v1/chat/completions', 'routed request URL (ParseSynthetic accepts the path form)'],
];

test('#108 every scheme form the Go store writes reads synthetic', () => {
  for (const [url, why] of SYNTHETIC) {
    assert.ok(isSyntheticBackendUrl(url), `${url} must be synthetic: ${why}`);
  }
});

test('#108 negatives: real and near-miss URLs stay local', () => {
  const LOCAL: [string, string][] = [
    ['', 'empty base_url'],
    ['http://localhost:11434/v1', 'plain http backend'],
    ['https://relay.example.fi/v1', 'plain https backend'],
    ['remote://1', 'remote backend is its own scheme (isRemoteBackendUrl)'],
    ['peer:/7', 'one slash is not the scheme'],
    ['hub:/c3', 'one slash is not the scheme'],
    ['xpeer://7', 'the prefix must be anchored'],
    ['peer', 'bare scheme word is not the scheme'],
    ['hub', 'bare scheme word is not the scheme'],
    // SQLite LIKE would fold case and match these server-side, but the
    // routing authority ParseSynthetic (strings.CutPrefix) is
    // case-sensitive and no write path can mint such a row (urlRe demands
    // ^https?:// on every base_url write; federation writes lowercase only)
    // — the divergence is documented at the predicate in api.ts.
    ['Peer://7', 'uppercase scheme — client follows ParseSynthetic, not LIKE folding'],
    ['HUB://c3', 'uppercase scheme — client follows ParseSynthetic, not LIKE folding'],
  ];
  for (const [url, why] of LOCAL) {
    assert.ok(!isSyntheticBackendUrl(url), `${url || '(empty)'} must NOT be synthetic: ${why}`);
  }
});

// ---- cross-language drift pin (same idiom as the #97 checker.go pin) ----

const fedGo = readFileSync(new URL('../../internal/store/fedmaterialize.go', import.meta.url), 'utf8');
const apiTs = readFileSync(new URL('./api.ts', import.meta.url), 'utf8');

test('#108 the client scheme set mirrors syntheticWhereB exactly', () => {
  // Pull the scheme set out of BOTH sources of truth and compare sets: if a
  // scheme is added to the SQL (or the client) alone, this goes red.
  const goLine = fedGo.match(/const syntheticWhereB = `([^`]+)`/);
  assert.ok(goLine, 'syntheticWhereB not found in fedmaterialize.go');
  const goSchemes = [...goLine[1].matchAll(/b\.base_url LIKE '(\w+):\/\/%'/g)].map((m) => m[1]).sort();
  assert.deepEqual(goSchemes, ['hub', 'peer'], 'unexpected syntheticWhereB shape');
  const fn = apiTs.slice(apiTs.indexOf('export function isSyntheticBackendUrl'));
  const clientSchemes = [...fn.slice(0, fn.indexOf('}')).matchAll(/\.startsWith\('(\w+):\/\/'\)/g)]
    .map((m) => m[1])
    .sort();
  assert.deepEqual(clientSchemes, goSchemes, 'client scheme set must equal syntheticWhereB');
});

test('#108 spoke-side hub://c rows get the synthetic treatment (#105)', () => {
  // The unit fact: a spoke-side borrowed row is synthetic.
  assert.ok(isSyntheticBackendUrl('hub://c3'));
  // And the #105 treatment follows it automatically: AdminModels derives its
  // synthetic set ONLY through the predicate, and every #105 surface keys on
  // that same flag — so a hub://c row gets managed-by-the-peer copy and the
  // pp/tg dashes exactly like a hub-side peer:// row.
  const am = readFileSync(new URL('./pages/AdminModels.tsx', import.meta.url), 'utf8');
  // 1. the set is built from the predicate, nothing else;
  assert.match(am, /\.filter\(\(b\) => isSyntheticBackendUrl\(b\.base_url\)\)/);
  assert.match(am, /const isSynthetic = \(m: CatalogModel\) => syntheticBackendIds\.has\(m\.backend_id\)/);
  // 2. the table share-tag guard and the speed formatter take that flag;
  // #116: the guard exempts hub-side borrowed rows (there the stored value is
  // real); a spoke-side hub://c row still fails both guards → no share tag.
  assert.match(am, /\{\(!isSynthetic\(m\) \|\| hubBorrowed\(m\)\) && \(/);
  assert.match(am, /\{speedLabel\(m, isSynthetic\(m\)\)\}/);
  // 3. the drawer receives it, and the lock copy is keyed on it.
  assert.match(am, /synthetic=\{isSynthetic\(drawerModel\)\}/);
  assert.match(am, /if \(hubBorrowed\(m\)\) \{\n\s*return 'Borrowed from a peer/);
  assert.match(am, /return 'Managed by the peer/);
});
