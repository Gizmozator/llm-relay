// Admin Models page (#53 rework): the table is a pure SCAN layer — one row
// per model at a constant height, quick toggles (Enabled, Share) and a
// read-only metrics summary; nothing expands inline anymore. Every editable
// setting lives in the per-model side DRAWER as a labeled row with a VISIBLE
// one-line helper. The groups section got the same treatment: compact rows +
// a details drawer. All edits still ride the existing PATCH endpoints with
// the existing validation and 409 semantics — this is a UI restructure only.
import { Fragment, useEffect, useMemo, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { api, errMsg, isSyntheticBackendUrl, FASTPASS_MODES, FED_VISIBILITIES, VISIBILITIES } from '../api';
import type {
  Backend,
  CatalogModel,
  FastpassMode,
  FedPeer,
  FedVisibility,
  GroupPatch,
  ModelGroup,
  ModelPatch,
  Visibility,
} from '../api';
import { fmtDateTime, microToPerM } from '../format';
import { groupPatchToast } from '../groupPatch';
import { parsePriceFields, posNumInput } from '../numinput';
import { memberPatchMembers, memberWeightError, seedMembers } from '../groupMembers';
import type { MemberDraft } from '../groupMembers';
import { useLoad } from '../useLoad';
import { HEALTH_POLL_MS, usePoll } from '../usePoll';
import { useSort } from '../useSort';
import type { SortColumn } from '../useSort';
import { catalogCountLine, filterCatalog } from '../catalogFilter';
import { usePriceGate } from '../pricegate';
import { useToast } from '../components/Toast';
import { SortHeader } from '../components/SortHeader';
import {
  Banner,
  ConfirmButton,
  EditableNumber,
  EditableText,
  Empty,
  Field,
  Loading,
  Modal,
  Toggle,
} from '../components/ui';
import { Drawer, DrawerRow } from '../components/Drawer';
import { confirmKey } from '../components/confirm';
import { RawEntryModal } from '../components/RawEntryModal';
import { UserAllowlistPicker } from '../components/UserAllowlistPicker';
import { PeerAllowlistPicker } from '../components/PeerAllowlistPicker';
import {
  FED_VISIBILITY_LABELS,
  fedShareTitle,
  ModelStatusBadges,
  ownerCellLabel,
  ownerCellTitle,
  safePatch,
} from '../components/ModelCells';
import type { ModelPatchFn, PatchableKey } from '../components/ModelCells';
import { mergePendingPatches, releasePendingKeys, PENDING_TTL_MS } from '../pendingPatches';
import type { PendingEdit } from '../pendingPatches';

// The fixed modality enum (#119) — same closed set the server gates on.
const MODALITIES = ['text', 'image', 'video', 'audio'] as const;

// The sortable columns of the catalog table (#189). The Backend and Status
// headers keep their plain markup on purpose — #144/#112 pin those headers
// verbatim — and the #190 filter already searches backend and upstream, so
// what gains a sort control here is the name (the column every operator
// scans for) and Enabled (find the rows that are off).
const CATALOG_COLUMNS: SortColumn<CatalogModel>[] = [
  { key: 'name', type: 'text', value: (m) => m.name },
  { key: 'enabled', type: 'number', value: (m) => (m.enabled ? 1 : 0) },
];

// Module-level like the column list, so the sort hook's memo has stable
// inputs and re-sorts only when the rows or the order actually changed.
const byModelId = (m: CatalogModel): number => m.id;

// nextModality toggles one value in a modality list (sorted, like the
// server stores them): the drawer chip commit builds the whole array from
// the current one, so a click never drops the other declarations.
function nextModality(cur: string[], mod: string): string[] {
  const next = cur.includes(mod) ? cur.filter((x) => x !== mod) : [...cur, mod];
  return [...next].sort();
}

// ModalityChips: the chip-toggle row for one direction (#119). Pressed
// chips are the declared set; clicking toggles and commits the full array.
function ModalityChips({
  values,
  kind,
  modelName,
  onToggle,
}: {
  values: string[];
  kind: 'input' | 'output';
  modelName: string;
  onToggle: (mod: string) => void;
}) {
  return (
    <span className="modality-chips">
      {MODALITIES.map((mod) => {
        const on = values.includes(mod);
        return (
          <button
            key={mod}
            type="button"
            className={`chip modality-chip${on ? ' chip-highlight' : ''}`}
            aria-pressed={on}
            aria-label={`${kind} modality ${mod} of ${modelName}`}
            onClick={() => onToggle(mod)}
          >
            {mod}
          </button>
        );
      })}
    </span>
  );
}

/** The Backend column cell (#144): the backend serving the row — federation
 *  rows name the peer — plus the owner user as a dim sub-line. Ownership
 *  rides the backend (model rows have no owner of their own), and the label
 *  is the shared ownerCellLabel: ONE implementation with the Backends page,
 *  so the "Server" / provider / `user #id` claims cannot drift between the
 *  two tables. While the backend list is still loading the name stands
 *  alone — absence renders nothing rather than a wrong claim. */
function BackendCell({
  m,
  synthetic,
  backendById,
  userNames,
}: {
  m: CatalogModel;
  synthetic: boolean;
  backendById: Map<number, Backend>;
  userNames: Map<number, string>;
}) {
  const b = backendById.get(m.backend_id);
  const fed = b !== undefined && isSyntheticBackendUrl(b.base_url);
  return (
    <td className="col-owner">
      <div>{synthetic ? `peer: ${m.backend_name}` : m.backend_name}</div>
      {b && (
        <div className="dim" title={ownerCellTitle(b, fed)}>
          {ownerCellLabel(b, fed, b.owner_user_id !== null ? userNames.get(b.owner_user_id) : undefined)}
        </div>
      )}
    </td>
  );
}

export default function AdminModelsPage() {
  const toast = useToast();
  const models = useLoad(() => api.models().then((r) => r.models), []);
  const settings = useLoad(() => api.settings(), []);
  const currency = settings.data?.currency ?? '';
  // Local copy of the rows: a field commit merges the PATCH response here
  // instead of a full reload, which would clobber mid-edit values in the
  // other inputs of the table. Re-synced whenever a fresh list arrives.
  const [rows, setRows] = useState<CatalogModel[] | null>(null);
  const [rowsBase, setRowsBase] = useState<CatalogModel[] | null>(null);
  // Confirmed PATCHes held against the health poll's list resets: a poll whose
  // fetch raced a field PATCH lands a snapshot from before the edit, and the
  // re-sync below would silently revert the row for up to one interval. The
  // reconcile re-applies ONLY the patched fields over the fresh list (the health
  // stamp and untouched fields still flow from the server) and retires each
  // entry once the fresh list reflects it — or once it ages out
  // (PENDING_TTL_MS), so a field the server changes again after our PATCH still
  // wins eventually and the client never pins a value forever (#144 review;
  // logic pinned in pendingPatches.ts). State, not a ref: the reconcile runs
  // during render (StrictMode double-invokes it), and a ref mutated there
  // would survive a discarded concurrent render and lose the held edit.
  const [pendingEdits, setPendingEdits] = useState<ReadonlyMap<number, PendingEdit>>(
    () => new Map(),
  );
  const fresh = models.data;
  if (fresh !== null && fresh !== rowsBase) {
    setRowsBase(fresh);
    const { rows: next, retired } = mergePendingPatches(
      fresh,
      pendingEdits,
      Date.now(),
      PENDING_TTL_MS,
    );
    if (retired.length > 0) {
      setPendingEdits((prev) => {
        const next = new Map(prev);
        for (const id of retired) next.delete(id);
        return next;
      });
    }
    setRows(next);
  }
  // The Status column reads the server's LAST-KNOWN health (the shared cache
  // never probes) — without a poll of its own the badges would freeze at
  // mount (#112's lesson; the Backends/Models pattern: the cache caps real
  // probes at one per backend per minute, so this poll is cheap). Row
  // replacement is safe mid-edit: the table carries no inline text inputs
  // (edits live in the drawer, whose drafts are component state keyed by the
  // row id), and the PATCH merge below preserves the stamp.
  //
  // `reloadAsync` rather than `reload` because the hook can only skip a tick
  // while it can see the request is still running, and `reload()` returns
  // before the request even starts (#188). Its rejection is the hook's to
  // swallow: useLoad has already recorded the error the banner shows.
  usePoll(() => models.reloadAsync(), HEALTH_POLL_MS);
  // The #190 filter and the #189 order, both over the MERGED rows.
  //
  // Order matters and is the whole point: `rows` is the list the render-phase
  // reconcile above produced (fresh server list + the confirmed PATCHes still
  // held). mergePendingPatches retires a held edit whose row is missing from
  // the list it is given, so filtering BEFORE the merge would read "the
  // operator hid this row" as "the row left the catalog" and drop the edit —
  // the next poll would revert the value they just set. Filtering AFTER it
  // only hides: the edit stays held, the drawer keeps reading the live row,
  // and clearing the filter shows the value that was set.
  const [query, setQuery] = useState('');
  const visible = useMemo(() => filterCatalog(rows ?? [], query), [rows, query]);
  // The order lives in state (useSort), so a poll landing a differently
  // ordered list re-sorts it instead of resetting the operator's choice.
  const sort = useSort(visible, 'name', CATALOG_COLUMNS, byModelId);
  // Id of the model whose benchmark is in flight; the server serializes
  // benchmarks, so while one runs the others would only get a 409.
  const [benching, setBenching] = useState<number | null>(null);
  // #119: model whose re-detect is in flight (the button shows the wait and
  // cannot double-fire; a re-detect probes the engine, so it can take seconds).
  const [redetecting, setRedetecting] = useState<number | null>(null);
  // #132: the model whose "Report wrong detection" dialog is open — keyed by
  // id like the drawer, so the dialog always reads the LIVE row (a re-detect
  // that lands while it is open updates what it shows).
  const [reportForId, setReportForId] = useState<number | null>(null);
  const reportModel =
    reportForId === null ? null : (rows ?? []).find((m) => m.id === reportForId) ?? null;
  // Model whose price calculator dialog is open.
  const [calcFor, setCalcFor] = useState<CatalogModel | null>(null);
  // #53: the expand-swap rows are gone — rows never change height. Editing
  // happens in a side drawer, keyed by model id so the drawer always renders
  // the LIVE row (a PATCH merge lands through `rows`), and closes itself
  // when the row disappears (deleted mid-flight).
  const [drawerModelId, setDrawerModelId] = useState<number | null>(null);
  const drawerModel =
    drawerModelId === null ? null : (rows ?? []).find((m) => m.id === drawerModelId) ?? null;
  // Model groups: the list drives the groups section AND the per-row group
  // badge (a model belongs to at most one group — the store rejects a
  // second membership with 409).
  const groups = useLoad(() => api.groups().then((r) => r.groups), []);
  // Group whose details drawer is open; looked up from the fresh list so a
  // reload never edits a stale copy (same rule as the model drawer).
  const [drawerGroupId, setDrawerGroupId] = useState<number | null>(null);
  const drawerGroup =
    drawerGroupId === null ? null : (groups.data ?? []).find((g) => g.id === drawerGroupId) ?? null;
  // Synthetic (federation-materialized) backends: base_url peer://… or
  // hub://…. Their model rows mirror another instance's catalog, so every
  // field is read-only here; the kill switches are the peer/backend disable
  // in the Servers section.
  const backends = useLoad(() => api.backends().then((r) => r.backends), []);
  const fedRole = useLoad(() => api.fedRole(), []);
  // The allowlist picker names USERS (ticket #21): a spoke may use a model
  // when its owner is listed, so the list is accounts, not spokes.
  const users = useLoad(() => api.users().then((r) => r.users), []);
  // #116: a borrowed row's allowlist names PEERS instead — the hub's own
  // spoke registrations (names local to this hub; usernames never enter
  // federation visibility). Hub role only: a spoke/standalone box has no
  // peer rows to pick and the door is closed there anyway.
  const fedIsHub = fedRole.data?.role === 'hub';
  const peers = useLoad(
    () => (fedIsHub ? api.adminPeers().then((r) => r.peers) : Promise.resolve([])),
    [fedIsHub],
  );
  const syntheticBackends = useMemo(
    () => (backends.data ?? []).filter((b) => isSyntheticBackendUrl(b.base_url)),
    [backends.data],
  );
  const syntheticBackendIds = useMemo(
    () => new Set(syntheticBackends.map((b) => b.id)),
    [syntheticBackends],
  );
  // The Backend column's owner sub-line (#144): ownership rides the backend
  // (model rows have no owner of their own), and both lists the join needs
  // are already loaded for the allowlist pickers — no new endpoint.
  const backendById = useMemo(() => {
    const m = new Map<number, Backend>();
    for (const b of backends.data ?? []) m.set(b.id, b);
    return m;
  }, [backends.data]);
  const userNames = useMemo(() => {
    const m = new Map<number, string>();
    for (const u of users.data ?? []) m.set(u.id, u.display_name || u.username);
    return m;
  }, [users.data]);
  const syntheticBackendNames = useMemo(
    () => new Set(syntheticBackends.map((b) => b.name)),
    [syntheticBackends],
  );
  // #116: the hub-side synthetic backends — base_url peer://… (borrowed from
  // spokes). On a hub these are the borrowed rows' homes: the spoke-side
  // forms (hub://c…, peer://c….…) never exist here, and the hub admin's door
  // (fed_visibility / visibility / enabled, server-enforced) opens on their
  // rows. Empty until the backend list lands → hubBorrowed fails closed.
  const peerBackendIds = useMemo(
    () =>
      new Set(
        syntheticBackends.filter((b) => b.base_url.startsWith('peer://')).map((b) => b.id),
      ),
    [syntheticBackends],
  );
  // #59: rows whose provider re-pushed changed prices — the table badges
  // them and this count banner points at the drawers that hold the decision.
  const pendingPriceCount = useMemo(
    () => (rows ?? []).filter((m) => m.price_pending).length,
    [rows],
  );
  const knownBackendIds = useMemo(
    () => new Set((backends.data ?? []).map((b) => b.id)),
    [backends.data],
  );
  // Two predicates, kept apart (scan2 ocr round): isSynthetic is the truth
  // about the backend (drives the `federation` badge and the "managed by
  // the peer" copy — a local backend the snapshot has never seen must not
  // be labelled federation). isLocked is the fail-closed EDIT gate: until
  // the backend list is in (or once it has failed outright), every row is
  // locked, and a backend_id the list does not know is locked too — a peer
  // materialized after this page loaded is absent from the snapshot, and
  // its rows must not flash fully editable while the revalidation below
  // lands (scan2 #41). Locking a local row for a beat is the safe error.
  const isSynthetic = (m: CatalogModel) => syntheticBackendIds.has(m.backend_id);
  // #116: a hub-side borrowed row — the rows whose door is open (Share /
  // Visibility / Enabled). Fails closed with the backend list (unknown
  // backend → isLocked stays, no door).
  const hubBorrowed = (m: CatalogModel) => fedIsHub === true && peerBackendIds.has(m.backend_id);
  const isLocked = (m: CatalogModel) =>
    backends.data === null || !knownBackendIds.has(m.backend_id) || isSynthetic(m);
  // Honest read-only copy: only true synthetic rows are peer-managed; an
  // unknown-backend lock says what it actually is. The drawer shows this as
  // a visible banner (#53: locked rows explain their lock, never silently
  // disable). #116: on a hub-side borrowed row the lock is partial — the
  // provider owns the model data, the admin owns Share/Visibility/Enabled.
  const lockTitle = (m: CatalogModel) => {
    if (!isSynthetic(m)) {
      return 'Backend not in the loaded list — editing stays locked until the backend list catches up';
    }
    if (hubBorrowed(m)) {
      return 'Borrowed from a peer — the provider owns the model data; Share, Visibility and Enabled are yours';
    }
    return 'Managed by the peer — to stop serving this model, disable the peer in the Servers section';
  };
  // The lock is computed from the backend list, so the list must not go
  // stale under the model table: any models.reload() can surface rows for
  // backends created since the last snapshot. Revalidate — but only when a
  // row actually references an unknown backend (scan2 ocr round): the
  // first model list lands right after the backends load, so an
  // unconditional reload just duplicates that request on every mount.
  useEffect(() => {
    if (models.data === null || backends.data === null) return;
    if (models.data.every((m) => knownBackendIds.has(m.backend_id))) return;
    backends.reload();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [models.data]);
  const [showGroupAdd, setShowGroupAdd] = useState(false);
  // Id of the group whose member editor is open; the group itself is looked
  // up from the fresh list so a reload never edits a stale copy.
  const [editGroupId, setEditGroupId] = useState<number | null>(null);
  const groupOf = useMemo(() => {
    const map = new Map<number, string>();
    for (const g of groups.data ?? []) {
      for (const mem of g.members) map.set(mem.model_id, g.name);
    }
    return map;
  }, [groups.data]);
  const editGroup =
    editGroupId === null
      ? null
      : (groups.data ?? []).find((g) => g.id === editGroupId) ?? null;
  // Models claimed by another group: one group per model, so the member
  // picker must not offer these.
  const takenModelIds = useMemo(() => {
    const set = new Set<number>();
    for (const g of groups.data ?? []) {
      if (g.id === editGroupId) continue;
      for (const mem of g.members) set.add(mem.model_id);
    }
    return set;
  }, [groups.data, editGroupId]);

  const patch = async (id: number, p: ModelPatch): Promise<boolean> => {
    try {
      const updated = await api.patchModel(id, p);
      // Hold the confirmed edit against the poll's resets (pendingEdits):
      // accumulate the patched field names so a stale list cannot revert them,
      // and reconcile only those over the fresh row so the health stamp survives
      // (#144 review). heldAt restarts on every edit — the TTL counts from the
      // LAST confirmed PATCH, so rapid successive edits stay protected.
      setPendingEdits((prev) => {
        const held = prev.get(id);
        const keys = [
          ...new Set([...(held?.keys ?? []), ...(Object.keys(p) as PatchableKey[])]),
        ];
        const next = new Map(prev);
        next.set(id, { row: updated, keys, heldAt: Date.now() });
        return next;
      });
      // Spread onto the existing row: the PATCH answer is the raw store row
      // (no health stamp), so the merge must KEEP the row's online/draining
      // instead of dropping the badge until the next list poll (#144).
      setRows((prev) => (prev ?? []).map((m) => (m.id === id ? { ...m, ...updated } : m)));
      // A rename or an enabled flip must also refresh the groups payload:
      // the group chips and the member editor render model names and
      // model_enabled state from its member rows.
      if (p.name !== undefined || p.enabled !== undefined) groups.reload();
      return true;
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
      models.reload();
      return false;
    }
  };

  // Timed generation + prefill upstream; the request can take minutes.
  const benchmark = async (m: CatalogModel) => {
    setBenching(m.id);
    try {
      const r = await api.benchmarkModel(m.id);
      if (r.bench_pp_tok_per_s) {
        toast.push(
          'success',
          `Benchmark: TG ${r.bench_tok_per_s.toFixed(1)} · PP ${r.bench_pp_tok_per_s.toFixed(0)} tok/s`,
        );
      } else {
        toast.push(
          'error',
          `Benchmark: TG ${r.bench_tok_per_s.toFixed(1)} tok/s (PP failed: ${r.pp_error ?? 'unknown'})`,
        );
      }
      models.reload();
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setBenching(null);
    }
  };

  // Re-detect (#119): re-seed this row's declared modalities from the
  // engine's current /v1/models entry (engine fields → pinned heuristics →
  // text/text) and reset the source to 'auto'. The one-click fix for an
  // engine that advertises wrong; a backend that no longer offers the row
  // answers 400 and the stored values stay untouched.
  const redetect = async (m: CatalogModel) => {
    setRedetecting(m.id);
    try {
      const upd = await api.redetectModel(m.id);
      toast.push(
        'success',
        `Re-detected “${m.name}”: in ${upd.input_modalities.join(', ')} · out ${upd.output_modalities.join(', ')}`,
      );
      // Re-detect re-seeded the modality pair server-side: release any held
      // modality edit so the fresh list's values flow through instead of being
      // pinned over the re-detect for the TTL (#144 review, ocr round 2 #9).
      setPendingEdits((prev) =>
        releasePendingKeys(prev, m.id, ['input_modalities', 'output_modalities']),
      );
      models.reload();
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setRedetecting(null);
    }
  };

  const remove = async (m: CatalogModel) => {
    try {
      await api.deleteModel(m.id);
      toast.push('success', `Deleted “${m.name}”.`);
      models.reload();
      // Deleting a member row silently drops its group membership
      // server-side: the badges and the member chips must follow.
      groups.reload();
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    }
  };

  // A group write re-applies member visibility server-side (membership: join
  // → internal, leave → public; expose → members public; delete: members
  // released → public). Release any held visibility edit on the affected rows
  // so the group-driven change flows through instead of being pinned over it
  // for the TTL — the same server-wins rule re-detect and price accept follow
  // (#144 review, ocr round 3). releasePendingKeys is a per-id no-op when the
  // row holds no visibility edit, so this is cheap when nothing is held.
  const releaseMemberVisibility = (ids: Iterable<number>) =>
    setPendingEdits((prev) => {
      let next = prev;
      for (const id of ids) next = releasePendingKeys(next, id, ['visibility']);
      return next;
    });

  // Group membership flips member visibility (join → internal, leave →
  // public), so membership changes reload the model table too; name/enable
  // edits touch only the group row.
  const patchGroup = async (g: ModelGroup, p: GroupPatch): Promise<boolean> => {
    try {
      await api.patchGroup(g.id, p);
      toast.push('success', groupPatchToast(g.name, p));
      // Membership writes and bare expose flips re-apply the visibility rule
      // server-side (join → internal, leave → public; exposed pool → public
      // members), so the model table must follow — otherwise its Visibility
      // column keeps showing the pre-patch values until some unrelated
      // reload. Success only: a failed PATCH changed nothing server-side. The
      // door rewrote member visibility — release any held edit on the affected
      // rows (the group's old members plus the new list) so the group-driven
      // value flows through instead of being pinned (#144 review, ocr round 3).
      if (p.members !== undefined || p.expose_members !== undefined) {
        const ids = new Set<number>(g.members.map((m) => m.model_id));
        for (const m of p.members ?? []) ids.add(m.model_id);
        releaseMemberVisibility(ids);
        models.reload();
      }
      return true;
    } catch (e: unknown) {
      // e.g. enabling an empty group → 409; the reload reverts the toggle.
      toast.push('error', errMsg(e));
      return false;
    } finally {
      // groups reloads even on failure: the optimistic toggle must revert to
      // what the server actually holds.
      groups.reload();
    }
  };

  const removeGroup = async (g: ModelGroup) => {
    try {
      await api.deleteGroup(g.id);
      toast.push('success', `Deleted group “${g.name}”.`);
    } catch (e: unknown) {
      // The group survives a failed delete: reloading would clobber mid-edit
      // table values for nothing, and closing the editor would lie about it.
      toast.push('error', errMsg(e));
      return;
    }
    // Deleting a group releases its members (visibility flips back), so the
    // model table follows as well — and any held visibility edit on those rows
    // is released so the flip flows through instead of being pinned for the
    // TTL (#144 review, ocr round 3).
    releaseMemberVisibility(g.members.map((m) => m.model_id));
    groups.reload();
    models.reload();
    // If the members editor was open on this group, close it: editGroup
    // would resolve to null after the reload and the modal would silently
    // vanish instead.
    if (editGroupId === g.id) setEditGroupId(null);
  };

  return (
    <div className="page">
      <div className="page-head">
        <h2>Model catalog</h2>
      </div>

      {/* Visibility and Share sit side by side and read as duplicates without
          this: one is local visibility, the other federation sharing. The
          drawer rows carry the per-value detail; this line only draws the
          contrast so the two switches stop looking alike. */}
      <p className="dim">
        <b>Visibility</b> and <b>Share</b> are independent: Visibility is who can see a
        model <em>on this relay</em> (<code>public</code> = listed on <code>/v1/models</code>{' '}
        and the dashboard; <code>internal</code> = hidden from the catalog but still directly
        requestable); Share is who can use it <em>in the federation</em> (<code>local</code> =
        not shared; <code>allowlist</code> = the selected users’ relays; <code>owner only</code>
        = the backend owner’s relays; <code>all</code> = the hub and every peer).
      </p>

      {/* Auxiliary loads fail visibly, and each degrades honestly: no
          backend list → every row stays locked; no role → Share
          controls hidden; no users → the allowlist picker shows the error
          instead of an empty list. */}
      {backends.error ? (
        backends.data ? (
          // The background revalidation can fail while the old snapshot is
          // still on screen: the lock follows that snapshot, so say so —
          // "federation state unknown / rows locked" would promise a
          // fail-closed state that is not in effect (scan2 ocr round, the
          // #41 two-case pattern). Retry affordance so the stale state is
          // escapable before the next models.reload().
          <Banner kind="info">
            Backend list refresh failed — locks follow the last loaded list. {backends.error}{' '}
            <button className="btn small" onClick={() => backends.reload()}>
              Retry
            </button>
          </Banner>
        ) : (
          <Banner>Backend list unavailable — model rows stay locked (federation state unknown): {backends.error}</Banner>
        )
      ) : null}
      {fedRole.error && (
        <Banner>Federation role unavailable — Share controls hidden: {fedRole.error}</Banner>
      )}
      {users.error && (
        <Banner>User list unavailable — allowlist editing disabled: {users.error}</Banner>
      )}

      {models.loading && !models.data ? (
        <Loading />
      ) : models.error && (!rows || rows.length === 0) ? (
        <Banner>{models.error}</Banner>
      ) : !rows || rows.length === 0 ? (
        <section className="panel">
          <Empty label="No models in the catalog. Add a backend and sync its models." />
        </section>
      ) : (
        <section className="panel">
          {/* A failed refetch must not wipe the retained catalog (ticket #140,
              the groups section's contract and the backends.error two-case
              pattern above): useLoad keeps `data` across a failed reload, so
              the error rides as a banner above the rows with a retry; only
              the no-data case replaces the panel. */}
          {models.error && (
            <Banner>
              Refresh failed — showing the last loaded catalog: {models.error}{' '}
              <button className="btn small" onClick={() => models.reload()}>
                Retry
              </button>
            </Banner>
          )}
          {pendingPriceCount > 0 && (
            <Banner kind="info">
              {pendingPriceCount} materialized model{pendingPriceCount === 1 ? ' awaits' : 's await'}{' '}
              price acceptance from the provider — serving and sharing stay off until you accept it
              in the model’s drawer.
            </Banner>
          )}
          {/* #190: the filter and the row count sit in the panel head, above
              the table — on a hub that materializes a peer model per row the
              catalog is a scroll-and-scan page, so the count says how many of
              what is on screen the filter kept. The count is derived from the
              merged rows on every render, so a poll that changes M changes
              the line with it. */}
          <div className="panel-head catalog-head">
            <div className="catalog-filter">
              <label className="field">
                <span className="field-label">Filter</span>
                <input
                  className="input"
                  type="search"
                  value={query}
                  placeholder="name, alias, backend or upstream"
                  aria-label="Filter the model catalog by name, alias, backend or upstream model"
                  onChange={(e) => setQuery(e.target.value)}
                />
              </label>
              {query !== '' && (
                <button
                  className="btn small"
                  onClick={() => setQuery('')}
                  title="clear the catalog filter"
                >
                  Clear filter
                </button>
              )}
            </div>
            <p className="dim catalog-count" role="status">
              {catalogCountLine(visible.length, (rows ?? []).length, query)}
            </p>
          </div>
          {/* Scan layer (#53): one row per model, constant height — nothing
              expands here. Owner rounds: the whole row opens the drawer
              (interactive cells stopPropagation) and the name itself is
              the focusable keyboard/AT trigger, so every trigger lives
              in the left region the drawer never covers — no separate
              Details button (owner round 3: redundant with row click).
              Share moved out of the table into its drawer row; the
              summary line carries the rest. */}
          <div className="table-scroll table-wrap">
            <table>
              <caption className="visually-hidden">Model catalog</caption>
              <thead>
                <tr>
                  <SortHeader sort={sort} colKey="name" label="Model" />
                  <th
                    scope="col"
                    className="col-owner"
                    title="The backend serving this model (federation rows name the peer) and the user who owns it — ownership rides the backend; model rows have no owner of their own"
                  >
                    Backend
                  </th>
                  {/* No shed class on purpose (#144): at narrow widths the
                      table sheds owner/access/summary, but health is THE
                      operational column — it stays visible. */}
                  <th
                    scope="col"
                    title="The engine's last-known health — the same verdict the user-facing Models page shows. Draining: no new sessions, running ones finish."
                  >
                    Status
                  </th>
                  <SortHeader sort={sort} colKey="enabled" label="Enabled" />
                  <th
                    scope="col"
                    className="col-access"
                    title="Read-only at a glance — visibility (who can see it here) and share (who can use it in the federation). Both are edited in the drawer."
                  >
                    Access
                  </th>
                  <th scope="col" className="col-metrics">Summary</th>
                </tr>
              </thead>
              <tbody>
                {sort.rows.map((m) => (
                  // Whole-row click opens the drawer. Keyboard/AT access
                  // stays on the name button (a focusable <tr> with role
                  // games inside a data table is worse for screen readers
                  // than one plain button; Enter on the button fires a
                  // click that bubbles to this handler too).
                  <tr key={m.id} className="row-click" onClick={() => setDrawerModelId(m.id)}>
                    <td className="model-name">
                      <button
                        type="button"
                        className="model-name-link mono"
                        title="Open details"
                        onClick={() => setDrawerModelId(m.id)}
                      >
                        {m.name}
                      </button>
                      {groupOf.has(m.id) && (
                        <span className="tag" title={`Member of group “${groupOf.get(m.id)}”`}>
                          group:{groupOf.get(m.id)}
                        </span>
                      )}
                      {isSynthetic(m) && (
                        <span
                          className="badge fed"
                          title="Materialized from a federation peer — this row mirrors the peer’s catalog"
                        >
                          federation
                        </span>
                      )}
                      {/* Price gate (#59, #124): the provider's prices for this
                          row await review — first materialization included —
                          and serving stays off until they are accepted. */}
                      {m.price_pending && (
                        <span
                          className="badge warn"
                          title="The provider's prices for this model await your acceptance — serving is disabled until you accept them in the drawer"
                        >
                          price review
                        </span>
                      )}
                      {/* Alias tag (#52): the second name this row answers
                          to. On federation rows it starts as the peer wire
                          name — showing it here is the point (it is the name
                          old clients still request). */}
                      {m.alias && (
                        <span
                          className="tag mono"
                          title="Local alias — a second name clients can request this model by"
                        >
                          alias:{m.alias}
                        </span>
                      )}
                    </td>
                    <BackendCell m={m} synthetic={isSynthetic(m)} backendById={backendById} userNames={userNames} />
                    {/* Status (#144): the shared health verdict — absence
                        (bundle/server version skew) dashes, never claims
                        offline (the user page's rule, #112). */}
                    <td>
                      {m.online === undefined ? (
                        <span className="dim">—</span>
                      ) : (
                        <ModelStatusBadges online={m.online} draining={m.draining === true} />
                      )}
                    </td>
                    {/* The toggle cell stops propagation: flipping Enabled
                        must never pop the drawer open (row-click rule). */}
                    <td
                      onClick={(e) => {
                        // Read-only rows (locked, not hub-borrowed) render a
                        // plain span — nothing to flip, so let the click
                        // bubble and the row still opens the drawer (#141).
                        if (!(isLocked(m) && !hubBorrowed(m))) e.stopPropagation();
                      }}
                    >
                      {/* #116: the Enabled toggle is the hub admin's "I do not
                          want this model on my hub" switch — it renders on
                          borrowed rows too (durable: the materializer no
                          longer re-enables behind the admin). */}
                      {isLocked(m) && !hubBorrowed(m) ? (
                        <span className="dim" title={lockTitle(m)}>
                          {m.enabled ? 'on' : 'off'}
                        </span>
                      ) : (
                        <Toggle
                          checked={m.enabled}
                          ariaLabel={`Enable ${m.name}`}
                          onChange={(v) => patch(m.id, { enabled: v })}
                        />
                      )}
                    </td>
                    <td className="col-access">
                      {/* Read-only indicators (owner final round): the two
                          sharing states at a glance, without opening the
                          drawer — editing stays in the drawer rows. Plain
                          spans, so clicks bubble and the row still opens
                          the drawer; muted .tag styling so they don't
                          compete with the group/federation badges. */}
                      <span className="tag" title="Visibility — who can see it on this relay (edit in the drawer)">
                        {m.visibility}
                      </span>
                      {/* #105: a materialized row's stored fed_visibility used
                          to be inert (never written) — printing it lied, so
                          borrowed rows carried no share tag. #116 made it
                          REAL on the hub: the materializer now writes 'all'
                          and the admin's door edits it, so hub-side borrowed
                          rows print the label again. A spoke-side borrowed
                          row keeps no tag: there the stored value is still
                          not what happens (a spoke never re-advertises). */}
                      {(!isSynthetic(m) || hubBorrowed(m)) && (
                        <span className="tag" title="Federation sharing — who can use it (edit in the drawer)">
                          {FED_VISIBILITY_LABELS[m.fed_visibility]}
                        </span>
                      )}
                    </td>
                    <td className="col-metrics">
                      {/* Read-only summary (one constant-height line);
                          clicking it opens the drawer like the row does. */}
                      <button
                        type="button"
                        className="model-summary"
                        title={`${currency ? `${currency}/1M` : 'Prices per 1M'} · context in tokens · speeds in tok/s · streams = max parallel · busy = threshold % · ${speedTooltip(m, isSynthetic(m))}`}
                        aria-label={`Summary of ${m.name} — open details`}
                        onClick={() => setDrawerModelId(m.id)}
                      >
                        in {microToPerM(m.price_in)} · out {microToPerM(m.price_out)} · cache{' '}
                        {microToPerM(m.price_cache_read)}/{microToPerM(m.price_cache_write)} · ctx{' '}
                        {m.context_length} · {speedLabel(m, isSynthetic(m))} ·{' '}
                        streams {m.concurrency_limit} · busy {m.busy_threshold_pct}%
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}

      <section className="panel">
        <div className="panel-head">
          <h3>Model groups</h3>
          <button className="btn small primary" onClick={() => setShowGroupAdd(true)}>
            + New group
          </button>
        </div>
        {groups.loading && !groups.data ? (
          <Loading />
        ) : groups.data && groups.data.length > 0 ? (
          <>
            {/* A background refetch failure (groups.reload also fires from
                unrelated paths: model rename/enable patches, group delete)
                must not wipe a good table — the error rides as a banner
                above the rows; only the no-data case replaces the panel. */}
            {groups.error && <Banner>{groups.error}</Banner>}
            <div className="table-scroll">
              <table>
                <caption className="visually-hidden">Model groups</caption>
                <thead>
                  <tr>
                    <th scope="col">Group</th>
                    <th scope="col">Members</th>
                    <th scope="col">Enabled</th>
                    <th scope="col" title="Provider pool (ticket #31): on, the members stay public beside the pool name, each billed at its own price; off (default), only the group name is public. The drawer spells it out.">
                      Pool mode
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {groups.data.map((g) => {
                    const unhealthy = g.members.map(memberHealthTags).filter(Boolean);
                    return (
                      // Same row-click contract as the model table: the
                      // row opens the group drawer, toggle cells stop it.
                      <tr key={g.id} className="row-click" onClick={() => setDrawerGroupId(g.id)}>
                        <td>
                          <button
                            type="button"
                            className="model-name-link mono"
                            title="Open details"
                            onClick={() => setDrawerGroupId(g.id)}
                          >
                            {g.name}
                          </button>
                          {!g.enabled && <span className="tag">disabled</span>}
                          {/* #145: the held verdict is the actionable one —
                              it rides the row with the problem as tooltip;
                              the drawer carries the full verdict either way. */}
                          {g.publish && !g.publish.published && (
                            <span className="tag warn" title={g.publish.problem}>
                              publish held
                            </span>
                          )}
                        </td>
                        <td>
                          {g.members.length === 0 ? (
                            <span className="dim">no members</span>
                          ) : (
                            <span
                              title={g.members
                                .map(
                                  (mem) =>
                                    `${mem.model_name} @ ${mem.backend_name} · weight ${fmtWeight(mem.weight)} · position ${mem.position}`,
                                )
                                .join('\n')}
                            >
                              {g.members.length} member{g.members.length === 1 ? '' : 's'}
                            </span>
                          )}
                          {unhealthy.length > 0 && (
                            <span className="tag warn">{unhealthy.join(', ')}</span>
                          )}
                        </td>
                        <td
                          onClick={(e) => {
                            // Review #53: a memberless group's Enabled toggle is
                            // disabled — nothing to flip, so let the click bubble
                            // to the row handler (opens the drawer) instead of
                            // swallowing it. Actionable toggles still stop here.
                            if (g.enabled || g.members.length > 0) e.stopPropagation();
                          }}
                        >
                          <span title="Disabled groups are not advertised on /v1/models; enabling needs ≥1 member">
                            <Toggle
                              checked={g.enabled}
                              ariaLabel={`Enable group ${g.name}`}
                              // A memberless group cannot be enabled (the store 409s) —
                              // spare the round-trip. Disabling is always allowed.
                              disabled={!g.enabled && g.members.length === 0}
                              onChange={(v) => patchGroup(g, { enabled: v })}
                            />
                          </span>
                        </td>
                        <td onClick={(e) => e.stopPropagation()}>
                          <Toggle
                            checked={g.expose_members}
                            ariaLabel={`Expose members of group ${g.name}`}
                            onChange={(v) => patchGroup(g, { expose_members: v })}
                          />
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          </>
        ) : groups.error ? (
          <Banner>{groups.error}</Banner>
        ) : (
          <Empty label="No model groups. A group pools several model rows under one public name; sessions spread across members and stay pinned to one." />
        )}
      </section>

      {drawerModel && (
        <ModelDrawer
          m={drawerModel}
          currency={currency}
          locked={isLocked(drawerModel)}
          synthetic={isSynthetic(drawerModel)}
          hubBorrowed={hubBorrowed(drawerModel)}
          lockReason={lockTitle(drawerModel)}
          groupName={groupOf.get(drawerModel.id)}
          fedRole={fedRole.data?.role}
          users={users.data}
          usersLoading={users.loading}
          usersError={users.error}
          peers={peers.data}
          peersLoading={peers.loading}
          peersError={peers.error}
          benching={benching}
          redetecting={redetecting}
          patch={patch}
          onBenchmark={benchmark}
          onRedetect={redetect}
          onReport={(m) => setReportForId(m.id)}
          onCalc={setCalcFor}
          onDelete={remove}
          onPriceDecided={() => {
            // A price accept applied the provider's proposal server-side:
            // release any held price edit so the fresh list's values flow
            // through instead of being pinned over the accept for the TTL
            // (#144 review, ocr round 2 #9). The drawer's model is the one
            // whose prices were just decided.
            const dm = drawerModel;
            if (dm !== null) {
              setPendingEdits((prev) => releasePendingKeys(prev, dm.id, PRICE_KEYS));
            }
            models.reload();
          }}
          onClose={() => setDrawerModelId(null)}
        />
      )}

      {reportModel && (
        <RawEntryModal m={reportModel} onClose={() => setReportForId(null)} />
      )}

      {drawerGroup && (
        <GroupDrawer
          g={drawerGroup}
          synthetic={syntheticBackendNames}
          fedRole={fedRole.data?.role}
          onPatch={(p) => patchGroup(drawerGroup, p)}
          onEditMembers={() => setEditGroupId(drawerGroup.id)}
          onDelete={removeGroup}
          onClose={() => setDrawerGroupId(null)}
        />
      )}

      {showGroupAdd && (
        <GroupCreateModal
          onClose={() => setShowGroupAdd(false)}
          onCreated={(name) => {
            toast.push('success', `Group “${name}” created — add members first, then flip its Enabled toggle.`);
            setShowGroupAdd(false);
            groups.reload();
          }}
        />
      )}

      {editGroup && (
        <GroupMembersModal
          group={editGroup}
          models={rows ?? []}
          taken={takenModelIds}
          synthetic={syntheticBackendNames}
          onClose={() => setEditGroupId(null)}
          onPatch={(p) => patchGroup(editGroup, p)}
          onSaved={() => {
            // patchGroup already toasted and reloaded both tables (members
            // re-apply visibility), so the modal only needs to close.
            setEditGroupId(null);
          }}
        />
      )}

      {calcFor && (
        <PriceCalcModal
          model={calcFor}
          currency={currency}
          onClose={() => setCalcFor(null)}
          onApply={async (prices) => {
            if (await patch(calcFor.id, prices)) {
              toast.push('success', `Prices updated for “${calcFor.name}”.`);
              setCalcFor(null);
            }
          }}
        />
      )}
    </div>
  );
}

// ---------- price-change approval gate (#59) ----------

const PRICE_LABELS = ['Input', 'Output', 'Cache read', 'Cache write'] as const;

function pricePairs(m: CatalogModel): [string, number, number | null | undefined][] {
  return [
    [PRICE_LABELS[0], m.price_in, m.pending_price_in],
    [PRICE_LABELS[1], m.price_out, m.pending_price_out],
    [PRICE_LABELS[2], m.price_cache_read, m.pending_price_cache_read],
    [PRICE_LABELS[3], m.price_cache_write, m.pending_price_cache_write],
  ];
}

/** The default announcement text the accept checkbox prefills (editable
 *  pre-save). Mirrors the server's generated default (#124: a birth accept
 *  — old == new — announces a new arrival, not a change), so a scripted
 *  {"notify":true} accept and a UI accept announce the same way. */
function priceNoticeDefaults(m: CatalogModel, currency: string) {
  const unit = currency ? `${currency} per 1M tokens` : 'per 1M tokens';
  const pairs = pricePairs(m);
  if (priceIsBirth(m)) {
    const body =
      `The provider of ${m.name} now shares it on this relay; the accepted prices are now in effect (${unit}):\n` +
      pairs.map(([label, , nw]) => `  ${label.toLowerCase()}: ${microToPerM(nw ?? 0)}`).join('\n');
    return { title: `Now serving: ${m.name}`, body };
  }
  const body =
    `The provider of ${m.name} changed its prices and the new prices are now in effect (${unit}):\n` +
    pairs
      .map(([label, old, nw]) => `  ${label.toLowerCase()}: ${microToPerM(old)} -> ${microToPerM(nw ?? 0)}`)
      .join('\n');
  return { title: `Price change: ${m.name}`, body };
}

/** A birth-gated row (#124): the proposal equals the stored prices (the
 *  frame's proposal was written to BOTH column sets), so accepting applies
 *  nothing new — it just lifts the flag. A change-gated row always has
 *  pending ≠ stored (the gate only fires on a difference). */
function priceIsBirth(m: CatalogModel): boolean {
  return pricePairs(m).every(([, old, nw]) => nw != null && nw === old);
}

/**
 * The drawer's decision panel for a gated row (#59, #124): the price table
 * and ACCEPT (optionally announcing via a #51 notice whose default text is
 * prefilled editable). There is no REJECT (#124 Decision 3 — the hub admin
 * does not decide provider costs): leaving the row gated IS the no. Renders
 * only while price_pending; unlike the field rows it is actionable even on
 * a locked (synthetic) row, because the decision is exactly the admin's.
 */
function PriceGateSection({
  m,
  currency,
  onDecided,
}: {
  m: CatalogModel;
  currency: string;
  onDecided: () => void;
}) {
  const toast = useToast();
  const priceGate = usePriceGate();
  const [busy, setBusy] = useState(false);
  const [notify, setNotify] = useState(false);
  const birth = priceIsBirth(m);
  const defaults = priceNoticeDefaults(m, currency);
  const [title, setTitle] = useState(defaults.title);
  const [body, setBody] = useState(defaults.body);
  // Re-prefill when the prefilled TEXT changes: a newer proposal landing
  // while the drawer is open, a currency switch, or a birth<->change flip
  // (the pending AND stored prices feed the wording itself). The old
  // proposal-only key left the previous notice body standing next to
  // recomputed defaults, quoting stale amounts (#258). The deps are the
  // strings being written, so equal text never clobbers an admin's edit.
  useEffect(() => {
    setTitle(defaults.title);
    setBody(defaults.body);
  }, [defaults.title, defaults.body]);
  const hasProposal = m.pending_price_in != null;
  const accept = async () => {
    setBusy(true);
    try {
      const r = await api.acceptModelPrice(m.id, notify ? { notify: true, title, body } : {});
      if (r.notice_error) toast.push('error', r.notice_error);
      else if (birth) toast.push('success', `Prices accepted for “${m.name}” — now serving.`);
      else toast.push('success', `Price change accepted for “${m.name}” — serving restored.`);
      onDecided();
      priceGate.refresh(); // the global banner drops with the accept
    } catch (e: unknown) {
      toast.push('error', errMsg(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="price-gate">
      <p className="price-gate-head">
        {birth ? (
          <>
            <b>A borrowed model awaits price acceptance.</b> Serving stays off — and the row is
            not shared on — until you accept the provider’s prices.
          </>
        ) : (
          <>
            <b>The provider changed this model’s prices.</b> Serving is disabled until you
            accept the new ones — leaving it gated is your no.
          </>
        )}
      </p>
      {hasProposal ? (
        <>
          <div className="drawer-grid">
            <span />
            <span className="dim">{birth ? 'proposed' : 'current → proposed'}</span>
            {pricePairs(m).map(([label, old, nw]) => (
              <Fragment key={label}>
                <span>{label}</span>
                <span className="mono">
                  {birth ? microToPerM(nw ?? 0) : `${microToPerM(old)} → ${microToPerM(nw ?? 0)}`}
                </span>
              </Fragment>
            ))}
          </div>
          <label className="price-gate-notify">
            <input
              type="checkbox"
              checked={notify}
              onChange={(e) => setNotify(e.target.checked)}
            />
            Notify users (posts an announcement banner)
          </label>
          {notify && (
            <div className="price-gate-notice">
              <input
                className="input"
                value={title}
                maxLength={200}
                aria-label="Price-change notice title"
                onChange={(e) => setTitle(e.target.value)}
              />
              <textarea
                className="input"
                rows={5}
                value={body}
                maxLength={4000}
                aria-label="Price-change notice body"
                onChange={(e) => setBody(e.target.value)}
              />
            </div>
          )}
          <div className="price-gate-actions">
            <button className="btn small primary" disabled={busy} onClick={accept}>
              Accept prices
            </button>
          </div>
        </>
      ) : (
        <p className="dim">
          No price proposal is pending on this row — it stays disabled until the provider
          re-pushes its prices.
        </p>
      )}
    </div>
  );
}

// #105 audit helpers — one flat formatter per speed concern, shared by the
// table summary and the drawer so the two renders cannot drift. A borrowed
// row's speeds are mirrored from the provider: bench_tok_per_s is omitempty
// on the wire (a provider without a benchmark publishes nothing → 0) and
// bench_pp_tok_per_s never crosses at all — a 0 on a synthetic row means
// "not published", never a measured zero, so it prints as an em-dash. Own
// rows keep today's 0-means-unset presentation.
function speedLabel(m: CatalogModel, synthetic: boolean): string {
  if (synthetic) {
    const tg = m.bench_tok_per_s ? m.bench_tok_per_s.toFixed(1) : '—';
    return `tg ${tg} · pp — tok/s`;
  }
  const tg = m.bench_tok_per_s ? m.bench_tok_per_s.toFixed(1) : '0';
  const pp = m.bench_pp_tok_per_s ? m.bench_pp_tok_per_s.toFixed(0) : '0';
  return `tg ${tg} · pp ${pp} tok/s`;
}

// #105 audit: the speed-summary tooltip — bench_at never crosses the wire, so
// no borrowed row ever benchmarks locally; the copy names the source.
function speedTooltip(m: CatalogModel, synthetic: boolean): string {
  if (synthetic) {
    return m.bench_tok_per_s
      ? 'tg mirrored from the provider · pp not shared'
      : 'tg not published · pp not shared';
  }
  return m.bench_at ? `benchmarked ${fmtDateTime(m.bench_at)}` : 'speeds set manually';
}

// #105 audit: the drawer's Speeds help — same split, same source naming.
function speedHelp(m: CatalogModel, synthetic: boolean): string {
  if (synthetic) {
    return 'tg mirrors the provider’s published speed (— = not published); pp (prompt-processing speed) is not shared across the federation.';
  }
  return m.bench_at
    ? `Benchmarked ${fmtDateTime(m.bench_at)} — editing a value overrides it manually.`
    : 'Manual values — run a benchmark to measure timed generation (TG) and prompt-processing (PP) speed.';
}

// #105 — the Share row's help, role-aware. #116 rewrote the hub copy: on a
// hub the stored fed_visibility is now the admin's OWN switch (born 'all' =
// inherit the provider, editable off/all/allowlist), so the help spells out
// the inherit semantics instead of the old "editing does nothing". A spoke
// keeps the read-only copy: a spoke never re-advertises a borrowed row and
// never serves it onward, and the stored value there is still inert. Own
// rows keep the role-neutral fedShareTitle.
function shareHelp(synthetic: boolean, role: string | undefined): string {
  if (synthetic) {
    if (role === 'spoke') {
      // #114 ocr: the stored-value explanation lives ONCE — two verbatim
      // copies drift on the next wording pass.
      const stored = 'The stored value is “off” by design — materialization never writes it';
      return `Who can use it in the federation — decided by the peer that provides this row. A spoke never re-advertises a borrowed row and never serves it onward: this relay only consumes it locally. ${stored} — and editing it here does nothing.`;
    }
    if (role === 'hub') {
      return 'Who can use it in the federation — decided by THIS hub: all = inherit the provider (the row exists only while the provider shares it, and while it does, this hub re-advertises it to its other spokes and serves their requests); off = this hub does not re-share it — LOCAL use is unaffected, that is Visibility; allowlist = only the checked spokes.';
    }
    return 'Who can use it in the federation — decided by the peer that provides this row.';
  }
  return fedShareTitle(role);
}

// #114 — the EFFECTIVE share value of a borrowed row on a SPOKE: a spoke
// never re-advertises, so the effective value is 'off · local only', and it
// stays read-only (the provider's catalog is the real switch there). #116
// retired the hub-side read-only twin: on a hub the stored fed_visibility is
// now the admin's own switch (born 'all' = inherit), so the hub renders the
// editable select instead.
function borrowedShareValue(): string {
  return 'off · local only';
}

// The borrowed-row Share select (#116): 'owner' is user-derived and never
// valid on a borrowed row — the server refuses it there, so the select
// never offers it.
const BORROWED_SHARES = FED_VISIBILITIES.filter((v) => v !== 'owner');

// #105 — the Share value: #116 hub-side borrowed rows get the editable
// select (off/all/allowlist, PATCH fed_visibility); locked rows print
// read-only (spoke-side synthetic → the effective value via
// borrowedShareValue, own or hub-side fail-closed lock → stored label);
// anything else prints the editable select. Flat helper keeps the JSX
// un-nested.
function shareValue(
  m: CatalogModel,
  locked: boolean,
  synthetic: boolean,
  role: string | undefined,
  patch: ModelPatchFn,
  hubBorrowed = false,
) {
  if (hubBorrowed) {
    return (
      <select
        className="input input-inline"
        value={m.fed_visibility}
        aria-label={`Federation sharing of ${m.name}`}
        onChange={(e) => safePatch(patch, m.id, { fed_visibility: e.target.value as FedVisibility })}
      >
        {BORROWED_SHARES.map((v) => (
          <option key={v} value={v}>
            {FED_VISIBILITY_LABELS[v]}
          </option>
        ))}
      </select>
    );
  }
  if (locked) {
    return synthetic && role === 'spoke'
      ? <span className="dim">{borrowedShareValue()}</span>
      : <span>{FED_VISIBILITY_LABELS[m.fed_visibility]}</span>;
  }
  return (
    <select
      className="input input-inline"
      value={m.fed_visibility}
      aria-label={`Federation sharing of ${m.name}`}
      onChange={(e) => safePatch(patch, m.id, { fed_visibility: e.target.value as FedVisibility })}
    >
      {FED_VISIBILITIES.map((v) => (
        <option key={v} value={v}>
          {FED_VISIBILITY_LABELS[v]}
        </option>
      ))}
    </select>
  );
}

// ---------- model details drawer ----------

/**
 * One drawer row per editable setting (#53), each with a VISIBLE one-line
 * helper. Every commit rides the page's single `patch` path (per-field PATCH,
 * revert-on-failure via reload, 409 semantics untouched). Locked rows render
 * read-only values and a banner that says WHY (synthetic → peer-managed;
 * unknown backend → waiting for the list) instead of silently disabling.
 */
function ModelDrawer({
  m,
  currency,
  locked,
  synthetic,
  hubBorrowed,
  lockReason,
  groupName,
  fedRole,
  users,
  usersLoading,
  usersError,
  peers,
  peersLoading,
  peersError,
  benching,
  redetecting,
  patch,
  onBenchmark,
  onRedetect,
  onReport,
  onCalc,
  onDelete,
  onPriceDecided,
  onClose,
}: {
  m: CatalogModel;
  currency: string;
  locked: boolean;
  synthetic: boolean;
  /** #116: hub-side borrowed row (peer:// backend on a hub) — the drawer
   *  opens Share (off/all/allowlist), Visibility and Enabled for it. */
  hubBorrowed: boolean;
  lockReason: string;
  groupName?: string;
  fedRole?: string;
  // Shape the picker consumes (the page loads /api/admin/users — AdminUser
  // rows are structurally this plus admin columns the picker never reads).
  users: { id: number; username: string; display_name?: string }[] | null;
  usersLoading: boolean;
  usersError: string | null;
  /** #116: this hub's peer registrations for the borrowed-row allowlist
   *  (hub role only; null until loaded). */
  peers: FedPeer[] | null;
  peersLoading: boolean;
  peersError: string | null;
  benching: number | null;
  /** #119: model id whose re-detect is in flight (button disabled + label). */
  redetecting: number | null;
  patch: ModelPatchFn;
  onBenchmark: (m: CatalogModel) => void;
  onRedetect: (m: CatalogModel) => void;
  /** #132: open the "Report wrong detection" dialog for this row. */
  onReport: (m: CatalogModel) => void;
  onCalc: (m: CatalogModel) => void;
  onDelete: (m: CatalogModel) => void;
  /** #59: a price decision landed — the page reloads so the badge, the
   *  count banner and the applied prices all follow at once. */
  onPriceDecided: () => void;
  onClose: () => void;
}) {
  return (
    <Drawer title={m.name} target={m.id} onClose={onClose}>
      {m.price_pending && (
        <PriceGateSection key={m.id} m={m} currency={currency} onDecided={onPriceDecided} />
      )}
      {locked && <Banner kind="info">{lockReason}</Banner>}
      <p className="dim drawer-meta">
        backend <b>{m.backend_name}</b> · upstream <span className="mono">{m.upstream_model}</span>
      </p>

      <DrawerRow label="Public name" help="The public name clients request this model by.">
        {locked ? (
          <span className="mono">{m.name}</span>
        ) : (
          <EditableText
            value={m.name}
            ariaLabel={`Public name of ${m.name}`}
            onCommit={(v) => patch(m.id, { name: v })}
          />
        )}
      </DrawerRow>

      {/* Alias (#52): the one field an admin owns even on a federation row
          (the server refuses every other field there, and the materializer
          leaves this one alone across re-pushes once it is no longer the
          peer wire name). So the edit gate here is NOT `locked` — that flag
          also covers synthetic rows — but only the fail-closed unknown-
          backend lock, where every row stays read-only until the backend
          list catches up. */}
      <DrawerRow
        label="Alias"
        help={
          synthetic
            ? 'A local second name clients can request this model by — routes and meters to this row, never listed on /v1/models. This row’s alias starts as the peer’s wire name; your own alias survives catalog re-pushes, and clearing hands the name back to the peer.'
            : 'A second, globally unique name clients can request this model by — routes and meters to this row, never listed on /v1/models. Empty = none.'
        }
      >
        {locked && !synthetic ? (
          <span className="mono">{m.alias || '—'}</span>
        ) : (
          <EditableText
            value={m.alias}
            allowEmpty
            placeholder="none"
            ariaLabel={`Alias of ${m.name}`}
            onCommit={(v) => patch(m.id, { alias: v })}
          />
        )}
      </DrawerRow>

      {/* #116: the Enabled switch on a borrowed row is the hub admin's "I do
          not want this model on my hub" control: off takes the row out of
          local use AND out of the federation (not advertised, not forwarded)
          and survives provider re-pushes — the materializer no longer
          re-enables what the admin disabled. */}
      {hubBorrowed && (
        <DrawerRow
          label="Enabled"
          help="Off takes this borrowed model off your hub: local users cannot use it, and this hub neither advertises it to the other spokes nor forwards requests for it. The provider’s re-pushes will not turn it back on."
        >
          <Toggle
            checked={m.enabled}
            ariaLabel={`Enable ${m.name}`}
            onChange={(v) => patch(m.id, { enabled: v })}
          />
        </DrawerRow>
      )}

      <DrawerRow
        label="Visibility"
        help={
          groupName
            ? `Member of group “${groupName}”: any later membership edit of the group forces members back to internal, so a manual “public” here is transient.`
            : 'Who can see it on this relay: public = listed on /v1/models and the dashboard; internal = hidden from the catalog but still directly requestable.'
        }
      >
        {/* #116: on a hub-side borrowed row visibility is admin-owned (the
            group-member use case: hide the row, expose it through a group
            name), so the read-only branch is the lock WITHOUT the borrowed
            door. */}
        {locked && !hubBorrowed ? (
          <span>{m.visibility}</span>
        ) : (
          <select
            className="input input-inline"
            value={m.visibility}
            aria-label={`Visibility of ${m.name}`}
            onChange={(e) => patch(m.id, { visibility: e.target.value as Visibility })}
          >
            {VISIBILITIES.map((v) => (
              <option key={v} value={v}>
                {v}
              </option>
            ))}
          </select>
        )}
      </DrawerRow>

      {/* Share lives here now (owner round): the table dropped its Share
          column, so even locked rows show the state read-only — the
          editable select keeps the exact safePatch/409-revert path the
          old table cell had. #105: on synthetic rows the stored value is
          inert (materialization never writes it), so the read-only span
          prints who actually decides sharing — echoing the lock banner and
          the Federation row below — instead of a misleading 'local'. #114:
          that read-only span now prints the EFFECTIVE value — 'all · via
          relay' on a hub (the relay re-advertises the row), 'off · local
          only' on a spoke (a spoke never re-advertises). */}
      {fedRole !== undefined && (
        <DrawerRow
          label="Share"
          help={shareHelp(synthetic, fedRole)}
        >
          {shareValue(m, locked, synthetic, fedRole, patch, hubBorrowed)}
        </DrawerRow>
      )}

      {/* #116: the borrowed-row allowlist names PEERS (this hub's spokes),
          never users — usernames do not cross spokes and must not enter
          federation visibility. The user picker above can never render here
          (borrowed rows are locked for everything the door does not open). */}
      {hubBorrowed && m.fed_visibility === 'allowlist' && (
        <DrawerRow
          label="Peer allowlist"
          help="Only the checked spokes may see and use this borrowed model through this hub. The provider keeps serving you either way — this list is what THIS hub re-shares."
        >
          <PeerAllowlistPicker
            title="Check the spokes this hub may re-share this borrowed model with"
            ariaLabel={`Peer allowlist of ${m.name}`}
            ids={m.fed_peer_ids}
            peers={peers}
            loading={peersLoading}
            error={peersError}
            onCommit={(ids) => void patch(m.id, { fed_visibility: 'allowlist', fed_peer_ids: ids })}
          />
        </DrawerRow>
      )}

      {m.fed_visibility === 'allowlist' && !locked && (
        <DrawerRow
          label="User allowlist"
          help="Only the checked users’ relays may use this model in the federation — a spoke may use it when its owner is listed here."
        >
          <UserAllowlistPicker
            title="Check the users whose relays may use this model"
            ariaLabel={`User allowlist of ${m.name}`}
            ids={m.fed_user_ids}
            users={users}
            loading={usersLoading}
            error={usersError}
            onCommit={(ids) => void patch(m.id, { fed_visibility: 'allowlist', fed_user_ids: ids })}
          />
        </DrawerRow>
      )}

      <DrawerRow
        label={`Prices per 1M${currency ? ` (${currency})` : ''}`}
        help="Charged per 1M tokens: input, output, cache read, cache write. 0 = free."
      >
        {locked ? (
          <span className="mono">
            in {microToPerM(m.price_in)} · out {microToPerM(m.price_out)} · read{' '}
            {microToPerM(m.price_cache_read)} · write {microToPerM(m.price_cache_write)}
          </span>
        ) : (
          <>
            <div className="drawer-grid">
              <span>Input</span>
              <EditableNumber
                display={microToPerM(m.price_in)}
                ariaLabel={`Input price of ${m.name}`}
                onCommit={(n) => patch(m.id, { price_in: Math.round(n * 1e6) })}
              />
              <span>Output</span>
              <EditableNumber
                display={microToPerM(m.price_out)}
                ariaLabel={`Output price of ${m.name}`}
                onCommit={(n) => patch(m.id, { price_out: Math.round(n * 1e6) })}
              />
              <span>Cache read</span>
              <EditableNumber
                display={microToPerM(m.price_cache_read)}
                ariaLabel={`Cache read price of ${m.name}`}
                onCommit={(n) => patch(m.id, { price_cache_read: Math.round(n * 1e6) })}
              />
              <span>Cache write</span>
              <EditableNumber
                display={microToPerM(m.price_cache_write)}
                ariaLabel={`Cache write price of ${m.name}`}
                onCommit={(n) => patch(m.id, { price_cache_write: Math.round(n * 1e6) })}
              />
            </div>
            <button className="btn small" onClick={() => onCalc(m)}>
              Calculate from power + electricity
            </button>
          </>
        )}
      </DrawerRow>

      {/* #118: the per-image price rides its own row because its unit is
          different — PER IMAGE, not per 1M like the token prices above —
          but it DISPLAYS and COMMITS in currency like its neighbours
          (#118 ocr): a raw micro-units box beside currency boxes is a
          trap where typing "0.04" rounds to 0 and makes images free. */}
      <DrawerRow
        label={`Price per image${currency ? ` (${currency})` : ''}`}
        help="Charged per image — one image, one unit, unlike the per-1M token prices above. 0 = free."
      >
        {locked ? (
          <span className="mono">{microToPerM(m.price_image)} per image</span>
        ) : (
          <EditableNumber
            display={microToPerM(m.price_image)}
            ariaLabel={`Price per image of ${m.name}`}
            onCommit={(n) => patch(m.id, { price_image: Math.round(n * 1e6) })}
          />
        )}
      </DrawerRow>

      <DrawerRow
        label="Context window"
        help="Input window in tokens the engine advertises (0 = unset). Keep the prompt plus the output inside it."
      >
        {locked ? (
          String(m.context_length)
        ) : (
          <EditableNumber
            display={String(m.context_length)}
            ariaLabel={`Context length of ${m.name}`}
            onCommit={(n) => patch(m.id, { context_length: Math.round(n) })}
          />
        )}
      </DrawerRow>

      <DrawerRow
        label="Engine output limits"
        help="The engine’s own per-request output-token limits — the relay shows these to clients but does NOT enforce them. 0 = not set. The default must not exceed the cap."
      >
        {locked ? (
          <span className="mono">
            max output {m.max_tokens_cap} · default {m.max_tokens_default}
          </span>
        ) : (
          <div className="drawer-fields">
            <div className="drawer-field">
              <span className="drawer-field-label">Max output cap</span>
              <EditableNumber
                display={String(m.max_tokens_cap)}
                ariaLabel={`Max tokens cap of ${m.name}`}
                onCommit={(n) => patch(m.id, { max_tokens_cap: Math.round(n) })}
              />
            </div>
            <div className="drawer-field">
              <span className="drawer-field-label">Default output</span>
              <EditableNumber
                display={String(m.max_tokens_default)}
                ariaLabel={`Max tokens default of ${m.name}`}
                onCommit={(n) => patch(m.id, { max_tokens_default: Math.round(n) })}
              />
            </div>
          </div>
        )}
      </DrawerRow>

      {/* #119: declared modalities. Chip toggles per direction (the fixed
          enum); any edit marks the pair manual and survives every re-scan.
          The input side is a real control — the relay refuses requests
          carrying undeclared input (400 before any upstream work); the
          output side is advertising, not enforced. Re-detect re-seeds from
          the engine's current entry and resets the source to auto. */}
      <DrawerRow
        label="Modalities"
        help="What this model eats and produces. Requests carrying input the model does not declare are refused (400) before the relay dials the engine; text is never blocked. Declared output is shown to clients but not enforced. Any edit marks the pair manual — a re-scan never touches it; re-detect re-seeds from the engine."
      >
        {locked ? (
          <span className="mono">
            in {m.input_modalities.join(', ') || '—'} · out {m.output_modalities.join(', ') || '—'}
          </span>
        ) : (
          <>
            <div className="drawer-fields">
              <div className="drawer-field">
                <span className="drawer-field-label">Input</span>
                <ModalityChips
                  values={m.input_modalities}
                  kind="input"
                  modelName={m.name}
                  onToggle={(mod) =>
                    void patch(m.id, {
                      input_modalities: nextModality(m.input_modalities, mod),
                    })
                  }
                />
              </div>
              <div className="drawer-field">
                <span className="drawer-field-label">Output</span>
                <ModalityChips
                  values={m.output_modalities}
                  kind="output"
                  modelName={m.name}
                  onToggle={(mod) =>
                    void patch(m.id, {
                      output_modalities: nextModality(m.output_modalities, mod),
                    })
                  }
                />
              </div>
            </div>
            <div className="drawer-fields modality-source-row">
              <span className="dim">
                source:{' '}
                <b>{m.modalities_source === 'manual' ? 'manual' : 'detected'}</b>
              </span>
              <button
                className="btn small"
                disabled={redetecting !== null}
                onClick={() => onRedetect(m)}
              >
                {redetecting === m.id ? 'Re-detecting…' : 'Re-detect from engine'}
              </button>
              {/* #132: the way OUT of a wrong guess. The dialog shows the raw
                  /v1/models entry the detector read (stored at probe time, so
                  it survives the engine moving on) and links to the tracker
                  with the model and the pair prefilled. Only local rows get
                  here at all — a federated row renders the read-only branch
                  above, and the spoke has no origin entry to show anyway. */}
              <button
                className="btn small"
                onClick={() => onReport(m)}
                title="Show the raw /v1/models entry the engine replied, to report a wrong detection"
              >
                Report wrong detection
              </button>
            </div>
          </>
        )}
      </DrawerRow>

      <DrawerRow
        label="Speeds (tok/s)"
        help={speedHelp(m, synthetic)}
      >
        {locked ? (
          <span className="mono">{speedLabel(m, synthetic)}</span>
        ) : (
          <>
            <div className="drawer-grid">
              <span>TG tok/s</span>
              <EditableNumber
                display={m.bench_tok_per_s ? m.bench_tok_per_s.toFixed(1) : '0'}
                ariaLabel={`Generation speed (tok/s) of ${m.name}`}
                onCommit={(n) => patch(m.id, { bench_tok_per_s: n })}
              />
              <span>PP tok/s</span>
              <EditableNumber
                display={m.bench_pp_tok_per_s ? m.bench_pp_tok_per_s.toFixed(0) : '0'}
                ariaLabel={`Prompt-processing speed (tok/s) of ${m.name}`}
                onCommit={(n) => patch(m.id, { bench_pp_tok_per_s: n })}
              />
            </div>
            <button
              className="btn small"
              disabled={benching !== null}
              onClick={() => onBenchmark(m)}
            >
              {benching === m.id ? 'Benching…' : 'Benchmark'}
            </button>
          </>
        )}
      </DrawerRow>

      <DrawerRow
        label="Max parallel streams"
        help="Streams the engine serves at once; the next request queues behind them (0 = unset)."
      >
        {locked ? (
          String(m.concurrency_limit)
        ) : (
          <EditableNumber
            display={String(m.concurrency_limit)}
            ariaLabel={`Concurrency limit of ${m.name}`}
            onCommit={(n) => patch(m.id, { concurrency_limit: Math.round(n) })}
          />
        )}
      </DrawerRow>

      <DrawerRow
        label="Busy threshold (%)"
        help="Mean busy % at which agents see “busy” (0 = default 80; over 100 = several parallel streams must be busy at once)."
      >
        {locked ? (
          String(m.busy_threshold_pct)
        ) : (
          <EditableNumber
            display={String(m.busy_threshold_pct)}
            ariaLabel={`Busy threshold (percent) of ${m.name}`}
            max={10000}
            onCommit={(n) => patch(m.id, { busy_threshold_pct: Math.round(n) })}
          />
        )}
      </DrawerRow>

      <DrawerRow
        label="Fast-pass"
        help="Who jumps this model’s request queue when Max parallel streams is full: off = nobody (plain FIFO); owner = the backend owner’s requests go first; allowlist = the owner plus the checked users below. Needs Max parallel streams or Fast-pass limit above 0."
      >
        {locked ? (
          <span>{m.fastpass_mode}</span>
        ) : (
          <select
            className="input input-inline"
            value={m.fastpass_mode}
            aria-label={`Fast-pass mode of ${m.name}`}
            onChange={(e) => safePatch(patch, m.id, { fastpass_mode: e.target.value as FastpassMode })}
          >
            {FASTPASS_MODES.map((v) => (
              <option key={v} value={v}>
                {v}
              </option>
            ))}
          </select>
        )}
      </DrawerRow>

      {m.fastpass_mode !== 'off' && !locked && (
        // Owner round 4: the compound "window · limit · slots" row read as
        // a wall of bare inputs — now three named sub-fields, each with its
        // own visible label and a small hint under it.
        <DrawerRow
          label="Fast-pass settings"
          help="Fast-pass lets selected users skip the queue during the active window."
        >
          <div className="drawer-fields">
            <div className="drawer-field">
              <span className="drawer-field-label">Active hours</span>
              <EditableText
                value={m.fastpass_schedule}
                allowEmpty
                mono
                placeholder="all day"
                ariaLabel={`Fast-pass schedule of ${m.name}`}
                onCommit={(v) => patch(m.id, { fastpass_schedule: v })}
              />
              <span className="drawer-field-hint">
                When fast-pass is on (server time). Empty = all day. End before start = wraps past
                midnight.
              </span>
            </div>
            <div className="drawer-field">
              <span className="drawer-field-label">Daytime max streams</span>
              <EditableNumber
                display={String(m.fastpass_limit)}
                ariaLabel={`Fast-pass limit of ${m.name}`}
                onCommit={(n) => patch(m.id, { fastpass_limit: Math.round(n) })}
              />
              <span className="drawer-field-hint">
                Parallel streams allowed while the backend owner is active (0 = use Max parallel
                streams).
              </span>
            </div>
            <div className="drawer-field">
              <span className="drawer-field-label">Priority slots</span>
              <EditableNumber
                display={String(m.fastpass_slots)}
                ariaLabel={`Fast-pass slots of ${m.name}`}
                onCommit={(n) => patch(m.id, { fastpass_slots: Math.round(n) })}
              />
              <span className="drawer-field-hint">
                How many fast-pass requests can run at once (0 = unlimited).
              </span>
            </div>
          </div>
        </DrawerRow>
      )}

      {m.fastpass_mode === 'allowlist' && !locked && (
        <DrawerRow
          label="Fast-pass users"
          help="Checked users’ requests jump this model’s queue (the backend owner is always first)."
        >
          <UserAllowlistPicker
            title="Check the users whose requests jump this model's queue"
            ariaLabel={`Fast-pass user allowlist of ${m.name}`}
            ids={m.fastpass_user_ids}
            users={users}
            loading={usersLoading}
            error={usersError}
            onCommit={(ids) => void patch(m.id, { fastpass_mode: 'allowlist', fastpass_user_ids: ids })}
          />
        </DrawerRow>
      )}

      {(synthetic || locked) && (
        <DrawerRow
          label="Federation"
          help={
            synthetic
              ? 'This row mirrors the peer’s catalog: sharing and prices are decided there. To stop serving it, disable the peer in the Servers section.'
              : 'Editing unlocks as soon as the backend list loads.'
          }
        >
          {synthetic ? (
            <span>
              Materialized mirror of peer <b>{m.backend_name}</b>
            </span>
          ) : (
            <span>Backend not in the loaded list</span>
          )}
        </DrawerRow>
      )}

      {!locked && (
        <div className="danger-zone">
          <span className="drawer-row-label">Danger zone</span>
          <ConfirmButton
            // The identity names the model: the drawer stays mounted when
            // another row is clicked, so an arm made here would otherwise be
            // waiting on the next model's Delete (#197).
            identity={confirmKey('delete', m.id)}
            label="Delete model"
            onConfirm={() => onDelete(m)}
          />
          <p className="drawer-help">
            Removes this row from the catalog. The backend keeps serving the upstream model; a
            re-sync can add it back.
          </p>
        </div>
      )}
    </Drawer>
  );
}

// ---------- group details drawer ----------

/**
 * Group details (#53): compact table row + this drawer. Name, Enabled and
 * Pool mode are edited per-field through the page's single patchGroup path
 * (409s — e.g. enabling an empty group — toast and revert via the groups
 * reload). Members are listed read-only with weight and position; the
 * full-weight member editor stays the existing modal (one draft, one PATCH).
 *
 * #145 adds two read-side pieces: the Publish row (the group's verdict in
 * the shared catalog — rendered only when the server computed one, i.e. on
 * a spoke) and the Hub price picker (spoke-only: it chooses which member's
 * prices the group publishes to the hub).
 */
function GroupDrawer({
  g,
  synthetic,
  fedRole,
  onPatch,
  onEditMembers,
  onDelete,
  onClose,
}: {
  g: ModelGroup;
  /** Backend names belonging to federation (synthetic) backends: member
   *  locations read “peer: <name>” instead of “@ <name>”. */
  synthetic: Set<string>;
  /** This instance's federation role (#145): the hub-price picker shows on
   *  a spoke only — groups publish from spokes, nowhere else. */
  fedRole?: string;
  onPatch: (p: GroupPatch) => Promise<boolean>;
  onEditMembers: () => void;
  onDelete: (g: ModelGroup) => void;
  onClose: () => void;
}) {
  return (
    <Drawer title={`Group — ${g.name}`} target={g.id} onClose={onClose}>
      {g.publish && (
        <DrawerRow
          label="Publish"
          help="This group's verdict in the federation's shared catalog — the same report the catalog push and the Federation page read, so no two surfaces disagree. Absent means unknown (disabled group, all members down, or a failed report), never a verdict."
        >
          {g.publish.published ? (
            <span className="badge ok" title="The group publishes to the hub as one entry">
              published
            </span>
          ) : (
            <span className="badge err" title={g.publish.problem}>
              held
            </span>
          )}
          {!g.publish.published && g.publish.problem && (
            <p className="drawer-help">{g.publish.problem}</p>
          )}
        </DrawerRow>
      )}

      <DrawerRow
        label="Public name"
        help="The group owns this public name: it must not collide with a public model or another group."
      >
        <EditableText
          value={g.name}
          mono
          ariaLabel={`Name of group ${g.name}`}
          onCommit={(v) => onPatch({ name: v })}
        />
      </DrawerRow>

      <DrawerRow
        label="Enabled"
        help="Disabled groups are not advertised on /v1/models. Enabling needs at least one member — the store refuses an empty pool with a 409."
      >
        <Toggle
          checked={g.enabled}
          ariaLabel={`Enable group ${g.name}`}
          disabled={!g.enabled && g.members.length === 0}
          onChange={(v) => void onPatch({ enabled: v })}
        />
      </DrawerRow>

      <DrawerRow
        label="Pool mode (expose members)"
        help="Provider pool (#31): on, the members stay public — listed on /v1/models beside the pool name, each billed at its own price, and replies name the member that served. Off (default), membership hides them and only the group name is public."
      >
        <Toggle
          checked={g.expose_members}
          ariaLabel={`Expose members of group ${g.name}`}
          onChange={(v) => void onPatch({ expose_members: v })}
        />
      </DrawerRow>

      {/* Spoke-only, and local groups only: a federated group's price is the
          hub's (the publish fold ignores it), so the picker would silently
          no-op on a borrowed row. */}
      {fedRole === 'spoke' && !g.federated && (
        <DrawerRow
          label="Hub price"
          help="Which member sets the price the group publishes to the hub (#145): pick one and the shared entry carries that member's prices even when members disagree — the spoke's served rows bill the same published price, so the family books balance. The default (uniform) publishes the group only when every shareable member agrees on one price."
        >
          <select
            className="input input-inline"
            value={g.price_model_id ?? ''}
            aria-label={`Hub price source of group ${g.name}`}
            onChange={(e) =>
              void onPatch({
                price_model_id: e.target.value === '' ? null : Number(e.target.value),
              })
            }
          >
            <option value="">Uniform member prices (default)</option>
            {g.members.map((mem) => (
              <option key={mem.model_id} value={mem.model_id}>
                {mem.model_name} @ {mem.backend_name}
              </option>
            ))}
          </select>
        </DrawerRow>
      )}

      <DrawerRow
        label={`Members (${g.members.length})`}
        help="Sessions spread across members by weight and stay pinned to one; position breaks ties. Weights and order are edited in the member editor."
      >
        <div className="group-members">
          {g.members.length === 0 ? (
            <span className="dim">no members</span>
          ) : (
            g.members.map((mem) => {
              const tags = memberHealthTags(mem);
              const loc = synthetic.has(mem.backend_name)
                ? `peer: ${mem.backend_name}`
                : `@ ${mem.backend_name}`;
              // #145: the hub-price source is marked inline so the picker
              // above and the member list read as one story.
              const isPrice = g.price_model_id === mem.model_id;
              return (
                <span
                  className="tag"
                  key={mem.model_id}
                  title={`${mem.model_name} ${loc} · weight ${fmtWeight(mem.weight)} · position ${mem.position}${isPrice ? ' · hub price source' : ''}`}
                >
                  {mem.model_name} {loc} · w {fmtWeight(mem.weight)} · pos {mem.position}
                  {isPrice && ' · hub price'}
                  {tags && ` (${tags})`}
                </span>
              );
            })
          )}
        </div>
        <button className="btn small" onClick={onEditMembers}>
          Edit members
        </button>
      </DrawerRow>

      <div className="danger-zone">
        <span className="drawer-row-label">Danger zone</span>
        <ConfirmButton
          // The identity names the group, so an arm made for one group cannot
          // be waiting on another group's Delete when the drawer is re-pointed
          // without remounting (#197).
          identity={confirmKey('delete', g.id)}
          label="Delete group"
          onConfirm={() => onDelete(g)}
        />
        <p className="drawer-help">
          Deleting releases every member: their visibility flips back to public.
        </p>
      </div>
    </Drawer>
  );
}

// ---------- price calculator ----------
//
// Cost-recovery pricing from electricity: energy per token is W / tok/s
// joules, 1 kWh is 3.6 MJ, so the cost of 1M tokens in micro-currency is
// elec × W × 1e6 / (3.6 × tok/s). Output tokens are priced from the generation
// pair (power, tok/s); input and cache-write from the prompt-processing pair
// (writing cache is prefilling new content); cache read is 0 — cached tokens
// skip prefill. Values round up to whole cents per 1M.

type PriceSet = {
  price_in: number;
  price_out: number;
  price_cache_read: number;
  price_cache_write: number;
};

interface CalcInputs {
  tgW: string;
  tgTps: string;
  ppW: string;
  ppTps: string;
  elec: string;
}

const CALC_LS_KEY = 'llmrel…calc';
const CALC_DEFAULTS: CalcInputs = { tgW: '', tgTps: '', ppW: '', ppTps: '', elec: '' };
const PRICE_KEYS = ['price_in', 'price_out', 'price_cache_read', 'price_cache_write'] as const;

function loadCalcInputs(): CalcInputs {
  try {
    return { ...CALC_DEFAULTS, ...(JSON.parse(localStorage.getItem(CALC_LS_KEY) ?? '{}') as Partial<CalcInputs>) };
  } catch {
    return CALC_DEFAULTS;
  }
}

// Calculator inputs are strict (posNumInput): "12abc" or "1e3" are invalid,
// not silently read as 12 or 1000 — a truncated power/speed would skew the
// derived price without any visible error.

// Round a micro-unit price up to whole cents per 1M (1 cent = 10 000 µ).
const ceilCent = (micro: number) => Math.ceil(micro / 10_000) * 10_000;
const microPerM = (w: number, tps: number, elec: number) => (elec * w * 1e6) / (3.6 * tps);

function PriceCalcModal({
  model,
  currency,
  onClose,
  onApply,
}: {
  model: CatalogModel;
  currency: string;
  onClose: () => void;
  onApply: (p: PriceSet) => Promise<void>;
}) {
  const stored = useMemo(loadCalcInputs, []);
  const [inp, setInp] = useState<CalcInputs>({
    ...stored,
    tgTps: model.bench_tok_per_s ? String(model.bench_tok_per_s) : stored.tgTps,
    ppTps: model.bench_pp_tok_per_s ? String(model.bench_pp_tok_per_s) : stored.ppTps,
  });
  const set = (k: keyof CalcInputs) => (e: { target: { value: string } }) =>
    setInp((prev) => ({ ...prev, [k]: e.target.value }));

  // Derived prices in micro/1M; null until every input is a positive number.
  const calc = useMemo(() => {
    const tgW = posNumInput(inp.tgW);
    const tgTps = posNumInput(inp.tgTps);
    const ppW = posNumInput(inp.ppW);
    const ppTps = posNumInput(inp.ppTps);
    const elec = posNumInput(inp.elec);
    if (!tgW || !tgTps || !ppW || !ppTps || !elec) return null;
    const pp = ceilCent(microPerM(ppW, ppTps, elec));
    return {
      price_in: pp,
      price_out: ceilCent(microPerM(tgW, tgTps, elec)),
      price_cache_read: 0,
      price_cache_write: pp,
    };
  }, [inp]);

  // Editable preview in currency/1M: recomputed whenever the derived prices
  // change, manual edits stick until the next calculator-input change.
  const [prices, setPrices] = useState<Record<(typeof PRICE_KEYS)[number], string>>({
    price_in: '',
    price_out: '',
    price_cache_read: '',
    price_cache_write: '',
  });
  useEffect(() => {
    if (!calc) return;
    setPrices({
      price_in: String(calc.price_in / 1e6),
      price_out: String(calc.price_out / 1e6),
      price_cache_read: '0',
      price_cache_write: String(calc.price_cache_write / 1e6),
    });
  }, [calc]);

  // Strict parse of the editable price fields: "1,5" is 1.5 (EU comma) and
  // "12abc" is invalid — never the truncated 1 / 12 parseFloat would have
  // committed silently through pricesValid.
  const parsed = parsePriceFields(PRICE_KEYS.map((k) => prices[k]));
  const pricesValid = parsed !== null;
  const [busy, setBusy] = useState(false);
  const toast = useToast();

  const apply = async () => {
    if (parsed === null) return; // gated by pricesValid at both call sites; keeps the narrowing honest
    setBusy(true);
    try {
      try {
        localStorage.setItem(CALC_LS_KEY, JSON.stringify(inp));
      } catch (e: unknown) {
        // Quota/private-mode storage failure: worth a note, but the price
        // commit below must still run.
        toast.push('error', `Could not remember calculator inputs: ${errMsg(e)}`);
      }
      const [price_in, price_out, price_cache_read, price_cache_write] = parsed.map((v) =>
        Math.round(v * 1e6),
      );
      await onApply({ price_in, price_out, price_cache_read, price_cache_write });
    } catch (e: unknown) {
      // setItem or onApply rejecting must not vanish as an unhandled
      // rejection behind `void apply()` — the operator needs to see it.
      toast.push('error', errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  const cur = currency || 'EUR';
  const numProps = { className: 'input', type: 'number' as const, min: 0 };

  return (
    <Modal title={`Price calculator — ${model.name}`} onClose={onClose}>
      <form
        className="form-stack"
        onSubmit={(e) => {
          e.preventDefault();
          if (calc && pricesValid && !busy) void apply();
        }}
      >
        <Field label="Generation power (W)">
          <input {...numProps} step="1" value={inp.tgW} onChange={set('tgW')} autoFocus />
        </Field>
        <Field label="Generation speed (tok/s)">
          <input {...numProps} step="0.1" value={inp.tgTps} onChange={set('tgTps')} />
        </Field>
        <Field label="Prompt-processing power (W)">
          <input {...numProps} step="1" value={inp.ppW} onChange={set('ppW')} />
        </Field>
        <Field label="Prompt-processing speed (tok/s)">
          <input {...numProps} step="1" value={inp.ppTps} onChange={set('ppTps')} />
        </Field>
        <Field label={`Electricity price (${cur}/kWh)`}>
          <input {...numProps} step="0.001" value={inp.elec} onChange={set('elec')} />
        </Field>
        <p className="dim">
          Cost per 1M tokens = W × {cur}/kWh ÷ (3.6 × tok/s), rounded up to 1 cent. Cache read
          stays 0: cached tokens skip prefill. You can adjust the values below before applying.
        </p>
        <Field label={`Input price (${cur}/1M)`}>
          <input
            {...numProps}
            step="0.000001"
            disabled={!calc}
            value={prices.price_in}
            onChange={(e) => setPrices({ ...prices, price_in: e.target.value })}
          />
        </Field>
        <Field label={`Output price (${cur}/1M)`}>
          <input
            {...numProps}
            step="0.000001"
            disabled={!calc}
            value={prices.price_out}
            onChange={(e) => setPrices({ ...prices, price_out: e.target.value })}
          />
        </Field>
        <Field label={`Cache read price (${cur}/1M)`}>
          <input
            {...numProps}
            step="0.000001"
            disabled={!calc}
            value={prices.price_cache_read}
            onChange={(e) => setPrices({ ...prices, price_cache_read: e.target.value })}
          />
        </Field>
        <Field label={`Cache write price (${cur}/1M)`}>
          <input
            {...numProps}
            step="0.000001"
            disabled={!calc}
            value={prices.price_cache_write}
            onChange={(e) => setPrices({ ...prices, price_cache_write: e.target.value })}
          />
        </Field>
        <div className="modal-actions">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={!calc || !pricesValid || busy}>
            Apply prices
          </button>
        </div>
      </form>
    </Modal>
  );
}

// ---------- model groups ----------

// Weight display: seeded weights are floats (bench tok/s), so trim to two
// decimals instead of printing 42.50000000000001-style noise.
const fmtWeight = (w: number) => String(Math.round(w * 100) / 100);

// One health wording for every member listing (groups-table tags, the group
// drawer and the member editor); "" when the member is fully servable.
const memberHealthTags = (m: {
  model_enabled: boolean;
  backend_enabled: boolean;
  backend_draining: boolean;
}) =>
  [
    !m.model_enabled && 'model off',
    !m.backend_enabled && 'backend off',
    m.backend_draining && 'draining',
  ]
    .filter(Boolean)
    .join(', ');

// The seed / validate / PATCH-payload trio lives in groupMembers.ts (pure, so
// `node --test` can pin the seam between the three steps — see #160).

function GroupCreateModal({
  onClose,
  onCreated,
}: {
  onClose: () => void;
  onCreated: (name: string) => void;
}) {
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      const g = await api.createGroup(name.trim());
      onCreated(g.name);
    } catch (err: unknown) {
      setError(errMsg(err));
      setBusy(false);
    }
  };

  return (
    <Modal title="New model group" onClose={onClose} dismissable={!busy}>
      <form
        className="form-stack"
        onSubmit={(e) => {
          void submit(e);
        }}
      >
        {error && <Banner>{error}</Banner>}
        <Field label="Public name">
          <input
            className="input mono"
            value={name}
            placeholder="qwen3-coder"
            onChange={(e) => setName(e.target.value)}
            autoFocus
          />
        </Field>
        <p className="dim">
          The group owns this public name: it must not collide with a public model or another
          group. New groups start disabled: add members first, then flip its Enabled toggle
          in the details drawer — a group without members cannot be enabled.
        </p>
        <div className="modal-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !name.trim()}>
            {busy ? 'Creating…' : 'Create group'}
          </button>
        </div>
      </form>
    </Modal>
  );
}

/**
 * Member editor. The group PATCH replaces the whole member list, so the
 * modal edits a local copy and commits once: row order is the member
 * position. Weight contract: blank = the server seeds from the model's
 * bench_tok_per_s; anything else must be a positive number — the input is
 * free text (inputMode decimal) so save()'s validator owns every rule
 * (a type=number field would silently sanitize garbage to blank).
 * Joining flips a model to internal, leaving flips it
 * back (store rule) — members stay directly requestable either way.
 */
function GroupMembersModal({
  group,
  models,
  taken,
  synthetic,
  onClose,
  onSaved,
  onPatch,
}: {
  group: ModelGroup;
  models: CatalogModel[];
  taken: Set<number>;
  /** Backend names that belong to federation (synthetic) backends: the
   *  member location reads “peer: <name>” instead of “@ <name>”. */
  synthetic: Set<string>;
  onClose: () => void;
  onSaved: () => void;
  /** The page's single group-PATCH path (patchGroup): owns the toast and the
   *  reloads, never throws — false means the failure was already surfaced. */
  onPatch: (p: GroupPatch) => Promise<boolean>;
}) {
  // Lazy initializer: seedMembers builds the whole draft array; evaluating
  // it on every render (plain argument) allocates work React discards
  // after the first mount.
  const [members, setMembers] = useState<MemberDraft[]>(() => seedMembers(group.members));
  // Re-seed rules (the PATCH is a full replace, so a draft seeded from a
  // stale copy could commit members that no longer exist):
  //  - a DIFFERENT group id always reseeds (the editor moved to another
  //    group);
  //  - the SAME group arriving as a fresh object from a late-landing
  //    groups.reload() (one fired just BEFORE the modal opened) reseeds
  //    only while the draft is UNTOUCHED. Keyed on the group id plus a
  //    touched flag, not object identity: identity alone would discard an
  //    in-progress member/weight draft on any reload of the same group.
  const touched = useRef(false);
  const seededId = useRef(group.id);
  useEffect(() => {
    if (group.id !== seededId.current) {
      seededId.current = group.id;
      touched.current = false;
    }
    if (!touched.current) setMembers(seedMembers(group.members));
  }, [group]);
  // Every draft mutation goes through here so the re-seed above knows the
  // operator is mid-edit.
  const mutate = (next: MemberDraft[]) => {
    touched.current = true;
    setMembers(next);
  };
  const [addId, setAddId] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Two-step arm for the destructive save (see save()): clearing every
  // member commits server-side either way (the store only rejects an empty
  // list when the payload itself flips enabled=true) — an enabled group
  // would serve nothing, a disabled one would publish every departing
  // member — so the UI makes the operator confirm it explicitly.
  const [armedEmpty, setArmedEmpty] = useState(false);

  // Member location: federation members are named by their peer, local
  // ones by their backend.
  const loc = (backendName: string) =>
    synthetic.has(backendName) ? `peer: ${backendName}` : `@ ${backendName}`;
  const label = (id: number) => {
    const mem = group.members.find((m) => m.model_id === id);
    if (mem) return `${mem.model_name} ${loc(mem.backend_name)}`;
    const m = models.find((x) => x.id === id);
    return m ? `${m.name} ${loc(m.backend_name)}` : `model ${id}`;
  };
  // One group per model (store enforces it with 409), so models claimed by
  // another group and models already listed here are not offered.
  const candidates = models.filter(
    (m) => !taken.has(m.id) && !members.some((x) => x.model_id === m.id),
  );

  const add = () => {
    if (!addId) return;
    mutate([...members, { model_id: Number(addId), weight: '' }]);
    setAddId('');
  };

  // Reorder within the draft: the whole row (weight draft included) swaps,
  // so moving never loses an edited weight. Index = the position sent.
  const move = (from: number, to: number) => {
    const next = [...members];
    [next[from], next[to]] = [next[to], next[from]];
    mutate(next);
  };

  // Health hints with the shared wording (memberHealthTags), from the
  // member payload (the model list carries no backend state, so newly
  // added candidates can only show the model-off hint below). Returns
  // the finished tag element (or null) so the wording is evaluated once.
  const healthHint = (id: number) => {
    const mem = group.members.find((m) => m.model_id === id);
    if (!mem) return null;
    const hints = memberHealthTags(mem);
    return hints ? <span className="tag warn">{`(${hints})`}</span> : null;
  };

  // Any draft change disarms the empty-save confirmation (change-based,
  // unlike ConfirmButton's time-based auto-disarm — a timer could disarm
  // while the operator reads the warning).
  useEffect(() => setArmedEmpty(false), [members]);

  // Clearing the member list is the destructive edit the backend does not
  // reject (it only refuses an empty list when the payload flips
  // enabled=true), so it needs an explicit second click either way: an
  // ENABLED group would serve nothing, a disabled one would publish every
  // departing member to the public catalog. Only arming when members are
  // actually leaving: a freshly created (already empty) group saving empty
  // is a no-op, not a destruction.
  const emptyDanger = members.length === 0 && group.members.length > 0;

  const save = async () => {
    // Weight validation lives in groupMembers.ts (memberWeightError) so the
    // seed → validate → payload seam is pinned by a node test: what the seed
    // writes, this must accept (#160).
    for (const m of members) {
      const err = memberWeightError(m.weight, label(m.model_id));
      if (err) {
        setError(err);
        return;
      }
    }
    if (emptyDanger && !armedEmpty) {
      setArmedEmpty(true);
      return;
    }
    setBusy(true);
    setError(null);
    // One PATCH path for every group write: onPatch (patchGroup) owns the
    // toast and the reloads — groups always, models because membership
    // re-applies visibility. It never throws; false = already surfaced.
    const ok = await onPatch({ members: memberPatchMembers(members) });
    if (ok) {
      onSaved();
      return;
    }
    setBusy(false);
    // A failed destructive save must not leave the confirmation armed:
    // the next click would then commit without the second click.
    setArmedEmpty(false);
  };

  // Flat label computation (no nested ternary): the destructive-action
  // affordance must be scannable.
  let submitLabel = 'Save members';
  if (busy) {
    submitLabel = 'Saving…';
  } else if (emptyDanger && armedEmpty) {
    submitLabel = 'Confirm: remove all members';
  }

  return (
    <Modal title={`Members — ${group.name}`} onClose={onClose} wide dismissable={!busy}>
      <form
        className="form-stack"
        onSubmit={(e) => {
          e.preventDefault();
          if (!busy) void save();
        }}
      >
        {error && <Banner>{error}</Banner>}
        <fieldset disabled={busy} aria-label="Member editor">
          {members.length === 0 ? (
            <Empty label="No members yet — add at least one model row below." />
          ) : (
            <div className="table-scroll">
              <table>
                <caption className="visually-hidden">Members of the {group.name} group</caption>
                <thead>
                  <tr>
                    <th scope="col">Model</th>
                    <th scope="col" className="num" title="Relative share of new sessions; leave blank to seed from the model's benchmark speed (a positive number is required otherwise)">
                      Weight
                    </th>
                    <th scope="col" title="Member order (position): ties in the session-to-member choice break by it">
                      Order
                    </th>
                    <th scope="col"><span className="visually-hidden">Actions</span></th>
                  </tr>
                </thead>
                <tbody>
                  {members.map((mem, i) => (
                    <tr key={mem.model_id}>
                      <td className="mono">
                        {label(mem.model_id)}
                        {healthHint(mem.model_id)}
                      </td>
                      <td className="num">
                        <input
                          className="input input-num"
                          type="text"
                          inputMode="decimal"
                          placeholder="auto"
                          title="Blank = seed from benchmark speed; otherwise a positive number — digits with one . or , as decimal separator (no thousands separators)"
                          value={mem.weight}
                          aria-label={`Weight of ${label(mem.model_id)}`}
                          onChange={(e) =>
                            mutate(members.map((x, j) => (j === i ? { ...x, weight: e.target.value } : x)))
                          }
                        />
                      </td>
                      <td>
                        <button
                          type="button"
                          className="btn small"
                          disabled={i === 0}
                          aria-label={`Move ${label(mem.model_id)} up`}
                          onClick={() => move(i, i - 1)}
                        >
                          ↑
                        </button>
                        <button
                          type="button"
                          className="btn small"
                          disabled={i === members.length - 1}
                          aria-label={`Move ${label(mem.model_id)} down`}
                          onClick={() => move(i, i + 1)}
                        >
                          ↓
                        </button>
                      </td>
                      <td>
                        <button
                          type="button"
                          className="btn small"
                          onClick={() => mutate(members.filter((_, j) => j !== i))}
                        >
                          Remove
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {/* Not a Field: a <label> may associate with only one control, and
              this row holds a select AND a button. Same classes, div wrapper. */}
          <div className="field">
            <span className="field-label">Add model</span>
            <div className="copy-row">
              <select className="input" value={addId} onChange={(e) => setAddId(e.target.value)} aria-label="Model to add">
                <option value="">— choose a model —</option>
                {candidates.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.name} {loc(m.backend_name)}
                    {!m.enabled && ' (model off)'}
                  </option>
                ))}
              </select>
              <button type="button" className="btn" disabled={!addId} onClick={add}>
                Add
              </button>
            </div>
          </div>
        </fieldset>
        <p className="dim">
          Adding a model hides it from the public catalog (it becomes internal); removing it
          makes it public again. Members stay directly requestable either way. Row order is
          the member position — use ↑/↓ to move a member.
        </p>
        {!group.enabled && (
          <p className="dim">This group is disabled — enable it from the group drawer after saving.</p>
        )}
        {emptyDanger && armedEmpty && (
          <Banner kind="info">
            {group.enabled
              ? `This removes every member from the ENABLED group “${group.name}”. All of them are published to the public catalog (visibility flips to public) and the group stops pooling: the name keeps resolving to a former member only if one carries it (lowest id, no failover) — otherwise it resolves to nothing until a member is added.`
              : `This removes every member of “${group.name}”. All of them will be published to the public catalog (their visibility flips back to public).`}{' '}
            Click the button again to confirm.
          </Banner>
        )}
        <div className="modal-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button
            type="submit"
            className={emptyDanger && armedEmpty ? 'btn danger' : 'btn primary'}
            disabled={busy}
          >
            {submitLabel}
          </button>
        </div>
      </form>
    </Modal>
  );
}
