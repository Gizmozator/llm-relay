import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import type { FedCounts, FedLocalOnlyEntry, FedLocalUsageEntry, FedOwnUsageEntry, FedSpendEntry, FedUserTotals } from '../api';
import { fmtInt, fmtMoney, inNewTokens } from '../format';
import { totalTokens } from '../metrics';
import { contextSummaryRows, fedLedgerState, localOnlyLabel } from '../pages/fedLedger';
import { Drawer } from './Drawer';
import { Empty } from './ui';

/** Sign class for a served−consumed delta: green when the row gave more than
 *  it took (net provider), red when it took more (net consumer), plain at 0. */
function netClass(n: number): string {
  if (n > 0) return 'net-pos';
  if (n < 0) return 'net-neg';
  return '';
}

/** The role-dependent name of the server-owned capacity (#141): on a spoke it
 *  is the HUB's, on a hub it is the relay's own engines. One helper for the
 *  three sites that quote it — the header tooltip, the drawer's Local section
 *  and the personal note — so they cannot drift. */
function serverOwnedPhrase(side: FairnessRole): string {
  return side === 'spoke' ? 'the hub’s server-owned capacity' : 'the relay’s own server-owned backends';
}

/** The four figures one side of the ledger is made of (REQ / IN NEW / OUT /
 *  COST). The drawer sections take these pre-computed numbers rather than a
 *  FedCounts so the Net section can carry the served−consumed delta — whose
 *  "in new" is the difference of the two clamped in-new values, not the
 *  clamped difference (inNewTokens floors at 0). */
type LedgerValues = { req: number; inNew: number; out: number; cost: number };

function valuesOf(c: FedCounts): LedgerValues {
  return { req: c.requests, inNew: inNewTokens(c), out: c.completion_tokens, cost: c.cost_micro };
}

function diffValues(a: LedgerValues, b: LedgerValues): LedgerValues {
  return { req: a.req - b.req, inNew: a.inNew - b.inNew, out: a.out - b.out, cost: a.cost - b.cost };
}

/**
 * One drawer section: a labeled REQ / IN NEW / OUT / COST breakdown of one
 * side of the ledger (#60). Every value sits under ITS OWN label — the whole
 * point of the drawer is that nothing rides a column header that belongs to
 * another figure. `signed` colors each value by sign (the Net section);
 * `values: null` (an unattributable Own/Local) keeps honest em-dashes.
 */
function BreakdownSection({
  title,
  values,
  currency,
  signed = false,
  help,
}: {
  title: string;
  values: LedgerValues | null;
  currency: string;
  signed?: boolean;
  help?: ReactNode;
}) {
  // No num/money classes here: those rules are td/th-scoped and would be dead
  // on a <dd> — the drawer's own .fairness-breakdown rules align and tabulate
  // the values (and color the signed ones), so only the sign class rides.
  const cell = (n: number | null, money = false) => {
    const cls = signed && n !== null ? netClass(n) : undefined;
    // Flattened from the old nested ternary (#141).
    let text = '—';
    if (n !== null) text = money ? fmtMoney(n, currency) : fmtInt(n);
    return <dd className={cls}>{text}</dd>;
  };
  return (
    <section className="fairness-breakdown">
      <h4>{title}</h4>
      <dl>
        <dt>Req</dt>
        {cell(values?.req ?? null)}
        <dt>In new</dt>
        {cell(values?.inNew ?? null)}
        <dt>Out</dt>
        {cell(values?.out ?? null)}
        <dt>Cost</dt>
        {cell(values?.cost ?? null, true)}
      </dl>
      {help && <p className="drawer-help">{help}</p>}
    </section>
  );
}

/**
 * The explained side drawer for one ledger row (#60): the full labeled
 * breakdown the compact table only summarizes — Served / Consumed / Own /
 * Local / Net, each with its own REQ / IN NEW / OUT / COST labels, plus the
 * honest Own/Local explanations that used to sit as footnotes under the
 * table. Same Drawer contract as the Models (#53) / Backends (#55) pages:
 * `target` follows row switches so close returns focus to the last row
 * clicked; Escape and the stacked-modal yield live inside Drawer itself.
 */
