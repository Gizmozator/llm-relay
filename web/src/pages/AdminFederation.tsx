import { Fragment, Suspense, useEffect, useMemo, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { api, errMsg, isSyntheticBackendUrl, FED_ROLES, FED_NAME_MAX_LEN } from '../api';
import type {
  Backend,
  CatalogModel,
  FedAdminStats,
  FedCounts,
  FedPeer,
  FedRole,
  HubConnection,
} from '../api';
import { fmtAgo, fmtDateTime, fmtInt, fmtMoney, inNewTokens } from '../format';
import { fedInboundIndex } from '../fedinbound';
import { FairnessPanel } from '../components/FairnessPanel';
import { RedLimitPanel } from '../components/RedLimitPanel';
import { Drawer } from '../components/Drawer';
import { lazyPage } from '../lazyPage';
import { suggestFedName } from '../fedNameSuggest';
import { useFedRole } from '../fedrole';
import { useLoad } from '../useLoad';
import { usePoll, HEALTH_POLL_MS, FED_STATS_POLL_MS } from '../usePoll';
import type { LoadState } from '../useLoad';
import { useToast, staleRefresh } from '../components/Toast';
import { confirmKey } from '../components/confirm';
import {
  Banner,
  ConfirmButton,
  CopyField,
  Empty,
  Field,
  Loading,
  Modal,
  StatsWindowSelect,
  Toggle,
  windowToQuery,
} from '../components/ui';
import type { StatsWindow } from '../components/ui';
import { utcWindowLabel } from '../windowlabel';

/**
 * Federation (admin) — the one page for the whole feature. It used to be two
 * routes (Federation + Servers) that each loaded the same settings and ledger
 * and bounced a hub admin between them to do one job; they are merged here into
 * three role-aware sections:
 *
 *   1. Role & connections — the instance role switch; for a spoke the LIST of
 *      hub connections it dials (add/edit/enable/delete, live per-channel
 *      status) plus what it shares.
 *   2. Servers — the peer registry (tokens, online state, shared models,
 *      enable/rotate/delete). Hub only: peer channels only live at a hub.
 *   3. Ledger — the served/consumed rollup (per-user fairness + per-server on
 *      a hub; served-to-hub + consumed-locally on a spoke).
 *
 * Visibility follows the role: a hub sees all three, a spoke sees role +
 * connection + its ledger panels (no peer registry), a standalone sees the role
 * switch only. The role is read from the shared {@link useFedRole} context (the
 * same state the sidebar keys on) so a saved change re-shapes the page at once.
 *
 * #88 merged the two sibling admin pages in; #90 reshaped where they sit: the
 * Peering panel is the body of a drawer opened from the page head (hub only —
 * peering needs a named hub), and the Fed-performance view stays a drawer of
 * its own. The Federation page reads: settings inline + two head buttons
 * (Peering, Fed performance), each opening its drawer. Both bodies pull in
 * their own machinery, so both stay code-split: lazy-loaded when the drawer
 * first opens, through the shared one-retry lazyPage rule (the same helper
 * App wires every routed page through).
 */
const FedPerfContent = lazyPage(() => import('./AdminFedPerf'));
const PeeringContent = lazyPage(() => import('../components/PeeringSection'));

export default function AdminFederationPage() {
  const toast = useToast();
  const fedRole = useFedRole();
  const settings = useLoad(() => api.fedSettings(), []);
  const [role, setRole] = useState<FedRole | null>(null);
  const [fedName, setFedName] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // Hub-connection editor (ticket #24): one modal serves add and edit; id
  // null means add. fed_token is blank on edit = keep the stored secret.
  const [connModal, setConnModal] = useState<{
    id: number | null;
    label: string;
    hub_url: string;
    fed_token: string;
    hub_pin: string;
    enabled: boolean;
  } | null>(null);
  const [connBusy, setConnBusy] = useState(false);
  const [win, setWin] = useState<StatsWindow>({ kind: 'days', days: 30 });
  // Peer-registry UI state (moved from the old Servers page).
  const [rotateToken, setRotateToken] = useState<{ name: string; token: string } | null>(null);
  const [expanded, setExpanded] = useState<number | null>(null);
  // #107: the spoke's hub-connections table expands the same way the hub's
  // Servers table does — one open row, keyed by the connection id.
  const [expandedConn, setExpandedConn] = useState<number | null>(null);
  // Fed-performance drawer (#88, old /admin/fedperf page): open state only —
  // the drawer body owns its window select and its own data load, exactly as
  // the old page did, so opening it shows the same figures and actions.
  const [perfOpen, setPerfOpen] = useState(false);
  // Peering drawer (#90, moved out of the inline #88 section): same contract —
  // open state only, the body loads its own link list. It mounts only while
  // open, so peerLinks() never fires for a box that cannot peer.
  const [peeringOpen, setPeeringOpen] = useState(false);

  const cur = settings.data;
  // The persisted role drives which sections show. Read it from the shared
  // context (the sidebar's source of truth, updated the instant a save lands);
  // the settings payload carries the same value and covers the first paint
  // before the context load resolves. The draft select overrides both so the
  // panels preview as you switch role before saving.
  const persistedRole = fedRole.role ?? cur?.role ?? 'standalone';
  const curRole = role ?? persistedRole;
  // Currency for the money columns — fetched only once the role is known to
  // be federated (#141): a standalone renders neither RedLimitPanel nor the
  // Ledger, and the old unconditional load fired a full settings GET on
  // every mount of every role. The failure is no longer swallowed either:
  // the columns silently lose their unit suffix, so the read is loud.
  const currencyFeed = useLoad(
    () => (curRole === 'standalone' ? Promise.resolve(null) : api.settings()),
    [curRole],
  );
  const currency = currencyFeed.data?.currency ?? '';
  useEffect(() => {
    if (currencyFeed.error) console.warn('currency unavailable:', currencyFeed.error);
  }, [currencyFeed.error]);
  const curName = fedName ?? cur?.fed_name ?? '';
  // "Dirty" is always measured against what the SERVER has (the settings
  // payload), never the context echo, so Save offers exactly the pending edit.
  // Since ticket #24 the spoke's dial-in lives in the connection list, so the
  // role form only carries the role itself (plus the hub's federation name).
  const dirty =
    curRole !== cur?.role ||
    // Trim on the fed_name leg: save() submits curName.trim(), so an
    // untrimmed delta would light up Save for a write the store trims
    // back to what it already holds.
    curName.trim() !== cur?.fed_name;

  // #90 review: the Peering drawer reads the SERVER's link list, so it
  // follows the PERSISTED role, never the draft select. A box that is not a
  // hub server-side has no peering to show — and if the role moves away from
  // hub while the drawer is open (a save, or another admin's change landing
  // on the reload), the drawer closes instead of keeping a live link list
  // for a role that no longer owns it.
  useEffect(() => {
    if (persistedRole !== 'hub') setPeeringOpen(false);
  }, [persistedRole]);

  // #141: the Fed-performance drawer mirrors the #90 peering contract. Its
  // head button is gated on the role, but the drawer itself rendered on the
  // open flag alone — if the role moves to standalone while it is open (this
  // admin's save, or another admin's change on the reload), it stayed
  // mounted on its "this instance is standalone" empty state.
  useEffect(() => {
    if (curRole === 'standalone') setPerfOpen(false);
  }, [curRole]);

  // #90 review: a hub saved BEFORE the required-name rule can load with an
  // empty fed_name — the field is required, and the switch-to-hub prefill
  // cannot help because the role already IS hub. Seed the same editable
  // suggestion once, and only while the field is untouched (fedName still
  // null): an operator who cleared it by hand stays cleared.
  useEffect(() => {
    if (persistedRole === 'hub' && cur && (cur.fed_name ?? '') === '' && fedName === null) {
      setFedName(suggestFedName());
    }
  }, [persistedRole, cur, fedName]);

  // Hub connections (ticket #24): the spoke's LIST of hubs. Same poll
  // cadence as the channel status — the dialer reconnects on its own, the
  // page follows. The endpoint answers on any role (a standalone simply has
  // no rows), so the load stays live while the role select drafts "spoke"
  // and the operator adds their first hub before saving the role.
  const conns = useLoad(() => api.hubConnections(), []);

  // Peer registry (hub only): the registry itself, plus the catalog + backends
  // that drive the expandable shared-model list (the wire carries only the
  // count; names derive from fed_visibility + allowlists, filtered by the same
  // servability rule the server counts with). #107: the backends list is also
  // the inbound join on BOTH roles — a spoke attributes its materialized
  // hub://c<conn> rows to the connection they arrived on — so it loads for a
  // spoke too. Only the peer registry stays hub-idle.
  const peers = useLoad(
    () => (curRole === 'hub' ? api.adminPeers().then((r) => r.peers) : Promise.resolve([])),
    [curRole],
  );
  const backends = useLoad(
    () =>
      curRole === 'standalone'
        ? Promise.resolve([])
        : api.backends().then((r) => r.backends),
    [curRole],
  );
  // The model catalog serves two sections: the spoke's shared list and the
  // hub's expandable per-peer list. Standalone needs neither.
  const models = useLoad(
    () => (curRole === 'standalone' ? Promise.resolve([]) : api.models().then((r) => r.models)),
    [curRole],
  );
  // The ledger: hub fairness + per-peer rollup, spoke served/consumed. One
  // load feeds both (the old pages each carried their own fedAdminStats call).
  const stats = useLoad(
    () => (curRole === 'standalone' ? Promise.resolve(null) : api.fedAdminStats(windowToQuery(win))),
    [curRole, win],
  );

  // Live status follows the poll on BOTH federated roles (#140): the gate
  // used to be `curRole !== 'spoke'`, so a hub never reloaded — the Servers
  // table's online/last_seen/version_state columns, cur.version_warnings and
  // the whole ledger stayed frozen at first paint, with no manual refresh
  // either. The ledger went stale on a spoke too, so these hooks sit below
  // those loaders for that reason.
  //
  // TWO ticks, split by what the reads cost (#188 sweep). The cheap group —
  // settings, conns, peers — is what the page is polled FOR: the online /
  // last-seen / version badges and the role echo, three small list reads, on a
  // 10 s tick. The stats leg is the heaviest read in the backend: it runs the
  // window's `FedUserSpend` + `SummarizeUsage` rollup (30 days by default)
  // under the 30 s default request timeout, and the ledger it fills is an
  // operator drawer, not a status strip.
  //
  // They used to be one allSettled batch, which made the hook's single in-flight
  // guard wait for the slowest leg: a grinding aggregate held the cheap badges
  // with it and the panel read as frozen for up to that window. Separating them
  // is safe because the two groups never shared ordering — every useLoad has its
  // OWN generation guard (`useLoad.ts` `genRef`), so a late reply from one
  // endpoint can never overwrite a fresher reply from another — and each tick
  // still refuses to pile up on its own unfinished reply, which is the only thing
  // the shared guard was ever buying. allSettled stays inside the cheap group so
  // one failing endpoint neither cuts the tick short nor escapes as an unhandled
  // rejection: each useLoad has already recorded its own error.
  //
  // The ledger's 60 s is set against that 30 s timeout, not picked for looks: a
  // cadence at or under the timeout would find the previous aggregate still
  // running on every tick, and a box slow enough to notice would then never
  // re-read the ledger at all. Standalone has nothing federated to poll and a
  // hook cannot be left uncalled for a role, so BOTH ticks are gated on
  // `enabled` — which stops the interval AND the visibility tick. What the split
  // costs is that a tab focus now fires two ticks instead of one: the same four
  // requests, in two groups rather than one.
  usePoll(
    () =>
      Promise.allSettled([
        settings.reloadAsync(),
        conns.reloadAsync(),
        peers.reloadAsync(),
      ]),
    HEALTH_POLL_MS,
    { enabled: curRole !== 'standalone' },
  );
  usePoll(() => stats.reloadAsync(), FED_STATS_POLL_MS, { enabled: curRole !== 'standalone' });

  const save = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      // The hub_* fields are the legacy single-hub contract: empty means
      // "leave the connection list alone" (ticket #24 — the list is edited
      // in its own section, not through this form).
      const res = await api.putFedSettings({
        role: curRole,
        hub_url: '',
        hub_token: '',
        hub_pin: '',
        fed_name: curName.trim(),
      });
      // Publish the role the server says it persisted: the sidebar menu and this
      // page's own sections are keyed on the shared role, so they follow the
      // save at once — no reload, and no stale entry left pointing at a section
      // that no longer applies. The federation name rides along for the same
      // reason (the topbar chip updates live, ticket #22).
      fedRole.saved(res.role, res.fed_name);
      // The server echoes a `warning` when the write committed but the live
      // reload failed (#41): the save is real, the dialer is not in step —
      // say so instead of a plain success toast.
      if (res.warning) toast.push('error', res.warning);
      else toast.push('success', 'Federation settings saved.');
      setRole(null);
      setFedName(null);
      settings.reload();
      conns.reload();
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  // ---- hub connections (ticket #24) ----

  const saveConn = async (e: FormEvent) => {
    e.preventDefault();
    if (!connModal) return;
    setConnBusy(true);
    try {
      if (connModal.id === null) {
        const r = await api.createHubConnection({
          label: connModal.label.trim(),
          hub_url: connModal.hub_url.trim(),
          fed_token: connModal.fed_token.trim(),
          hub_pin: connModal.hub_pin.trim(),
          enabled: connModal.enabled,
        });
        // No copy-once echo on this path (#110): the token was minted on the
        // HUB and pasted in here — the spoke already holds it, so there is
        // nothing to copy back. The row's token-set badge confirms the save.
        // Same contract as the settings PUT (#41): a committed create with a
        // failed reconcile rides the response as a warning, not a plain
        // success.
        if (r.warning) toast.push('error', r.warning);
        else toast.push('success', 'Hub connection added.');
      } else {
        const body: {
          label: string;
          hub_url: string;
          hub_pin: string;
          enabled: boolean;
          fed_token?: string;
        } = {
          label: connModal.label.trim(),
          hub_url: connModal.hub_url.trim(),
          hub_pin: connModal.hub_pin.trim(),
          enabled: connModal.enabled,
        };
        // Blank = keep the stored secret: the server never echoes it back,
        // so an omitted field is the only way to say "unchanged".
        if (connModal.fed_token.trim() !== '') body.fed_token = connModal.fed_token.trim();
        await api.patchHubConnection(connModal.id, body);
        toast.push('success', 'Hub connection updated.');
      }
      setConnModal(null);
      conns.reload();
      settings.reload();
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      setConnBusy(false);
    }
  };

  // The enable toggle's PATCH and its re-read both live inside the row guard
  // (#200, the `removeConn` shape). `reload()` only bumps a nonce and returns
  // synchronously, so the old fire-and-forget refetch released the tag the
  // moment the PATCH resolved: the row re-enabled while it still showed the
  // PRE-PATCH `enabled` value, and the next click PATCHed off a value the server
  // had already changed — the direction the guard's claim below never actually
  // covered. Awaiting `reloadAsync` makes the guard span mutation + re-read, so
  // the fresh row and the released guard arrive in one render.
  const patchConn = async (c: HubConnection, enabled: boolean) => {
    let patched = true;
    try {
      await api.patchHubConnection(c.id, { enabled });
    } catch (e: unknown) {
      patched = false;
      toast.push('error', errMsg(e));
    }
    // Re-read on the failure path too: a PATCH that failed after committing
    // server-side is exactly when the table has to be current before its
    // controls are live again.
    try {
      await conns.reloadAsync();
    } catch (e: unknown) {
      // A failed re-read is a stale table, not a failed toggle (#181's
      // contract). Only worth saying out loud when the PATCH itself landed: a
      // failed PATCH has already toasted its real error, and useLoad keeps the
      // load error either way, so the page's own "Refresh failed" banner covers
      // the stale view.
      if (patched) staleRefresh(toast, `Hub “${connLabel(c)}” updated`, e);
    }
  };

  // The enable toggles PATCH on change, so two clicks inside one round-trip
  // send two PATCHes for one row. The guard is a ref, not state: it flips
  // synchronously, so both clicks in the same frame are caught, and it is
  // keyed per row so unrelated rows stay responsive (#50).
  const pendingRef = useRef<Set<string>>(new Set());
  // The ref is the guard (synchronous, same-frame safe); this mirror is only
  // the affordance — a dropped second click must not look like a dead row
  // (#50 ocr), so the toggle shows disabled while its PATCH is in flight.
  const [pendingTags, setPendingTags] = useState<Set<string>>(new Set());
  const withPending = (tag: string, run: () => Promise<void>) => {
    if (pendingRef.current.has(tag)) return;
    pendingRef.current.add(tag);
    setPendingTags(new Set(pendingRef.current));
    const release = () => {
      pendingRef.current.delete(tag);
      setPendingTags(new Set(pendingRef.current));
    };
    try {
      void run().finally(release);
    } catch (e: unknown) {
      // run() threw before its promise existed: without this the tag would
      // stay and that row's toggle would be unresponsive forever (#50 ocr).
      release();
      toast.push('error', errMsg(e));
    }
  };

  // One guard per hub-connection row (#200) — the peer rows' `peerBusy` shape
  // (#181), applied to the row above them. The enable toggle owns `conn-${id}`
  // and the Delete keeps `conn-${id}-delete`; separate tags do not exclude each
  // other at the lock level, so this affordance is what keeps the PATCH off a
  // connection the delete already removed, and what stops a second confirm from
  // firing a second DELETE over the first. Both actions now await their
  // re-read, so the affordance holds in both directions: a row goes live again
  // only once the list it renders is the list the server has. (`connBusy` was
  // the obvious name and is taken — it is the connection modal's save flag.)
  //
  // Deliberately OUT of this guard: `saveConn`, the modal's submit. The modal is
  // only ever opened from a row that is not busy (Edit is now gated on the same
  // guard) and its overlay covers the table while it is open, so this page cannot
  // lose the row between opening the editor and submitting it. What it can still
  // do is submit a connection another admin or tab deleted in the meantime, and
  // no row guard can see that — the guard is this page's own in-flight state, not
  // a lock on the server's row. That submit answers with the API's own error
  // toast, which is the honest report; wrapping it in `withPending` would claim a
  // row tag it does not own and grey a row the submit has nothing to do with.
  const connRowBusy = (id: number) =>
    pendingTags.has(`conn-${id}`) || pendingTags.has(`conn-${id}-delete`);

  const removeConn = async (c: HubConnection) => {
    try {
      await api.deleteHubConnection(c.id);
      // The settings panel is a different list: it stays fire-and-forget, but it
      // is fired as soon as the delete has landed, so a failed re-read below
      // cannot leave a removed connection counted there.
      settings.reload();
      // Awaited refresh INSIDE the guarded action, same contract as the peer
      // rows' remove (#181) and Keys' deletePeer: `reload()` only bumps a nonce,
      // so a fire-and-forget refetch would release the guard while the row was
      // still on screen and re-enabled. A failed re-read is a stale table, not a
      // failed delete, so it goes to the shared helper.
      try {
        await conns.reloadAsync();
        toast.push('success', `Hub “${connLabel(c)}” removed.`);
      } catch (e: unknown) {
        staleRefresh(toast, `Hub “${connLabel(c)}” removed`, e);
      }
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    }
  };

  // The peer enable toggle, on the same span as this page's conn toggle
  // (#200) and its own rotate/remove (#181): the PATCH AND its re-read live
  // inside withPending's critical section, so the guard does not release until
  // the refreshed list lands. The old fire-and-forget `peers.reload()` released
  // the tag the moment the PATCH resolved: the Toggle kept rendering the
  // PRE-PATCH `enabled` value, and a second click PATCHed off a value the
  // server had already changed — it could flip the channel back. A failed
  // re-read is a stale table, not a failed toggle, so it goes to the shared
  // helper — and only when the PATCH itself landed, because a failed PATCH has
  // already toasted its real error (patchConn's contract, #200).
  const patch = async (p: FedPeer, enabled: boolean) => {
    let patched = true;
    try {
      await api.adminPatchPeer(p.id, enabled);
    } catch (e: unknown) {
      patched = false;
      toast.push('error', errMsg(e));
    }
    // Re-read on the failure path too: a PATCH that failed after committing
    // server-side is exactly when the table has to be current before its
    // controls are live again.
    try {
      await peers.reloadAsync();
    } catch (e: unknown) {
      if (patched) staleRefresh(toast, `Server “${p.name}” updated`, e);
    }
  };

  // Both row actions await their refresh INSIDE the guarded action (#181 sweep).
  // `reload()` only bumps a nonce in useLoad and returns synchronously, so a
  // fire-and-forget refetch let withPending release the guard while the re-read
  // was still in flight: the row stayed on screen, re-enabled, for a peer the
  // server had already changed or deleted, and the enable PATCH could land on it
  // and toast over a gone peer — the exact hazard this guard exists to close, and
  // one the lock cannot cover on its own either, because the three tags
  // (`peer-<id>`, `-rotate`, `-delete`) do not exclude each other at the lock
  // level and rest on the `disabled` affordance alone. Awaiting reloadAsync makes
  // the guard span mutation + refresh: the fresh list and the released guard
  // arrive in the same render, so there is no window of live controls over a dead
  // row. A failed re-read is a REFRESH failure, not a failed mutation, so it goes
  // to the shared staleRefresh helper instead of being discarded — the Keys page's
  // revoke / purgeKey / deletePeer contract.
  const rotate = async (p: FedPeer) => {
    try {
      const r = await api.adminRotatePeer(p.id);
      // The token is shown once, so it is handed over as soon as it is minted —
      // the awaited refresh below must not delay it behind a round-trip.
      setRotateToken({ name: p.name, token: r.token });
      try {
        await peers.reloadAsync();
      } catch (e: unknown) {
        staleRefresh(toast, `Server “${p.name}” token rotated`, e);
      }
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    }
  };

  const remove = async (p: FedPeer) => {
    try {
      await api.adminDeletePeer(p.id);
      // The stats panel is a different list: it stays fire-and-forget, but it is
      // fired as soon as the delete has landed, so a failed peers re-read below
      // cannot strand the counts of a peer that is already gone.
      stats.reload();
      try {
        await peers.reloadAsync();
        toast.push('success', `Server “${p.name}” removed.`);
      } catch (e: unknown) {
        staleRefresh(toast, `Server “${p.name}” removed`, e);
      }
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    }
  };

  // One guard per Servers row (#181 sweep). The tags stay namespaced per action
  // — the enable toggle owns `peer-${id}` and the two ConfirmButtons keep their
  // own arm keys — but any action that holds the row makes every action on it
  // inert, because they do not compose: a second rotate overwrites the token
  // that is shown exactly once, so the first one becomes unrecoverable for the
  // peer that already copied it, and a PATCH that lands after a delete toasts
  // an error over a peer that is already gone. withPending is the lock; this is
  // the affordance over all three of its tags (the Keys page's servers cell is
  // the same shape, #55/#180).
  const peerBusy = (id: number) =>
    pendingTags.has(`peer-${id}`) ||
    pendingTags.has(`peer-${id}-rotate`) ||
    pendingTags.has(`peer-${id}-delete`);

  const backendById = useMemo(
    () => new Map<number, Backend>((backends.data ?? []).map((b) => [b.id, b])),
    [backends.data],
  );
  // #109: the relayed-to-them chips name their SOURCE peer, so the join's
  // origin ids need display names — same memo idiom as backendById.
  const peerNameById = useMemo(
    () => new Map<number, string>((peers.data ?? []).map((p) => [p.id, p.name])),
    [peers.data],
  );

  // #107 (ocr round): the inbound join, indexed in ONE pass per catalog/
  // backends change. The page re-renders on every keystroke in the role form
  // and on every status poll, so the per-row lookups below must be map reads
  // on this memoized index, not a full scan per row per render.
  const inboundIndex = useMemo(
    () => fedInboundIndex(models.data ?? [], backends.data ?? []),
    [models.data, backends.data],
  );

  // Mirror the server's SharedModels SQL (store.sharedModelsExpr): servable
  // (model AND backend enabled) and never a synthetic backend — the hub does
  // not re-share materialized peer rows. The allowlist names users and the
  // peer passes it through its owner; 'owner' rows need the backend's
  // fairness owner to be the peer's owner (ticket #21). Keeps the expanded
  // list honest against the Shared count.
  const sharedNames = (p: FedPeer, list: CatalogModel[]) =>
    list.filter((m) => {
      const b = backendById.get(m.backend_id);
      return (
        m.enabled &&
        !!b?.enabled &&
        !isSyntheticBackendUrl(b.base_url) &&
        (m.fed_visibility === 'all' ||
          (m.fed_visibility === 'allowlist' && m.fed_user_ids.includes(p.owner_user_id)) ||
          (m.fed_visibility === 'owner' && b.owner_user_id === p.owner_user_id))
      );
    });

  const spokeStatus = cur?.spoke;
  // Ticket #30: the spoke's publish view, computed server-side on every
  // settings read — the exact names shared with the hubs (groups included,
  // one entry each) and the validation's actionable lines for what is held
  // back. The connections table badges each channel, the banner spells out
  // every problem line. The fields are OMITTED when the server could not
  // compute them (unknown ≠ empty): publishKnown then stays false and the
  // UI says "unavailable" instead of claiming a clean empty set.
  const publishKnown = spokeStatus?.publish_names !== undefined;
  const publishProblems = spokeStatus?.publish_problems ?? [];
  const publishNames = spokeStatus?.publish_names;
  // The server ships fed_visibility='all' AND model-enabled AND backend-
  // enabled; the model payload carries the model flag only, so a model on
  // a disabled backend can linger in this list (residual over-count, the
  // hub-side share filter is the authority).
  const shared = (models.data ?? []).filter((m) => m.fed_visibility === 'all' && m.enabled);

  // The Hub-connections section's load states, same early-return shape
  // as renderPeersSection below (#141).
  const renderConnsSection = () => {
    if (conns.loading && !conns.data) return <Loading />;
    if (conns.error && !conns.data)
      return <Banner>Could not load hub connections: {conns.error}</Banner>;
    return (
        <>
          {(conns.data ?? []).length === 0 ? (
            <Empty label="This spoke has no hub connections yet — add one below to start sharing models over federation." />
          ) : (
            <div className="table-scroll">
              <table>
                <caption className="visually-hidden">Hub connections</caption>
                <thead>
                  <tr>
                    <th scope="col">Label</th>
                    <th scope="col">Hub URL</th>
                    <th scope="col">Namespace</th>
                    <th scope="col">Hub name</th>
                    <th scope="col">Status</th>
                    <th scope="col" title="Publish state of the shared catalog. The publish set is spoke-global — every hub connection receives the same list — so the badge combines the channel state with that one verdict.">
                        Publish
                    </th>
                    <th scope="col">Token</th>
                    <th scope="col">Enabled</th>
                    <th scope="col"><span className="visually-hidden">Actions</span></th>
                  </tr>
                </thead>
                <tbody>
                  {(conns.data ?? []).map((c) => {
                    // #107: the spoke's mirror of the hub's Servers expand —
                    // what THIS connection brought us (map reads on the
                    // memoized index). The hub's own catalog rides
                    // hub://c<conn>; catalogs the hub relays onward (other
                    // spokes, peering partners) ride peer://c<conn>.* and are
                    // labeled apart — they arrive on this channel but are not
                    // the hub's own capacity. Outbound is deliberately not
                    // repeated here: the spoke's publish set is spoke-global
                    // (every connection receives the same list), so it lives
                    // in the Publish badge and the Shared models section, not
                    // per row.
                    const own = inboundIndex.fromHub(c.id);
                    const relayed = inboundIndex.relayedVia(c.id);
                    return (
                    <Fragment key={c.id}>
                    <tr>
                      <td>
                        <button
                          className="btn small"
                          title="Show which models this hub shares with you and what it relays onward"
                          aria-expanded={expandedConn === c.id}
                          aria-label={`Show models shared by ${connLabel(c)}`}
                          onClick={() => setExpandedConn(expandedConn === c.id ? null : c.id)}
                        >
                          {expandedConn === c.id ? '▾' : '▸'}
                        </button>{' '}
                        {connLabel(c)}
                      </td>
                      <td className="mono">{c.hub_url}</td>
                      <td className="mono" title="models from this hub appear as <namespace>/<owner>/<model>">
                        {c.slug}/
                      </td>
                      <td>{c.hub_name || '—'}</td>
                      <td>
                        {c.connected ? (
                          <span className="badge ok" title={c.hub_version ? `hub version ${c.hub_version}` : undefined}>
                            connected
                          </span>
                        ) : (
                          <span className="badge err">offline</span>
                        )}
                      </td>
                      <td>
                        <PublishBadge
                          connected={c.connected}
                          publishKnown={publishKnown}
                          problems={publishProblems}
                        />
                      </td>
                      <td>
                        {c.token_set ? (
                          <span className="badge ok">set</span>
                        ) : (
                          <span className="badge err">missing</span>
                        )}
                      </td>
                      <td>
                        <Toggle
                          checked={c.enabled}
                          ariaLabel={`Enable hub connection ${connLabel(c)}`}
                          disabled={connRowBusy(c.id)}
                          onChange={(v) => withPending(`conn-${c.id}`, () => patchConn(c, v))}
                        />
                      </td>
                      <td className="actions">
                        {/* #200 (sweep 6): the guard was already here and this
                            button read none of it. Arm + confirm Delete, then
                            click Edit before the re-render lands, and the modal
                            opens seeded on a connection the DELETE has already
                            removed — its submit PATCHes a gone row and toasts a
                            404 over the delete's own success toast. One line
                            closes it: the row guard is what every other control
                            in this cell already consults. */}
                        <button
                          className="btn small"
                          disabled={connRowBusy(c.id)}
                          onClick={() =>
                            setConnModal({
                              id: c.id,
                              label: c.label,
                              hub_url: c.hub_url,
                              fed_token: '',
                              hub_pin: c.hub_pin,
                              enabled: c.enabled,
                            })
                          }
                        >
                          Edit
                        </button>
                        {/* #200: the one ConfirmButton on this page that had no
                            guard to fold. Its identity named only the row — a
                            constant for the button's whole life, since c.id is
                            already fixed by the Fragment key — so an arm made
                            here could never be invalidated, and the row's
                            in-flight state was wired to neither `disabled` nor
                            the identity because the action never went through
                            withPending. Now it is the peer rows' shape: the
                            delete runs inside the row guard, and the guard state
                            rides both the affordance and the arm's identity. */}
                        <ConfirmButton
                          identity={confirmKey('delete', connRowBusy(c.id) ? 'busy' : undefined)}
                          label="Delete"
                          disabled={connRowBusy(c.id)}
                          onConfirm={() => withPending(`conn-${c.id}-delete`, () => removeConn(c))}
                        />
                      </td>
                    </tr>
                    {expandedConn === c.id && (
                      <tr className="sub-row">
                        <td colSpan={9}>
                          {catalogPlaceholder(models, backends) ?? (
                            <>
                              <div className="share-group">
                                <span className="share-group-label">Shared by this hub:</span>{' '}
                                {own.length === 0 ? (
                                  <span className="dim">Nothing shared by this hub yet.</span>
                                ) : (
                                  own.map((m) => <ShareChip key={m.id} m={m} inbound />)
                                )}
                              </div>
                              {relayed.length > 0 && (
                                <div className="share-group">
                                  <span className="share-group-label">Relayed through this hub:</span>{' '}
                                  {relayed.map((m) => <ShareChip key={m.id} m={m} inbound />)}
                                </div>
                              )}
                            </>
                          )}
                        </td>
                      </tr>
                    )}
                    </Fragment>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          {conns.error && conns.data && (
            <Banner>Refresh failed: {conns.error}</Banner>
          )}
          <div className="modal-actions">
            <button
              className="btn primary"
              onClick={() =>
                setConnModal({ id: null, label: '', hub_url: '', fed_token: '', hub_pin: '', enabled: true })
              }
            >
              Add hub
            </button>
          </div>
          <p className="dim">
            The <b>namespace</b> is the prefix every model this hub shares with you
            carries here (<code className="mono">slug/owner/model</code>) — two hubs
            offering the same model never collide. The hub token is a secret: paste
            the <code className="mono">fed-…</code> token from the hub’s My keys page;
            it is stored on save and never shown again (the row’s token badge confirms
            it is set) — edit the row to replace it.
          </p>
          {spokeStatus && !spokeStatus.connected && (conns.data ?? []).some((c) => c.enabled) && (
            <Banner kind="info">
              No live connection to any hub right now — the spoke keeps retrying
              with backoff; check a hub URL, that its cert pin matches, and that
              your token is still enabled on the hub.
            </Banner>
          )}
        </>
    );
  };

  // The Servers section's load states as early returns (#141) — the old
  // loading → error → empty → table ternary chain nested four deep in the
  // JSX. A local function (not a module component): the table branch reads
  // a dozen page-local bindings (expanded row, pending tags, patch/rotate/
  // remove handlers), so a <PeersTable> would only move the problem into
  // a prop list.
  const renderPeersSection = () => {
    if (peers.loading && !peers.data) return <Loading />;
    if (peers.error && !peers.data) return <Banner>{peers.error}</Banner>;
    if (!peers.data || peers.data.length === 0) {
      return (
        <>
          {/* A registry that loaded empty and then failed to refresh is
              not an authoritative empty list (#50 ocr): the failure has
              to survive the empty branch, or an outage reads as truth. */}
          {peers.error && (
            <Banner>
              Refresh failed — the server list may be incomplete. {peers.error}
            </Banner>
          )}
          <Empty label="No servers enrolled yet. Users create server tokens on their My keys page." />
        </>
      );
    }
    return (
        <>
          {/* A failed reload keeps the table (#50): the rows are the
              last known truth and the banner says what happened —
              swapping the registry for a banner hid every peer. */}
          {peers.error && (
            <Banner>Refresh failed — showing the last loaded list. {peers.error}</Banner>
          )}
          <div className="table-scroll">
          <table>
            <caption className="visually-hidden">Servers federated with this hub</caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Owner</th>
                <th scope="col">Status</th>
                <th scope="col">Last seen</th>
                <th scope="col">Version</th>
                <th
                  scope="col"
                  className="num"
                  title="→ models this hub shares with the peer · ← models the peer shares with this hub. Expand a row for the names."
                >
                  Shared
                </th>
                <th scope="col">Enabled</th>
                <th scope="col"><span className="visually-hidden">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              {peers.data.map((p) => {
                const names = sharedNames(p, models.data ?? []);
                // #107: inbound = the rows this spoke pushed to us, materialized
                // on its peer://<id> backend (fedinbound.ts index — a map read
                // per row). The join needs both loads; until they are in, the
                // count column stays outbound-only rather than claiming a false
                // zero.
                const inboundKnown = !!models.data && !!backends.data;
                const inbound = inboundIndex.fromPeer(p.id);
                // #109: what this hub relays TO this peer from the other
                // spokes' catalogs — the union of every OTHER ONLINE peer's
                // materialized rows. Self-exclusion mirrors the server's
                // relay set (catalogCtl.others, internal/fed/catalog.go:
                // the destination is the only spoke excluded), and offline
                // sources are skipped because a dead peer's relay set is
                // cleared server-side (manager.go cats.set(peerID, nil)) —
                // its rows linger disabled but are not being relayed. Honest
                // caveat: the live relay set is the hub's in-memory spoke
                // cache; these materialized rows are the client-visible
                // proxy — they persist while the provider shares. Only the
                // open row pays the union; the Shared column stays the
                // share-list →/← counts (relayed rows are not folded in).
                const relayedTo =
                  expanded === p.id
                    ? inboundIndex.relayedTo(
                        (peers.data ?? []).filter((o) => o.id !== p.id && o.online).map((o) => o.id),
                      )
                    : [];
                return (
                  <Fragment key={p.id}>
                    <tr>
                      <td>
                        <button
                          className="btn small"
                          title="Show which models this peer may see, which it shares with you and what this hub relays to it"
                          aria-expanded={expanded === p.id}
                          aria-label={`Show shared models for ${p.name}`}
                          onClick={() => setExpanded(expanded === p.id ? null : p.id)}
                        >
                          {expanded === p.id ? '▾' : '▸'}
                        </button>{' '}
                        {p.name}
                      </td>
                      <td>{p.owner_name}</td>
                      <td>
                        {p.online ? (
                          <span className="badge ok">online</span>
                        ) : (
                          <span className="badge err">offline</span>
                        )}
                      </td>
                      <td className="nowrap" title={p.last_seen ? fmtDateTime(p.last_seen) : undefined}>
                        {p.last_seen ? fmtAgo(p.last_seen) : 'never'}
                      </td>
                      <td className="mono">
                        {p.version || '—'}
                        {/* Small note (plan 2026-11-25-version-awareness):
                            a connected peer running an older build than
                            this hub — the peer's owner should update. */}
                        {p.online && p.version_state === 'older' && (
                          <span className="dim" title={`${p.version} is older than this server`}>
                            {' '}
                            old
                          </span>
                        )}
                      </td>
                      <td className="num">
                        {inboundKnown
                          ? `${p.shared_models} → / ${inbound.length} ←`
                          : p.shared_models}
                      </td>
                      <td>
                        <Toggle
                          checked={p.enabled}
                          ariaLabel={`Enable server ${p.name}`}
                          disabled={peerBusy(p.id)}
                          onChange={(v) => withPending(`peer-${p.id}`, () => patch(p, v))}
                        />
                      </td>
                      <td className="actions">
                        {/* #181: rotating is a credential kill — the peer's
                            tunnel drops the moment the token changes and it
                            cannot dial back in until its owner pastes the new
                            one — so one click must not do it. Same shape as
                            the peering drawer's Rotate. ConfirmButton keeps its
                            arm in its own fiber and a fiber is reused by key or
                            by index, so the arm is labelled with the identity it
                            was armed for and the button renders armed only while
                            that label matches (#197): `disabled` gates the click
                            and nothing else — the button's 3 s auto-disarm timer
                            keeps running while it is disabled — so an arm made
                            before the row guard landed would still be armed when
                            the guard lifts, and the next single click would fire
                            the action with no second confirm. The identity
                            therefore carries the guard state (confirmKey is the
                            shared helper for exactly this: "disabled clears the
                            button, not the arm"), so the arm dies the moment the
                            guard lands. The action prefix keeps the two arms
                            disjoint — a Rotate arm must never surface as an
                            armed Delete, the #148 shape from the Keys page.
                            #181 sweep: the two-step gate stops an accidental
                            click, not a second confirm while the first request
                            is still running, so both actions also run inside
                            the row's own guard (peerBusy / withPending). A
                            second rotate would overwrite the token that is
                            shown once and make the first one unrecoverable; a
                            second delete only toasts over a gone peer. */}
                        <ConfirmButton
                          identity={confirmKey('rotate', peerBusy(p.id) ? 'busy' : undefined)}
                          label="Rotate token"
                          title="Rotate this server's token? Its tunnel drops now and it cannot reconnect until its owner pastes the new token."
                          disabled={peerBusy(p.id)}
                          onConfirm={() => withPending(`peer-${p.id}-rotate`, () => rotate(p))}
                        />
                        <ConfirmButton
                          identity={confirmKey('delete', peerBusy(p.id) ? 'busy' : undefined)}
                          label="Delete"
                          disabled={peerBusy(p.id)}
                          onConfirm={() => withPending(`peer-${p.id}-delete`, () => remove(p))}
                        />
                      </td>
                    </tr>
                    {expanded === p.id && (
                      <tr className="sub-row">
                        <td colSpan={8}>
                          {/* A failed catalog/backend load must never read
                              as “nothing shared” — both lists need both. */}
                          {catalogPlaceholder(models, backends) ?? (
                            <>
                              <div className="share-group">
                                <span className="share-group-label">Shared to them:</span>{' '}
                                {names.length === 0 ? (
                                  <span className="dim">Nothing shared to this peer.</span>
                                ) : (
                                  names.map((m) => (
                                    <ShareChip key={m.id} m={m} inbound={false} />
                                  ))
                                )}
                              </div>
                              <div className="share-group">
                                <span className="share-group-label">Shared by them:</span>{' '}
                                {inbound.length === 0 ? (
                                  <span className="dim">Nothing shared by this peer.</span>
                                ) : (
                                  inbound.map((m) => (
                                    <ShareChip key={m.id} m={m} inbound />
                                  ))
                                )}
                              </div>
                              {/* #109: hidden when empty — unlike the two
                                  share directions there is nothing to say
                                  about a peer the hub relays nothing to. */}
                              {relayedTo.length > 0 && (
                                <div className="share-group">
                                  <span className="share-group-label">Relayed to them:</span>{' '}
                                  {relayedTo.map(({ model: m, originPeerId }) => (
                                    <ShareChip
                                      key={m.id}
                                      m={m}
                                      inbound
                                      title={`relayed from ${peerNameById.get(originPeerId) ?? `peer ${originPeerId}`}`}
                                    />
                                  ))}
                                </div>
                              )}
                            </>
                          )}
                        </td>
                      </tr>
                    )}
                  </Fragment>
                );
              })}
            </tbody>
          </table>
          </div>
        </>
    );
  };

  return (
    <div className="page">
      <div className="page-head">
        <h2>Federation</h2>
        <div className="page-head-actions">
          {curRole !== 'standalone' && <StatsWindowSelect value={win} onChange={setWin} />}
          {/* #90: Peering moved from an inline section to this head button +
              drawer. Gated on the PERSISTED role (not the draft select):
              peering links require role=hub with a federation name on the
              SERVER, so a box that only drafts "hub" gets no button and the
              drawer body (its peerLinks() fetch) never mounts for it. */}
          {persistedRole === 'hub' && (
            <button className="btn" onClick={() => setPeeringOpen(true)}>
              Peering
            </button>
          )}
          {/* #88: the old Fed performance page lives in this drawer now —
              same data, same actions, one click away. Gated on the role like
              the window select: a standalone has no fed tunnels to measure,
              so the drawer would only open to its "this instance is
              standalone" empty state. */}
          {curRole !== 'standalone' && (
            <button className="btn" onClick={() => setPerfOpen(true)}>
              Fed performance
            </button>
          )}
        </div>
      </div>

      {settings.loading && !settings.data ? (
        <Loading />
      ) : !settings.data ? (
        <Banner>{settings.error ?? 'Could not load federation settings.'}</Banner>
      ) : (
        <>
          {settings.error && (
            <Banner>
              Refresh failed — showing the last loaded values. {settings.error}
            </Banner>
          )}

          {/* ---- Section 1: Role & connection ---- (#56: the role card and
              the fairness red limit share a row on wide screens — the page
              used to stack two short cards into a long scroll; the grid
              collapses to one column when they no longer fit side by side.) */}
          <div className="panel-row">
            <form className="panel form-stack settings-form" onSubmit={save}>
              <h3>Instance role</h3>
              <Field label="This relay acts as">
                <select
                  className="input"
                  value={curRole}
                  onChange={(e) => {
                    const next = e.target.value as FedRole;
                    setRole(next);
                    // #90: a hub save requires the federation name, and an
                    // empty one is a dead end the operator should not walk
                    // into. Switching to hub with no name pre-fills an
                    // editable suggestion they can accept or overwrite.
                    if (next === 'hub' && curName.trim() === '') {
                      setFedName(suggestFedName());
                    }
                  }}
                >
                  {FED_ROLES.map((r) => (
                    <option key={r} value={r}>
                      {r}
                    </option>
                  ))}
                </select>
              </Field>
              <p className="dim">
                <b>standalone</b> — no federation. <b>hub</b> — accepts other relays
                (servers) connecting here; manage them in the <b>Servers</b> section
                below. <b>spoke</b> — this box dials a hub and shares its opted-in
                models there.
              </p>

              {curRole === 'hub' && (
                <>
                  <Field label="Federation name (required — shown to every user in the top bar)">
                    <input
                      className="input"
                      maxLength={FED_NAME_MAX_LEN}
                      required
                      placeholder="My Federation"
                      value={curName}
                      onChange={(e) => setFedName(e.target.value)}
                    />
                  </Field>
                  <p className="dim">
                    A human-readable name for this federation (max{' '}
                    {FED_NAME_MAX_LEN} characters, required while the role is hub).
                    It is the identity spokes and peers see: every logged-in user
                    gets it beside the role chip in the top bar, and it namespaces
                    every model a hub shares. Clearing it hides the chip; leaving
                    hub mode clears it automatically.
                  </p>
                </>
              )}

              {curRole === 'spoke' && (
                <p className="dim">
                  A spoke dials a <b>list</b> of hubs — manage them in the{' '}
                  <b>Hub connections</b> section below. Save the role on its own
                  if you are not ready yet: a spoke with no connections just sits
                  idle, and each hub you add afterwards gets its own channel, its
                  own namespace prefix for the models it shares with you, and its
                  own on/off switch.
                </p>
              )}

              {/* #90 (owner follow-up): the trap was a role change sitting
                  unsaved while the operator worked the connections card.
                  The card now says out loud that the select is a draft —
                  and that the other card saves on its own, in any order. */}
              {dirty && (
                <p className="dim" role="status">
                  Unsaved role change — press Save to apply it. The Hub
                  connections card saves on its own, before or after this one.
                </p>
              )}

              <div>
                <button className="btn primary" type="submit" disabled={busy || !dirty}>
                  {busy ? 'Saving…' : 'Save'}
                </button>
              </div>
            </form>

            {/* Fairness red limit — hub and spoke both gate their own
                consumers on their own ledger (ticket #26); #56 moved it up
                beside the role card, where the instance's fairness posture
                reads as one block. */}
            {curRole !== 'standalone' && <RedLimitPanel currency={currency} />}
          </div>

          {curRole === 'spoke' && (
            <section className="panel">
              <h3>Hub connections</h3>
              {renderConnsSection()}
              {/* The publish diagnosis rides the SETTINGS payload, not the
                  connections one: a first-load failure of the connections
                  endpoint must not swallow it. Rendered from settings state
                  alone, outside the connections ternary. */}
              {publishKnown && publishProblems.length > 0 && (
                <Banner>
                  Some models are <b>not shared</b> with your hubs — fix each line and
                  they publish automatically:
                  <ul>
                    {publishProblems.map((p) => (
                      <li key={p}>{p}</li>
                    ))}
                  </ul>
                </Banner>
              )}
            </section>
          )}

          {/* Version notes (plan 2026-11-25-version-awareness): connected
              instances running a different build. This server being the old
              one is the red all-user banner (Layout); here everything is a
              small admin note. */}
          {curRole !== 'standalone' && cur?.version_warnings && cur.version_warnings.length > 0 && (
            <Banner kind="info">
              Version mismatch on live channels:{' '}
              {cur?.version_warnings
                .map((w) => `${w.kind} “${w.name}” ${w.version} (${w.state} than this server)`)
                .join('; ')}
              {cur?.version_warnings.some((w) => w.state === 'newer') &&
                ' — this relay is the older one; update it.'}
            </Banner>
          )}

          {curRole === 'spoke' && (
            <section className="panel">
              <h3>Shared models</h3>
              <SharedModelsList publishNames={publishNames} models={models} shared={shared} />
              {models.error && models.data && <Banner>Refresh failed: {models.error}</Banner>}
              <p className="dim">
                Only <code className="mono">all</code> is shared from a spoke;{' '}
                <code className="mono">allowlist</code> names rows of this
                instance’s own peer table, which a spoke does not have. An
                enabled <b>model group</b> is shared as one entry under the
                group name — its members stay home; a group whose members
                carry different prices is held back until they match.
              </p>
            </section>
          )}

          {/* ---- Section 2: Servers (peer registry) — hub only ---- */}
          {curRole === 'hub' && (
            <section className="panel">
              <h3>Servers</h3>
              {renderPeersSection()}
            </section>
          )}

          {/* ---- Section 3: Ledger — hub and spoke (standalone has none) ----
              (the fairness red limit card moved up beside the role card in
              #56; it is no longer a standalone section here.) */}
          {curRole !== 'standalone' && <Ledger stats={stats} currency={currency} />}
        </>
      )}

      {rotateToken && (
        <Modal title={`Token rotated — ${rotateToken.name}`} onClose={() => setRotateToken(null)}>
          <Banner kind="info">
            The old token died with this rotation. The spoke must be updated with the
            new one before it can reconnect; this is the only time it is shown.
          </Banner>
          <CopyField value={rotateToken.token} hint="" label="New server token" />
          <div className="modal-actions">
            <button className="btn primary" onClick={() => setRotateToken(null)}>
              Done
            </button>
          </div>
        </Modal>
      )}

      {connModal && (
        <Modal
          title={connModal.id === null ? 'Add hub connection' : 'Edit hub connection'}
          onClose={() => setConnModal(null)}
          dismissable={!connBusy}
        >
          <form className="form-stack" onSubmit={saveConn}>
            <Field label="Label (names the row; the namespace comes from the hub)">
              <input
                className="input"
                placeholder="Main hub"
                required
                value={connModal.label}
                onChange={(e) => setConnModal({ ...connModal, label: e.target.value })}
              />
            </Field>
            <Field label="Hub URL (the hub relay’s base URL)">
              <input
                className="input mono"
                placeholder="https://hub.example.fi"
                autoComplete="off"
                value={connModal.hub_url}
                onChange={(e) => setConnModal({ ...connModal, hub_url: e.target.value })}
              />
            </Field>
            <Field
              label={
                connModal.id === null
                  ? 'Hub token (fed-… from the hub’s My keys page)'
                  : 'Hub token (leave empty to keep the stored one)'
              }
            >
              <input
                className="input mono"
                type="password"
                autoComplete="new-password"
                placeholder={connModal.id === null ? 'fed-…' : '•••• unchanged'}
                value={connModal.fed_token}
                onChange={(e) => setConnModal({ ...connModal, fed_token: e.target.value })}
              />
            </Field>
            <Field label="Hub pin (optional — the hub cert fingerprint)">
              <input
                className="input mono"
                placeholder="sha256:…"
                value={connModal.hub_pin}
                onChange={(e) => setConnModal({ ...connModal, hub_pin: e.target.value })}
              />
            </Field>
            <p className="dim">
              The pin is required when the hub uses a self-signed cert: paste the
              fingerprint from the hub’s Settings → TLS page. Leave it empty when the
              hub has a real CA cert (a TLS-terminating proxy) — it verifies normally.
            </p>
            <Field label="Enabled">
              <Toggle
                checked={connModal.enabled}
                ariaLabel="Enable this hub connection"
                onChange={(v) => setConnModal({ ...connModal, enabled: v })}
              />
            </Field>
            <div className="modal-actions">
              <button className="btn" type="button" disabled={connBusy} onClick={() => setConnModal(null)}>
                Cancel
              </button>
              <button className="btn primary" type="submit" disabled={connBusy}>
                {connBusy ? 'Saving…' : 'Save'}
              </button>
            </div>
          </form>
        </Modal>
      )}

      {/* Fed-performance drawer (#88): the whole old page, same data and
          actions, behind one button in the page head. Escape / the × close
          it (Drawer's contract); the body loads on first open. */}
      {perfOpen && curRole !== 'standalone' && (
        <Drawer title="Federation performance" onClose={() => setPerfOpen(false)} wide>
          <Suspense fallback={<Loading label="Loading performance…" />}>
            <FedPerfContent />
          </Suspense>
        </Drawer>
      )}

      {/* Peering drawer (#90): the old #88 inline section, same panel and
          controls, behind the hub-only head button. Same wide drawer and
          lazy-body contract as the performance one. Rendered on the
          PERSISTED role as well as the open flag: the close effect runs after
          commit, and one frame of the link list mounted on a box that is not
          a hub is one frame too many. */}
      {peeringOpen && persistedRole === 'hub' && (
        <Drawer title="Peering" onClose={() => setPeeringOpen(false)} wide>
          <Suspense fallback={<Loading label="Loading peering…" />}>
            <PeeringContent />
          </Suspense>
        </Drawer>
      )}
    </div>
  );
}

/** connLabel is a connection's display name: the admin's label, falling back
 *  to the server-derived slug when the label was left empty. */
function connLabel(c: { label: string; slug: string }): string {
  return c.label.trim() !== '' ? c.label : c.slug;
}

/**
 * One model chip in an expanded share row (#107). The outbound side names the
 * sharing mode (the same tooltip the list always carried); the inbound side
 * names what the provider calls the model at home — a materialized row's
 * alias is its wire name upstream, and on a hub the canonical name is the
 * namespaced one, so the alias is what the peer's own catalog shows.
 * #109: the relayed-to-them group passes an explicit title naming the SOURCE
 * peer — an override wins over both defaults.
 * #113: an inbound chip whose provider stamp says offline renders a visible
 * “(offline)” — the tunnel is up but the provider's engine is not answering
 * (strict `=== false`: absent = old provider payload = assume online). The
 * note COMPOSES with the base tooltip (ocr #113): an operator investigating
 * an offline engine still needs the upstream name / source peer.
 */
function ShareChip({
  m,
  inbound,
  title,
}: {
  m: CatalogModel;
  inbound: boolean;
  title?: string;
}) {
  const providerOffline = inbound && m.fed_provider_online === false;
  // Truthiness first, not `!== ''`: a row whose alias is missing on the wire
  // (older payload) must fall back to no tooltip, never "their name: undefined".
  const base =
    title ??
    (inbound
      ? m.alias && m.alias !== m.name
        ? `their name: ${m.alias}`
        : undefined
      : `federation: ${m.fed_visibility}`);
  const offlineNote = 'the provider reports this engine offline';
  const tip = providerOffline ? (base ? `${base} — ${offlineNote}` : offlineNote) : base;
  return (
    <span className="tag" title={tip}>
      {m.name}
      {providerOffline && <span className="dim"> (offline)</span>}
    </span>
  );
}

/**
 * The shared placeholder for both expandable share rows (#107, ocr round):
 * while either load is in flight the row shows Loading, and a failed load
 * shows the honest Banner — a catalog read that died must never read as
 * “nothing shared”. null = both lists are in and the caller renders the
 * groups. One definition keeps the hub and spoke rows in sync (the old
 * copy-pasted nested ternary blamed the model catalog for a backends
 * failure too; the message stays shared-list-generic on purpose).
 */
function catalogPlaceholder(
  models: LoadState<CatalogModel[]>,
  backends: LoadState<Backend[]>,
): ReactNode {
  if (models.data && backends.data) return null;
  if (models.error || backends.error) {
    return <Banner>Could not load the model catalog — shared list unavailable.</Banner>;
  }
  return <Loading label="Loading catalog…" />;
}

/**
 * The served/consumed ledger (section 3). The payload is role-shaped, so the
 * tables follow the server's role, not the draft select: a hub gets the
 * per-user fairness table and the per-server rollup; a spoke gets what it served
 * to the hub and what its own users consumed on federated models. A refresh
 * failure keeps the last good payload on screen (useLoad retains data on error).
 * The hub fairness panel distinguishes three states (ticket #13): ledger
 * rows, "nothing to attribute" (only unattributable local usage exists —
 * named, so the gap reads as design, not a bug), and "no data at all". A
 * failed poll over a retained payload says so above the figures (#181) —
 * every panel names the interval of the payload it renders, so without the
 * note a frozen ledger would read as live.
 */
function Ledger({
  stats,
  currency,
}: {
  stats: LoadState<FedAdminStats | null>;
  currency: string;
}) {
  if (stats.loading && !stats.data) return <Loading />;
  if (!stats.data) {
    return <Banner>{stats.error ?? 'Could not load the federation ledger.'}</Banner>;
  }
  // Every panel below names the interval the SERVER resolved (#154) — the
  // UTC-anchored since/until of the payload it is rendering, never a window
  // rebuilt from the select. A failed refetch keeps the previous payload on
  // screen, and this follows the payload, so label and figures cannot disagree.
  // (Standalone has no ledger and no window, so it answers before this.)
  if (stats.data.role === 'standalone') {
    return (
      <section className="panel">
        <Empty label="This instance is standalone — no federation ledger." />
      </section>
    );
  }
  // #181: the page re-reads stats on its own slower tick (#188 sweep), and
  // useLoad keeps the last good payload when a poll fails — so during an outage
  // the ledger stays on
  // screen labelled with the RETAINED payload's own since/until and reads as
  // live. That is the UI stating something untrue, so say what happened, and
  // say it ABOVE the figures the note describes (a note below them points at
  // nothing — the AdminFedPerf rule). Gated on error AND data: an in-flight
  // refetch is not a failure (#115 — background refreshes stay silent), and
  // with no data there is nothing stale to explain (the Banner above covers
  // that case on its own). Built once, rendered by both role branches.
  const staleBanner =
    stats.error && stats.data ? (
      <Banner>
        Refresh failed — the ledger below is from the last successful load. {stats.error}
      </Banner>
    ) : null;
  const resolved = { since: stats.data.since, until: stats.data.until };
  const winLabel = utcWindowLabel(resolved);
  if (stats.data.role === 'hub') {
    return (
      <>
        {staleBanner}
        <FairnessPanel
          users={stats.data.users}
          localOnly={stats.data.local_only}
          own={stats.data.own}
          local={stats.data.local}
          spend={stats.data.spend}
          spendTruncated={stats.data.spend_truncated}
          win={resolved}
          currency={currency}
          variant="hub"
        />

        <section className="panel">
          <h3>Per server ({winLabel})</h3>
          {stats.data.peers.length === 0 ? (
            <Empty label="No federation traffic in this window." />
          ) : (
            <>
              <div className="table-scroll">
                <table>
                  <caption className="visually-hidden">Per server — served and consumed totals</caption>
                  {/* Two header rows, so the scopes have to be said out loud
                      (#191). `Server` spans both rows but labels ONE column,
                      so it is scope="col". `Served` and `Consumed *` each span
                      four columns, so they are column groups: scope="col" on
                      them would have a screen reader offer "Served" as the
                      label of the first column of the group only — the Req
                      column — and read the other three as unlabelled, which is
                      a wrong answer given confidently, and worse than nothing.
                      The eight leaf headers are scope="col" and need no
                      `headers` attribute: the HTML table algorithm already
                      hands every data cell the group header above it as well
                      as its own leaf header, so a cell reads "Served, Req, 12"
                      — and hand-written ids would be a second copy of that
                      association, free to drift the day a column is added. */}
                  <thead>
                    <tr>
                      <th scope="col" rowSpan={2}>Server</th>
                      <th scope="colgroup" colSpan={4} className="num">Served</th>
                      <th scope="colgroup" colSpan={4} className="num">Consumed *</th>
                    </tr>
                    <tr>
                      <th scope="col" className="num">Req</th>
                      <th scope="col" className="num">In new</th>
                      <th scope="col" className="num">Out</th>
                      <th scope="col" className="num">Cost</th>
                      <th scope="col" className="num">Req</th>
                      <th scope="col" className="num">In new</th>
                      <th scope="col" className="num">Out</th>
                      <th scope="col" className="num">Cost *</th>
                    </tr>
                  </thead>
                  <tbody>
                    {stats.data.peers.map((p) => (
                      <tr key={p.peer_id}>
                        <td>{p.peer}</td>
                        <td className="num">{fmtInt(p.served.requests)}</td>
                        <td className="num">{fmtInt(inNewTokens(p.served))}</td>
                        <td className="num">{fmtInt(p.served.completion_tokens)}</td>
                        <td className="num money">{fmtMoney(p.served.cost_micro, currency)}</td>
                        <td className="num">{fmtInt(p.consumed.requests)}</td>
                        <td className="num">{fmtInt(inNewTokens(p.consumed))}</td>
                        <td className="num">{fmtInt(p.consumed.completion_tokens)}</td>
                        <td className="num money">{fmtMoney(p.consumed.cost_micro, currency)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <p className="dim footnote">
                * owner-level: a server’s consumed figures are every consumed row of its{' '}
                <b>owner</b> — an owner with several servers carries the same total
                under each, so these columns must not be summed.
              </p>
            </>
          )}
        </section>
      </>
    );
  }
  if (stats.data.role === 'spoke') {
    return (
      <>
        {staleBanner}
        <FairnessPanel
          users={stats.data.users}
          localOnly={stats.data.local_only}
          own={stats.data.own}
          local={stats.data.local}
          spend={stats.data.spend}
          spendTruncated={stats.data.spend_truncated}
          win={resolved}
          currency={currency}
          variant="spoke"
        />

        <section className="panel">
          <h3>Served to hub users ({winLabel})</h3>
          {stats.data.served_by_source.length === 0 ? (
            <Empty label="Nothing served to the hub in this window." />
          ) : (
            <CountsTable
              head="Hub user"
              rows={stats.data.served_by_source}
              keyOf={(s) => s.fed_user}
              labelOf={(s) => s.fed_user}
              currency={currency}
            />
          )}
          {stats.data.served_by_source_truncated && <ServedSourceTruncatedNote />}
        </section>

        <section className="panel">
          <h3>Consumed by local users on federated models ({winLabel})</h3>
          {stats.data.consumed.length === 0 ? (
            <Empty label="No local user spent on federated models in this window." />
          ) : (
            <CountsTable
              head="User"
              rows={stats.data.consumed}
              keyOf={(c) => c.user_id}
              labelOf={(c) => c.user}
              currency={currency}
            />
          )}
        </section>
      </>
    );
  }
  // Unreachable: the union is hub | spoke | standalone and all three are
  // answered above. An empty panel beats a lie about the window.
  return null;
}

/** The honest note under the spoke's "Served to hub users" table (#185): the
 *  store caps that list at one pass's worth of hub identities, because
 *  `fed_user` is a hub-supplied string and nothing local bounds how many a hub
 *  can stamp onto its served rows. What the cap drops is whole identities, never
 *  part of one, so every row shown is exact and what is missing is the LIST —
 *  the note says that out loud instead of letting a short table read as
 *  "everyone we served". Worded like the fairness panel's own truncation note
 *  (#146): name the limit, then name what is unaffected. */
function ServedSourceTruncatedNote() {
  return (
    <p className="dim footnote">
      <b>This list is incomplete:</b> more hub users were served in this window than the panel
      lists in one pass, so the rows above are the first of them by name. Every row shown is
      exact — the cap drops whole identities, never part of one — but others are missing. The
      fairness ledger above is unaffected.
    </p>
  );
}

/** One served/consumed rollup table, shared by the spoke ledger panels (both
 *  payloads carry {label, counts} rows): requests / in-new / out / cost. */
function CountsTable<T extends { counts: FedCounts }>({
  head,
  rows,
  keyOf,
  labelOf,
  currency,
}: {
  head: string;
  rows: T[];
  keyOf: (r: T) => string | number;
  labelOf: (r: T) => string;
  currency: string;
}) {
  return (
    <div className="table-scroll">
      <table>
        {/* Named from the same `head` the first column prints, so the caption
            and the column it names cannot disagree (#191). */}
        <caption className="visually-hidden">Requests, tokens and cost per {head.toLowerCase()}</caption>
        <thead>
          <tr>
            <th scope="col">{head}</th>
            <th scope="col" className="num">Requests</th>
            <th scope="col" className="num">In new</th>
            <th scope="col" className="num">Out</th>
            <th scope="col" className="num">Cost</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={keyOf(r)}>
              <td className="mono">{labelOf(r)}</td>
              <td className="num">{fmtInt(r.counts.requests)}</td>
              <td className="num">{fmtInt(inNewTokens(r.counts))}</td>
              <td className="num">{fmtInt(r.counts.completion_tokens)}</td>
              <td className="num money">{fmtMoney(r.counts.cost_micro, currency)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/**
 * Publish badge for one hub-connection row: the channel state first, then
 * the spoke-global publish verdict (ticket #30). Extracted from a
 * four-deep ternary chain (#41) — each branch is now one early return.
 */
function PublishBadge({
  connected,
  publishKnown,
  problems,
}: {
  connected: boolean;
  publishKnown: boolean;
  problems: string[];
}) {
  if (!connected)
    return (
      <span className="badge na" title="the channel is down — nothing is being published right now">
        n/a (channel down)
      </span>
    );
  if (!publishKnown)
    return (
      <span className="badge na" title="publish status unavailable — the server could not compute the shared set">
        n/a (unavailable)
      </span>
    );
  if (problems.length === 0)
    return (
      <span className="badge ok" title="Everything opted in is being published">
        ok
      </span>
    );
  return (
    <span className="badge err" title={`Held back from the shared catalog: ${problems.join('; ')}`}>
      {problems.length} problem{problems.length === 1 ? '' : 's'}
    </span>
  );
}

/**
 * The spoke's "Shared models" list: the server-computed publish set when
 * known, else the client-side catalog filter. Extracted from a six-deep
 * ternary chain (#41); the branch order is the old chain's, one early
 * return each.
 */
function SharedModelsList({
  publishNames,
  models,
  shared,
}: {
  publishNames: string[] | undefined;
  models: LoadState<CatalogModel[]>;
  shared: CatalogModel[];
}) {
  const nothingShared = (
    <Empty label="Nothing shared yet — set a model’s Share to “all” on the Models page, or pool same-name rows in a model group." />
  );
  if (publishNames !== undefined) {
    // The server-computed publish set is authoritative and rides the
    // SETTINGS payload — independent of the catalog request, so a transient
    // catalog failure cannot hide it. It shows a group as its one shared
    // name and never names the members.
    if (publishNames.length === 0) return nothingShared;
    return (
      <div>
        {publishNames.map((name) => (
          <span className="tag" key={name}>
            {name}
          </span>
        ))}
      </div>
    );
  }
  if (models.loading && !models.data) return <Loading />;
  if (models.error && !models.data)
    return (
      <Banner>
        Could not load the model catalog: {models.error} — and the server-computed publish set is
        unavailable, so the shared list cannot be shown.
      </Banner>
    );
  if (shared.length === 0) return nothingShared;
  // Fallback while the settings payload carries no publish view (unknown):
  // the client-side filter, keyed by id because model names are only unique
  // per backend.
  return (
    <div>
      {shared.map((m) => (
        <span className="tag" key={m.id}>
          {m.name}
        </span>
      ))}
    </div>
  );
}
