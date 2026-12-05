// Ticket #88: the dashboard nav rework. Five owner requests — Federation
// absorbs Peering and Fed performance, Users absorbs Invites (section), the
// dropped routes redirect, and both nav columns get an exact order. No DOM
// harness here (node --test only), so the JSX wiring is source-pinned (the
// hardening.test.ts pattern) and the route/nav tables are imported and
// asserted directly. #90 reshaped the Federation page inside that contract:
// Peering moved from an inline section to a hub-only head button + drawer
// (like the perf one), so the peering pins below read the drawer shape.
// #100 reshaped the Users page the same way: the Invites section moved into
// a head-button drawer, so the invites pins below read that shape too.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { ADMIN_ROUTES, ROUTES } from './routes.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// ---------- admin nav: exact order, merged entries gone ----------

test('#88 admin nav order is exactly the owner list', () => {
  assert.deepEqual(
    ADMIN_ROUTES.map((r) => `${r.label}|${r.path}`),
    [
      'Model catalog|/admin/models',
      'Backends|/admin/backends',
      'Notices|/admin/notices',
      'Users|/admin/users',
      'All usage|/admin/usage',
      'All history|/admin/history',
      'Federation|/admin/federation',
      'Settings|/admin/settings',
      'Audit log|/admin/audit',
    ],
    'admin nav order/labels/paths are pinned as one list',
  );
});

test('#88 the merged admin entries are off the menu', () => {
  for (const gone of ['/admin/fedperf', '/admin/peering', '/admin/invites']) {
    assert.ok(
      !ADMIN_ROUTES.some((r) => r.path === gone),
      `${gone} merged into its host page — it must not keep a menu entry`,
    );
  }
});

// ---------- dropped routes: constants kept, redirects wired ----------

test('#88 the three dropped routes keep legacy constants for their redirects', () => {
  assert.equal(ROUTES.adminInvitesLegacy, '/admin/invites');
  assert.equal(ROUTES.adminFedPerfLegacy, '/admin/fedperf');
  assert.equal(ROUTES.adminPeeringLegacy, '/admin/peering');
});