function UserBreakdownDrawer({
  user,
  own,
  local,
  spend,
  currency,
  side,
  winLabel,
  onClose,
}: {
  user: FedUserTotals;
  own: FedCounts | null;
  local: FedCounts | null;
  spend: FedCounts | null;
  currency: string;
  side: FairnessRole;
  winLabel: string;
  onClose: () => void;
}) {
  const served = valuesOf(user.served);
  const consumed = valuesOf(user.consumed);
  return (
    <Drawer title={user.user} target={user.user_id} onClose={onClose}>
      <p className="dim drawer-meta">Fairness ledger · {winLabel}</p>
      <BreakdownSection
        title="Total spent"
        values={spend ? valuesOf(spend) : null}
        currency={currency}
        help={<TotalColumnFootnote />}
      />
      <BreakdownSection title="Served" values={served} currency={currency} />
      <BreakdownSection title="Consumed" values={consumed} currency={currency} />
      <BreakdownSection
        title="Own"
        values={own ? valuesOf(own) : null}
        currency={currency}
        help={<OwnColumnFootnote role={side} />}
      />
      <BreakdownSection
        title="Local"
        values={local ? valuesOf(local) : null}
        currency={currency}
        help={<LocalColumnFootnote role={side} />}
      />
      <BreakdownSection
        title="Net (served − consumed)"
        values={diffValues(served, consumed)}
        currency={currency}
        signed
      />
    </Drawer>
  );
}

/**
 * Own/Local figures for the accounts the fairness table does not show (the
 * local-only accounts): a minimal summary so the Own and Local columns'
 * promise holds in every panel state — below the ledger when it has rows,
 * in place of it in the no-fed-activity state (ticket #29 review). Same
 * units as the table's Own/Local columns: total tokens (cache buckets
 * included, hence the explicit label) and cost. (#56: this replaced
 * LocalSummary, which summarized only the old single "Local" list.)
 */
