import { useEffect, useId, useRef, useState } from 'react';
import type { KeyboardEvent, ReactNode } from 'react';
import { copyToClipboard } from '../format';
import { parseNumInput } from '../numinput';
import { ARM_WINDOW_MS, armFor, IDLE_ARM, isArmed, isIdle } from './confirm';
import type { ArmRecord } from './confirm';
import { STATS_DAY_CHOICES, monthOffset, weekOffset, windowLabel } from '../statswindow';
import type { StatsWindow } from '../statswindow';
import { useToast } from './Toast'; // one-way: Toast.tsx imports only React, no cycle

// The window model itself is pure TS (unit-tested, shared with the API
// client); ui.tsx re-exports it so pages keep importing from one place.
export { STATS_DAY_CHOICES, windowToQuery, windowLabel, isoWeekOf } from '../statswindow';
export type { StatsWindow } from '../statswindow';

// The strict shared parser lives in numinput.ts (pure, unit-tested); ui.tsx
// re-exports it so existing importers keep one home for the editor kit.
export { parseNumInput } from '../numinput';

/** Inline error/info banner. */
export function Banner({ kind = 'error', children }: { kind?: 'error' | 'info'; children: ReactNode }) {
  return <div className={`banner banner-${kind}`}>{children}</div>;
}

/** Stat card for the dashboard/usage card rows (shared: the two pages
 *  duplicated this markup and the copies had drifted apart). */
export function Card({
  label,
  value,
  accent,
  title,
}: {
  label: string;
  value: ReactNode;
  accent?: boolean;
  title?: string;
}) {
  return (
    <div className={`card${accent ? ' card-accent' : ''}`} title={title}>
      <div className="card-label">{label}</div>
      <div className="card-value">{value}</div>
    </div>
  );
}

export function Loading({ label = 'Loading…' }: { label?: string }) {
  return (
    <div className="loading">
      <span className="spinner" /> {label}
    </div>
  );
}

export function Empty({ label = 'Nothing here yet.' }: { label?: string }) {
  return <div className="empty">{label}</div>;
}

export function Modal({
  title,
  onClose,
  children,
  wide,
  dismissable = true,
}: {
  title: string;
  onClose: () => void;
  children: ReactNode;
  wide?: boolean;
  /** Set false while a commit is in flight: overlay click, the header × and
   *  Escape stop closing the dialog so the user cannot walk away from a
   *  request that will still land. */
  dismissable?: boolean;
}) {
  const titleId = useId();
  const boxRef = useRef<HTMLDivElement | null>(null);
  // The opener is captured DURING RENDER (#41 ocr round): the first render
  // runs before commit, so autoFocus (applied in the commit phase) has not
  // moved focus yet — activeElement is still the control that opened the
  // dialog. Capturing in the passive effect saw the auto-focused inner
  // input instead, and restoring to it (a node unmounted on close) was a
  // silent no-op that dumped focus on <body>.
  const openerRef = useRef<HTMLElement | null>(document.activeElement as HTMLElement | null);
  // Latest onClose/dismissable in refs (the useLoad loaderRef pattern):
  // call sites pass inline arrows, so keeping them in the deps re-ran the
  // whole focus wiring on every parent render — tearing down the listener,
  // bouncing focus to the button behind the overlay, and yanking the caret
  // out of whatever the user was typing whenever a poll landed.
  const closeRef = useRef(onClose);
  const dismissRef = useRef(dismissable);
  useEffect(() => {
    closeRef.current = onClose;
    dismissRef.current = dismissable;
  });

  // Accessibility basics for a hand-rolled dialog (ticket #41): focus moves
  // in on open and back to the opener on close, Tab cycles inside, Escape
  // closes (when dismissable). aria-modal alone does none of that. Mounts
  // exactly once — the dialog's own mount/unmount is its open/close.
  useEffect(() => {
    const box = boxRef.current;
    const focusables = () =>
      box
        ? Array.from(
            box.querySelectorAll<HTMLElement>(
              // :not([type="hidden"]) (#50) on the input only: a hidden input
              // matches a focus selector but cannot take focus, so it would
              // trap the Tab cycle on a dead node. A <button> has no hidden
              // type (the attribute is submit/reset/button), so no such clause
              // belongs there (#50 ocr).
              'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
            ),
          )
            .filter((el) => !el.closest('fieldset:disabled')) // a fieldset-disabled control cannot take focus (#41 ocr round)
            .filter((el) => !el.closest('[hidden]')) // nor can one inside a hidden subtree (#50)
        : [];
    // Only move focus when the dialog body has not already taken it: an
    // autoFocus field wins (it fired during commit) — overriding it would
    // land the caret on the header × instead of the intended input.
    if (box && !box.contains(document.activeElement)) {
      (focusables()[0] ?? box).focus();
    }

    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (dismissRef.current) closeRef.current();
        return;
      }
      if (e.key !== 'Tab' || !box) return;
      // Minimal focus trap: keep Tab cycling inside the dialog.
      const items = focusables();
      if (items.length === 0) {
        e.preventDefault();
        box.focus();
        return;
      }
      const firstEl = items[0];
      const lastEl = items[items.length - 1];
      const active = document.activeElement;
      // "Inside" means one of the dialog's tabbable controls, not "anywhere in
      // the subtree" (#140): focus can sit on the container itself
      // (tabIndex=-1, e.g. after a click on non-focusable body content), and
      // Shift+Tab from there would otherwise walk out to the page behind the
      // overlay.
      const inside = items.includes(active as HTMLElement);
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
      // Restore focus to whatever opened the dialog; if it is gone (row
      // deleted mid-flight) focus simply does not move — better than a trap.
      openerRef.current?.focus?.();
    };
    // Mount-only by design: onClose/dismissable ride refs above so the
    // wiring never re-runs while the dialog is open (#41 ocr round).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <div className="modal-overlay" onClick={dismissable ? onClose : undefined}>
      <div
        ref={boxRef}
        className={`modal${wide ? ' modal-wide' : ''}`}
        onClick={(e) => e.stopPropagation()}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
      >
        <div className="modal-head">
          <h3 id={titleId}>{title}</h3>
          <button className="icon-btn" onClick={onClose} disabled={!dismissable} aria-label="Close">
            ×
          </button>
        </div>
        <div className="modal-body">{children}</div>
      </div>
    </div>
  );
}

