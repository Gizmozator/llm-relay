/**
 * `ConfirmButton`'s arm policy (#197), kept in a pure leaf module so `node
 * --test` can run it and so the rule lives with the component that must obey
 * it rather than in whichever page discovered it first.
 *
 * THE RULE: an arm belongs to an identity, never to a fiber.
 *
 * `ConfirmButton` keeps its arm in its own `useState`, and a fiber is whatever
 * React decided to reuse: a keyed child matches a child with the same key, and
 * an unkeyed child matches the child at the same index, as long as the
 * component type is the same. So the arm has to say what it was armed FOR, and
 * the component renders it armed only when that label is the identity it is
 * being rendered with. A reused fiber then cannot carry a stale arm, whatever
 * the call site forgot to pass — which is the point: the React `key` used to
 * be the only thing that could drop an arm, and forgetting it was invisible.
 *
 * The shape that made this load-bearing (#148): Revoke and Delete share one
 * cell and exactly one of them renders, so a live→revoked transition hands
 * React `[Revoke, -, -]` and asks for `[-, Delete, -]`. When both buttons
 * carried the same key, that transition reused the armed Revoke fiber and the
 * row offered an already-armed **Delete** — one click from a permanent purge,
 * bounded only by the auto-disarm window below. The same reuse happens with no
 * key at all when one slot renders a different action (`{live ? <Revoke/> :
 * <Delete/>}`), and it happens with neither a shared key nor a shared slot when
 * the cell's children come from a filtered array: `[Revoke, Delete]` →
 * `[Delete]` moves Delete up to index 0, where the walk matches it to the fiber
 * that was Revoke's. So no call-site discipline about keys and slots closes
 * this — and it happens for the *same* button every time an
 * in-flight guard lands, which is why the guard belongs in the identity too
 * (#181): `disabled` gates the click and nothing else, so an arm made before
 * the guard arrived would still be armed when it lifted.
 */

/** How long an arm stays live: the confirming click has to land inside this
 *  window, so a confirm walked away from cannot be picked up minutes later. */
export const ARM_WINDOW_MS = 3000;

/**
 * What `ConfirmButton` keeps in its fiber: the identity the arm was made for,
 * or `null` when nobody has clicked. Deliberately not a boolean — a boolean
 * arms whatever button happens to inherit the fiber (#197).
 */
export interface ArmRecord {
  readonly for: string | null;
}

/**
 * The unarmed state, and the state an expired arm falls back to.
 *
 * FROZEN, and it has to be: this one object is the `useState` initial value of
 * every `ConfirmButton` in the app, the value every reset writes, and the
 * reference React compares against when it bails out of `setArm(IDLE_ARM)`
 * without re-rendering. `readonly` on `ArmRecord.for` is compile-time only, so
 * one write through a cast — or one future field that is not `readonly` — would
 * corrupt the idle state of every button at once and break the bail-out
 * silently, arming buttons nobody clicked. `Object.freeze` makes that a
 * TypeError at the line that did it, at zero runtime cost (#197 sweep).
 */
export const IDLE_ARM: ArmRecord = Object.freeze({ for: null });

/** Arm the button for `identity`. */
export function armFor(identity: string): ArmRecord {
  return { for: identity };
}

/**
 * Is the arm in this fiber an arm for the button now rendering it? False for a
 * fresh mount, false for an expired arm, and — the half that matters — false
 * for a reused fiber armed under a different identity: a different action, or
 * the same action with a different guard.
 */
export function isArmed(arm: ArmRecord, identity: string): boolean {
  return arm.for === identity;
}

/**
 * Does this record hold no arm at all? The complement of `isArmed` for the
 * unarmed case — false only for `IDLE_ARM` (or a record reset to it), and true
 * for any identity, whether or not it is the one now rendering.
 *
 * It lives here for the same reason the rest of the rule does: `ArmRecord`'s
 * shape has one home. A consumer that reaches past this module for `arm.for`
 * has to be found and updated in lockstep whenever the record grows a field
 * (`armedAt`, for a sliding window), and a missed one silently schedules the
 * auto-disarm timer for a button nobody clicked. Anything asking "is there an
 * arm?" asks this instead (#197 sweep).
 */
export function isIdle(arm: ArmRecord): boolean {
  return arm.for === null;
}

/**
 * The identity string for one cell action's `ConfirmButton` — `identity=`, and
 * the value the arm is labelled with. Namespaced by the action.
 *
 * It exists so the arm dies when the thing it was armed for changes: an arm
 * made before the row guard landed must not survive it (disabled clears the
 * button, not the arm). Being unique is only half the job — the identities must
 * also be disjoint **between actions in one cell**. Revoke and Delete share one
 * cell and exactly one of them renders, so a live→revoked transition hands
 * React `[Revoke, -, -]` and asks for `[-, Delete, -]`: if the two collide, or
 * if a cell writes the pair as one slot, React reuses the old fiber instead of
 * mounting a new one, and the reused fiber keeps its armed state. Prefixing
 * with the action makes the two sets disjoint. Disjointness only has to hold
 * among the buttons of one cell, so the same action name may legitimately
 * appear in another table too.
 *
 * The servers cell has that same shape with a different pair (#180): Rotate
 * token became a ConfirmButton, so 'rotate' joins the union — one cell, both
 * buttons armable, and a Rotate arm must not survive onto Delete any more than
 * a Revoke arm survives onto Delete above.
 *
 * The admin Federation page's servers row is the same cell again (#181 sweep)
 * and calls this helper with its own guard vocabulary: its row guard is one
 * boolean over three pending tags rather than a per-action map, so it passes
 * 'busy' where Keys.tsx passes the in-flight action's name. Only the guard's
 * spelling differs — the rule is the same, and it is the half of the pattern an
 * earlier pass of #181 left behind when it copied the Keys page: the guard was
 * wired to `disabled` but not into the identity, so the arm outlived it.
 *
 * The second slot is anything that must invalidate an arm made for this action:
 * the in-flight guard tag, or the id of the entity the button acts on when the
 * same button can be re-pointed at another row without remounting — a drawer
 * that swaps its subject while open is the same hazard wearing a different hat.
 */
export function confirmKey(
  action: string,
  guard: string | number | undefined,
): string {
  return `${action}-${guard ?? 'idle'}`;
}
