import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';
import App from './App';
import { ErrorBoundary } from './components/ErrorBoundary';
import { brandName } from './brand';
import './base.css';
import './styles.css';

document.title = brandName();

const rootEl = document.getElementById('root');
if (rootEl) {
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
} else {
  // A missing #root means a broken index.html — say so instead of
  // rendering a blank page with no trace (ticket #41: a console-only
  // error is invisible to the user staring at the white screen).
  console.error('mount target #root not found; app not rendered');
  const note = document.createElement('div');
  note.setAttribute('role', 'alert');
  note.setAttribute(
    'style',
    'font: 14px/1.6 system-ui, sans-serif; color: #e2e8f0; background: #0f172a; padding: 32px; text-align: center;',
  );
  note.textContent =
    'The dashboard could not start: this page is missing its #root element (broken index.html). Reload the page; if it persists, the deployment is incomplete.';
  document.body.appendChild(note);
}
