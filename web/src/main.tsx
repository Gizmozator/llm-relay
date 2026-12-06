import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';
import App from './App';
import { ErrorBoundary } from './components/ErrorBoundary';
import { brandName } from './brand';
import './base.css';
import './base-overrides.css';
import './styles.css';

document.title = brandName();

/** A visible failure notice for a mount that never happened: a console line
 *  is invisible to the user staring at a white screen (#41 established the
 *  rule for the missing #root; #50 extends it to a throwing mount). */
function showFatalNotice(message: string) {
  console.error(message);
  const note = document.createElement('div');
  note.setAttribute('role', 'alert');
  note.setAttribute(
    'style',
    'font: 14px/1.6 system-ui, sans-serif; color: #e2e8f0; background: #0f172a; padding: 32px; text-align: center;',
  );
  note.textContent = message;
  document.body.appendChild(note);
}

const rootEl = document.getElementById('root');
if (rootEl) {
  // A throw from createRoot/render itself (not from a component — those land
  // on the ErrorBoundary) would otherwise leave a blank page with no trace
  // (#50). Module-top-level throws happen at import and cannot be caught
  // here; this covers the mount call itself.
  try {
    createRoot(rootEl).render(
      <StrictMode>
        {/* Top-level boundary (ticket #41): outside the router so even a
            router-level throw lands on the visible fallback, not a blank
            page. Per-route boundaries live in Layout's content area. */}
        <ErrorBoundary>
          <BrowserRouter>
            <App />
          </BrowserRouter>
        </ErrorBoundary>
      </StrictMode>,
    );
  } catch (e: unknown) {
    showFatalNotice(
      `The dashboard could not start: ${e instanceof Error ? e.message : String(e)}. Reload the page; if it persists, the deployment is broken.`,
    );
  }
} else {
  // A missing #root means a broken index.html — say so instead of
  // rendering a blank page with no trace (ticket #41: a console-only
  // error is invisible to the user staring at the white screen).
  showFatalNotice(
    'The dashboard could not start: this page is missing its #root element (broken index.html). Reload the page; if it persists, the deployment is incomplete.',
  );
}