test('#88 the dropped routes redirect to their merged hosts (replace, like #7)', () => {
  const app = src('./App.tsx');
  // One table drives the redirect routes (the file's own one-list rule, #88
  // fix round): a redirect cannot exist on one side only.
  assert.match(app, /const LEGACY_REDIRECTS: \{ from: string; to: string \}\[\] = \[/);
  const redirects: [string, string][] = [
    ['adminServersLegacy', 'ROUTES.adminFederation'],
    ['adminInvitesLegacy', '`${ROUTES.adminUsers}#invites`'],
    ['adminFedPerfLegacy', 'ROUTES.adminFederation'],
    ['adminPeeringLegacy', 'ROUTES.adminFederation'],
  ];
  for (const [legacy, target] of redirects) {
    assert.match(
      app,
      new RegExp(`\\{ from: ROUTES\\.${legacy}, to: ${target.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')} \\}`),
      `${legacy} must redirect to ${target}`,
    );
  }
  // The table is the only source of the redirect routes.
  assert.match(
    app,
    /LEGACY_REDIRECTS\.map\(\(r\) => \(\s*<Route\s+key=\{r\.from\}\s+path=\{childPath\(r\.from\)\}\s+element=\{<Navigate to=\{r\.to\} replace \/>\}/,
  );
});

// ---------- user nav: exact order, gates intact ----------

test('#88 user nav order is exactly the owner list (My * contiguous, History after)', () => {
  const layout = src('./Layout.tsx');
  const nav = layout.slice(layout.indexOf('<nav>'), layout.indexOf('</nav>'));
  const order = [...nav.matchAll(/to=\{ROUTES\.(\w+)\}/g)].map((m) => m[1]);
  assert.deepEqual(order, [
    'dashboard',
    'models',
    'usage',
    'fairness',
    'keys',
    'servers',
    'history',
    'chat',
    'agents',
    'setup',
  ]);
});

test('#88 the conditional user entries keep their visibility gates', () => {
  const layout = src('./Layout.tsx');
  const nav = layout.slice(layout.indexOf('<nav>'), layout.indexOf('</nav>'));
  // My fairness: only while this box federates.
  assert.match(nav, /\{\(fed\.role === 'hub' \|\| fed\.role === 'spoke'\) && \(\s*<NavLink to=\{ROUTES\.fairness\}/);
  // My backends: only while the self-service toggle is on.
  assert.match(nav, /\{ub\.enabled && \(\s*<NavLink to=\{ROUTES\.servers\}/);
  // Chat: only while CHAT_PAGE is on.
  assert.match(nav, /\{chatOn && \(\s*<NavLink to=\{ROUTES\.chat\}/);
  // Connect server (setup guide): only while this instance is a hub.
  assert.match(nav, /\{fed\.role === 'hub' && \(\s*<NavLink to=\{ROUTES\.setup\}/);
});

// ---------- Federation page: peering drawer + perf drawer ----------

test('#90 the Federation page opens Peering from a head button, as a drawer', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The inline section is gone; the body is the lazy drawer content.
  assert.doesNotMatch(fed, /<PeeringSection \/>/, 'the inline section moved into the drawer');
  assert.doesNotMatch(fed, /from '\.\/AdminPeering'/, 'the panel no longer lives under pages/');
  assert.match(fed, /const PeeringContent = lazyPage\(\(\) => import\('\.\.\/components\/PeeringSection'\)\)/);
  // Trigger button in the page head, drawer state, and the close path —
  // the same contract the perf drawer uses.
  assert.match(fed, /const \[peeringOpen, setPeeringOpen\] = useState\(false\)/);
  assert.match(fed, /onClick=\{\(\) => setPeeringOpen\(true\)\}/);
  assert.match(
    fed,
    /\{peeringOpen && persistedRole === 'hub' && \(\s*<Drawer title="Peering" onClose=\{\(\) => setPeeringOpen\(false\)\} wide>/,
    'the drawer renders only while open AND on the persisted hub role; onClose clears the flag',
  );
  assert.match(
    fed,
    /<Suspense fallback=\{<Loading label="Loading peering…" \/>}\s*>\s*<PeeringContent \/>\s*<\/Suspense>/,
  );
});

test('#90 the Peering button is hub-only: a spoke or standalone never mounts the link list', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // Peering requires role=hub with a federation name, so the button — and
  // with it the drawer body and its peerLinks() fetch — is gated on the
  // PERSISTED role (#90 review): the draft select must not open a server
  // surface the box does not have yet.
  assert.match(
    fed,
    /\{persistedRole === 'hub' && \(\s*<button className="btn" onClick=\{\(\) => setPeeringOpen\(true\)\}>/,
    'no Peering button off a persisted hub: peerLinks() must not fire for spoke/standalone/draft-hub',
  );
});

test('#90 the Peering panel is drawer content now, with its data fetch intact', () => {
  const peering = src('./components/PeeringSection.tsx');
  assert.match(peering, /export default function PeeringSection/, 'default export: lazyPage needs it');
  assert.doesNotMatch(peering, /AdminPeeringPage/, 'the page export is gone — it is drawer content');
  assert.match(peering, /<h3>Peering<\/h3>/);
  assert.match(peering, /useLoad\(\(\) => api\.peerLinks\(\), \[\]\)/, 'the link list still loads itself');
});

test('#88 the Fed-performance drawer opens from the page head and closes back', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // Trigger button in the page head, drawer state, and the close path.
  assert.match(fed, /const \[perfOpen, setPerfOpen\] = useState\(false\)/);
  assert.match(fed, /onClick=\{\(\) => setPerfOpen\(true\)\}/);
  assert.match(
    fed,
    /\{perfOpen && curRole !== 'standalone' && \(\s*<Drawer title="Federation performance" onClose=\{\(\) => setPerfOpen\(false\)\} wide>/,
    'the drawer renders only while open (and the role still owns it, #141) and its onClose clears the flag',
  );
  // #141: the role guard mirrors the #90 peering contract — the drawer must
  // not stay mounted when the role moves to standalone under it.
  assert.match(fed, /if \(curRole === 'standalone'\) setPerfOpen\(false\);/);
  // The body is the whole old page, code-split behind Suspense.
  assert.match(
    fed,
    /<Suspense fallback=\{<Loading label="Loading performance…" \/>}>\s*<FedPerfContent \/>\s*<\/Suspense>/,
  );
});

test('#88 the FedPerf body is drawer content now, with its data fetch intact', () => {
  const perf = src('./pages/AdminFedPerf.tsx');
  assert.match(perf, /export default function FedPerfContent/);
  assert.doesNotMatch(perf, /AdminFedPerfPage/, 'the page export is gone — it is drawer content');
  assert.match(perf, /api\.fedAdminPerf\(windowToQuery\(win\)\)/, 'the perf payload still loads');
  assert.match(perf, /<StatsWindowSelect value=\{win\} onChange=\{setWin\} \/>/, 'its own window select lives in the drawer');
});

// ---------- Users page: invites drawer (#100) ----------

test('#100 the Users page opens Invites from a head button, as a drawer', () => {
  const users = src('./pages/Users.tsx');
  // The inline section is gone; the body is the lazy drawer content.
  assert.doesNotMatch(users, /<InvitesSection \/>/, 'the inline section moved into the drawer');
  assert.doesNotMatch(users, /from '\.\/Invites'/, 'the body no longer lives under pages/');
  assert.match(
    users,
    /const InvitesContent = lazyPage\(\(\) => import\('\.\.\/components\/InvitesSection'\)\)/,
    'the drawer body is code-split through the shared one-retry lazyPage',
  );
  // Trigger button, drawer state, and the close path — the same contract the
  // Peering/perf drawers are pinned to.
  assert.match(users, /const \[invitesOpen, setInvitesOpen\] = useState/);
  assert.match(users, /onClick=\{\(\) => setInvitesOpen\(true\)\}/);
  assert.match(
    users,
    /\{invitesOpen && \(\s*<Drawer title="Invites" onClose=\{closeInvites\} wide>/,
    'the drawer renders only while open (conditional mount, not hidden); closeInvites clears the flag',
  );
  assert.match(
    users,
    /<Suspense fallback=\{<Loading label="Loading invites…" \/>\}\s*>\s*<InvitesContent \/>\s*<\/Suspense>/,
  );
});

test('#100 the Invites button sits in the page head, beside the title', () => {
  const users = src('./pages/Users.tsx');
  // Between the head opening and the create-user form: the button belongs to
  // the head row beside the h2, not to the scroll below it.
  const headStart = users.indexOf('<div className="page-head">');
  const bodyStart = users.indexOf('<form className="panel form-row"');
  assert.notEqual(headStart, -1, 'page-head marker missing');
  assert.notEqual(bodyStart, -1, 'create-user form marker missing');
  const head = users.slice(headStart, bodyStart);
  assert.match(head, /page-head-actions/, 'the head keeps the shared actions row');
  assert.match(
    head,
    /<button className="btn" onClick=\{\(\) => setInvitesOpen\(true\)}>\s*Invites\s*<\/button>/,
    'the Invites button lives in the head, before the page body',
  );
});

test('#100 the Invites panel is drawer content now, with its CRUD intact', () => {
  const inv = src('./components/InvitesSection.tsx');
  assert.match(inv, /export default function InvitesSection/, 'default export: lazyPage needs it');
  assert.doesNotMatch(inv, /InvitesPage/, 'the page export is gone — it is drawer content');
  // ocr #100 fix round: the Drawer head renders the "Invites" title and
  // labels the dialog with it — a second heading in the body is a duplicated
  // title (visually, and twice for AT inside one dialog).
  assert.doesNotMatch(inv, /<h3>Invites<\/h3>/, 'no duplicate heading under the drawer title');
  assert.match(inv, /api\.invites\(\)/, 'the list still loads itself');
  assert.match(inv, /api\.createInvite/, 'minting still works');
  assert.match(inv, /api\.revokeInvite/, 'revoking still works');
});

test('#100 the #invites hash opens the drawer on warm navigations too', () => {
  const users = src('./pages/Users.tsx');
  // ocr #100 fix round: reading the hash only at mount covers a cold load;
  // back/forward into /admin/users#invites while the page is mounted changes
  // the hash WITHOUT a remount, so a hash-watching effect must open it. The
  // router location is the source (the repo idiom: Layout/useInstanceValue),
  // so the effect sees exactly what the router sees.
  assert.match(users, /const location = useLocation\(\)/);
  assert.match(
    users,
    /useEffect\(\(\) => \{\s*if \(location\.hash === '#invites'\) setInvitesOpen\(true\);\s*\}, \[location\.hash\]\);/,
    'the hash is watched, not just read at mount',
  );
  // Cold load still opens straight from the initial state (no closed-frame flash).
  assert.match(users, /useState\(\(\) => location\.hash === '#invites'\)/);
});

test('#100 closing the drawer consumes the #invites hash', () => {
  const users = src('./pages/Users.tsx');
  // ocr #100 fix round: dismissal must stick — the URL stops claiming
  // #invites, through the router (replace: the cleared URL replaces the
  // anchored entry, so back/forward and a reload see the honest address).
  assert.match(
    users,
    /const closeInvites = \(\) => \{\s*setInvitesOpen\(false\);\s*if \(location\.hash === '#invites'\) \{\s*navigate\(`\$\{location\.pathname\}\$\{location\.search\}`, \{ replace: true \}\);\s*\}\s*\};/,
  );
  assert.match(
    users,
    /\{invitesOpen && \(\s*<Drawer title="Invites" onClose=\{closeInvites\} wide>/,
    'every close path (×, Escape, scrim) runs the consuming close',
  );
});

test('#100 the lazy drawer body sits behind an error boundary', () => {
  const users = src('./pages/Users.tsx');
  // ocr #100 fix round: lazyPage retries once, then the rejection throws at
  // render and Suspense does not catch throws — without a boundary a missing
  // chunk takes the whole Users page (table, in-progress edits) down. The
  // repo's own boundary component guards the drawer body instead.
  assert.match(users, /import \{ ErrorBoundary \} from '\.\.\/components\/ErrorBoundary'/);
  assert.match(
    users,
    /<ErrorBoundary label="the Invites drawer">\s*<Suspense fallback=\{<Loading label="Loading invites…" \/>\}\s*>\s*<InvitesContent \/>\s*<\/Suspense>\s*<\/ErrorBoundary>/,
  );
});

// ---------- the wide drawer the perf charts need ----------

test('#88 Drawer gained a wide variant and the perf drawer uses it', () => {
  const drawer = src('./components/Drawer.tsx');
  assert.match(drawer, /wide = false/, 'wide is an opt-in prop (fairness drawer keeps the narrow width)');
  assert.match(drawer, /className=\{wide \? 'drawer drawer-wide' : 'drawer'\}/);
  assert.match(src('./styles.css'), /\.drawer-wide \{[^}]*width: min\(920px/);
});

// ---------- fix round (ocr review on the base commit) ----------

test('#88 the Fed-performance button is role-gated like the window select', () => {
  const fed = src('./pages/AdminFederation.tsx');
  assert.match(
    fed,
    /\{curRole !== 'standalone' && \(\s*<button className="btn" onClick=\{\(\) => setPerfOpen\(true\)\}>/,
    'a standalone has no fed tunnels to measure — no button, no empty drawer',
  );
});

test('#88 the perf drawer body uses the SHARED one-retry lazyPage (no hand-rolled copy)', () => {
  // The retry rule is defined once and both callers import it, so they
  // cannot drift (the #50 one-source rule applied to the lazy wrapper).
  assert.match(src('./lazyPage.ts'), /export function lazyPage/);
  assert.match(src('./lazyPage.ts'), /lazy\(\(\) => load\(\)\.catch\(\(\) => load\(\)\)/);
  assert.match(src('./App.tsx'), /import \{ lazyPage \} from '\.\/lazyPage'/);
  assert.doesNotMatch(src('./App.tsx'), /function lazyPage</, 'App must not keep a private copy');
  assert.match(src('./pages/AdminFederation.tsx'), /import \{ lazyPage \} from '\.\.\/lazyPage'/);
  assert.doesNotMatch(
    src('./pages/AdminFederation.tsx'),
    /\.catch\(\(\) => import\(/,
    'the drawer must not re-implement the retry inline',
  );
});

test('#88 the wide drawer goes full-width below 960px (no 720–958px dead zone)', () => {
  const css = src('./styles.css');
  assert.match(css, /@media \(max-width: 960px\) \{\s*\.drawer-wide \{\s*width: 100%;\s*\}/);
  // The narrow fairness drawer is untouched: base width stays the row-editor
  // width and the ≤720px full-width rule still belongs to plain .drawer.
  assert.match(css, /\.drawer \{[^}]*width: min\(460px/);
});

test('#100 the invites redirect opens the drawer: the hash opens it, the scroll machinery is gone', () => {
  // /admin/invites still redirects to /admin/users#invites (the LEGACY_REDIRECTS
  // pin above holds the target). The hash now seeds the drawer open instead of
  // scrolling to a section that is not mounted until the drawer is.
  const users = src('./pages/Users.tsx');
  assert.match(users, /location\.hash === '#invites'/);
  assert.doesNotMatch(users, /scrollIntoView/, 'nothing scrolls — the body mounts on open');
  assert.doesNotMatch(users, /getElementById\('invites'\)/, 'the dead anchor lookup is gone');
  // The dead anchor CSS went with the scroll.
  assert.doesNotMatch(src('./styles.css'), /#invites \{/);
});
