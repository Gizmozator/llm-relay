import { Component } from 'react';
import type { ErrorInfo, ReactNode } from 'react';

/**
 * Error boundary (ticket #41): without one, any throw during render
 * unmounts the whole tree to a blank page with no trace. This one keeps a
 * visible fallback with two ways out — retry the render in place, or reload
 * the page. Placed top-level (main.tsx) and per-route (Layout's content),
 * so one broken page cannot take the whole dashboard down.
 */
interface Props {
  children: ReactNode;
  /** Names the guarded region in the fallback ("the Backends page"). */
  label?: string;
  /** When it changes while the fallback is showing, the boundary resets —
   *  navigating to another route gets a fresh chance instead of keeping one
   *  route's crash forever. */
  resetKey?: unknown;
}

interface State {
  error: Error | null;
  /** resetKey folded into state so getDerivedStateFromProps can compare it
   *  against the incoming props (it sees no prevProps). */
  resetKey: unknown;
}

export class ErrorBoundary extends Component<Props, State> {
  state: State = { error: null, resetKey: this.props.resetKey };
  // When the fallback replaces the crashed subtree the focused element is
  // removed and focus silently falls back to <body> — keyboard and screen-
  // reader users get no sign the view changed. A callback ref fires exactly
  // when the fallback node enters the tree (the transition this guard exists
  // for), so focus moves into it then — no lifecycle hook, and the #41 rule
  // that the RESET stays in getDerivedStateFromProps stays untouched (#141).
  private focusOnMount = (el: HTMLDivElement | null) => {
    if (el) el.focus();
  };

  static getDerivedStateFromError(e: unknown): Partial<State> {
    // Only the error: resetKey must survive untouched, or the next
    // getDerivedStateFromProps would read the crash as a key change and
    // clear the fallback right away.
    return { error: e instanceof Error ? e : new Error(String(e)) };
  }

  // The reset runs during render, not from componentDidUpdate (#41 ocr
  // round): when resetKey changes in the SAME commit that captured the
  // error (navigating straight to a route whose page throws on mount),
  // componentDidUpdate cleared the error only after the fallback had
  // already committed — a second crash/recover cycle for one navigation.
  static getDerivedStateFromProps(props: Props, state: State): Partial<State> | null {
    if (props.resetKey === state.resetKey) return null;
    return { error: null, resetKey: props.resetKey };
  }

  componentDidCatch(error: Error, info: ErrorInfo): void {
    // The console keeps the stack for diagnosis; the user gets the
    // readable message below.
    console.error('render error caught by ErrorBoundary:', error, info.componentStack);
  }

  render(): ReactNode {
    if (this.state.error === null) return this.props.children;
    return (
      <div className="error-boundary" role="alert" tabIndex={-1} ref={this.focusOnMount}>
        <h3>Something went wrong{this.props.label ? ` on ${this.props.label}` : ''}.</h3>
        <p className="dim">
          This screen hit an unexpected error and stopped rendering. Nothing on the
          server changed — retry, or reload the page.
        </p>
        <pre className="error-boundary-detail">{this.state.error.message}</pre>
        <div className="modal-actions">
          <button className="btn" onClick={() => this.setState({ error: null })}>
            Try again
          </button>
          <button className="btn primary" onClick={() => window.location.reload()}>
            Reload page
          </button>
        </div>
      </div>
    );
  }
}
