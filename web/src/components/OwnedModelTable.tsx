// Per-backend model table for My backends (ticket #36): the owner's own models
// with inline editing mirroring the Admin Models cells. The shared cells
// (prices + context, fast-pass block, share select) live in components/
// ModelCells so admin and user pages render one implementation — this file
// keeps only what genuinely differs: no name editing, no bench speeds, no
// price calculator, no group section (renames, grouping, benchmarks and
// removal stay admin-only) — but the alias (#52) is the owner's to set on
// their own rows, so it gets an inline editor here. The PATCH goes through
// the caller's patch fn so the parent owns the merge + toasts, typed
// UserModelPatch so an admin-only field cannot be passed even at compile time.
import { Fragment, useEffect, useState } from 'react';
import { VISIBILITIES } from '../api';
import type { CatalogModel, PublicUser, UserModelPatch, Visibility } from '../api';
import { microToPerM } from '../format';
import { EditableNumber, EditableText, Toggle } from './ui';
import { UserAllowlistPicker } from './UserAllowlistPicker';
import { FastpassCells, PriceContextCells, safePatch, ShareCell } from './ModelCells';
import { useToast } from './Toast';

export function OwnedModelTable({
  models,
  users,
  usersLoading,
  usersError,
  currency,
  shareTitle,
  patch,
}: {
  models: CatalogModel[];
  users: PublicUser[] | null;
  usersLoading: boolean;
  usersError: string | null;
  currency: string;
  /** Tooltip for the Share cell (fedShareTitle(role)); null while the role is
   *  unknown — the cell hides until it is known, exactly like the admin page
   *  (a spoke must not be promised allowlist behavior that never publishes). */
  shareTitle: string | null;
  /** PATCHes one row; resolves true on success (the Editable* revert-on-
   *  rejection contract), false/reject after surfacing the error itself. */
  patch: (id: number, p: UserModelPatch) => Promise<boolean>;
}) {
  const toast = useToast();
  // Details expander per row (same shape as the admin table): collapsed rows
  // show a compact read-only summary, expanded rows get the editable inputs.
  const [openRows, setOpenRows] = useState<Set<number>>(new Set());
  const toggleRow = (id: number) =>
    setOpenRows((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });

  // Prune ids whose row is gone: a model removed by a re-sync would otherwise
  // stay "open" for the page's lifetime, and a later row reusing the id would
  // silently render expanded (#141).
  useEffect(() => {
    setOpenRows((prev) => {
      if (prev.size === 0) return prev;
      const live = new Set(models.map((m) => m.id));
      const next = new Set([...prev].filter((id) => live.has(id)));
      return next.size === prev.size ? prev : next;
    });
  }, [models]);

  // Fire-and-forget PATCH for the controls with no commit contract (toggles,
  // selects). The contract says `patch` surfaces its own failures and
  // resolves false — but it may also reject, and a fire-and-forget call with
  // no handler would then be an unhandled rejection with nothing on screen
  // (#50).
  const fire = (id: number, p: UserModelPatch) => {
    // Same backstop the shared cells use, and it is not silent: a rejected
    // PATCH leaves the control showing a value the server refused, so the
    // user gets the same toast ConfirmButton gives (#50 ocr).
    safePatch(patch, id, p, () =>
      toast.push('error', 'That change failed — the details are in the browser console.'),
    );
  };

  return (
    <div className="table-scroll">
      <table>
        <caption className="visually-hidden">Models you own</caption>
        <thead>
          <tr>
            <th scope="col">Model</th>
            <th scope="col">Enabled</th>
            <th scope="col" title="Who can see it on this relay — public: listed on /v1/models and the dashboard; internal: hidden from the catalog but still directly requestable">
              Visibility
            </th>
            <th scope="col" className="num" title="Parallel streams the engine serves at once; the N+1th request queues (0 = unlimited)">
              Parallel
            </th>
            <th scope="col" className="num" title="Mean busy % at which agents see “busy” (0 = default 80; over 100 = several parallel streams)">
              Busy ≥ %
            </th>
            <th scope="col" className="actions">Details</th>
          </tr>
        </thead>
        <tbody>
          {models.map((m) => (
            <Fragment key={m.id}>
              <tr className="model-main">
                <td>
                  <span className="mono">{m.name}</span>{' '}
                  <span className="dim mono">{m.upstream_model}</span>
                </td>
                <td>
                  <Toggle checked={m.enabled} ariaLabel={`Enable ${m.name}`} onChange={(v) => fire(m.id, { enabled: v })} />
                </td>
                <td>
                  <select
                    className="input input-inline"
                    value={m.visibility}
                    aria-label={`Visibility of ${m.name}`}
                    onChange={(e) => fire(m.id, { visibility: e.target.value as Visibility })}
                  >
                    {VISIBILITIES.map((v) => (
                      <option key={v} value={v}>
                        {v}
                      </option>
                    ))}
                  </select>
                </td>
                <td className="num">
                  <EditableNumber
                    display={String(m.concurrency_limit)}
                    ariaLabel={`Concurrency limit of ${m.name}`}
                    onCommit={(n) => patch(m.id, { concurrency_limit: Math.round(n) })}
                  />
                </td>
                <td className="num">
                  <EditableNumber
                    display={String(m.busy_threshold_pct)}
                    ariaLabel={`Busy threshold (percent) of ${m.name}`}
                    max={10000}
                    onCommit={(n) => patch(m.id, { busy_threshold_pct: Math.round(n) })}
                  />
                </td>
                <td className="actions">
                  <button
                    className="btn small metrics-toggle"
                    aria-expanded={openRows.has(m.id)}
                    title={openRows.has(m.id) ? 'Hide the editable values' : 'Edit prices, context, alias and sharing'}
                    onClick={() => toggleRow(m.id)}
                  >
                    {openRows.has(m.id) ? '▾' : '▸'} details
                  </button>
                </td>
              </tr>
              <tr className="sub-row">
                <td colSpan={6}>
                  <div className="model-metrics">
                    {!openRows.has(m.id) ? (
                      <span
                        className="model-summary"
                        title={`${currency ? `${currency}/1M` : 'Prices per 1M'} · context in tokens`}
                      >
                        in {microToPerM(m.price_in)} · out {microToPerM(m.price_out)} · cache{' '}
                        {microToPerM(m.price_cache_read)}/{microToPerM(m.price_cache_write)} · ctx {m.context_length}
                      </span>
                    ) : (
                      <>
                        <PriceContextCells m={m} currency={currency} patch={patch} />
                        <FastpassCells m={m} patch={patch} />
                        {/* Alias (#52): the owner's local second name for a
                            model on their own backend — same inline-commit
                            pattern as the price cells; the server refuses a
                            collision with 409 and the control reverts. */}
                        <span className="metric">
                          <span className="metric-label" title="A second, globally unique name clients can request this model by — routes and meters to this row, never listed on /v1/models">
                            Alias
                          </span>
                          <EditableText
                            value={m.alias}
                            allowEmpty
                            placeholder="none"
                            ariaLabel={`Alias of ${m.name}`}
                            onCommit={(v) => patch(m.id, { alias: v })}
                          />
                        </span>
                      </>
                    )}
                    {/* The Share select is an editable input, so it belongs
                        to the expanded branch like the pickers below it
                        (#140): editable-while-collapsed contradicted the
                        openRows contract above, and picking `allowlist` from
                        a collapsed row landed a share with an empty allowlist
                        and no picker in sight to fix it. */}
                    {openRows.has(m.id) && shareTitle && (
                      <ShareCell m={m} patch={patch} shareTitle={shareTitle} />
                    )}
                    {openRows.has(m.id) && m.fed_visibility === 'allowlist' && (
                      <UserAllowlistPicker
                        label="Users"
                        title="Check the users whose relays may use this model"
                        ariaLabel={`User allowlist of ${m.name}`}
                        ids={m.fed_user_ids}
                        users={users}
                        loading={usersLoading}
                        error={usersError}
                        onCommit={(ids) => fire(m.id, { fed_visibility: 'allowlist', fed_user_ids: ids })}
                      />
                    )}
                    {openRows.has(m.id) && m.fastpass_mode === 'allowlist' && (
                      <UserAllowlistPicker
                        label="FP users"
                        title="Check the users whose requests jump this model's queue (you, the backend owner, are always first)"
                        ariaLabel={`Fast-pass user allowlist of ${m.name}`}
                        ids={m.fastpass_user_ids}
                        users={users}
                        loading={usersLoading}
                        error={usersError}
                        onCommit={(ids) => fire(m.id, { fastpass_mode: 'allowlist', fastpass_user_ids: ids })}
                      />
                    )}
                  </div>
                </td>
              </tr>
            </Fragment>
          ))}
        </tbody>
      </table>
    </div>
  );
}
