import { lazy, Suspense } from 'react';
import type { ComponentType, ReactNode } from 'react';
import { Navigate, Route, Routes } from 'react-router-dom';
import { AuthProvider } from './auth';
import { FedRoleProvider } from './fedrole';
import { UserBackendsProvider } from './userbackends';
import { ChatPageProvider } from './chatpage';
import { ToastProvider } from './components/Toast';
import Layout, { RequireAdmin, RequireAuth } from './Layout';
import { Loading } from './components/ui';
import { ADMIN_ROUTES, ROUTES, childPath } from './routes';
import type { AdminPath } from './routes';

// Every page is code-split (#50): a login used to parse all eighteen pages —
// charts, the federation tables, the guides — before the first screen. Each
// page now loads when it is first visited; the shell (Layout, providers)
// stays eager because every authenticated route needs it. Suspense lives in
// Layout's content area (the sidebar and topbar stay up while a chunk
// loads); the boundary here covers the routes outside Layout.
//
// A chunk fetch can fail — a tab left open across a redeploy asks for a hashed
// file that no longer exists — and React.lazy CACHES the rejection, so the
// ErrorBoundary's "Try again" would rethrow the same failure forever. One
// retry per page means a blip costs a moment instead of a dead route (#50 ocr).
function lazyPage<T extends ComponentType<any>>(load: () => Promise<{ default: T }>) {
  return lazy(() => load().catch(() => load()));
}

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

export default function App() {
  return (
    <ToastProvider>
      <AuthProvider>
        <FedRoleProvider>
          <UserBackendsProvider>
            <ChatPageProvider>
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
                    {/* The Servers page merged into Federation (#7). The route stays
                        as a redirect so old bookmarks and links keep working; replace
                        keeps it out of the back-stack so the browser does not ping-pong
                        between the dead URL and the merged page. #88 merged three more
                        pages the same way: Invites into Users, Fed performance and
                        Peering into Federation. */}
                    <Route
                      path={childPath(ROUTES.adminServersLegacy)}
                      element={<Navigate to={ROUTES.adminFederation} replace />}
                    />
                    <Route
                      path={childPath(ROUTES.adminInvitesLegacy)}
                      element={<Navigate to={ROUTES.adminUsers} replace />}
                    />
                    <Route
                      path={childPath(ROUTES.adminFedPerfLegacy)}
                      element={<Navigate to={ROUTES.adminFederation} replace />}
                    />
                    <Route
                      path={childPath(ROUTES.adminPeeringLegacy)}
                      element={<Navigate to={ROUTES.adminFederation} replace />}
                    />
                  </Route>
                  <Route path="*" element={<Navigate to={ROUTES.dashboard} replace />} />
                </Routes>
              </Suspense>
            </ChatPageProvider>
          </UserBackendsProvider>
        </FedRoleProvider>
      </AuthProvider>
    </ToastProvider>
  );
}
