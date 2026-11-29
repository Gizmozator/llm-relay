# Federation — hub/spoke mesh concepts & operations

Relay-to-relay sharing: spokes consume hub-shared models over a WS tunnel; hubs collect fairness accounting. Code: `internal/fed/*`, `api/federation.go`, `store/{federation,hubconns,fedmaterialize,fedstats}.go`. Channel wire mechanics: [tunnels.md](tunnels.md); ledger/red-limit: [fairness.md](fairness.md). Hub↔hub links between organizations (peering) are a separate mechanism with its own rules: [peering.md](peering.md).

## Roles

Settings keys `federation_role` (`standalone` default | `hub` | `spoke`), `fed_name` (hub-only, ≤64 runes). Set via `PUT /api/admin/federation` (full replacement + live `Manager.Reload`). Leaving hub clears `fed_name`; leaving spoke deletes ALL `hub_connections`; role≠hub → hub channels closed + `PurgeSynthetic` (before commit; failed purge aborts reload). Reload = settings read → teardown → commit → dialer reconcile (`sameDial`: unchanged url+token+pin keeps live channel). Settings-read failure ≠ role change (live config untouched, API 500 "settings saved but live reload failed" — next PUT/restart retries).

- **hub**: accepts spoke channels; materializes spoke catalogs (`peer://<id>`); broadcasts `status`; relays spoke↔spoke catalogs + transits their requests; stamps `FedUser`; meters ledger.
- **spoke**: one dialer per enabled `hub_connections` row; materializes hub catalogs (`hub://c<conn>`, `peer://c<conn>.<peer>`); serves only local http(s) members for tunneled requests (`FedServe.LocalOnly`).
- **standalone**: dialers stopped, channels closed, stats endpoints answer `{"role":"standalone"}`.

## Peers (hub side) & tokens

`peers` row = one spoke: `{name, owner_user_id, key_hash, enabled, last_seen, version}`. Self-service: `POST /api/peers {name}` mints `fed-`+40hex token (shown once, owner=creator); `GET /api/peers`; rotate/delete own. Admin: `GET /api/admin/peers` (+`online`,`version_state`,`shared_models`), rotate/PATCH `{enabled}`/delete any. Disable/rotate/delete kick the live channel immediately; sweeps catch bypasses ≤30 s.

## Hub connections (spoke side, ticket #24)

`hub_connections {label, hub_url, fed_token, hub_pin?, enabled, slug, hub_name}` — full multi-hub dial list; each hub = independent namespace/channel, **no failover between hubs** (failover is inside group member walk only). Routes: `GET/POST /api/admin/federation/connections`, `PATCH/DELETE …/{id}` (token echoed once on create; omit `fed_token` on PATCH keeps it; `hub_url` must be `https://`). Legacy single-hub triple (`hub_url/hub_token/hub_pin` in settings view) mirrors the primary (lowest-id) row; spoke PUT with triple upserts it (label "Primary hub"). Slug: hub_name > label > URL host, sanitized ≤24, `-2/-3` uniquified; drives materialized names.

## Sharing rules (what a hub offers a peer)

`models.fed_visibility`: `off` (default) | `all` | `allowlist` (`fed_allowlist` = per-user allowlist: peer eligible via its **owner** user) | `owner` (only backend's fairness owner's relays). Spoke→hub push shares only spoke-local `fed_visibility='all'` rows (`ListSpokeShareable`; synthetic excluded; usernames never leave). Hub→spoke per peer: other spokes' relayed frames + hub's own visible set (`ListHubShareable`), groups last (`visibleGroups`). Re-push debounced 500 ms on model/backend/group edits; a push that could not deliver everything (failed read, failed/timed-out Send) re-arms the debounce so the miss self-heals without waiting for an unrelated edit — consecutive failures back off exponentially (500 ms → 60 s cap, reset by any fully delivered push) so a persistent failure is background noise, not a query storm.

## Materialization (synthetic backends)

