import { useRef, useState } from 'react';
import { ROUTES } from '../routes';
import type { FormEvent } from 'react';
import { Navigate, useLocation } from 'react-router-dom';
import { useAuth } from '../auth';
import { brandName } from '../brand';
import { errMsg, MAX_PASSWORD_BYTES, MIN_PASSWORD_LEN, passwordTooLong, passwordTooShort } from '../api';
import { Banner, Field } from '../components/ui';

type Mode = 'signin' | 'signup';

// Submit-button label, one branch per state (busy → pending → ready).
function submitLabel(mode: Mode, busy: boolean, ready: boolean): string {
  if (busy) return mode === 'signup' ? 'Creating account…' : 'Signing in…';
  if (!ready) return 'Checking…';
  return mode === 'signup' ? 'Sign up' : 'Sign in';
}

export default function LoginPage() {
  const { ready, user, login, signup } = useAuth();
  const [mode, setMode] = useState<Mode>('signin');
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  // Remember-me (#57): default OFF — an unchecked box keeps today's short
  // session; checked asks the server for the long JWT_TTL_REMEMBER token.
  const [remember, setRemember] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // Re-entrancy guard (ticket #41): the button's disabled state only lands
  // on the NEXT render, so a same-frame double click (or Enter held down)
  // would fire two logins before it applies. The ref flips synchronously.
  const busyRef = useRef(false);

  // RequireAuth carries the attempted path (same-app pathname only, never an
  // external URL); a deep link now returns to where the user meant to go
  // instead of dead-ending at the dashboard (#141).
  const from = (useLocation().state as { from?: string } | null)?.from ?? ROUTES.dashboard;

  // Wait until the stored token is revalidated, otherwise a hard load with a
  // stale token flashes /login → / → /login.
  if (ready && user) return <Navigate to={from} replace />;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    // Same shared policy the admin user forms gate on (api.ts) — signup
    // only: signing in with an old short password stays allowed.
    if (mode === 'signup' && (passwordTooShort(password) || passwordTooLong(password))) {
      setError(`password must be ${MIN_PASSWORD_LEN}–${MAX_PASSWORD_BYTES} bytes`);
      return;
    }
    if (busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    setError(null);
    try {
      if (mode === 'signup') {
        // A successful signup stores the session and sets the user — the
        // Navigate above takes over, straight into the dashboard.
        await signup(username.trim(), password, code.trim());
      } else {
        await login(username.trim(), password, remember);
      }
    } catch (err: unknown) {
      setError(errMsg(err));
    } finally {
      busyRef.current = false;
      setBusy(false);
    }
  };

  const switchMode = (next: Mode) => {
    setMode(next);
    setError(null);
    // The two flows have unrelated secrets: leaving the freshly chosen
    // ("new-password") value in the field meant Enter right after
    // signup → signin attempted a sign-in with a password the account does
    // not have; the invite code belongs to signup only (#141).
    setPassword('');
    setCode('');
  };

  return (
    <div className="login-wrap">
      <form className="login-card" onSubmit={submit}>
        <h1 className="login-brand">
          <span className="brand-accent">&lt;&nbsp;</span>
          {brandName()}
          <span className="brand-accent">&nbsp;/&gt;</span>
        </h1>
        {error && <Banner>{error}</Banner>}
        <Field label="Username">
          <input
            className="input"
            value={username}
            autoComplete="username"
            autoFocus
            disabled={!ready}
            onChange={(e) => setUsername(e.target.value)}
          />
        </Field>
        <Field label="Password">
          <input
            className="input"
            type="password"
            value={password}
            autoComplete={mode === 'signup' ? 'new-password' : 'current-password'}
            disabled={!ready}
            onChange={(e) => setPassword(e.target.value)}
          />
        </Field>
        {mode === 'signup' && password !== '' && passwordTooShort(password) && (
          <p className="dim">Password must be at least {MIN_PASSWORD_LEN} characters.</p>
        )}
        {mode === 'signup' && (
          <Field label="Invite code">
            <input
              className="input mono"
              value={code}
              placeholder="inv-…"
              autoComplete="off"
              disabled={!ready}
              onChange={(e) => setCode(e.target.value)}
            />
          </Field>
        )}
        {/* Sign-in only: signup always lands on the default TTL (#57). */}
        {mode === 'signin' && (
          <label className="login-remember dim">
            <input
              type="checkbox"
              checked={remember}
              disabled={!ready}
              onChange={(e) => setRemember(e.target.checked)}
            />
            Remember me on this device
          </label>
        )}
        {/* !ready: the stored token is still being revalidated — submitting
            (or typing) into a session that is about to be confirmed or
            dropped is a race the operator should not be able to hit. */}
        <button className="btn primary login-btn" type="submit" disabled={busy || !ready}>
          {submitLabel(mode, busy, ready)}
        </button>
        {/* Registration is invite-only: the code is what opens the door. */}
        <p className="dim login-switch">
          {mode === 'signin' ? (
            <>
              Got an invite code?{' '}
              <button
                type="button"
                className="btn link"
                disabled={busy || !ready}
                onClick={() => switchMode('signup')}
              >
                Sign up
              </button>
            </>
          ) : (
            <>
              Already have an account?{' '}
              <button
                type="button"
                className="btn link"
                disabled={busy || !ready}
                onClick={() => switchMode('signin')}
              >
                Sign in
              </button>
            </>
          )}
        </p>
      </form>
    </div>
  );
}
