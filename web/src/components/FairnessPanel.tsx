import type { FedCounts, FedLocalOnlyEntry, FedLocalUsageEntry, FedUserTotals } from '../api';
import { fmtInt, fmtMoney, inNewTokens } from '../format';
import { totalTokens } from '../metrics';
import { fedLedgerState, localOnlyLabel, localSummaryRows } from '../pages/fedLedger';
import { Empty } from './ui';

/** Sign class for a served−consumed delta: green when the row gave more than
 *  it took (net provider), red when it took more (net consumer), plain at 0. */
function netClass(n: number): string {
  return n > 0 ? 'net-pos' : n < 0 ? 'net-neg' : '';
}

/** The served−consumed delta across the same four columns as the Served and
 *  Consumed groups, so the fairness balance reads at a glance instead of
 *  being subtracted by hand. Positive = this account's hardware served more
 *  than it consumed (a net contributor to the federation). */
function NetCells({
  served,
  consumed,
  currency,
}: {
  served: FedCounts;
  consumed: FedCounts;
  currency: string;
}) {
  const req = served.requests - consumed.requests;
  const inNew = inNewTokens(served) - inNewTokens(consumed);
  const out = served.completion_tokens - consumed.completion_tokens;
  const cost = served.cost_micro - consumed.cost_micro;
  return (
    <>
      <td className={`num ${netClass(req)}`}>{fmtInt(req)}</td>
      <td className={`num ${netClass(inNew)}`}>{fmtInt(inNew)}</td>
      <td className={`num ${netClass(out)}`}>{fmtInt(out)}</td>
      <td className={`num money ${netClass(cost)}`}>{fmtMoney(cost, currency)}</td>
    </>
  );
}

/**
 * Local figures for the accounts the fairness table does not show (the
 * local-only accounts): a minimal summary so the Local column's promise
 * holds in every panel state — below the ledger when it has rows, in place
 * of it in the no-fed-activity state (ticket #29 review). Same units as the
 * table's Local group: total tokens (cache buckets included, hence the
 * explicit label) and cost.
 */