| scheme | side | meaning |
|---|---|---|
| `peer://<peerID>` | hub | spoke's shared models |
| `hub://c<conn>` | spoke | this hub's own models (+groups) |
| `peer://c<conn>.<peerID>` | spoke | another spoke, relayed via that hub |

Names: hub canonical `<hub-slug>/<owner>/<model>` (2-seg ownerless; hub slug = sanitize(`fed_name`) fallback "hub"); spoke keeps frame `global_name` verbatim else builds `<slug>/<owner>/<model>`; spoke's plain name stored as `models.alias` (forwarded requests rewritten to it, `rewriteWireName`). Federated groups → `<slug>/<group>`, `model_groups.federated=1`, members forced internal (`prev_visibility` saved). Collisions with local group/public model → skip+log. Lifecycle: channel death → rows **disabled, kept** (model-id stability); peer delete → cascade; conn delete → `DeleteConnSynthetic`; startup/role-change → `PurgeSynthetic`. `nil` catalog = no data (don't prune), `[]` = shares nothing (prune all).

## Request tunnel path

Proxy transport `schemeDispatch` (`proxy/fedserving.go`) routes `peer://`/`hub://` URLs → `Manager.RoundTripFed`. Route: spoke `hub://c<n>`→that chan; spoke `peer://c<n>.<p>`→that chan + `TargetPeer=p` (transit); hub `peer://<p>`→peer chan. Headers stripped (`StripRequestHeaders`: auth/cookie/host/conn/upgrade…; `X-Session-Id` kept for affinity). Body ≤ MaxBody. `FedUser` stamped hub-only (direct user name, or origin peer's owner for forwarded spoke traffic).

Far side: `fed.Serve` mounts on the relay mux (`AttachServe`), path must start `/v1/` else ResEnd "path not served"; served via same proxy pipeline with `FedServe` injected; loop guard refuses return-to-origin. Hub transit (`transitFrame`): red gate first (blocked → ResEnd "fairness red limit reached", no rows), clears wire origin/fed_user, stamps honest owner, rewrites body `model`→alias, pumps frames; requester death → `Cancel`; target death → ResEnd "target peer channel lost". No tunnel timeout — bounded by request ctx / channel death / Cancel. Errors pre-`res` are dial-class → group failover.

Accounting: hub serving peer → charged to peer's **owner user**, synthetic key `{0,"federation"}`, `fed_direction='consumed'` (+ mirrored `served` row via `fedOf`); **server-owned exception (#47):** when the served model's backend has no fairness owner (the hub's own capacity), the row lands **plain and unstamped** — free for the whole family, nobody pays, nobody earns (`fedAttribFor`). Rollout caveat (#47 review): the hub-side skip is unconditional (keys on the local backend's owner, not the peer's version), so in a mixed-version fleet a hub upgraded ahead of its spokes stops stamping while old spokes still charge their users (they ignore the flag) — the pre-#47 status quo persists there; **upgrade spokes before hubs** for the free rule to take effect. Spoke serving → user `{0,"federation"}`, `fed_direction='served'`, `fed_user`=hub-stamped name, `fed_conn_id`; spoke local users on federated models → plain unstamped rows (the spoke-side free rule for hub server-owned rows is a ledger fold over `models.server_owned`, see [fairness.md](fairness.md) pass 4); hub transit meters its own double-entry pair (`transitMeter`, 512 KiB tail window, nominal costs). Sharing gate on serve: `SharedWithPeer` → 403. Rate limiting: tier 3b buckets tunneled traffic per authenticated peer (`p:<peerID>`) on the hub and per hub connection (`c:<connID>`) on the spoke — the synthetic key 0 is never a bucket ([fairness.md](fairness.md), #34).

## Stats & versions

`GET /api/admin/federation/stats` (hub: users/peers/local_only; spoke: users/local_only/served_by_source/consumed), `GET /api/federation/stats` (caller-scoped +currency), `GET /api/federation/role` (cheap role probe), `GET /api/admin/federation/perf` (hub-only routing headroom — per-peer concurrency vs `MaxInflight`, req/min vs the tier-3b ceiling, request latency (fed-vs-local), bandwidth estimate; reconstructed from usage rows, no new recording, ticket #45 — see the **Fed performance** admin page). The perf payload adds two live-telemetry series (#54, bounded in-memory rings, gaps never zeros): per-peer `link_latency` — the WS keepalive **pong round-trip** on each peer's live tunnel channel (measured ping-write→pong-receive in `fed/conn.go`, zero extra traffic; the hub ring holds 7 days at the 20 s ping interval per peer, 32 peers max) — and `host`, this container's own cgroup v2 CPU %/RAM sampled once a minute (`hoststats`, `RELAY_CGROUP_PATH`, degrades to a page caption when unreadable). Window params `?days=1..365` (def 30) | `month=` | `week=` | `all=1`, precedence all>week>month>days. Virtual accounts: `Federation` id −1; per-conn `Federation - <hub>` id `-1-connID`. hello/hello_ack carry versions; newer peer/backend → `VERSION WARNING` log + dashboard banner (`version_warn` setting, `version_state` on lists).

## Notices (ticket #51)

Admin announcements as dashboard banners; the federation half is a hub→spoke **set-sync** of the hub's active notices. Frame `notices` (push-only, hub→spoke): `{"t":"notices","notices":[{id,title,body,severity,created_at,expires_at?}]}` — the FULL active set, never a delta. The hub pushes on channel-up (the peer-event worker's online branch — this is the offline-spoke catch-up) and on any create/update/delete/expiry (`Manager.NoticesChanged`, debounced like the catalog push, failure-retry backed off like `catalogCtl`). The spoke **set-replaces** its hub-tagged cache (`notices` rows tagged `source='hub', hub_conn_id, hub_notice_id`): deletions propagate for free (a vanished entry is simply absent from the next set), and one hub's push can never clear another hub's cache (multi-hub spokes, #24). Like `catalog`, the `notices` field carries NO omitempty: `null` = no data (frame ignored, cache kept), `[]` = "nothing to announce" (cache cleared) — a hub never sends a frame it could not build completely (a failed read aborts the push and re-arms). PUSH-ONLY is deliberate: the set-sync push fires on every event and on reconnect, so a scheduled pull could only re-deliver a set that cannot have drifted. Spoke notices NEVER travel up (no handler on hub-side channels; the spoke's push loop is hub-role-only). Cache teardown has two paths: deleting a hub connection drops its conn-scoped rows, and a ROLE CHANGE away from spoke purges ALL hub-tagged rows (the Reload sweep, same rule as materialized models — a box that is not a spoke has no dialer left to clear them). Ids are the hub's local row ids, namespaced per connection on the spoke (`hub:<conn>:<id>` dismissal keys survive set-replaces and separate two hubs' id spaces). Inbound entries are normalized at the boundary (severity enum, rune-truncated text, UTC-canonical timestamps — an unparseable `expires_at` drops the entry). Expiry is a lazy read filter on BOTH sides (an expired row is never served even in a stale cache); a periodic sweep deletes dead rows and, on the hub, fires the re-push. Old peers ignore the unknown frame type (forward-compat rule in the read pump); old hubs simply never push, and spoke users see only local notices.

## Failure & recovery

- Channel drop: spoke backs off 1→60 s; hub marks that connection's synthetic backends disabled (rows kept), broadcasts `status offline`, drops relayed catalog.
- Hub restart: purges synthetic at startup; spokes redial, re-push, receive merged catalogs. Spoke restart: hub replaces stale channel immediately.
- Token rotation: old dies instantly; update spoke's `PATCH …/connections/{id} {fed_token}` or it 401-backs off forever.
- Cert rotation: live channels fine; new handshakes need updated `hub_pin`.
- Red limit: consumption 429s / transit refused; serving always works (climb-out).
- Shutdown: dialers stop, channels close ("shutdown"), served tunnel requests cancelled, ≤5 s wait.
- Audit actions: `fed.peer.connect/disconnect`, `fed.hub.connect/disconnect`, `peer.*`, `federation.update`, `federation.redlimit`, `hubconn.*`, `tls.*`, `invite.*`, `notice.*`.
