import { createContext, useContext, useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import {
  api,
  ApiError,
  clearSession,
  getToken,
  loadStoredUser,
  saveSession,
  setUnauthorizedHandler,
} from './api';
import type { Session, User } from './api';

interface AuthContextValue {
  ready: boolean;
  user: User | null;
  login: (username: string, password: string, remember?: boolean) => Promise<void>;
  /** Redeem an invite code and land in the new account (ticket #25). */
  signup: (username: string, password: string, code: string) => Promise<void>;
  logout: () => void;
  /** Replace the stored user object after a /api/me update (e.g. display name). */
  refreshUser: (u: User) => void;
}

const AuthContext = createContext<AuthContextValue | null>(null);

// A sign-in reply is the one response the whole session is built from, so it
// is checked before it is persisted: request() resolves null for a
// 200-with-a-non-JSON body (a proxy page, an API change), and saveSession
// would write a half-session that survives reloads with an empty bearer
// (#50; the boot path got the same guard in #41). Module scope: a pure guard,
// no component state involved (#50 ocr).
function requireSession(s: Session | null | undefined, flow: 'sign in' | 'sign up'): Session {
  if (!s || !s.token || !s.user) {
    // Signup is the case where the account may already exist server-side by
    // the time the reply is dropped — "try again" would then land the user in
    // an "already taken" failure they cannot interpret (#50 ocr).
    throw new ApiError(
      flow === 'sign up'
        ? 'Sign-up reply was malformed — your account may already exist; try logging in.'
        : 'Sign-in reply was malformed — please try again.',
      0,
    );
  }
  return s;
}

export function AuthProvider({ children }: { children: ReactNode }) {
  const [user, setUser] = useState<User | null>(() => loadStoredUser());
  const [ready, setReady] = useState(false);

  useEffect(() => {
    // Restore the previous handler on unmount (ticket #41): without the
    // cleanup, HMR or a test teardown leaves the global 401 path wired to
    // this dead provider's setUser. setUnauthorizedHandler returns the
    // PREVIOUS handler, not a restore thunk (#140), so cleanup must
    // re-install it — calling it would run the default hard redirect to
    // /login and leave the global path pointing at this dead setUser.
    const prevHandler = setUnauthorizedHandler(() => setUser(null));
    let cancelled = false;
    if (!getToken()) {
      // A stored user without a token is the ''-token half-session older
      // builds could write (saveSession persisting an empty-token fallback).
      // Booting it would render the app logged-in with an empty bearer until
      // the first 401 — erase the record instead of re-booting it (#41 ocr
      // round), in storage AND in the seeded state.
      clearSession();
      setUser(null);
      setReady(true);
      // No async work was started on this path, so there is nothing to
      // cancel — only the handler needs putting back.
      return () => setUnauthorizedHandler(prevHandler);
    }
    // Revalidate the stored token and refresh the role.
    api
      .me()
      .then((u) => {
        if (cancelled) return;
        // Never persist an empty token (ticket #41): if the session was
        // cleared mid-flight (logout elsewhere, a 401 on another call),
        // getToken() is null and `?? ''` would write back an empty token
        // plus a user — a half-session that survives reloads.
        const token = getToken();
        if (!token) {
          setUser(null);
          return;
        }
        saveSession({ token, user: u });
        setUser(u);
      })
      .catch((e: unknown) => {
        if (cancelled) return;
        // Only an auth rejection means the token is dead. A network blip
        // or a 5xx must NOT wipe a valid session — the user would be
        // logged out by a server hiccup.
        if (e instanceof ApiError && (e.status === 401 || e.status === 403)) {
          clearSession();
          setUser(null);
        } else {
          console.error('session revalidation failed (keeping session):', e);
        }
      })
      .finally(() => {
        if (!cancelled) setReady(true);
      });
    return () => {
      cancelled = true;
      setUnauthorizedHandler(prevHandler);
    };
  }, []);

  const login = async (username: string, password: string, remember = false) => {
    const s = requireSession(await api.login(username, password, remember), 'sign in');
    saveSession(s);
    setUser(s.user);
  };

  const signup = async (username: string, password: string, code: string) => {
    const s = requireSession(await api.signup(username, password, code), 'sign up');
    saveSession(s);
    setUser(s.user);
  };

  const logout = () => {
    clearSession();
    setUser(null);
  };

  const refreshUser = (u: User) => {
    const token = getToken();
    if (token) saveSession({ token, user: u });
    setUser(u);
  };

  return (
    <AuthContext.Provider value={{ ready, user, login, signup, logout, refreshUser }}>
      {children}
    </AuthContext.Provider>
  );
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error('useAuth must be used inside AuthProvider');
  return ctx;
}
