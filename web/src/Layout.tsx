import { Suspense, useEffect, useState } from 'react';
import { NavLink, Navigate, Outlet, useLocation } from 'react-router-dom';
import { useAuth } from './auth';
import { api, errMsg } from './api';
import type { VersionInfo } from './api';
import { shouldShowUpdateBanner, safeReleasesHref, DISMISS_STORAGE_KEY } from './updatecheck';
import { brandName } from './brand';
import { useFedRole } from './fedrole';
import { useUserBackends } from './userbackends';
import { useChatPage } from './chatpage';
import { ADMIN_ROUTES, ROUTES } from './routes';
import { Loading } from './components/ui';
import { ErrorBoundary } from './components/ErrorBoundary';
import AccountModal from './components/AccountModal';
import NoticeStack from './components/NoticeStack';
import type { ReactNode } from 'react';

export function RequireAuth({ children }: { children: ReactNode }) {
  const { ready, user } = useAuth();
  if (!ready) return <Loading label="Checking session…" />;
  if (!user) return <Navigate to={ROUTES.login} replace />;
  return <>{children}</>;
}

export function RequireAdmin({ children }: { children: ReactNode }) {
  // `ready` is checked here too (#50): today RequireAdmin only ever renders
  // nested inside RequireAuth, which gates on ready — but a guard that
  // decides from `user` alone would redirect a still-loading session to the
  // dashboard the moment anyone reused it outside that nesting.
  const { ready, user } = useAuth();
  if (!ready) return <Loading label="Checking session…" />;
  if (!user || user.role !== 'admin') return <Navigate to={ROUTES.dashboard} replace />;
  return <>{children}</>;
}

function navClass({ isActive }: { isActive: boolean }): string {
  return isActive ? 'active' : '';
}

/** The routed page wrapped in an ErrorBoundary keyed on the path: a crash
 *  stays inside the content area, and navigating away clears the fallback
 *  (ticket #41). Split out because the boundary is a class and the path
 *  needs the router hook. */
function RouteBoundary() {
  const { pathname } = useLocation();
  return (
    // label names the dead route in the fallback (#41 ocr round): operators
    // see which page crashed, not just that one did.
    <ErrorBoundary resetKey={pathname} label={`"${pathname}"`}>
      {/* Suspense lives here, not above the shell (#50): a lazily loaded page
          swaps only the content area while the sidebar and topbar stay up. */}
      <Suspense fallback={<Loading label="Loading page…" />}>
        <Outlet />
      </Suspense>
    </ErrorBoundary>
  );
}

