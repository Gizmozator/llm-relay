// #262 pins: the audit dashboard's category catalog must EQUAL the audit-
// action family census of the server's emit sites, and the census must be
// re-derived from the Go sources at test time so a new emit family reddens
// the pin until the catalog catches up. Finding C.217: AdminAudit.tsx's
// CATEGORIES lacked peering/invite/notice/hubconn although the server emits
// those prefixes, and the server's LIKE '<cat>.%' predicate meant a
// truncated "peer" entry could never surface peering.* rows (token
// collision). The Go-side exact-or-dot-boundary predicate is pinned in
// internal/store/auditcategory262_test.go; this file pins the catalog half.
//
// PROVENANCE — EMIT SITE CENSUS (re-verified live at 86633788, origin/main):
// every audit write goes through store.InsertAudit / insertAuditTx from four
// writer surfaces; the family (first dotted token) per surface:
//   internal/api/*.go (s.audit / s.auditAs wrappers; :line anchors at the
//   census sha):
//     user.*      admin.go:100/253/299/323/330/361/395, invites.go:297,
//                 api.go:916/919/961 (user.self.*)
//     settings.*  admin.go:2728/2813
//     federation.* federation.go:627, fedredlimit.go:74
//     backend.*   admin.go:493/662/711/916, userbackends.go:293/418/444,
//                 remote.go:123/146 (backend.remote.*)
//     model.*     admin.go:1614/1698/2110/2163, usermodels.go:411,
//                 pricegate.go:170 (model.price_accept)
//     group.*     admin.go:2355/2619/2646
//     peer.*      federation.go:270/316/352/394/443/464
//     hubconn.*   federation.go:737/787/850
//     peering.*   peering.go:160/228/280/327/400/482
//     invite.*    invites.go:108/144/298
//     notice.*    notices.go:158/163/235/267, pricegate.go:207/209
//     tls.*       tls.go:100/114
//   internal/store/fedmaterialize.go:1103/1203/1237/1262 (insertAuditTx):
//     model.price_pending / price_cleared / price_autoaccepted
//   internal/fed/manager.go:897/938/1079 (InsertAudit; :1079's action is a
//   variable assigned fed.peer.connect / fed.peer.disconnect at :1070-1072):
//     fed.hub.connect / fed.hub.disconnect / fed.peer.connect|disconnect
//   internal/remote/registry.go:258/278 (InsertAudit):
//     remote.backend.connect / remote.backend.disconnect
// Family census: backend federation fed group hubconn invite model notice
// peer peering remote settings tls user — 14 families; pristine CATEGORIES
// carried 10 of them plus the '' Everything option.
//
// PIN SHAPE (disclosed + defended): AdminAudit.tsx is .tsx (JSX + React)
// and the house has no DOM harness under plain node --test, so the catalog
// arm is the source-shape idiom (uiGaps258 / chartA11y191 / #294 lineage):
// the comment-stripped CATEGORIES array is extracted verbatim and compared
// for SET EQUALITY against the census — missing families AND dead extra
// options both die, and the peer/peering collision pair is asserted
// explicitly because that is the lesson of C.217. The census arm extracts
// the families FROM THE GO SOURCES at test time (whole-file literal scan of
// the four writer surfaces, per-surface sentinel for non-vacuity).
// Block-comment stripping is deliberately NOT applied to the Go scan:
// route globs ("/federation/*", api.go:149, federation.go:3) sit inside
// line comments and would misfire the /*…*/ recipe into deleting real code;
// whole-line // stripping only. Strip safety verified at 86633788: the
// unstripped extraction returns exactly the 54 action literals above and
// zero phantoms, so even a future trailing-comment phantom has to survive
// the sentinel + equality arms to slip through — and equality reddens loud.
//
// RED STATE (recorded, two stages): stage 1 — this file alone on pristine
// 86633788 (262-red.log): the coverage arm fails its named assertion listing
// the four missing families (peering, invite, notice, hubconn); the census
// arm is GREEN pre-fix BY DESIGN (it pins the Go sources, which were
// already correct — the catalog is what drifted). Stage 2 — fix tip: both
// arms green, full web suite green with this file the only addition.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';

// The family census the catalog must equal (sorted; provenance above).
const EMITTED_FAMILIES = [
  'backend', 'federation', 'fed', 'group', 'hubconn', 'invite', 'model',
  'notice', 'peer', 'peering', 'remote', 'settings', 'tls', 'user',
];

// The four Go writer surfaces and the family each must contribute on its
// own (non-vacuity sentinels: a scan that silently finds nothing cannot
// pass as "in agreement").
const WRITER_SURFACES: Array<{ path: string; sentinel: string; dir?: boolean }> = [
  { path: '../../internal/api', sentinel: 'tls', dir: true },
  { path: '../../internal/store/fedmaterialize.go', sentinel: 'model' },
  { path: '../../internal/fed/manager.go', sentinel: 'fed' },
  { path: '../../internal/remote/registry.go', sentinel: 'remote' },
];

