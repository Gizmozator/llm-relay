import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import type { FedCounts, FedLocalOnlyEntry, FedLocalUsageEntry, FedOwnUsageEntry, FedSpendEntry, FedUserTotals } from '../api';
import { fmtInt, fmtMoney, fmtNetInt, fmtNetMoney, inNewTokens } from '../format';
import { totalTokens } from '../metrics';
import { contextSummaryRows, fedLedgerState, localOnlyLabel } from '../pages/fedLedger';
import { userOrigin } from '../pages/usageKey';
import { ANCHOR_NOTE, utcWindowLabel } from '../windowlabel';
import type { ResolvedWindow } from '../windowlabel';
import { Drawer } from './Drawer';
import { Empty } from './ui';

/** Sign class for a served−consumed delta: green when the row gave more than
 *  it took (net provider), red when it took more (net consumer), plain at 0.
 *  Reinforcement only since #182: the figure itself prints its sign (through
 *  fmtNetMoney / fmtNetInt), so the reading survives without colour. */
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

/** The page the Total column reads its figures from (#146). Named once: four
 *  places used to say "this is the Usage page's own figure" in their own words
 *  (with three different apostrophes), which is exactly the drift
 *  serverOwnedPhrase (#141) exists to prevent. */
const usagePage = 'the Usage page';
const usageFigure = `${usagePage}’s own figure`;

/** The four honest states of one Total figure (#146 OCR round). An em-dash may
 *  only mean the last two: "spent nothing" is a number, and rendering it as a
 *  gap is the ambiguity this column exists to remove.
 *   - `figure`: the store's entry for this id;
 *   - `zero`: no row in the window carries this id and it IS an account
 *     (user_id ≥ 1) — a host that spent nothing of its own;
 *   - `not-account`: the row is a box-level ledger identity, never an account.
 *     Two of the negative bands are DERIVED buckets — the Federation account and
 *     one per hub connection come from the synthetic backend a row rode
 *     (`fedIdent` in fedstats.go), not from `usage_log.user_id`, so the ledger
 *     shows them while the spend query has no bucket to answer with, and "0 ·
 *     spent nothing of its own" beside a non-zero Consumed would be a lie.
 *     The peering band is NOT like that: `fed/serve.go` stamps the served row's
 *     own `user_id` with `PeerLinkVirtualID`, so that org really does have a
 *     spend bucket and renders a `figure` (pinned by the reconciliation test) —
 *     consistent with Total being every row carrying the id. `user_id 0` is
 *     listed here for symmetry with the labeler and is defensive only.
 *   - `unknown`: the bucket cap bit, so the list is empty by design.
 *
 *  Reachability, so the next reader does not assume coverage that is not there:
 *  `figure` and `zero` are what a real account renders (and what the peering band
 *  renders — its served rows carry the org's id, so it has a bucket); `unknown`
 *  appears whenever `spend_truncated` is set (all four endpoints can send it);
 *  `not-account` is reachable for the two DERIVED bands — the spoke's Federation
 *  account and its per-connection rows. For `user_id 0` it holds
 *  only in principle — no store pass today emits a ledger row keyed by 0, so
 *  that half of the branch is defensive, not exercised. */
type TotalState = 'figure' | 'zero' | 'not-account' | 'unknown';

function totalState(counts: FedCounts | null, truncated: boolean, userId: number): TotalState {
  if (truncated) return 'unknown';
  if (counts) return 'figure';
  // The band test is the Usage page's own predicate (#150), not a threshold
  // copied here: the two pages must agree about which ids were never accounts.
  return userOrigin({ user_id: userId }) === 'identity' ? 'not-account' : 'zero';
}

/** The zero figure, so a "spent nothing" account shows 0 the way the Usage page
 *  does rather than an em-dash that reads as missing data. */
const NO_SPEND: FedCounts = {
  requests: 0,
  prompt_tokens: 0,
  completion_tokens: 0,
  cached_tokens: 0,
  cache_write_tokens: 0,
  cost_micro: 0,
};

/** The counts one Total cell renders for a state: the entry, the real zero, or
 *  null (the two states that are not a number). */
function totalCounts(counts: FedCounts | null, state: TotalState): FedCounts | null {
  if (state === 'zero') return NO_SPEND;
  return state === 'figure' ? counts : null;
}

