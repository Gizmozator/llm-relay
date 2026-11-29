// Source-level pins for ticket #57 (remember-me login + sign-out-all): the
// login checkbox wiring and the admin force-logout affordance are JSX the
// node test runner cannot execute, so pin the invariants in source (same
// pattern as hardening.test.ts / Backends.test.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#57 remember-me checkbox: default OFF, signin-only, wired to login', () => {
  const login = src('./pages/Login.tsx');
  // Default OFF: an unchecked box must keep the short session.
  assert.match(login, /const \[remember, setRemember\] = useState\(false\)/);
  // A real checkbox bound to the state.
  assert.match(login, /type="checkbox"/);
  assert.match(login, /checked=\{remember\}/);
  // Sign-in mode only: signup keeps the default TTL (the ticket).
  assert.match(login, /mode === 'signin' && \(\s*<label className="login-remember/);
  // The state reaches the login call.
  assert.match(login, /login\(username\.trim\(\), password, remember\)/);
});

test('#57 login request carries remember; auth context forwards it', () => {
  const api = src('./api.ts');
  assert.match(api, /login: \(username: string, password: string, remember = false\)/);
  assert.match(api, /body: \{ username, password, remember \}/);
  const auth = src('./auth.tsx');
  assert.match(auth, /const login = async \(username: string, password: string, remember = false\)/);
  assert.match(auth, /api\.login\(username, password, remember\)/);
});

test('#57 admin sign-out-all: api call + Users page button', () => {
  const api = src('./api.ts');
  assert.match(api, /signOutAll: \(id: number\) => request<\{ ok: true \}>\('POST', `\/api\/admin\/users\/\$\{id\}\/sign-out-all`\)/);
  const users = src('./pages/Users.tsx');
  assert.match(users, /api\.signOutAll\(u\.id\)/);
  assert.match(users, /Sign out/);
});