export function Toggle({
  checked,
  onChange,
  disabled,
  ariaLabel,
}: {
  checked: boolean;
  onChange: (v: boolean) => void;
  disabled?: boolean;
  /** Names the input for assistive tech: a bare switch has no text of its
   *  own, and a title on a wrapping span does not reach the checkbox. */
  ariaLabel?: string;
}) {
  return (
    <label className="switch">
      <input
        type="checkbox"
        checked={checked}
        disabled={disabled}
        aria-label={ariaLabel}
        onChange={(e) => onChange(e.target.checked)}
      />
      <span />
    </label>
  );
}

/**
 * Two-step confirm button: first click arms it, second confirms.
 * Like EditableNumber it surfaces failures through useToast, so it must
 * render under ToastProvider (every call site does — App wraps the tree).
 *
 * THE RULE (#197): the arm belongs to an identity, never to this fiber.
 *
 * The arm lives in this component's own `useState`, and a fiber is whatever
 * React decided to reuse: a keyed child matches the child with the same key, an
 * unkeyed one the child at the same index, as long as the component type is the
 * same. So the arm is stored **labelled** with the identity it was armed for
 * (`armFor(identity)`) and `armed` is derived by comparing that label to the
 * `identity` prop at render time. A reused fiber can then only ever be armed
 * for the action it was armed for, whatever the call site forgot — which is why
 * this lives in the component and not in each caller. Deriving is not the whole
 * of it: an identity change also clears the record in the render phase, because
 * a hidden arm is only one identity-change-back from firing (#181).
 *
 * The mechanism that made it load-bearing (#148): Revoke and Delete share one
 * cell and exactly one of them renders, so a live→revoked reload hands React
 * `[Revoke, -, -]` and asks for `[-, Delete, -]`. When those two buttons shared
 * one key, React reused the armed Revoke fiber and the row offered an
 * already-armed **Delete** — one click from a permanent purge. Namespacing the
 * key per action fixed that cell and left the rule invisible at every other
 * call site: a caller that passes no key reopens the hole the day someone
 * writes the pair as one slot (`{live ? <Revoke/> : <Delete/>}`), where React
 * matches the two by index with no key to tell them apart — or the day the cell
 * starts rendering its buttons out of a filtered array, which hands off with
 * neither a shared key nor a shared slot. `confirmKey` (in
 * ./confirm.ts, beside this file) builds the identity from the action plus
 * whatever must invalidate it — the in-flight guard, so an arm made before a
 * guard landed dies with it (#181); `disabled` alone no longer suffices to keep
 * one, because the component drops the arm whenever the button cannot be
 * clicked (#197 sweep), which makes the fold belt-and-braces rather than a rule
 * every call site has to remember. The other invalidator is the entity id when
 * the same
 * button can be re-pointed at another row without remounting, as a drawer that
 * swaps its subject does. A cell with one armable button and no guard can pass
 * a plain action name. Full write-up: ./confirm.ts.
 */
