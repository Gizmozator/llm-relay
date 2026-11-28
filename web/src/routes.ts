/**
 * Route paths in one place (#50). App wires them, Layout links them: a
 * sidebar entry can no longer point at a route that does not exist, and an
 * admin page cannot be added to the menu without its guard, because App
 * maps ADMIN_ROUTES instead of hand-writing ten RequireAdmin wrappers.
 * Pure leaf module (no imports) so node --test can pin it.
 */
export const ROUTES = {
  login: '/login',
  dashboard: '/',
  usage: '/usage',
  history: '/history',
  fairness: '/fairness',
  keys: '/keys',
  // Self-service backends (ticket #35): any user; the page and its nav entry
  // only surface when the admin toggle is on, and the API 404s when it is off.
  servers: '/servers',
  agents: '/agents',
  setup: '/setup',
  models: '/models',
  adminBackends: '/admin/backends',
  adminModels: '/admin/models',
  adminUsers: '/admin/users',
  adminInvites: '/admin/invites',
  adminUsage: '/admin/usage',
  adminHistory: '/admin/history',
  adminFederation: '/admin/federation',
  // Federation performance (ticket #45): separate route so the Federation nav
  // entry does not double-light.
  adminFedPerf: '/admin/fedperf',
  adminSettings: '/admin/settings',
  adminAudit: '/admin/audit',
} as const;

/** The admin section: one entry per guarded route. `path` is what App wires
 *  (always inside RequireAdmin), `label` is what the sidebar shows — so the
 *  menu and the routing cannot drift apart. */
export const ADMIN_ROUTES: { path: string; label: string }[] = [  { path: ROUTES.adminBackends, label: 'Backends' },
  { path: ROUTES.adminModels, label: 'Model catalog' },
  { path: ROUTES.adminUsers, label: 'Users' },
  { path: ROUTES.adminInvites, label: 'Invites' },
  { path: ROUTES.adminUsage, label: 'All usage' },
  { path: ROUTES.adminHistory, label: 'All history' },
  { path: ROUTES.adminFederation, label: 'Federation' },
  { path: ROUTES.adminFedPerf, label: 'Fed performance' },
  { path: ROUTES.adminSettings, label: 'Settings' },
  { path: ROUTES.adminAudit, label: 'Audit log' },
];

/** The child form of a route path (no leading slash): <Route> elements nested
 *  under the layout route declare themselves relative to it, while links and
 *  redirects use the absolute form above. */
export function childPath(path: string): string {
  return path.replace(/^\//, '');
}
