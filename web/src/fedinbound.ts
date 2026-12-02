// Pure helpers for the bidirectional Servers view (ticket #107): which
// materialized catalog rows belong to which peer or hub connection. Kept out
// of the component so they are testable without a DOM (the peering.ts idiom).
//
// The join key is the synthetic backend a peer's catalog materializes on
// (internal/store/fedmaterialize.go): on a HUB a spoke's rows land on
// peer://<peer-id>, keyed by the hub's own fed_peers id — the same id
// /api/admin/peers reports as FedPeer.id (fed.materializer.peerBackend). On
// a SPOKE the hub's own catalog lands on hub://c<conn> and everything the
// hub relays onward lands on peer://c<conn>.<origin>, keyed by the
// hub_connections id the connections API reports as HubConnection.id
// (fed.materializer.hubFrame).
//
// The component must NOT call the per-lookup wrappers per row: the page
// re-renders on every keystroke and every status poll, and each wrapper scan
// costs O(backends + models). Build ONE index with fedInboundIndex (memoized
// on the two loads) and read buckets per row; the wrappers stay as the thin
// tested API and delegate to the same index, so the "which backends, then
// which models" step exists in exactly one place.
import type { Backend, CatalogModel } from './api';

/** One-pass attribution index over the catalog + backends lists. Every
 *  lookup is a map read; build it once per data change (useMemo), not per
 *  table row. */
export interface FedInboundIndex {
  /** Hub side: the rows ONE spoke shares with this hub — every model on the
   *  backend whose base_url is exactly peer://<peer-id>. Exact equality is
   *  the contract: peer://p<link> (a peering link's partner catalog) is a
   *  DISJOINT id space and must never attribute to the numerically-equal
   *  spoke peer, and peer://c<conn>.<id> is the spoke-side relay form,
   *  never stored on a hub. */
  fromPeer(peerId: number): CatalogModel[];
  /** Spoke side: the hub's OWN catalog as materialized on this connection —
   *  every model on the backend whose base_url is exactly hub://c<conn-id>.
   *  The pre-#24 hub://federation row carries no connection segment and
   *  attributes to no connection (it is never written to a fresh DB). */
  fromHub(connId: number): CatalogModel[];
  /** Spoke side: what this connection RELAYS onward rather than what the hub
   *  shares itself — another spoke's catalog (peer://c<conn>.<peer>) or a
   *  partner hub's catalog learned over a peering link (peer://c<conn>.p<link>).
   *  The dot after the connection segment is load-bearing: without it c1
   *  would swallow c12. */
  relayedVia(connId: number): CatalogModel[];
  /** Hub side (#109): what this hub relays TO a peer from the OTHER spokes'
   *  catalogs — the union of the fromPeer buckets of the given peer ids,
   *  each row tagged with the peer it materializes from. The caller passes
   *  every ONLINE peer EXCEPT the destination — an offline source's relay set
   *  is cleared server-side, so its lingering rows must not count: the server's relay set
   *  (catalogCtl.others, internal/fed/catalog.go) excludes exactly the
   *  destination spoke and nothing else from the spoke catalogs, so this
   *  union mirrors it (peering-link catalogs are relayed too but materialize
   *  on peer://p<link>, attributed to no FedPeer row). Honest caveat: the
   *  live relay set is the hub's in-memory spoke cache; the materialized
   *  rows are the client-visible proxy — they persist while the provider
   *  shares. Buckets are disjoint (one backend per row), so the union never
   *  duplicates a model; per-id map reads, no rescan. */
  relayedTo(peerIds: number[]): RelayedRow[];
}

/** One row of the hub-side relayed-to-them union (#109): the materialized
 *  model plus the FedPeer.id of the spoke whose catalog it rides — the row
 *  it materializes from, which the chip tooltip names as the source. */
export interface RelayedRow {
  model: CatalogModel;
  originPeerId: number;
}

const EMPTY: CatalogModel[] = [];

/** Group every model by the synthetic identity of its backend in ONE pass:
 *  exact base_url buckets (peer://<id>, hub://c<conn>) plus relay buckets
 *  keyed by the connection segment of peer://c<conn>.<origin>. */
export function fedInboundIndex(
  models: CatalogModel[],
  backends: Backend[],
): FedInboundIndex {
  const urlById = new Map<number, string>();
  for (const b of backends) urlById.set(b.id, b.base_url);
  const byUrl = new Map<string, CatalogModel[]>();
  // Relay rows keyed by the bare connection id (the "c<conn>" segment minus
  // the c), so relayedVia is a map read like the others.
  const relayed = new Map<number, CatalogModel[]>();
  for (const m of models) {
    const url = urlById.get(m.backend_id);
    if (url === undefined) continue;
    const bucket = byUrl.get(url);
    if (bucket) bucket.push(m);
    else byUrl.set(url, [m]);
    const conn = relayConn(url);
    if (conn !== undefined) {
      const rb = relayed.get(conn);
      if (rb) rb.push(m);
      else relayed.set(conn, [m]);
    }
  }
  return {
    fromPeer: (peerId) => byUrl.get(`peer://${peerId}`) ?? EMPTY,
    fromHub: (connId) => byUrl.get(`hub://c${connId}`) ?? EMPTY,
    relayedVia: (connId) => relayed.get(connId) ?? EMPTY,
    relayedTo: (peerIds) => {
      const out: RelayedRow[] = [];
      for (const id of peerIds) {
        const bucket = byUrl.get(`peer://${id}`);
        if (!bucket) continue;
        for (const m of bucket) out.push({ model: m, originPeerId: id });
      }
      return out;
    },
  };
}

/** The connection id a RELAY base_url rides: peer://c<conn>.<origin> (an
 *  origin is a plain peer id or a p<link> — either way the row arrived on
 *  that hub connection). undefined for every other shape: the trailing dot
 *  is required, so peer://c1 never reads as a relay row of connection 1. */
function relayConn(baseUrl: string): number | undefined {
  if (!baseUrl.startsWith('peer://c')) return undefined;
  const rest = baseUrl.slice('peer://c'.length);
  const dot = rest.indexOf('.');
  if (dot <= 0) return undefined;
  const conn = Number(rest.slice(0, dot));
  return Number.isInteger(conn) && conn > 0 ? conn : undefined;
}

/** Hub-side single lookup (see FedInboundIndex.fromPeer). Builds the index
 *  per call — fine for one-off reads and tests; a table of rows uses the
 *  memoized index instead. */
export function inboundFromPeer(
  peerId: number,
  models: CatalogModel[],
  backends: Backend[],
): CatalogModel[] {
  return fedInboundIndex(models, backends).fromPeer(peerId);
}

/** Spoke-side single lookup (see FedInboundIndex.fromHub). */
export function inboundFromHub(
  connId: number,
  models: CatalogModel[],
  backends: Backend[],
): CatalogModel[] {
  return fedInboundIndex(models, backends).fromHub(connId);
}

/** Spoke-side single lookup (see FedInboundIndex.relayedVia). */
export function relayedViaConn(
  connId: number,
  models: CatalogModel[],
  backends: Backend[],
): CatalogModel[] {
  return fedInboundIndex(models, backends).relayedVia(connId);
}

/** Hub-side single lookup (see FedInboundIndex.relayedTo): the union of the
 *  inbound rows of every peer in peerIds — pass all peers except the
 *  destination. Builds the index per call like the other wrappers; the
 *  table reads the memoized index instead. */
export function relayedToPeers(
  peerIds: number[],
  models: CatalogModel[],
  backends: Backend[],
): RelayedRow[] {
  return fedInboundIndex(models, backends).relayedTo(peerIds);
}