export function ConfirmButton({
  onConfirm,
  label,
  identity,
  className = 'btn small danger',
  disabled = false,
  title,
}: {
  onConfirm: () => void | Promise<void>;
  label: string;
  /** What this button's arm belongs to: unique among the ConfirmButtons of
   *  one cell, and it must change whenever an arm must die. Required on
   *  purpose — a call site that leaves it out does not compile, which is the
   *  only place "impossible to forget" can mean anything. There is no default:
   *  React's `useId()` would identify the fiber, and a fiber-scoped identity
   *  is exactly the bug this prop exists to close. */
  identity: string;
  className?: string;
  /** Blocks the click and drops any arm: a disabled button holds none, so an
   *  arm made before this guard landed cannot fire once the guard lifts
   *  (#181/#197). E.g. the action is in flight. */
  disabled?: boolean;
  /** Hover explanation, for actions whose blast radius needs a sentence. */
  title?: string;
}) {
  const [arm, setArm] = useState<ArmRecord>(IDLE_ARM);
  // React's documented "adjust state when a prop changes" form: an identity
  // change DESTROYS the arm instead of merely hiding it. Deriving `armed` alone
  // is not enough — the record stays in the fiber, so an identity that comes
  // back brings the arm with it, which is #181 again: arm Rotate, the row guard
  // lands (the button renders unarmed but `arm.for` is still `rotate-idle`),
  // the PATCH finishes inside the auto-disarm window, the guard lifts, the
  // identity is `rotate-idle` again and the button is live showing "Confirm?" —
  // one click from firing. The reset must happen in the render phase: an effect
  // lands after paint, so the window would only be narrower, not closed.
  //
  // `disabled` gets the same treatment, and it closes the same hole from the
  // other side (#197 sweep). `disabled` gates the CLICK and nothing else, so a
  // call site whose `disabled` is stricter than its `identity` kept a live arm —
  // timer running — behind a greyed button: arm Kick on a connected link, any
  // action on another row re-reads the list and reports this link disconnected,
  // the button sits disabled-but-armed, and the next re-read that says
  // "connected" hands the operator a live "Confirm?" one click from dropping the
  // channel. Making the call site fold every disabling condition into
  // `identity` was the rule that rule (#181) — the component now drops the arm
  // whenever the button cannot be clicked, so the fold is belt-and-braces
  // instead of a rule every call site has to remember. The test is a LEVEL
  // ("disabled now"), not an edge ("disabled just turned true"), so no arm is
  // ever in the record while the button is inert.
  const [seenIdentity, setSeenIdentity] = useState(identity);
  if (seenIdentity !== identity) {
    setSeenIdentity(identity);
    setArm(IDLE_ARM);
  } else if (disabled && !isIdle(arm)) {
    setArm(IDLE_ARM);
  }
  const toast = useToast();
  // Derived at render time rather than stored: a fiber React reused cannot arm a
  // different action with its stale record, and there is no effect to run first.
  const armed = isArmed(arm, identity);

  useEffect(() => {
    if (isIdle(arm)) return;
    const t = window.setTimeout(() => setArm(IDLE_ARM), ARM_WINDOW_MS);
    return () => window.clearTimeout(t);
  }, [arm]);

  return (
    <button
      className={className}
      disabled={disabled}
      title={title}
      onClick={() => {
        if (armed) {
          setArm(IDLE_ARM);
          // Callers pass async handlers; a rejected promise would be an
          // unhandled rejection with the failure invisible. Surface it:
          // every current caller catches and toasts on its own, so this is
          // the backstop for the next one that forwards a raw promise (#50).
          const fail = (e: unknown) => {
            console.error('confirm action failed:', e);
            toast.push('error', 'That action failed — the details are in the browser console.');
          };
          try {
            void Promise.resolve(onConfirm()).catch(fail);
          } catch (e: unknown) {
            fail(e);
          }
        } else {
          setArm(armFor(identity));
        }
      }}
    >
      {armed ? 'Confirm?' : label}
    </button>
  );
}

