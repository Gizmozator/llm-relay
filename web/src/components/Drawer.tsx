// Side drawer (ticket #53): the per-model / per-group editor that replaced
// the expand-swap rows on the Admin Models page. It slides in from the right
// while the table stays visible; on narrow widths the scrim darkens and the
// panel goes full-width (styles.css owns both). Same dialog contract as
// Modal (#41): focus moves in on open and back to the opener on close, Tab
// cycles inside, Escape closes when dismissable — one row per setting lives
// inside via DrawerRow, each with VISIBLE helper text (no tooltip-only
// explanations).
import { useEffect, useId, useRef } from 'react';
import type { ReactNode } from 'react';

export function Drawer({
  title,
  onClose,
  children,
  dismissable = true,
}: {
  title: string;
  onClose: () => void;
  children: ReactNode;
  /** Set false while a commit must not be walked away from (Modal's rule). */
  dismissable?: boolean;
}) {
  const titleId = useId();
  const boxRef = useRef<HTMLDivElement | null>(null);
  // The opener is captured DURING RENDER — the Modal's #41 lesson: autoFocus
  // fires in the commit phase, so a passive effect would capture the
  // auto-focused inner input instead of the button that opened the drawer,
  // and restoring to it after unmount would be a silent no-op.
  const openerRef = useRef<HTMLElement | null>(document.activeElement as HTMLElement | null);
  // Latest onClose/dismissable in refs (the useLoad loaderRef pattern): call
  // sites pass inline arrows, so keeping them in the deps would re-run the
  // whole focus wiring on every parent render.
  const closeRef = useRef(onClose);
  const dismissRef = useRef(dismissable);
  useEffect(() => {
    closeRef.current = onClose;
    dismissRef.current = dismissable;
  });

  useEffect(() => {
    const box = boxRef.current;
    const focusables = () =>
      box
        ? Array.from(
            box.querySelectorAll<HTMLElement>(
              // Same focus set as Modal (#41/#50): controls that cannot take
              // focus (disabled, hidden subtree) must not trap the Tab cycle.
              'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
            ),
          )
            .filter((el) => !el.closest('fieldset:disabled'))
            .filter((el) => !el.closest('[hidden]'))
        : [];
    // Only move focus when the drawer body has not already taken it (an
    // autoFocus field wins — don't dump the caret on the header ×).
    if (box && !box.contains(document.activeElement)) {
      (focusables()[0] ?? box).focus();
    }

    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (dismissRef.current) closeRef.current();
        return;
      }
      if (e.key !== 'Tab' || !box) return;
      const items = focusables();
      if (items.length === 0) {
        e.preventDefault();
        box.focus();
        return;
      }
      const firstEl = items[0];
      const lastEl = items[items.length - 1];
      const active = document.activeElement;
      const inside = box.contains(active);
      if (e.shiftKey && (active === firstEl || !inside)) {
        e.preventDefault();
        lastEl.focus();
      } else if (!e.shiftKey && (active === lastEl || !inside)) {
        e.preventDefault();
        firstEl.focus();
      }
    };
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('keydown', onKey);
      // Restore focus to whatever opened the drawer; if it is gone (row
      // deleted mid-flight) focus simply does not move.
      openerRef.current?.focus?.();
    };
    // Mount-only by design: onClose/dismissable ride refs above so the wiring
    // never re-runs while the drawer is open.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <div className="drawer-overlay">
      {/* Scrim: inert on wide screens (pointer-events: none in styles.css —
          the table stays browsable and another row click switches the drawer
          content); darkened and clickable under 720px, where the drawer
          covers the page and click-away closes it. */}
      <div className="drawer-scrim" onClick={dismissable ? onClose : undefined} aria-hidden="true" />
      <div
        ref={boxRef}
        className="drawer"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
      >
        <div className="drawer-head">
          <h3 id={titleId}>{title}</h3>
          <button className="icon-btn" onClick={onClose} disabled={!dismissable} aria-label="Close">
            ×
          </button>
        </div>
        <div className="drawer-body">{children}</div>
      </div>
    </div>
  );
}

/**
 * One labeled setting row inside a Drawer: label, control(s), and a VISIBLE
 * one-line helper (#53 — the whole point of the drawer is that explanations
 * sit under the control, not behind a hover tooltip). Not a <label> wrapper:
 * a row may hold several controls (the price row has four inputs), and a
 * label may associate with only one (#41 rule the CheckboxField idiom
 * follows). Controls carry their own aria-labels.
 */
export function DrawerRow({
  label,
  help,
  children,
}: {
  label: string;
  help: string;
  children: ReactNode;
}) {
  return (
    <div className="drawer-row">
      <span className="drawer-row-label">{label}</span>
      <div className="drawer-row-control">{children}</div>
      <p className="drawer-help">{help}</p>
    </div>
  );
}