// Action-shaped string literals: "family.verb" / "family.a.b" — lowercase
// token, dot, lowercase token. Verified phantom-free across the writer
// surfaces at 86633788 (see header).
const ACTION_LITERAL = /"[a-z][a-z0-9_]*\.[a-z][a-z0-9_.]*"/g;

function stripLineComments(src: string): string {
  // Whole-line // removal only — NEVER the /*…*/ half of the house recipe:
  // the Go writer surfaces carry route globs ("/federation/*") inside line
  // comments, and a /*…*/ pass would eat real code from there to the next
  // "*/". See header, strip-safety paragraph.
  return src.replace(/^[ \t]*\/\/.*$/gm, '');
}

function familiesIn(src: string): Set<string> {
  const out = new Set<string>();
  for (const m of src.match(ACTION_LITERAL) ?? []) {
    out.add(m.slice(1, m.indexOf('.')));
  }
  return out;
}

function categoriesFromPage(): string[] {
  const raw = readFileSync(new URL('./pages/AdminAudit.tsx', import.meta.url), 'utf8')
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/^[ \t]*\/\/.*$/gm, '');
  const m = /const\s+CATEGORIES\s*=\s*\[([\s\S]*?)\n\];/.exec(raw);
  assert.ok(m, 'CATEGORIES array anchor moved in AdminAudit.tsx — re-pin deliberately (#262)');
  return [...m[1].matchAll(/value:\s*'([^']*)'/g)].map((x) => x[1]);
}

function sortedSet(values: Iterable<string>): string {
  return [...new Set(values)].sort().join('|');
}

test('#262 AdminAudit CATEGORIES lists exactly the audit-action families the server emits', () => {
  const values = categoriesFromPage();

  // Shape guards: no duplicate option values (React key collisions), and
  // exactly one '' — the Everything option; a second '' would be a silent
  // no-filter duplicate.
  const empties = values.filter((v) => v === '');
  assert.equal(empties.length, 1, `exactly one '' (Everything) option expected, found ${empties.length}`);
  const nonEmpty = values.filter((v) => v !== '');
  assert.equal(
    new Set(nonEmpty).size,
    nonEmpty.length,
    `CATEGORIES values must be unique — duplicates: ${nonEmpty.filter((v, i) => nonEmpty.indexOf(v) !== i).join(', ')}`,
  );

  // THE named red on pristine: every emitted family is selectable, and
  // nothing dead ships. Missing = the catalog gap (C.217); extra = a
  // dropdown option that can never match a row.
  const have = new Set(nonEmpty);
  const missing = EMITTED_FAMILIES.filter((f) => !have.has(f));
  const extra = nonEmpty.filter((f) => !EMITTED_FAMILIES.includes(f));
  assert.deepEqual(
    missing,
    [],
    `CATEGORIES is missing emitted audit families: ${missing.join(', ')} — ` +
      'the dashboard cannot filter events the server writes (C.217)',
  );
  assert.deepEqual(extra, [], `CATEGORIES carries dead options no family emits: ${extra.join(', ')}`);

  // The C.217 lesson, stated outright: the overlapping pair must BOTH be
  // present under their FULL tokens. A truncated "peer" entry can never
  // match peering.* (the server predicate is exact-or-dot-boundary), so
  // "peer" standing in for "peering" is the defect, not a shorthand.
  assert.ok(have.has('peer') && have.has('peering'),
    "the peer/peering collision pair must both be present under full tokens (#262)");
});

test('#262 the Go emit-site census still equals the pinned family list', () => {
  const union = new Set<string>();
  for (const surface of WRITER_SURFACES) {
    const base = new URL(surface.path, import.meta.url);
    const sources: string[] = surface.dir
      ? readdirSync(base).filter((f) => f.endsWith('.go') && !f.endsWith('_test.go'))
          .map((f) => stripLineComments(readFileSync(new URL(surface.path + '/' + f, import.meta.url), 'utf8')))
      : [stripLineComments(readFileSync(base, 'utf8'))];
    const found = new Set<string>();
    for (const src of sources) {
      for (const fam of familiesIn(src)) found.add(fam);
    }
    // Non-vacuity: a renamed writer or a broken regex must fail loudly here
    // instead of passing as agreement.
    assert.ok(found.has(surface.sentinel),
      `emit-site scan of ${surface.path} found no '${surface.sentinel}' family — the scan is broken or the writer moved; re-pin deliberately (#262)`);
    for (const fam of found) union.add(fam);
  }
  assert.equal(
    sortedSet(union),
    sortedSet(EMITTED_FAMILIES),
    'the server\'s audit-action families drifted from the pinned census — update BOTH this list and AdminAudit CATEGORIES in the same commit (#262)',
  );
});