/**
 * Copy-button state shared by CopyField and CodeBlock (#50): the reset
 * timer is owned by a ref, so a second click replaces it instead of leaving
 * the first to clear "Copied ✓" early. The verdict is dropped when the text
 * changes and a late copy result is discarded after unmount, so "Copied ✓"
 * never vouches for something the user did not copy (#50 ocr). A failed copy
 * says so for the same window instead of silently reading "Copy".
 * Exported (#141) so the Keys secret modal rides the same verdict contract.
 */
const COPY_LABELS: Record<'idle' | 'copied' | 'failed', string> = {
  idle: 'Copy',
  copied: 'Copied ✓',
  failed: 'Copy failed',
};

export function useCopyButton(text: string) {
  const [state, setState] = useState<'idle' | 'copied' | 'failed'>('idle');
  const timer = useRef<number | null>(null);
  // copyToClipboard is async: without this, a copy that lands after the
  // unmount schedules a timer the cleanup already ran past, and the "Copied ✓"
  // it arms vouches for a button that is gone (#50 ocr).
  const alive = useRef(true);
  // Bumped whenever `text` changes: a copy promise in flight belongs to the
  // text it started with, and a verdict for a superseded value must not land
  // after the swap (#140). Checked in the .then alongside `alive`.
  const gen = useRef(0);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      if (timer.current !== null) window.clearTimeout(timer.current);
      timer.current = null;
    };
  }, []);
  // A value that changed under the button was never copied: drop the verdict
  // (and its timer) so "Copied ✓" only ever describes what is on screen —
  // SetupGuide fills RELAY_URL/RELAY_PIN in later, Settings swaps the PEM on
  // regenerate, both while an older verdict is still showing (#50 ocr). The
  // generation bump also drops a copy result still in flight for the old
  // text (#140): resetting the state alone was not enough, the late .then
  // would re-arm "Copied ✓" for text the user never copied.
  useEffect(() => {
    gen.current++;
    if (timer.current !== null) window.clearTimeout(timer.current);
    timer.current = null;
    setState('idle');
  }, [text]);
  const copy = () => {
    const at = gen.current;
    void copyToClipboard(text).then((ok) => {
      if (!alive.current || gen.current !== at) return;
      setState(ok ? 'copied' : 'failed');
      if (timer.current !== null) window.clearTimeout(timer.current);
      timer.current = window.setTimeout(() => {
        timer.current = null;
        setState('idle');
      }, 2000);
    });
  };
  // Lookup instead of the old nested ternary (#141): every state has a label.
  const label = COPY_LABELS[state];
  return { copy, label };
}

/** Read-only monospace value with a copy button; muted hint when unset. */
export function CopyField({
  label,
  value,
  hint,
}: {
  label?: string;
  value: string;
  hint: string;
}) {
  const { copy, label: copyLabel } = useCopyButton(value);

  return (
    <div className="field">
      {label && <span className="field-label">{label}</span>}
      {value ? (
        <div className="copy-row">
          <input
            className="input mono"
            readOnly
            value={value}
            onFocus={(e) => e.target.select()}
            aria-label={label ?? 'Copyable value'}
          />
          <button className="btn" onClick={copy}>
            {copyLabel}
          </button>
        </div>
      ) : (
        <span className="muted-hint">{hint}</span>
      )}
    </div>
  );
}

/**
 * Monospace snippet with a copy button; optional caption (a file name, a
 * command label). Shared by the agent guide and the connect-your-server
 * guide so the copy affordance stays identical across pages.
 */
export function CodeBlock({ text, title }: { text: string; title?: string }) {
  const { copy, label } = useCopyButton(text);
  return (
    <>
      {title && <div className="code-block-title mono">{title}</div>}
      <div className="code-block">
        <pre className="mono">{text}</pre>
        <button className="btn small" onClick={copy}>
          {label}
        </button>
      </div>
    </>
  );
}

