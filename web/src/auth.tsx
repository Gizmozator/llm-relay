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
import type { User } from './api';

interface AuthContextValue {
  ready: boolean;
  user: User | null;
  login: (username: string, password: string) => Promise<void>;
  /** Redeem an invite code and land in the new account (ticket #25). */
  signup: (username: string, password: string, code: string) => Promise<void>;
  logout: () => void;
  /** Replace the stored user object after a /api/me update (e.g. display name). */
  refreshUser: (u: User) => void;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const [user, setUser] = useState<User | null>(() => loadStoredUser());
  const [ready, setReady] = useState(false);

  useEffect(() => {
    // Restore the previous handler on unmount (ticket #41): without the
    // cleanup, HMR or a test teardown leaves the global 401 path wired to
    // this dead provider's setUser.
    const restoreHandler = setUnauthorizedHandler(() => setUser(null));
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
      return () => {
        cancelled = true;
        restoreHandler();
      };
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
      restoreHandler();
    };
  }, []);

  const login = async (username: string, password: string) => {
    const s = await api.login(username, password);
    saveSession(s);
    setUser(s.user);
  };

  const signup = async (username: string, password: string, code: string) => {
    const s = await api.signup(username, password, code);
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
