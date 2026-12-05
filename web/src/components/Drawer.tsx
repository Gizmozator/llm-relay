// Side drawer (ticket #53): the per-model / per-group editor that replaced
// the expand-swap rows on the Admin Models page. It slides in from the right
// while the table stays visible; on narrow widths the scrim darkens and the
// panel goes full-width (styles.css owns both). Same dialog contract as
// Modal (#41): focus moves in on open and back to the opener on close, Tab
// cycles inside, Escape closes when dismissable — one row per setting lives
// inside via DrawerRow, each with VISIBLE helper text (no tooltip-only
// explanations). A body that is FOCUS-EMPTY at mount (#104) — a lazy chunk
// still in flight (Peering, Fed performance, Invites) or a control-less
// readout (the fairness ledger, a fully locked model row) — holds focus on
// the dialog container until its first control lands, then moves it into the
// body — never on the head's bare ×.
import { useEffect, useId, useRef } from 'react';
import type { ReactNode } from 'react';

export function Drawer({
  title,
  target,
  onClose,
  children,
  dismissable = true,
  wide = false,
}: {
  title: string;
  /** Identity of the shown content (model/group id). When the parent swaps
   * it while open — clicking another row — the opener ref follows, so close
   * returns focus to the row last clicked, not the first one opened. */
  target?: string | number;
  onClose: () => void;
  children: ReactNode;
  /** Set false while a commit must not be walked away from (Modal's rule). */
  dismissable?: boolean;
  /** Widened panel for chart-bearing content (#88 fed-performance drawer);
   *  the default width is the row-editor width. */
  wide?: boolean;
}) {
  const titleId = useId();
  const boxRef = useRef<HTMLDivElement | null>(null);
  // The body region, watched while it is focus-empty (#104).
  const bodyRef = useRef<HTMLDivElement | null>(null);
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
    const body = bodyRef.current;
    // Same focus set as Modal (#41/#50): controls that cannot take focus
    // (disabled, hidden subtree) must not trap the Tab cycle.
    const focusablesIn = (root: HTMLElement) =>
      Array.from(
        root.querySelectorAll<HTMLElement>(
          'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
        ),
      )
        .filter((el) => !el.closest('fieldset:disabled'))
        .filter((el) => !el.closest('[hidden]'));
    const focusables = () => (box ? focusablesIn(box) : []);
    // Only move focus when the drawer body has not already taken it (an
    // autoFocus field wins — don't dump the caret on the header ×).
    let lazyObs: MutationObserver | undefined;
    if (box && !box.contains(document.activeElement)) {
      if (body && focusablesIn(body).length === 0) {
        // The body has no focusable control at mount (#104): either the lazy
        // chunk has not landed (the Loading fallback renders nothing
        // focusable) or the inline body is a pure readout — the fairness
        // ledger is <p> + dl/dt/dd only, and a fully locked model row prints
        // every value as a <span>. Either way the only focusable element in
        // the box is the head's ×, and parking on it makes a screen reader
        // announce "Close" with no context and starts the Tab order from the
        // wrong place. Hold focus on the dialog container — its
        // aria-labelledby announces the drawer title — and let the observer
        // below move it into the body when a control lands. For a permanently
        // control-less readout (the fairness ledger, a fully locked model
        // row) container-parking IS the intended terminal state: nothing
        // ever lands, the observer stays attached but idle (a static body
        // never mutates), cleanup disconnects it at unmount — bounded, no
        // leak — and the title announcement still beats a bare "Close".
        box.focus();
        lazyObs = new MutationObserver(() => {
          // Never a thief: the move happens only while the container still
          // holds the focus (the user has not clicked a table row or tabbed
          // elsewhere — then the next mutation just retires the observer),
          // and only once the body actually has a control (a chunk may
          // commit text before its buttons). The watch covers ATTRIBUTE
          // reveals too (#104 ocr): a body whose controls arrive disabled
          // and enable when their data lands mutates no child node at all —
          // the disabled/hidden flip is the only signal, and the filter
          // matches exactly what focusablesIn screens out.
          if (document.activeElement !== box) {
            lazyObs?.disconnect();
            return;
          }
          const first = focusablesIn(body)[0];
          if (first) {
            first.focus();
            // Retire only once the move LANDED (#104 ocr): focus() is a
            // silent no-op on a control that cannot actually take focus
            // (CSS-hidden, an inert ancestor — focusablesIn screens out
            // disabled/[hidden] but not those), and disconnecting before
            // verifying would drop the safety net with focus still parked
            // on the container — the very symptom this branch exists to
            // prevent. A move that did not land simply waits for the next
            // mutation; the give-up branch above and the cleanup below
            // still bound the observer's life.
            if (document.activeElement === first) {
              lazyObs?.disconnect();
            }
          }
        });
        lazyObs.observe(body, {
          childList: true,
          subtree: true,
          attributes: true,
          attributeFilter: ['disabled', 'hidden'],
        });
      } else {
        // Body has its controls at mount (the editable inline consumers):
        // unchanged pre-#104 behavior — first focusable in the box,
        // container as the last resort.
        (focusables()[0] ?? box).focus();
      }
    }

    const onKey = (e: globalThis.KeyboardEvent) => {
      // Review #53: a modal opened from the drawer (price calculator, member
      // editor) registers its own document-level trap. If both acted, Tab
      // ping-pongs between the two boxes (each yanks focus back to its own
      // first element) and one Escape closes BOTH dialogs — so the drawer's
      // trap goes fully inert while any modal overlay is mounted.
      if (document.querySelector('.modal-overlay')) return;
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
      // The container counts as a boundary (#104): while the body is
      // focus-empty focus rests on the box itself, and Shift+Tab from there
      // would otherwise walk out of the dialog into the page behind it.
      if (e.shiftKey && (active === firstEl || active === box || !inside)) {
        e.preventDefault();
        lastEl.focus();
      } else if (!e.shiftKey && (active === lastEl || active === box || !inside)) {
        e.preventDefault();
        firstEl.focus();
      }
    };
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('keydown', onKey);
      // No observer outlives the drawer it was watching.
      lazyObs?.disconnect();
      // Restore focus to whatever opened the drawer; if it is gone (row
      // deleted mid-flight) focus simply does not move.
      openerRef.current?.focus?.();
    };
    // Mount-only by design: onClose/dismissable ride refs above so the wiring
    // never re-runs while the drawer is open.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // Review #53: when the parent swaps the shown row while the drawer stays
  // open (clicking another row's name), re-capture the opener — the click
  // that switched the content left focus on the NEW row's trigger, and close
  // must restore focus there, not to the first row opened. Only adopt
  // activeElement when it sits outside the drawer (a row trigger); if focus
  // is still inside the panel the original opener stands.
  const targetRef = useRef(target);
  useEffect(() => {
    if (targetRef.current === target) return;
    targetRef.current = target;
    const el = document.activeElement as HTMLElement | null;
    if (el && !boxRef.current?.contains(el)) openerRef.current = el;
  }, [target]);

  return (
    <div className="drawer-overlay">
      {/* Scrim: inert on wide screens (pointer-events: none in styles.css —
          the table stays browsable and another row click switches the drawer
          content); darkened and clickable under 720px, where the drawer
          covers the page and click-away closes it. */}
      <div className="drawer-scrim" onClick={dismissable ? onClose : undefined} aria-hidden="true" />
      <div
        ref={boxRef}
        className={wide ? 'drawer drawer-wide' : 'drawer'}
        role="dialog"
        // aria-modal while the table stays mouse-browsable is a deliberate
        // trade (review #53): AT users get a proper dialog (table hidden from
        // the a11y tree while open); the row-switch browsing flow is mouse
        // driven, and keyboard users reach the next row via Escape + the name
        // link. Accepted.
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
        <div className="drawer-body" ref={bodyRef}>{children}</div>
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
 * follows). Controls carry their own aria-labels. The control group is
 * associated with both the label and the helper via aria-labelledby /
 * aria-describedby (#141), so a screen reader announces the visible
 * explanation when focus enters the row — not just the bare control.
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
  // Stable ids for the label/help association (useId survives re-renders
  // without a global counter).
  const id = useId();
  const labelId = `${id}-label`;
  const helpId = `${id}-help`;
  return (
    <div className="drawer-row">
      <span className="drawer-row-label" id={labelId}>
        {label}
      </span>
      <div
        className="drawer-row-control"
        role="group"
        aria-labelledby={labelId}
        aria-describedby={helpId}
      >
        {children}
      </div>
      <p className="drawer-help" id={helpId}>
        {help}
      </p>
    </div>
  );
}