/** The sentence one Total state owes the drawer.
 *
 *  A switch, not a ternary chain: the repo's frontend convention prohibits a
 *  `? (` branch following another ternary (pinned in AdminNotices.test.ts),
 *  and a fifth Total state is plausible — four arms of nested ternaries read
 *  as one expression and extend badly. Each arm is a FRAGMENT, never a <p>:
 *  BreakdownSection renders `help` inside <p className="drawer-help">, and a
 *  <p> in there is invalid nesting. */
function totalHelpFor(state: TotalState) {
  switch (state) {
    case 'unknown':
      return <TotalTruncatedText />;
    case 'not-account':
      return <TotalNotAnAccountText />;
    case 'zero':
      return <TotalNothingText />;
    default:
      return <TotalColumnFootnote />;
  }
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
 * another figure. `signed` marks the section as a delta: its values are colored
 * by sign and every one of them prints the sign (#182);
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
    if (n !== null) {
      // #182: a signed section prints EVERY value signed — its money through
      // fmtNetMoney, the same formatter the table's Net cell uses, so the
      // drawer can never read "1.50 EUR" where the table says "+1.50 EUR", and
      // its counts through fmtNetInt. All four are coloured by sign and
      // diffValues subtracts all four, so signing only the money left three
      // coloured figures reading as plain magnitudes beside a signed sibling.
      // An unsigned section stays plain fmtMoney / fmtInt: the sign formatters
      // serve the Net sections and nothing else.
      if (money) text = signed ? fmtNetMoney(n, currency) : fmtMoney(n, currency);
      else text = signed ? fmtNetInt(n) : fmtInt(n);
    }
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
  spendTruncated,
  currency,
  side,
  winLabel,
  onClose,
}: {
  user: FedUserTotals;
  own: FedCounts | null;
  local: FedCounts | null;
  spend: FedCounts | null;
  spendTruncated: boolean;
  currency: string;
  side: FairnessRole;
  winLabel: string;
  onClose: () => void;
}) {
  const served = valuesOf(user.served);
  const consumed = valuesOf(user.consumed);
  // Total has four honest states and the drawer has to say which one it is
  // showing (#146 OCR): an em-dash under a footnote that claims the Usage page's
  // figure reads as "spent nothing" to a host who spent nothing and as "no
  // data" to nobody, and the panel's own truncation note sits outside the modal.
  // The help is a fragment, never a <p>: BreakdownSection renders `help` inside
  // <p className="drawer-help">, and a <p> in there is invalid nesting.
  const tState = totalState(spend, spendTruncated, user.user_id);
  const tCounts = totalCounts(spend, tState);
  const totalHelp = totalHelpFor(tState);
  return (
    <Drawer title={user.user} target={user.user_id} onClose={onClose}>
      <p className="dim drawer-meta">Fairness ledger · {winLabel}</p>
      <BreakdownSection
        title="Total spent"
        values={tCounts ? valuesOf(tCounts) : null}
        currency={currency}
        help={totalHelp}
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
  truncated,
}: {
  rows: { user_id: number; user: string; own: FedCounts | null; local: FedCounts | null; spend: FedCounts | null }[];
  currency: string;
  truncated: boolean;
}) {
  if (rows.length === 0) return null;
  return (
    <div className="table-scroll">
      <table>
        <caption className="visually-hidden">Own and local usage for accounts with no ledger row</caption>
        <thead>
          <tr>
            <th scope="col">User</th>
            <th scope="col" className="num" title={`Everything this account spent in the window — ${usageFigure} (#146)`}>
              Total
            </th>
            <th scope="col" className="num">Own tokens (incl. cache)</th>
            <th scope="col" className="num">Own cost</th>
            <th scope="col" className="num">Local tokens (incl. cache)</th>
            <th scope="col" className="num">Local cost</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => {
            // Same four states as the ledger table's Total cell: a summarized
            // account that spent nothing shows 0, not an em-dash.
            const t = totalCounts(r.spend, totalState(r.spend, truncated, r.user_id));
            return (
              <tr key={r.user_id}>
                <td>{r.user}</td>
                <td className="num money">{t ? fmtMoney(t.cost_micro, currency) : '—'}</td>
                <td className="num">{r.own ? fmtInt(totalTokens(r.own)) : '—'}</td>
                <td className="num money">{r.own ? fmtMoney(r.own.cost_micro, currency) : '—'}</td>
                <td className="num">{r.local ? fmtInt(totalTokens(r.local)) : '—'}</td>
                <td className="num money">{r.local ? fmtMoney(r.local.cost_micro, currency) : '—'}</td>
              </tr>
            );
          })}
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
 * The note for the state the two-list decision could not express (#146 OCR):
 * the ledger has no rows and no account is local-only, yet accounts spent money
 * in the window. Their rows are federation-stamped but exempt from the fold
 * (the self-use guard, the server-owned exemption) or sit on a model row that is
 * gone (#155) — so they land in neither `users` nor `local_only` while the
 * spend bucket counts them. Claiming "no usage at all" here would have the panel
 * contradict its own Total column.
 *
 * Honest per variant (#50 rule, same as NoFedActivityNote): the personal view
 * shows one user, and "these accounts" addressed at a reader looking at their
 * own row is the copy that variant stopped having.
 */
function SpendOnlyNote({ variant }: { variant: FairnessVariant }) {
  if (variant === 'personal') {
    return (
      <p className="dim">
        You spent in this window, but none of that spend is cross-account traffic the ledger can
        attribute — self-use, server-owned capacity and rows whose model row is gone all sit outside
        the fairness fold. Your total is below; the detail is on {usagePage}.
      </p>
    );
  }
  return (
    <p className="dim">
      These accounts spent in this window, but none of that spend is cross-account traffic the ledger
      can attribute — self-use, server-owned capacity and rows whose model row is gone all sit outside
      the fairness fold. Their totals are below; the detail is on {usagePage}.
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
 *  numbers are a fairness double-entry, this one is the money, and the two were
 *  being read as each other. Total is every row carrying this account's id —
 *  `store.FedUserSpend` filters on nothing else — so it is ALWAYS the Usage
 *  page's figure, and that identity is the whole ticket. What "every row"
 *  includes surprises people in both directions, and two earlier drafts of this
 *  sentence each got one half wrong (#146 OCR):
 *    - own usage (Own) and server-owned capacity (Local) are here and in no
 *      fairness column — the ledger never books them;
 *    - the served credit this box records IN THE ACCOUNT'S OWN NAME is here too
 *      (the hub's mirror row carries `user_id = host`, `proxy.fedMirrorRow`),
 *      which is what makes spend == consumed + own + local + stampedServed
 *      balance — TestReconcile146LedgerAccountsForSpend;
 *    - what is NOT here is the served credit the ledger DERIVES from another
 *      account's row (backend ownership: `b.owner_user_id` of a row whose
 *      `user_id` is the spender). That moves Served and Net only. */
function TotalColumnFootnote() {
  return (
    <>
      <b>Total</b> is every row that carries this account’s id — what it spent, plus the served
      credits this box books in its own name — so it is always {usageFigure}. <b>Net</b> beside it is
      a fairness score (served − consumed over cross-account traffic), not a balance: what the ledger
      never books — your own usage (<b>Own</b>) and server-owned capacity (<b>Local</b>) — is in Total
      and in no fairness column, while the served credit the ledger <b>derives</b> from other
      accounts’ rows is in Net and in no Total.
    </>
  );
}

/** The truncation sentence (#146), shared by the note under the table and the
 *  drawer's Total section: an em-dash inside the modal is exactly as silent as
 *  one out here, so both must say why. A fragment so either host can wrap it —
 *  the drawer renders help text inside a <p>, so it must not bring its own. */
function TotalTruncatedText() {
  return (
    <>
      <b>Total</b> is unavailable for this window: more accounts spent here than the panel lists in one
      pass, so every figure in that column would be a guess. The fairness columns are unaffected, and
      the exact amounts are on <b>Usage</b>.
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
      <TotalTruncatedText />
    </p>
  );
}

/** The drawer's honest line when the account spent nothing (#146): the store
 *  returned no bucket because no row in the window carries its id — a fact to
 *  state, not a gap to hide behind an em-dash. The usual case is a host whose
 *  only ledger presence is a served credit the ledger DERIVES from other
 *  accounts' rows (backend ownership); a served row written in this account's
 *  own name would have given it a bucket, so a 0 rules that out. */
function TotalNothingText() {
  return (
    <>
      <b>Total</b> is 0: nothing in this window carries this account’s id, so it spent nothing of its
      own and no served credit was booked in its name. Any <b>Served</b> beside it is credit the
      ledger derives from other accounts’ rows — that money was theirs, and it sits in Served and
      Net, not here.
    </>
  );
}

/** The drawer's line for a row that is not an account at all (#146): user_id 0
 *  is this box serving the federation and the two DERIVED negative bands are the
 *  Federation account and one per hub connection (`fedIdent` derives them from
 *  the synthetic backend a row rode, so no spend bucket can answer for them).
 *  The peering band is deliberately not listed: its served rows carry the org's
 *  own `user_id`, so it has a bucket and renders a figure. None of these was ever
 *  an account, so "no entry" means "not this column's question", not "spent
 *  nothing". */
function TotalNotAnAccountText() {
  return (
    <>
      This row is a box-level ledger identity — this box’s own federation identity or one of its hub
      connections — not an account, so it has no spend of its own to report. The traffic it moved
      belongs to the accounts that spent it.
    </>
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
 * three honest empty states (ticket #13) plus the one #146 added: ledger rows →
 * the table; no rows but unattributable accounts → "nothing to attribute" plus
 * the Own/Local summary; no rows and no unattributable account but real spend →
 * "nothing to attribute" plus the spend summary (the ledger cannot place them and
 * the panel must not claim there is no usage); none of the three lists → no data. The spoke copy explains the Federation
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
  /** The interval this payload bounds, as the SERVER resolved it (#154):
   *  UTC-anchored instants from the stats payload, never a window the UI
   *  recomputed from its own `days=` select. */
  win: ResolvedWindow;
  currency: string;
} & (
  | /** the box's own view: the variant IS the role, nothing to lie about */
    { variant: FairnessRole; role?: never }
  | /** the caller's own row, which exists on either role */
    { variant: 'personal'; role: FairnessRole }
);

export function FairnessPanel({ users, localOnly, own, local, spend, spendTruncated, win, currency, variant, role }: FairnessPanelProps) {
  // The heading names the interval the server actually summed over, in UTC —
  // not the preset the select is sitting on (#154). A refetch that failed
  // keeps the previous payload on screen, and this label follows the payload,
  // so the figures and the window they bound can never disagree.
  const winLabel = utcWindowLabel(win);
  // For the box views the variant already is the role; only the personal view
  // carries one of its own (see the prop type).
  const side = variant === 'personal' ? role : variant;
  // The Local header tooltip is honest per role (#60 review), mirroring the
  // drawer's LocalColumnFootnote — both quote serverOwnedPhrase (#141).
  const localTitle = `Tokens (cache included) and cost on ${serverOwnedPhrase(side)} — free inside the family, never in Net`;
  // The Total header names the difference the reader used to have to guess at
  // (#146): this is the money, Net beside it is a fairness score.
  const totalTitle = `Everything this account spent in the window — ${usageFigure}. Net is a fairness score (served − consumed), not a balance`;
  const state = fedLedgerState(users.length, localOnly.length, spend.length);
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
  // The notes keyed on this flag promise the Own/Local figures below, so the
  // flag must mean "a row carrying an Own or Local figure" (#146 OCR): a summary
  // row can be spend-only — a window whose rows sit on a hard-deleted model is
  // folded away by both fedown.go and fedserverowned.go (#155) while the spend
  // bucket still counts it — and promising "shown below" for a row of four
  // em-dashes is the same em-dash-lies bug the Total column exists to kill.
  const hasOwnLocal = summary.some((r) => r.own !== null || r.local !== null);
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
      <h3 title={ANCHOR_NOTE}>
        {variant === 'personal'
          ? `Your fairness — served vs consumed · ${winLabel}`
          : `Fairness — served vs consumed per user · ${winLabel}`}
      </h3>
      <p className="dim">
        <VariantIntro variant={variant} role={side} />
      </p>
      {/* Why this window is not the Usage page's (#154): the two pages used to
          say "last 30 days" and bound different instants. The ledger's UTC
          anchor is a decision, not an accident, so the panel says so once,
          beside the interval it applies to. */}
      <p className="dim footnote">{ANCHOR_NOTE}</p>
      {/* The four ledger states as mutually exclusive && branches (#141) —
          fedLedgerState returns exactly one of them, so no nested ternary chain
          is needed to pick between them. */}
      {state === 'no-usage' && <Empty label="No usage at all in this window." />}
      {state === 'no-fed-activity' && (
        <>
          <Empty label="Nothing to attribute between accounts in this window." />
          <NoFedActivityNote variant={variant} localOnly={localOnly} hasSummary={hasOwnLocal} />
          {spendTruncated && <TotalUnavailableNote />}
          <OwnLocalSummary rows={summary} currency={currency} truncated={spendTruncated} />
        </>
      )}
      {state === 'spend-only' && (
        <>
          <Empty label="Nothing to attribute between accounts in this window." />
          <SpendOnlyNote variant={variant} />
          {/* Aligned with the two branches above even though it is unreachable
              today: fedLedgerState only returns 'spend-only' when spend.length >
              0, and store.FedUserSpend returns an EMPTY list whenever the bucket
              cap bit is set — so spendTruncated and 'spend-only' cannot
              co-occur. The invariant is enforced in the store, not here, and if
              FedUserSpend ever starts returning a partial list on truncation
              (the natural fix for "more accounts than the cap") this branch
              would render every Total cell as an em-dash with no explanation —
              exactly the silent-gap ambiguity the Total column was added to
              remove. The note costs nothing and makes the branch self-defending. */}
          {spendTruncated && <TotalUnavailableNote />}
          <OwnLocalSummary rows={summary} currency={currency} truncated={spendTruncated} />
        </>
      )}
      {state === 'rows' && (
        <>
          <div className="table-scroll">
            <table>
              <caption className="visually-hidden">Fairness ledger — served, consumed and net per account</caption>
              <thead>
                <tr>
                  <th scope="col">User</th>
                  <th scope="col" className="num" title={totalTitle}>
                    Total
                  </th>
                  <th
                    scope="col"
                    className="num"
                    title="Fairness score, not a balance: served − consumed over cross-account traffic. Your own usage and server-owned capacity are in Total, not here; part of served is credit derived from other accounts’ rows, so Served is not a figure of this account’s own spending"
                  >
                    Net
                  </th>
                  <th scope="col" className="num" title="Cost and requests this account’s hardware served to others">
                    Served
                  </th>
                  <th scope="col" className="num" title="Cost and requests this account spent on hardware owned by others">
                    Consumed
                  </th>
                  <th scope="col" className="num" title="Tokens (cache included) and cost on hardware this account owns — context only, never in Net">
                    Own
                  </th>
                  {/* Honest per role, like the drawer's Local section: on a
                      spoke the server-owned capacity is the HUB's, not this
                      box's. */}
                  <th scope="col" className="num" title={localTitle}>
                    Local
                  </th>
                </tr>
              </thead>
              <tbody>
                {users.map((u) => {
                  const o = ownBy.get(u.user_id);
                  const l = localBy.get(u.user_id);
                  const sRaw = spendBy.get(u.user_id) ?? null;
                  // Four states, one cell (#146 OCR): the figure, a real 0 for
                  // an account that spent nothing (a host whose ledger presence
                  // is other people's spend), or an em-dash for the two states
                  // that are not a number (truncated, not an account).
                  const s = totalCounts(sRaw, totalState(sRaw, spendTruncated, u.user_id));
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
                      <td className={`num money ${netClass(net)}`}>{fmtNetMoney(net, currency)}</td>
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
          {localOnly.length > 0 && <LocalOnlyFootnote localOnly={localOnly} hasSummary={hasOwnLocal} />}
          <OwnLocalSummary rows={summary} currency={currency} truncated={spendTruncated} />
        </>
      )}
      {openUser && (
        <UserBreakdownDrawer
          user={openUser}
          own={ownBy.get(openUser.user_id) ?? null}
          local={localBy.get(openUser.user_id) ?? null}
          spend={spendBy.get(openUser.user_id) ?? null}
          spendTruncated={spendTruncated}
          currency={currency}
          side={side}
          winLabel={winLabel}
          onClose={() => setOpenId(null)}
        />
      )}
    </section>
  );
}