function OwnLocalSummary({
  rows,
  currency,
}: {
  rows: { user_id: number; user: string; own: FedCounts | null; local: FedCounts | null; spend: FedCounts | null }[];
  currency: string;
}) {
  if (rows.length === 0) return null;
  return (
    <div className="table-scroll">
      <table>
        <thead>
          <tr>
            <th>User</th>
            <th className="num" title="Everything this account spent in the window — the Usage page's figure (#146)">
              Total
            </th>
            <th className="num">Own tokens (incl. cache)</th>
            <th className="num">Own cost</th>
            <th className="num">Local tokens (incl. cache)</th>
            <th className="num">Local cost</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.user_id}>
              <td>{r.user}</td>
              <td className="num money">{r.spend ? fmtMoney(r.spend.cost_micro, currency) : '—'}</td>
              <td className="num">{r.own ? fmtInt(totalTokens(r.own)) : '—'}</td>
              <td className="num money">{r.own ? fmtMoney(r.own.cost_micro, currency) : '—'}</td>
              <td className="num">{r.local ? fmtInt(totalTokens(r.local)) : '—'}</td>
              <td className="num money">{r.local ? fmtMoney(r.local.cost_micro, currency) : '—'}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/** The three shapes the panel renders, and the two sides of a federation.
 *  Named once (#50 ocr): the whole point of the #50 refactor is that the two
 *  unions never drift, so adding a fourth variant must be a one-line edit. */
export type FairnessVariant = 'hub' | 'spoke' | 'personal';
export type FairnessRole = 'hub' | 'spoke';

/** What the Own and Local columns mean for the personal view, honest per role. */
function PersonalLocalNote({ role }: { role: FairnessRole }) {
  if (role === 'spoke') {
    return (
      <>
        Your own usage on this box’s own engines shows under <b>Own</b>; what you
        spent on {serverOwnedPhrase(role)} shows under <b>Local</b>.
      </>
    );
  }
  return (
    <>
      Your own usage on hardware you own shows under <b>Own</b>; what you spent on
      {serverOwnedPhrase(role)} shows under <b>Local</b>.
    </>
  );
}

/** The panel's intro paragraph. One early-return component per variant
 *  (#50): the three copies used to be a nested ternary chain inside one
 *  <p>, which no reader could follow. */
function VariantIntro({ variant, role }: { variant: FairnessVariant; role: FairnessRole }) {
  if (variant === 'spoke') {
    return (
      <>
        Every request on capacity owned by someone else is double-entered: your users on
        hub-hosted models are <b>consumed</b> (the <b>Federation</b> account carries the
        remote serving side), and incoming hub traffic on backends you own is <b>served</b> for
        you. The hub’s server-owned models are free inside the family — they move neither
        side and show under <b>Local</b>. The Federation row mirrors this box’s account
        on the hub.
      </>
    );
  }
  if (variant === 'personal') {
    return (
      <>
        Your side of the fairness ledger: <b>served</b> is your hosted models and owned backends
        serving other accounts (local and federated traffic alike), <b>consumed</b> is what you
        spent on hardware owned by others. <PersonalLocalNote role={role} />
      </>
    );
  }
  return (
    <>
      Every request on a model hosted by another account counts as served for its host and
      consumed for the spender — local traffic and connected-server traffic alike. Using your own
      models is not part of that balance — it shows under <b>Own</b>; the relay’s own
      server-owned backends (its own capacity, free inside the family) show under <b>Local</b>.
    </>
  );
}

/** The note under the "nothing to attribute" empty state. */
function NoFedActivityNote({
  variant,
  localOnly,
  hasSummary,
}: {
  variant: FairnessVariant;
  localOnly: FedLocalOnlyEntry[];
  hasSummary: boolean;
}) {
  if (variant === 'personal') {
    return (
      <p className="dim">
        You only used models on backends you own or the server itself owns —{' '}
        {hasSummary
          ? 'what you ran on your own and the relay’s own hardware is shown below.'
          : 'that usage is on the Usage page.'}
      </p>
    );
  }
  return (
    <p className="dim">
      {localOnly.map(localOnlyLabel).join(', ')} only used models on backends they own or the
      server itself owns —{' '}
      {hasSummary
        ? 'what they ran on their own and the relay’s own hardware is shown below.'
        : 'that usage is on the Usage page.'}
    </p>
  );
}

/**
 * The footnote listing the accounts the ledger has no row for, shown under
 * the table. Only the multi-account copy exists (#50): a personal view never
 * gets here — the scoped endpoint filters the ledger to the caller, and the
 * server drops any account that HAS a ledger row from local_only, so
 * "ledger rows present" and "localOnly non-empty" cannot both hold for the
 * caller's own row. The personal wording this replaces was unreachable copy.
 */
function LocalOnlyFootnote({
  localOnly,
  hasSummary,
}: {
  localOnly: FedLocalOnlyEntry[];
  hasSummary: boolean;
}) {
  return (
    <p className="dim footnote">
      Not in this table — nothing attributable to them this window (own or server-owned usage
      only): {localOnly.map(localOnlyLabel).join(', ')}.{' '}
      {hasSummary
        ? 'What they ran on their own and the relay’s own hardware is in the Own/Local summary below; the rest is on the Usage page.'
        : 'Their usage is on the Usage page.'}
    </p>
  );
}

/** What the Own column means, honest per role. Lives in the drawer's Own
 *  section (#60) — the explanation belongs beside the figures it explains,
 *  and speaks as the section itself now (#60 review: "The Own column is…" was
 *  table-era copy inside a drawer that has no columns). */
function OwnColumnFootnote({ role }: { role: FairnessRole }) {
  if (role === 'spoke') {
    return (
      <>
        <b>Own</b> shows what the account consumed on this box’s own engines —
        shown for context. Cross-user local traffic is also part of served/consumed;{' '}
        <b>Own</b> itself never changes Net.
      </>
    );
  }
  return (
    <>
      <b>Own</b> shows what the account consumed on hardware it owns itself —
      shown for context, not part of fairness: it never enters served, consumed or Net.
    </>
  );
}

/** What the Total column means (#146). Deliberately blunt: the panel's other
 *  numbers are a fairness double-entry, this one is the money, and the two
 *  were being read as each other. It is the Usage page's own figure for this
 *  account (store.FedUserSpend → SummarizeUsage), so the two pages cannot
 *  disagree — and it is NOT Consumed + Own + Local: served-side rows ride in
 *  here and in no fairness column. */
function TotalColumnFootnote() {
  return (
    <>
      <b>Total</b> is everything this account spent in the window — the same
      figure the Usage page reports. <b>Net</b> beside it is a fairness score
      (served − consumed over cross-account traffic), not a balance: your own
      usage, server-owned capacity and what your hardware served to others all
      move Total and not Net.
    </>
  );
}

/** The honest note when Total could not be computed (#146): more accounts spent
 *  in the window than the store lists in one pass. The column is display-only,
 *  so the ledger stays and only Total goes quiet — and it says so out loud
 *  rather than letting an em-dash read as "spent nothing". */
function TotalUnavailableNote() {
  return (
    <p className="dim footnote">
      <b>Total</b> is unavailable for this window: more accounts spent here than the panel lists in one
      pass, so every figure in that column would be a guess. The fairness columns are unaffected, and
      the exact amounts are on the <b>Usage</b> page.
    </p>
  );
}

/** What the Local column means, honest per role (#56). Lives in the drawer's
 *  Local section (#60), beside the figures it explains. The role-dependent
 *  phrase comes from the shared serverOwnedPhrase (#141) — the header tooltip
 *  and the personal note quote the same words. */
function LocalColumnFootnote({ role }: { role: FairnessRole }) {
  return (
    <>
      <b>Local</b> shows what the account consumed on {serverOwnedPhrase(role)} —
      free inside the family, so the ledger never books it; shown for context, it
      never enters served, consumed or Net.
    </>
  );
}

/**
 * The fairness table shared by the hub admin view, the spoke admin view and
 * the personal view every user sees (plans 2026-11-25-fairness-ledger and
 * 2026-11-25-spoke-fairness): served/consumed/Net per account with the
 * three honest empty states (ticket #13): ledger rows → the table; no rows
 * but unattributable accounts → "nothing to attribute" plus the Own/Local
 * summary; neither → no data. The spoke copy explains the Federation
 * virtual account — the remote side as seen from this box, mirroring the
 * box's owner account on the hub. The personal variant renders the caller's
 * own single row from the scoped endpoint; it is the only variant that needs
 * a `role` of its own, so the type demands it there and forbids it elsewhere
 * (#50: the box views always know their own role, and a call site that
 * passed a variant and a contradicting role used to render mixed copy).
 * The Own column (ticket #29 as "Local", renamed #56) shows what each
 * account consumed on hardware it owns; the Local column (#56) shows what
 * it consumed on server-owned capacity — the relay's own engines, free
 * inside the family, which the ledger never books. Both are display-only
 * context beside the ledger that never changes Net. On a hub Own is fully
 * disjoint from served/consumed (self-use only); on a spoke it deliberately
 * overlaps the cross-user local traffic already inside served/consumed, and
 * the drawer says so honestly. Each entry is ONE compact row (#60 — the #56
 * two-row pair put row 2's numbers under row 1's headers): USER | TOTAL (cost
 * · req — the account's actual spend, added by #146 so the panel is
 * self-sufficient: this is the Usage page's own figure, while Net is only a
 * fairness score) | NET (cost, colored) | SERVED | CONSUMED (cost · req each)
 * | OWN | LOCAL (tokens · cost each, em-dashes when not attributable — owner
 * decision: always shown). Clicking the row — or the name link, the
 * keyboard/AT trigger like
 * the Models/Backends pages — opens the explained breakdown drawer where
 * every figure sits under its own label.
 */
export type FairnessPanelProps = {
  users: FedUserTotals[];
  localOnly: FedLocalOnlyEntry[];
  own: FedOwnUsageEntry[];
  local: FedLocalUsageEntry[];
  spend: FedSpendEntry[];
  /** The store could not list every spending account (its bucket cap bit), so
   *  `spend` is empty by design and Total says so instead of reading "spent
   *  nothing" (#146). The ledger itself is unaffected: the column is
   *  display-only and never fails the payload. */
  spendTruncated: boolean;
  winLabel: string;
  currency: string;
} & (
  | /** the box's own view: the variant IS the role, nothing to lie about */
    { variant: FairnessRole; role?: never }
  | /** the caller's own row, which exists on either role */
    { variant: 'personal'; role: FairnessRole }
);

export function FairnessPanel({ users, localOnly, own, local, spend, spendTruncated, winLabel, currency, variant, role }: FairnessPanelProps) {
  // For the box views the variant already is the role; only the personal view
  // carries one of its own (see the prop type).
  const side = variant === 'personal' ? role : variant;
  // The Local header tooltip is honest per role (#60 review), mirroring the
  // drawer's LocalColumnFootnote — both quote serverOwnedPhrase (#141).
  const localTitle = `Tokens (cache included) and cost on ${serverOwnedPhrase(side)} — free inside the family, never in Net`;
  // The Total header names the difference the reader used to have to guess at
  // (#146): this is the money, Net beside it is a fairness score.
  const totalTitle = 'Everything this account spent in the window — the Usage page’s own figure. Net is a fairness score (served − consumed), not a balance';
  const state = fedLedgerState(users.length, localOnly.length);
  // Own/Local are keyed by user_id; the Federation virtual account (-1) is
  // not an account and has neither — its cells stay em-dashes.
  const ownBy = new Map(own.map((o) => [o.user_id, o.counts]));
  const localBy = new Map(local.map((l) => [l.user_id, l.counts]));
  const spendBy = new Map(spend.map((s) => [s.user_id, s.counts]));
  // Own/Local entries whose account has no ledger row — they get the summary
  // table so own-hardware and server-owned usage is visible in EVERY state
  // (review #29). Their Total rides along (#146): an account the ledger
  // cannot place is exactly the account whose money needs stating.
  const summary = contextSummaryRows(own, local, users.map((u) => u.user_id), spend);
  // The drawer is keyed by user_id (the Backends #55 rule): it always renders
  // the LIVE row from the latest props, a row switch re-points the opener
  // ref, and a row that vanishes on refresh closes the drawer instead of
  // pinning a stale copy on screen.
  const [openId, setOpenId] = useState<number | null>(null);
  const openUser = openId === null ? null : (users.find((u) => u.user_id === openId) ?? null);
  // Hygiene (#60 review round): an explicit close clears openId (openUser is
  // derived from it, so both go), but an IMPLICIT close — the row vanishing
  // from a refresh while the drawer is open — left the id behind, and a later
  // row carrying the same user_id would silently reopen the drawer. Clear the
  // id whenever its row is gone.
  useEffect(() => {
    if (openId !== null && !users.some((u) => u.user_id === openId)) setOpenId(null);
  }, [openId, users]);
  return (
    <section className="panel">
      <h3>
        {variant === 'personal'
          ? `Your fairness — served vs consumed (${winLabel})`
          : `Fairness — served vs consumed per user (${winLabel})`}
      </h3>
      <p className="dim">
        <VariantIntro variant={variant} role={side} />
      </p>
      {/* The three ledger states as mutually exclusive && branches (#141) —
          fedLedgerState returns exactly one of the three, so no nested
          ternary chain is needed to pick between them. */}
      {state === 'no-usage' && <Empty label="No usage at all in this window." />}
      {state === 'no-fed-activity' && (
        <>
          <Empty label="Nothing to attribute between accounts in this window." />
          <NoFedActivityNote variant={variant} localOnly={localOnly} hasSummary={summary.length > 0} />
          {spendTruncated && <TotalUnavailableNote />}
          <OwnLocalSummary rows={summary} currency={currency} />
        </>
      )}
      {state === 'rows' && (
        <>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>User</th>
                  <th className="num" title={totalTitle}>
                    Total
                  </th>
                  <th
                    className="num"
                    title="Fairness score, not a balance: served − consumed over cross-account traffic. Your own usage, server-owned capacity and served-side rows are in Total, not here"
                  >
                    Net
                  </th>
                  <th className="num" title="Cost and requests this account’s hardware served to others">
                    Served
                  </th>
                  <th className="num" title="Cost and requests this account spent on hardware owned by others">
                    Consumed
                  </th>
                  <th className="num" title="Tokens (cache included) and cost on hardware this account owns — context only, never in Net">
                    Own
                  </th>
                  {/* Honest per role, like the drawer's Local section: on a
                      spoke the server-owned capacity is the HUB's, not this
                      box's. */}
                  <th className="num" title={localTitle}>
                    Local
                  </th>
                </tr>
              </thead>
              <tbody>
                {users.map((u) => {
                  const o = ownBy.get(u.user_id);
                  const l = localBy.get(u.user_id);
                  const s = spendBy.get(u.user_id);
                  const net = u.served.cost_micro - u.consumed.cost_micro;
                  return (
                    // Whole-row click opens the breakdown drawer; the name
                    // link is the keyboard/AT trigger (Enter on it fires a
                    // click that bubbles to this handler too) — the same
                    // affordance the Models (#53) / Backends (#55) tables use.
                    <tr key={u.user_id} className="row-click" onClick={() => setOpenId(u.user_id)}>
                      <td className="model-name">
                        {/* No onClick of its own (#141): the click bubbles to
                            the row handler, and Enter/Space on the button
                            dispatch a bubbling click too — two handlers for
                            one action only invite drift. The button stays as
                            the keyboard/AT trigger. */}
                        <button type="button" className="model-name-link" title="Open the full breakdown">
                          {u.user}
                        </button>
                      </td>
                      <td className="num money">
                        {s ? (
                          <>
                            {fmtMoney(s.cost_micro, currency)}
                            <span className="dim"> · {fmtInt(s.requests)} req</span>
                          </>
                        ) : (
                          '—'
                        )}
                      </td>
                      <td className={`num money ${netClass(net)}`}>{fmtMoney(net, currency)}</td>
                      <td className="num money">
                        {fmtMoney(u.served.cost_micro, currency)}
                        <span className="dim"> · {fmtInt(u.served.requests)} req</span>
                      </td>
                      <td className="num money">
                        {fmtMoney(u.consumed.cost_micro, currency)}
                        <span className="dim"> · {fmtInt(u.consumed.requests)} req</span>
                      </td>
                      <td className="num">
                        {o ? `${fmtInt(totalTokens(o))} tok` : '—'}
                        <span className="dim"> · {o ? fmtMoney(o.cost_micro, currency) : '—'}</span>
                      </td>
                      <td className="num">
                        {l ? `${fmtInt(totalTokens(l))} tok` : '—'}
                        <span className="dim"> · {l ? fmtMoney(l.cost_micro, currency) : '—'}</span>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          <p className="dim footnote">
            Click a row — or a name — for the full labeled breakdown: requests, new-input and
            output tokens, and cost for each of total, served, consumed, own, local and net.
          </p>
          {spendTruncated && <TotalUnavailableNote />}
          {variant === 'spoke' && (
            <p className="dim footnote">
              <b>Federation</b> is a virtual account — the remote side as seen from this box;
              once the hub reports its federation name the row is labelled with it. Its figures
              equal this box’s owner account on the hub, seen from the other side.
            </p>
          )}
          {localOnly.length > 0 && <LocalOnlyFootnote localOnly={localOnly} hasSummary={summary.length > 0} />}
          <OwnLocalSummary rows={summary} currency={currency} />
        </>
      )}
      {openUser && (
        <UserBreakdownDrawer
          user={openUser}
          own={ownBy.get(openUser.user_id) ?? null}
          local={localBy.get(openUser.user_id) ?? null}
          spend={spendBy.get(openUser.user_id) ?? null}
          currency={currency}
          side={side}
          winLabel={winLabel}
          onClose={() => setOpenId(null)}
        />
      )}
    </section>
  );
}