/** Labeled form field. */
export function Field({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  return (
    <label className="field">
      <span className="field-label">{label}</span>
      {children}
    </label>
  );
}

/**
 * Checkbox row with a caption: the Field layout WITHOUT the wrapping
 * <label> — a checkbox-line <label> nested inside Field's <label> is
 * invalid HTML with double activation (#41). The caption stays associated
 * via the group label so screen readers still announce it.
 */
export function CheckboxField({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  return (
    <div className="field" role="group" aria-label={label}>
      <span className="field-label">{label}</span>
      {children}
    </div>
  );
}



/** "Stats window" select (rolling days + calendar months + ISO weeks +
 *  all-time), shared by the federation pages. */
export function StatsWindowSelect({
  value,
  onChange,
}: {
  value: StatsWindow;
  onChange: (w: StatsWindow) => void;
}) {
  const now = new Date();
  const thisMonth = monthOffset(now, 0);
  const lastMonth = monthOffset(now, -1);
  const thisWeek = weekOffset(now, 0);
  const lastWeek = weekOffset(now, -1);
  // Flattened from nested ternaries (#141); dec also survives an unexpected
  // option value instead of committing NaN days.
  const enc = (w: StatsWindow): string => {
    if (w.kind === 'days') return `d${w.days}`;
    if (w.kind === 'month') return `m:${w.ym}`;
    if (w.kind === 'week') return `w:${w.yw}`;
    return 'all';
  };
  const dec = (s: string): StatsWindow => {
    if (s === 'all') return { kind: 'all' };
    if (s.startsWith('m:')) return { kind: 'month', ym: s.slice(2) };
    if (s.startsWith('w:')) return { kind: 'week', yw: s.slice(2) };
    const days = Number(s.slice(1));
    return { kind: 'days', days: Number.isFinite(days) ? days : STATS_DAY_CHOICES[0] };
  };
  return (
    <Field label="Stats window">
      <select className="input" value={enc(value)} onChange={(e) => onChange(dec(e.target.value))}>
        {STATS_DAY_CHOICES.map((d) => (
          <option key={d} value={`d${d}`}>
            last {d} days
          </option>
        ))}
        <option value={`w:${thisWeek}`}>this week ({windowLabel({ kind: 'week', yw: thisWeek })})</option>
        <option value={`w:${lastWeek}`}>last week ({windowLabel({ kind: 'week', yw: lastWeek })})</option>
        <option value={`m:${thisMonth}`}>this month ({windowLabel({ kind: 'month', ym: thisMonth })})</option>
        <option value={`m:${lastMonth}`}>last month ({windowLabel({ kind: 'month', ym: lastMonth })})</option>
        <option value="all">all time</option>
      </select>
    </Field>
  );
}

/**
 * Shared machinery for the inline editors (EditableText, EditableNumber):
 * draft state adopted from the stored value, a typed-since-adopt flag, the
 * commit guard implementing the Promise<boolean> contract, and a spreadable
 * inputProps(commitDraft) bundle so the focus/blur/keydown wiring lives once.
 * adopt() consumes the typed flag and (unless a commit is in flight) snaps the
 * draft back to the stored value; while a commit is in flight the snap is
 * suppressed (the draft then holds the value being sent) but the flag is still
 * consumed, so a later blur cannot re-PATCH an Escape-cancelled draft.
 * discard() is the revert-like variant that always fires the snap (failed
 * commit, rejected or abandoned input).
 * A commit fails — and the draft snaps back — when onCommit resolves
 * false, rejects, or throws synchronously (a sync throw must not escape the
 * blur handler with the draft showing a value the server never accepted). The
 * revert reads the LATEST stored value through a ref, so an external refresh
 * landing mid-flight wins over the commit-time snapshot; and only the newest
 * commit may revert, so a slow request #1 resolving false after request #2
 * succeeded cannot snap the draft back past the newer edit. The guard stays
 * silent toward the user: CALLERS own error surfacing (every current caller
 * toasts in its own catch); the console.error is a last-resort trace for
 * callers forwarding a raw API promise.
 */
function useEditable(stored: string, label: string) {
  const [draft, setDraft] = useState(stored);
  const focused = useRef(false);
  const storedRef = useRef(stored);
  const commitSeq = useRef(0);
  // "The user actually typed since the last adopt/commit." A focus-blur with
  // no keystrokes must never PATCH: the draft is then a stale echo of what-
  // ever was on screen when focus landed, and an external refresh (delib-
  // erately skipped while focused) may have moved the server past it.
  const dirty = useRef(false);
  // Commits whose server round-trip has not settled yet. While one is in
  // flight the draft already holds what the server is getting — a plain
  // adopt() (e.g. the !dirty guard firing on a re-focus+blur mid-flight)
  // would snap the cell back to the pre-commit stored value and flicker
  // until the reload lands. The revert-on-failure path is NOT an adopt:
  // it must fire even here (the server refused, the draft is wrong).
  const inflight = useRef(0);
  // Adopt external updates, but never clobber a value mid-edit in this input.
  // The revert-target ref rides the same effect: assigning it during render
  // is a side effect a discarded concurrent render could leave stale.
  useEffect(() => {
    storedRef.current = stored;
    if (!focused.current) {
      setDraft(stored);
      dirty.current = false;
    }
  }, [stored]);

  // Discard the draft: snap to the stored value and clear the typed flag.
  // Revert-like, so it fires even while a commit is in flight — the draft
  // is wrong or unwanted there (server refused it, invalid input, an
  // abandoned edit), not a stale echo of an accepted value.
  const discard = () => {
    dirty.current = false;
    setDraft(storedRef.current);
  };
  // User-facing adopt (Escape, unchanged short-circuits): inert while a
  // commit is in flight — the draft holds the value being sent; snapping
  // to the stale stored value would flicker. The typed flag is still
  // consumed: those keystrokes are legitimately spent (the draft already
  // carries what the server is being sent, or the user just cancelled the
  // edit with Escape), so a later blur must not re-PATCH a cancelled draft
  // once the in-flight commit settles and the !dirty guard would otherwise
  // let commitDraft's draft≠value branch through.
  const adopt = () => {
    dirty.current = false;
    if (inflight.current > 0) return;
    setDraft(storedRef.current);
  };
  // User keystrokes: mark the draft as actually edited.
  const typeDraft = (v: string) => {
    dirty.current = true;
    setDraft(v);
  };

  const commit = <T,>(next: T, onCommit: (v: T) => void | Promise<boolean>) => {
    if (!dirty.current) {
      // Nothing was typed since the draft last matched the server: adopt the
      // (possibly refreshed) stored value instead of PATCHing a stale echo.
      adopt();
      return;
    }
    dirty.current = false;
    const seq = ++commitSeq.current;
    // Revert is NOT adopt(): the server refused this value, so the draft
    // must snap back even if another commit is still in flight.
    const revert = () => {
      if (seq === commitSeq.current && !focused.current) discard();
    };
    try {
      const r = onCommit(next);
      if (r instanceof Promise) {
        inflight.current++;
        // A rejected promise (a caller forwarding a raw API promise) is a
        // failed commit just like resolving false — snap back either way,
        // and never leave an unhandled rejection.
        void r.then(
          (ok) => {
            inflight.current--;
            if (ok === false) revert();
          },
          (e) => {
            inflight.current--;
            revert();
            console.error(`${label} commit failed`, e);
          },
        );
      }
    } catch (e) {
      revert();
      console.error(`${label} commit failed`, e);
    }
  };
  // Spreadable focus/blur/keydown wiring shared by every inline editor:
  // the call site keeps its own attrs (className, value, onChange, size,
  // inputMode…), only the commit plumbing lives here.
  const inputProps = (commitDraft: () => void) => ({
    onFocus: () => {
      focused.current = true;
    },
    onBlur: () => {
      focused.current = false;
      commitDraft();
    },
    onKeyDown: (e: KeyboardEvent<HTMLInputElement>) => {
      // During IME composition (CJK candidate selection) Enter accepts the
      // candidate and Escape cancels it — both belong to the input method,
      // not the cell; hijacking them would commit a half-composed value.
      if (e.nativeEvent.isComposing) return;
      if (e.key === 'Enter') {
        // "Accept this cell", not "submit the form": inside a modal <form>
        // the default Enter would implicitly submit (save + close) while the
        // user was still working through the row grid.
        e.preventDefault();
        (e.target as HTMLInputElement).blur();
      }
      if (e.key === 'Escape') {
        adopt();
        // The cell consumed Escape (#140): without this, the event also
        // reaches an ancestor Modal's document-level Escape handler and
        // closes the whole dialog while the user only cancelled one field.
        e.stopPropagation();
      }
    },
  });

  return { draft, typeDraft, commit, adopt, discard, inputProps };
}

/** Inline-editable single-line text; commits on blur or Enter. */
export function EditableText({
  value,
  onCommit,
  mono,
  allowEmpty,
  placeholder,
  ariaLabel,
}: {
  value: string;
  /** Return Promise<boolean> to get revert-on-rejection: resolving false,
   *  rejecting or throwing synchronously snaps the input back to the stored
   *  value (a 409 "name taken" leaves the prop unchanged, so the
   *  adopt-external-updates effect alone would never fire). The component
   *  stays silent on failure — the CALLER owns user-visible error surfacing
   *  (toast in the catch); the hook's console.error only traces raw-promise
   *  callers. */
  onCommit: (v: string) => void | Promise<boolean>;
  mono?: boolean;
  allowEmpty?: boolean;
  placeholder?: string;
  ariaLabel?: string;
}) {
  const { draft, typeDraft, commit, adopt, inputProps } = useEditable(value, 'EditableText');

  const commitDraft = () => {
    const next = draft.trim();
    if (next ? next !== value : allowEmpty && value) commit(next, onCommit);
    else adopt();
  };

  return (
    <input
      className={`input input-inline${mono ? ' mono' : ''}`}
      value={draft}
      // Intrinsic width follows the value (tables size columns to max-content,
      // where a bare input would fall back to its ~20-char default and clip
      // long names). Grows live while editing.
      size={Math.max(draft.length, 10)}
      placeholder={placeholder}
      aria-label={ariaLabel}
      {...inputProps(commitDraft)}
      onChange={(e) => typeDraft(e.target.value)}
    />
  );
}

/**
 * Inline-editable number; commits on blur or Enter, reverts on invalid.
 * Unlike its ui.tsx siblings this one is NOT context-free: it surfaces
 * invalid/bound violations through useToast, so it must render under
 * ToastProvider (every call site does — App wraps the whole tree).
 */
export function EditableNumber({
  display,
  onCommit,
  ariaLabel,
  max,
}: {
  display: string;
  /** Same revert-on-rejection contract as EditableText: return
   *  Promise<boolean>; resolving false (or rejecting/throwing) snaps the
   *  input back to the stored display value. Failures stay silent here —
   *  the caller owns the error toast. */
  onCommit: (n: number) => void | Promise<boolean>;
  ariaLabel?: string;
  /** Largest accepted value, inclusive (default: no upper bound). Lower
   *  bounds are server-side rules (the unsigned parser already rejects
   *  anything below zero); an inclusive client min could not express the
   *  one strict bound that exists (price_multiplier > 0) anyway. */
  max?: number;
}) {
  const toast = useToast();
  const { draft, typeDraft, commit, adopt, discard, inputProps } = useEditable(display, 'EditableNumber');

  const commitDraft = () => {
    const raw = draft.trim();
    // Unchanged FIRST: a focus-blur no-op must never validate or PATCH.
    // Trimmed-string equality catches stored values the strict parser
    // cannot read back (legacy forms like "1e3"); the numeric compare
    // after it still counts "2,5" over "2.5" as unchanged.
    if (raw === display.trim()) {
      adopt();
      return;
    }
    const n = parseNumInput(raw);
    if (n !== null && n === parseNumInput(display)) {
      adopt();
      return;
    }
    // The paths below DISCARD the draft (abandoned or rejected input), so
    // they use discard(), not adopt(): a rejected draft must vanish even
    // while an unrelated commit is still in flight, or the invalid value
    // lingers on screen until the next reload.
    if (raw === '') {
      // Select-all + delete: abandoning the edit, not invalid typing —
      // revert quietly, the old silent snap-back.
      discard();
      return;
    }
    if (n === null) {
      // Invalid input is visible, not a silent snap-back: the user must
      // learn WHY the draft was rejected.
      discard();
      toast.push('error', 'Not a number — digits with one . or , separator (no thousands separators)');
      return;
    }
    if (max !== undefined && n > max) {
      discard();
      toast.push('error', `Value must be ≤ ${max}`);
      return;
    }
    commit(n, onCommit);
  };

  return (
    <input
      className="input input-inline input-num"
      value={draft}
      aria-label={ariaLabel}
      inputMode="decimal"
      {...inputProps(commitDraft)}
      onChange={(e) => typeDraft(e.target.value)}
    />
  );
}