export default function Layout() {
  const { user, logout } = useAuth();
  const [showAccount, setShowAccount] = useState(false);
  // Build version (plan 2026-11-25-version-awareness): the topbar chip is
  // informational for everyone; the red banner fires when a CONNECTED
  // instance runs newer than this server — this relay is the old one — and
  // an admin has not muted it (version_warn). Loaded once per session; the
  // fleet does not change often enough to poll.
  const [ver, setVer] = useState<VersionInfo | null>(null);
  useEffect(() => {
    let cancelled = false;
    api
      .version()
      .then((v) => {
        if (!cancelled) setVer(v);
      })
      .catch((e: unknown) => console.warn('version unavailable:', errMsg(e)));
    return () => {
      cancelled = true;
    };
  }, []);
  // Update-available banner (#86): shown when the server reports a newer
  // release. Dismissible per version: the dismissed version lives in one
  // localStorage key, read LAZILY in the useState initializer so the first
  // paint that carries the version is already correct — a post-paint effect
  // would flash the banner for a release the user already dismissed. A newer
  // release is a different version, so the banner re-arms itself. The version
  // arrives with the same one-per-session /api/version load as the topbar chip.
  const [dismissedUpdate, setDismissedUpdate] = useState<string | null>(() => {
    try {
      return window.localStorage.getItem(DISMISS_STORAGE_KEY);
    } catch {
      return null; // private-mode / quota throws: the banner just always shows
    }
  });
  const showUpdate = shouldShowUpdateBanner(ver, (v) => v === dismissedUpdate);
  // The link target is runtime data (#97), so it passes the https-only guard
  // before it can become an href — anything else renders the version as text.
  const releasesHref = safeReleasesHref(ver?.releases_url);
  const dismissUpdate = () => {
    const v = ver?.latest_version;
    if (!v) return;
    try {
      window.localStorage.setItem(DISMISS_STORAGE_KEY, v);
    } catch {
      /* dismissal is best-effort: a throw still hides it for this session */
    }
    setDismissedUpdate(v);
  };
  // Self-service backends (ticket #35): the "My backends" nav entry appears
  // only when the admin toggle is on. The flag is shared state (fedrole
  // pattern): /api/info carries it to any user (the settings pair itself is
  // admin-only), and the Settings page's save updates it in place — so an
  // admin who flips the toggle sees the entry without a reload.
  const ub = useUserBackends();
  // Dashboard chat playground (#87): the "Chat" nav entry appears only when
  // CHAT_PAGE is on — the flag rides /api/info (the env switch itself is
  // deployment config), and the API 404s the surface when it is off.
  const chatOn = useChatPage();
  // The setup guide only makes sense while this instance is a hub, so the nav
  // entry follows the shared federation role — the same state the Federation
  // page updates when an admin saves a new one, which is what makes the menu
  // change without a reload. A failure just hides the entry — the sidebar has
  // no banner surface worth dirtying, but it must not fail silent.
  const fed = useFedRole();
  useEffect(() => {
    if (fed.error) console.warn('federation role unavailable:', fed.error);
  }, [fed.error]);
  if (!user) return <Navigate to={ROUTES.login} replace />;
  const isAdmin = user.role === 'admin';
  // Defensive (#50): the server guarantees a non-empty list whenever it says
  // "outdated", but a banner reading "older than —" from a field that went
  // missing is worse than no banner at all.
  const newerThan = ver?.newer_than ?? [];

  return (
    <div className="shell">
      <aside className="sidebar">
        <div className="brand">
          <span className="brand-accent">&lt;&nbsp;</span>
          {brandName()}
          <span className="brand-accent">&nbsp;/&gt;</span>
        </div>
        <nav>
          <NavLink to={ROUTES.dashboard} end className={navClass}>
            Dashboard
          </NavLink>
          {/* Models sits right after Dashboard: it is the page users visit
              most (what can I run, what does it cost). */}
          <NavLink to={ROUTES.models} className={navClass}>
            Models
          </NavLink>
          <NavLink to={ROUTES.usage} className={navClass}>
            My usage
          </NavLink>
          {(fed.role === 'hub' || fed.role === 'spoke') && (
            <NavLink to={ROUTES.fairness} className={navClass}>
              My fairness
            </NavLink>
          )}
          <NavLink to={ROUTES.keys} className={navClass}>
            My keys
          </NavLink>
          {ub.enabled && (
            <NavLink to={ROUTES.servers} className={navClass}>
              My backends
            </NavLink>
          )}
          {/* #88: the "My *" block above stays contiguous; History sits after
              it (it is a lookup, not a personal surface), then Chat, then
              the two guides. Conditional entries keep their visibility gates. */}
          <NavLink to={ROUTES.history} className={navClass}>
            History
          </NavLink>
          {chatOn && (
            <NavLink to={ROUTES.chat} className={navClass}>
              Chat
            </NavLink>
          )}
          <NavLink to={ROUTES.agents} className={navClass}>
            Agent API
          </NavLink>
          {fed.role === 'hub' && (
            <NavLink to={ROUTES.setup} className={navClass}>
              Connect server
            </NavLink>
          )}
          {isAdmin && <div className="nav-group">Admin</div>}
          {isAdmin && (
            <>
              {/* One list drives both the menu and the guarded routes (App
                  maps the same ADMIN_ROUTES), so an admin page can never
                  exist on one side only (#50). */}
              {ADMIN_ROUTES.map((r) => (
                <NavLink key={r.path} to={r.path} className={navClass}>
                  {r.label}
                </NavLink>
              ))}
            </>
          )}
        </nav>
      </aside>
      <div className="main">
        <header className="topbar">
          <div className="topbar-user">
            {ver && (
              <span className="version-chip" title="This relay's build version">
                {ver.version}
              </span>
            )}
            {/* Server mode at a glance (hub / spoke / standalone) — the same
                shared role state the sidebar uses, so it updates live when an
                admin saves a new role on the Federation page. */}
            {fed.role && (
              <span
                className={`fed-chip fed-chip-${fed.role}`}
                title="Federation role — set on the admin Federation page"
              >
                {fed.role}
              </span>
            )}
            {/* Federation name (ticket #22): while this instance is a hub and
                the admin named the federation, every logged-in user sees
                which federation they are on. Same shared state as the role
                chip, so a save updates it without a reload. */}
            {fed.role === 'hub' && fed.fedName && (
              <span className="fed-chip fed-chip-name" title={`Federation name: ${fed.fedName}`}>
                🌐 {fed.fedName}
              </span>
            )}
            <span className="username">{user.display_name || user.username}</span>
            <span className="role-badge">{user.role}</span>
            <button className="btn small" onClick={() => setShowAccount(true)}>
              Account
            </button>
            <button className="btn small" onClick={logout}>
              Log out
            </button>
          </div>
        </header>
        {/* Admin notices (ticket #51): the announcement stack shares the
            banner slot with the version warning — shown on every page for
            every user, loaded once per shell mount (a tab open for days
            sees what is active at load time). */}
        <div className="banner-slot">
          <NoticeStack />
          {ver && ver.outdated && ver.warn_enabled && newerThan.length > 0 && (
            <div className="banner banner-error version-banner" role="alert">
              <strong>This relay is out of date.</strong> {ver.version} is older than{' '}
              {newerThan.map((w) => `${w.name} (${w.version})`).join(', ')} —{' '}
              {newerThan.length === 1 ? 'it' : 'they'} {newerThan.length === 1 ? 'runs' : 'run'} a
              newer version. Update this server.
            </div>
          )}
          {/* Newer release on GitHub (#86): a calm info banner (not the red
              outdated alert — that one means a connected peer already runs
              newer). Shown to every user, dismissible per version. */}
          {showUpdate && ver?.latest_version && (
            <div className="banner banner-info version-banner update-banner" role="status">
              <span>
                A new version is available:{' '}
                {/* The link target rides the same /api/version response that
                    raised the banner (#97) — the bundle holds no repo path.
                    It is runtime data, so only an absolute https URL becomes
                    an href (safeReleasesHref); an older server without the
                    field, or any other value, shows the version as plain
                    text: no dead '#' link, no javascript: target. */}
                {releasesHref ? (
                  <a href={releasesHref} target="_blank" rel="noreferrer">
                    {ver.latest_version}
                  </a>
                ) : (
                  ver.latest_version
                )}
              </span>
              <button className="btn small" onClick={dismissUpdate}>
                Dismiss
              </button>
            </div>
          )}
        </div>
        <div className="content">
          {/* Route-level boundary (ticket #41): one page's render crash
              shows the fallback in the content area only — the sidebar,
              topbar and navigation stay alive, and navigating to another
              route (resetKey) clears it. */}
          <RouteBoundary />
        </div>
      </div>
      {showAccount && <AccountModal onClose={() => setShowAccount(false)} />}
    </div>
  );
}