function LocalSummary({ rows, currency }: { rows: FedLocalUsageEntry[]; currency: string }) {
  if (rows.length === 0) return null;
  return (
    <div className="table-scroll">
      <table>
        <thead>
          <tr>
            <th>User</th>
            <th className="num">Local tokens (incl. cache)</th>
            <th className="num">Local cost</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((l) => (
            <tr key={l.user_id}>
              <td>{l.user}</td>
              <td className="num">{fmtInt(totalTokens(l.counts))}</td>
              <td className="num money">{fmtMoney(l.counts.cost_micro, currency)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/**
 * The fairness table shared by the hub admin view, the spoke admin view and
 * the personal view every user sees (plans 2026-11-25-fairness-ledger and
 * 2026-11-25-spoke-fairness): served/consumed/Net per account with the
 * three honest empty states (ticket #13): ledger rows → the table; no rows
 * but unattributable accounts → "nothing to attribute" plus the Local
 * summary; neither → no data. The spoke copy explains the Federation
 * virtual account — the remote side as seen from this box, mirroring the
 * box's owner account on the hub. The personal variant renders the caller's
 * own single row from the scoped endpoint; `role` tells it which side's
 * Local definition applies (a personal view exists on both roles).
 * The Local column (ticket #29) shows what each account consumed on
 * locally-owned hardware — display-only context beside the ledger that never
 * changes Net. On a hub it is fully disjoint from served/consumed (self-use
 * only); on a spoke it deliberately overlaps the cross-user local traffic
 * already inside served/consumed, and the footnote says so honestly.
 */
export function FairnessPanel({
  users,
  localOnly,
  local,
  winLabel,
  currency,
  variant,
  role,
}: {
  users: FedUserTotals[];
  localOnly: FedLocalOnlyEntry[];
  local: FedLocalUsageEntry[];
  winLabel: string;
  currency: string;
  variant: 'hub' | 'spoke' | 'personal';
  role: 'hub' | 'spoke';
}) {
  const state = fedLedgerState(users.length, localOnly.length);
  // Local is keyed by user_id; the Federation virtual account (-1) is not an
  // account and has no Local — its cells stay em-dashes.
  const localBy = new Map(local.map((l) => [l.user_id, l.counts]));
  // Local entries whose account has no ledger row — they get the summary
  // table so own-hardware usage is visible in EVERY state (review #29).
  const summary = localSummaryRows(local, users.map((u) => u.user_id));
  return (
    <section className="panel">
      <h3>
        {variant === 'personal'
          ? `Your fairness — served vs consumed (${winLabel})`
          : `Fairness — served vs consumed per user (${winLabel})`}
      </h3>
      <p className="dim">
        {variant === 'spoke' ? (
          <>
            Every request on capacity owned by someone else is double-entered: your users on
            hub-hosted models are <b>consumed</b> (the <b>Federation</b> account carries the
            remote serving side), and incoming hub traffic on backends you own is <b>served</b>{' '}
            for you. The Federation row mirrors this box’s account on the hub.
          </>
        ) : variant === 'personal' ? (
          <>
            Your side of the fairness ledger: <b>served</b> is your hosted models and owned
            backends serving other accounts (local and federated traffic alike),{' '}
            <b>consumed</b> is what you spent on hardware owned by others.{' '}
            {role === 'spoke' ? (
              <>Your own usage on this box’s own engines shows under <b>Local</b>.</>
            ) : (
              <>Your own usage on hardware you own shows under <b>Local</b>; usage on backends
                with no fairness owner is on the Usage page.</>
            )}
          </>
        ) : (
          <>
            Every request on a model hosted by another account counts as served for its host and
            consumed for the spender — local traffic and connected-server traffic alike. Using
            your own models is not part of that balance — it shows under <b>Local</b>; backends
            with no fairness owner are not listed.
          </>
        )}
      </p>
      {state === 'no-usage' ? (
        <Empty label="No usage at all in this window — neither local traffic nor federation traffic." />
      ) : state === 'no-fed-activity' ? (
        <>
          <Empty label="Nothing to attribute between accounts in this window." />
          <p className="dim">
            {variant === 'personal' ? (
              <>You only used models on backends you own or without a fairness owner —{' '}
                {summary.length > 0
                  ? 'what you ran on local hardware is shown below.'
                  : 'that usage is on the Usage page.'}</>
            ) : (
              <>{localOnly.map(localOnlyLabel).join(', ')} only used models on backends
                they own or without a fairness owner —{' '}
                {summary.length > 0
                  ? 'what they ran on local hardware is shown below.'
                  : 'that usage is on the Usage page.'}</>
            )}
          </p>
          <LocalSummary rows={summary} currency={currency} />
        </>
      ) : (
        <>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th rowSpan={2}>User</th>
                  <th colSpan={4} className="num">Served</th>
                  <th colSpan={4} className="num">Consumed</th>
                  <th colSpan={4} className="num">Net (served − consumed)</th>
                  <th colSpan={2} className="num">Local</th>
                </tr>
                <tr>
                  <th className="num">Req</th>
                  <th className="num">In new</th>
                  <th className="num">Out</th>
                  <th className="num">Cost</th>
                  <th className="num">Req</th>
                  <th className="num">In new</th>
                  <th className="num">Out</th>
                  <th className="num">Cost</th>
                  <th className="num">Req</th>
                  <th className="num">In new</th>
                  <th className="num">Out</th>
                  <th className="num">Cost</th>
                  <th className="num">Tokens (incl. cache)</th>
                  <th className="num">Cost</th>
                </tr>
              </thead>
              <tbody>
                {users.map((u) => {
                  const l = localBy.get(u.user_id);
                  return (
                    <tr key={u.user_id}>
                      <td>{u.user}</td>
                      <td className="num">{fmtInt(u.served.requests)}</td>
                      <td className="num">{fmtInt(inNewTokens(u.served))}</td>
                      <td className="num">{fmtInt(u.served.completion_tokens)}</td>
                      <td className="num money">{fmtMoney(u.served.cost_micro, currency)}</td>
                      <td className="num">{fmtInt(u.consumed.requests)}</td>
                      <td className="num">{fmtInt(inNewTokens(u.consumed))}</td>
                      <td className="num">{fmtInt(u.consumed.completion_tokens)}</td>
                      <td className="num money">{fmtMoney(u.consumed.cost_micro, currency)}</td>
                      <NetCells served={u.served} consumed={u.consumed} currency={currency} />
                      <td className="num">{l ? fmtInt(totalTokens(l)) : '—'}</td>
                      <td className="num money">{l ? fmtMoney(l.cost_micro, currency) : '—'}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          <p className="dim footnote">
            {role === 'spoke' ? (
              <>The <b>Local</b> column is what the account consumed on this box’s own engines —
                shown for context. Cross-user local traffic is also part of served/consumed;
                <b>Local</b> itself never changes Net.</>
            ) : (
              <>The <b>Local</b> column is what the account consumed on locally-owned hardware —
                shown for context, not part of fairness: it never enters served, consumed or
                Net.</>
            )}
          </p>
          {variant === 'spoke' && (
            <p className="dim footnote">
              <b>Federation</b> is a virtual account — the remote side as seen from this box;
              once the hub reports its federation name the row is labelled with it. Its figures
              equal this box’s owner account on the hub, seen from the other side.
            </p>
          )}
          {localOnly.length > 0 && (
            <p className="dim footnote">
              {variant === 'personal' ? (
                <>Not in this table — nothing attributable to you this window (own or
                  unowned-backend usage only).{' '}
                  {summary.length > 0
                    ? 'What you ran on local hardware is in the Local summary below; the rest is on the Usage page.'
                    : 'Your usage is on the Usage page.'}</>
              ) : (
                <>Not in this table — nothing attributable to them this window (own or
                  unowned-backend usage only): {localOnly.map(localOnlyLabel).join(', ')}.{' '}
                  {summary.length > 0
                    ? 'What they ran on local hardware is in the Local summary below; the rest is on the Usage page.'
                    : 'Their usage is on the Usage page.'}</>
              )}
            </p>
          )}
          <LocalSummary rows={summary} currency={currency} />
        </>
      )}
    </section>
  );
}
