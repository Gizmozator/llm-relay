import { Suspense } from 'react';
import type { ReactNode } from 'react';
import { Navigate, Route, Routes } from 'react-router-dom';
import { AuthProvider } from './auth';
import { FedRoleProvider } from './fedrole';
import { UserBackendsProvider } from './userbackends';
import { ChatPageProvider } from './chatpage';
import { PriceGateProvider } from './pricegate';
import { ToastProvider } from './components/Toast';
import Layout, { RequireAdmin, RequireAuth } from './Layout';
import { Loading } from './components/ui';
import { lazyPage } from './lazyPage';
import { ADMIN_ROUTES, ROUTES, childPath } from './routes';
import type { AdminPath } from './routes';

// Every page is code-split (#50): a login used to parse all eighteen pages —
// charts, the federation tables, the guides — before the first screen. Each
// page now loads when it is first visited; the shell (Layout, providers)
// stays eager because every authenticated route needs it. Suspense lives in
// Layout's content area (the sidebar and topbar stay up while a chunk
// loads); the boundary here covers the routes outside Layout. The one-retry
// rule lives in lazyPage.ts (shared with the Federation page's perf drawer).

const LoginPage = lazyPage(() => import('./pages/Login'));
const DashboardPage = lazyPage(() => import('./pages/Dashboard'));
const UsagePage = lazyPage(() => import('./pages/Usage'));
const HistoryPage = lazyPage(() => import('./pages/History'));
const FairnessPage = lazyPage(() => import('./pages/Fairness'));
const KeysPage = lazyPage(() => import('./pages/Keys'));
const ChatPage = lazyPage(() => import('./pages/Chat'));
const MyServersPage = lazyPage(() => import('./pages/MyServers'));
const AgentGuidePage = lazyPage(() => import('./pages/AgentGuide'));
const SetupGuidePage = lazyPage(() => import('./pages/SetupGuide'));
const BackendsPage = lazyPage(() => import('./pages/Backends'));
const ModelsPage = lazyPage(() => import('./pages/Models'));
const AdminModelsPage = lazyPage(() => import('./pages/AdminModels'));
const AdminAuditPage = lazyPage(() => import('./pages/AdminAudit'));
const AdminFederationPage = lazyPage(() => import('./pages/AdminFederation'));
const UsersPage = lazyPage(() => import('./pages/Users'));
const AdminNoticesPage = lazyPage(() => import('./pages/AdminNotices'));
const SettingsPage = lazyPage(() => import('./pages/Settings'));

/** The element behind each admin path in ADMIN_ROUTES. Every entry is
 *  rendered through RequireAdmin by the map below — adding a page to the
 *  menu without wiring it here shows an empty panel, never an unguarded one
 *  (#50: the ten hand-copied wrappers this replaces were the hazard).
 *
 *  Keyed by `AdminPath`, the union derived from ADMIN_ROUTES: a row added to
 *  the menu without its element is now a compile error, not a blank panel
 *  someone discovers by clicking (#50 ocr). */
const ADMIN_ELEMENTS: Record<AdminPath, ReactNode> = {
  [ROUTES.adminModels]: <AdminModelsPage />,
  [ROUTES.adminBackends]: <BackendsPage />,
  [ROUTES.adminNotices]: <AdminNoticesPage />,
  [ROUTES.adminUsers]: <UsersPage />,
  [ROUTES.adminUsage]: <UsagePage admin={true} />,
  [ROUTES.adminHistory]: <HistoryPage admin={true} />,
  [ROUTES.adminFederation]: <AdminFederationPage />,
  [ROUTES.adminSettings]: <SettingsPage />,
  [ROUTES.adminAudit]: <AdminAuditPage />,
};

/** Legacy paths → merged hosts, one table driving the redirect routes below
 *  (the file's own one-list rule, #50): a redirect cannot exist on one side
 *  only. The route stays as a redirect so old bookmarks and links keep
 *  working; replace keeps it out of the back-stack so the browser does not
 *  ping-pong between the dead URL and the merged page. Servers merged into
 *  Federation (#7); #88 merged Invites into Users — the #invites anchor now
 *  opens the page's Invites drawer (#100), so the bookmark still lands on
 *  the invite list — and Fed performance + Peering into Federation. */
const LEGACY_REDIRECTS: { from: string; to: string }[] = [
  { from: ROUTES.adminServersLegacy, to: ROUTES.adminFederation },
  { from: ROUTES.adminInvitesLegacy, to: `${ROUTES.adminUsers}#invites` },
  { from: ROUTES.adminFedPerfLegacy, to: ROUTES.adminFederation },
  { from: ROUTES.adminPeeringLegacy, to: ROUTES.adminFederation },
];

export default function App() {
  return (
    <ToastProvider>
      <AuthProvider>
        <FedRoleProvider>
          <UserBackendsProvider>
            <ChatPageProvider>
              <PriceGateProvider>
                <Suspense fallback={<Loading label="Loading…" />}>
                  <Routes>
                    <Route path={ROUTES.login} element={<LoginPage />} />
                    <Route
                      element={
                        <RequireAuth>
                          <Layout />
                        </RequireAuth>
                      }
                    >
                      <Route index element={<DashboardPage />} />
                      <Route path={childPath(ROUTES.usage)} element={<UsagePage admin={false} />} />
                      <Route path={childPath(ROUTES.history)} element={<HistoryPage admin={false} />} />
                      <Route path={childPath(ROUTES.fairness)} element={<FairnessPage />} />
                      <Route path={childPath(ROUTES.keys)} element={<KeysPage />} />
                      <Route path={childPath(ROUTES.chat)} element={<ChatPage />} />
                      <Route path={childPath(ROUTES.servers)} element={<MyServersPage />} />
                      <Route path={childPath(ROUTES.agents)} element={<AgentGuidePage />} />
                      <Route path={childPath(ROUTES.setup)} element={<SetupGuidePage />} />
                      <Route path={childPath(ROUTES.models)} element={<ModelsPage />} />
                      {ADMIN_ROUTES.map((r) => (
                        <Route
                          key={r.path}
                          path={childPath(r.path)}
                          element={<RequireAdmin>{ADMIN_ELEMENTS[r.path]}</RequireAdmin>}
                        />
                      ))}
                      {/* Merged pages keep their old URLs as redirects
                          (semantics per LEGACY_REDIRECTS above). */}
                      {LEGACY_REDIRECTS.map((r) => (
                        <Route
                          key={r.from}
                          path={childPath(r.from)}
                          element={<Navigate to={r.to} replace />}
                        />
                      ))}
                    </Route>
                    {/* Unmatched URLs redirect to the dashboard on purpose:
                        a stale link should land somewhere usable. Deep links
                        to real routes survive the login round-trip (RequireAuth
                        carries the path, #141).
                        TODO(#141): a real NotFound page inside Layout would make
                        a stale/typo'd link visible instead of looking like the
                        dashboard; see ROUTES table in routes.ts. */}
                    <Route path="*" element={<Navigate to={ROUTES.dashboard} replace />} />
                  </Routes>
                </Suspense>
              </PriceGateProvider>
            </ChatPageProvider>
          </UserBackendsProvider>
        </FedRoleProvider>
      </AuthProvider>
    </ToastProvider>
  );
}
