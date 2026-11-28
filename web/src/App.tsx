import { lazy, Suspense } from 'react';
import type { ReactNode } from 'react';
import { Navigate, Route, Routes } from 'react-router-dom';
import { AuthProvider } from './auth';
import { FedRoleProvider } from './fedrole';
import { UserBackendsProvider } from './userbackends';
import { ToastProvider } from './components/Toast';
import Layout, { RequireAdmin, RequireAuth } from './Layout';
import { Loading } from './components/ui';
import { ADMIN_ROUTES, ROUTES, childPath } from './routes';

// Every page is code-split (#50): a login used to parse all eighteen pages —
// charts, the federation tables, the guides — before the first screen. Each
// page now loads when it is first visited; the shell (Layout, providers)
// stays eager because every authenticated route needs it. Suspense lives in
// Layout's content area (the sidebar and topbar stay up while a chunk
// loads); the boundary here covers the routes outside Layout.
const LoginPage = lazy(() => import('./pages/Login'));
const DashboardPage = lazy(() => import('./pages/Dashboard'));
const UsagePage = lazy(() => import('./pages/Usage'));
const HistoryPage = lazy(() => import('./pages/History'));
const FairnessPage = lazy(() => import('./pages/Fairness'));
const KeysPage = lazy(() => import('./pages/Keys'));
const MyServersPage = lazy(() => import('./pages/MyServers'));
const AgentGuidePage = lazy(() => import('./pages/AgentGuide'));
const SetupGuidePage = lazy(() => import('./pages/SetupGuide'));
const BackendsPage = lazy(() => import('./pages/Backends'));
const ModelsPage = lazy(() => import('./pages/Models'));
const AdminModelsPage = lazy(() => import('./pages/AdminModels'));
const AdminAuditPage = lazy(() => import('./pages/AdminAudit'));
const AdminFederationPage = lazy(() => import('./pages/AdminFederation'));
const AdminFedPerfPage = lazy(() => import('./pages/AdminFedPerf'));
const UsersPage = lazy(() => import('./pages/Users'));
const InvitesPage = lazy(() => import('./pages/Invites'));
const SettingsPage = lazy(() => import('./pages/Settings'));

/** The element behind each admin path in ADMIN_ROUTES. Every entry is
 *  rendered through RequireAdmin by the map below — adding a page to the
 *  menu without wiring it here shows an empty panel, never an unguarded one
 *  (#50: the ten hand-copied wrappers this replaces were the hazard). */
const ADMIN_ELEMENTS: Record<string, ReactNode> = {
  [ROUTES.adminBackends]: <BackendsPage />,
  [ROUTES.adminModels]: <AdminModelsPage />,
  [ROUTES.adminUsers]: <UsersPage />,
  [ROUTES.adminInvites]: <InvitesPage />,
  [ROUTES.adminUsage]: <UsagePage admin={true} />,
  [ROUTES.adminHistory]: <HistoryPage admin={true} />,
  [ROUTES.adminFederation]: <AdminFederationPage />,
  [ROUTES.adminFedPerf]: <AdminFedPerfPage />,
  [ROUTES.adminSettings]: <SettingsPage />,
  [ROUTES.adminAudit]: <AdminAuditPage />,
};

export default function App() {
  return (
    <ToastProvider>
      <AuthProvider>
        <FedRoleProvider>
          <UserBackendsProvider>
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
                      between the dead URL and the merged page. */}
                  <Route path="admin/servers" element={<Navigate to={ROUTES.adminFederation} replace />} />
                </Route>
                <Route path="*" element={<Navigate to={ROUTES.dashboard} replace />} />
              </Routes>
            </Suspense>
          </UserBackendsProvider>
        </FedRoleProvider>
      </AuthProvider>
    </ToastProvider>
  );
}
