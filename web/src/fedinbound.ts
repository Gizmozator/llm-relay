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
import type { Backend, CatalogModel } from './api';

/** Hub side: the rows ONE spoke shares with this hub — every model on the
 *  backend whose base_url is exactly peer://<peer-id>. Exact equality is the
 *  contract: peer://p<link> (a peering link's partner catalog) is a DISJOINT
 *  id space and must never attribute to the numerically-equal spoke peer,
 *  and peer://c<conn>.<id> is the spoke-side relay form, never stored on a
 *  hub. */
export function inboundFromPeer(
  peerId: number,
  models: CatalogModel[],
  backends: Backend[],
): CatalogModel[] {
  return modelsOnBackend(`peer://${peerId}`, models, backends);
}

/** Spoke side: the hub's OWN catalog as materialized on this connection —
 *  every model on the backend whose base_url is exactly hub://c<conn-id>.
 *  The pre-#24 hub://federation row carries no connection segment and
 *  attributes to no connection (it is never written to a fresh DB). */
export function inboundFromHub(
  connId: number,
  models: CatalogModel[],
  backends: Backend[],
): CatalogModel[] {
  return modelsOnBackend(`hub://c${connId}`, models, backends);
}

/** Spoke side: what this connection RELAYS onward rather than what the hub
 *  shares itself — another spoke's catalog (peer://c<conn>.<peer>) or a
 *  partner hub's catalog learned over a peering link (peer://c<conn>.p<link>).
 *  The trailing dot is load-bearing: without it c1 would swallow c12. */
export function relayedViaConn(
  connId: number,
  models: CatalogModel[],
  backends: Backend[],
): CatalogModel[] {
  const prefix = `peer://c${connId}.`;
  const ids = new Set(backends.filter((b) => b.base_url.startsWith(prefix)).map((b) => b.id));
  return models.filter((m) => ids.has(m.backend_id));
}

function modelsOnBackend(
  baseUrl: string,
  models: CatalogModel[],
  backends: Backend[],
): CatalogModel[] {
  const ids = new Set(backends.filter((b) => b.base_url === baseUrl).map((b) => b.id));
  return models.filter((m) => ids.has(m.backend_id));
}
