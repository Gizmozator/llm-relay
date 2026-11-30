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
  // Dashboard chat playground (#87): any user; the page and its nav entry
  // only surface when CHAT_PAGE is on, and the API 404s when it is off.
  chat: '/chat',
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
  // Hub↔hub peering (ticket #46): org-to-org links, its own page beside
  // Federation (spoke links) rather than a section inside it.
  adminPeering: '/admin/peering',
  adminSettings: '/admin/settings',
  adminAudit: '/admin/audit',
  // Admin notices (ticket #51): announcements every user sees as banners.
  adminNotices: '/admin/notices',
  // Legacy path the Federation page replaced. A redirect, not a page: it is
  // deliberately NOT in ADMIN_ROUTES (no menu entry, no guard of its own — it
  // navigates to one that has both), it just may not be the one path the
  // table does not know about (#50 ocr).
  adminServersLegacy: '/admin/servers',
} as const;

/** The admin section: one entry per guarded route. `path` is what App wires
 *  (always inside RequireAdmin), `label` is what the sidebar shows — so the
 *  menu and the routing cannot drift apart.
 *
 *  `as const` keeps each `path` a literal, so `AdminPath` is the union of the
 *  ten admin paths and App's element map is typed against it: add a row here
 *  and forget the element there and `tsc` fails instead of shipping a guarded
 *  panel that renders nothing (#50 ocr). */
export const ADMIN_ROUTES = [
  { path: ROUTES.adminBackends, label: 'Backends' },
  { path: ROUTES.adminModels, label: 'Model catalog' },
  { path: ROUTES.adminUsers, label: 'Users' },
  { path: ROUTES.adminInvites, label: 'Invites' },
  { path: ROUTES.adminUsage, label: 'All usage' },
  { path: ROUTES.adminHistory, label: 'All history' },
  { path: ROUTES.adminFederation, label: 'Federation' },
  { path: ROUTES.adminFedPerf, label: 'Fed performance' },
  { path: ROUTES.adminPeering, label: 'Peering' },
  { path: ROUTES.adminSettings, label: 'Settings' },
  { path: ROUTES.adminAudit, label: 'Audit log' },
  { path: ROUTES.adminNotices, label: 'Notices' },
] as const satisfies readonly { path: string; label: string }[];

/** The union of the admin route paths, derived from the table above. */
export type AdminPath = (typeof ADMIN_ROUTES)[number]['path'];

/** The child form of a route path (no leading slash): <Route> elements nested
 *  under the layout route declare themselves relative to it, while links and
 *  redirects use the absolute form above. */
export function childPath(path: string): string {
  return path.replace(/^\//, '');
}
