# Peering — hub↔hub org-to-org links (ticket #46)

Relay-to-relay sharing between **organizations**: two hubs link, each shares an explicit list of its
LOCAL models with the other, and each side's users consume the partner's models as
`<partner-slug>/<model>`. Code: `internal/fed/peering.go` (+`peeringproof.go`), `api/peering.go`,
`store/peering.go`. Spoke↔hub federation is a different mechanism: [federation.md](federation.md);
ledger: [fairness.md](fairness.md); tunnel frames: [tunnels.md](tunnels.md).

## Fixed rules (owner decisions)

- **Direction is fixed at setup and never flips.** The side with the publicly **CA-valid** HTTPS
  endpoint is the LISTENER; the other side is the DIALER (`peering_links.direction`). A link row
  stores one direction; nothing renegotiates it.
- **Public CA certs only, no pins.** The dialer verifies the partner endpoint against the system
  root pool (`nil` RootCAs — no opt-out, no `InsecureSkipVerify`, no pin field: the API refuses
  `pin`/`hub_pin` with 400). Self-signed endpoints fail at save (probe) and at dial.
- **Mutual HMAC proof-of-possession.** The link token (`hp-`+40hex, minted per side, shown once)
  never crosses the wire. Each side stores `own_hash` = SHA-256 of the token IT gave the partner
  (the verifier key) and the partner's token verbatim (the presenter secret). First frame
  `peer_hello` {proto, name, version, fed_name, nonce, proof}: proof =
  HMAC-SHA256(key=own_hash, session_binding ‖ fresh 32-byte nonce), session binding =
  `tls.ConnectionState.ExportKeyingMaterial("exf:llm-relay:peering-v1", nil, 32)` — the proof is
  bound to THIS TLS session (a captured frame cannot replay onto another connection) and to the
  token (a wrong token fails verification with no timing oracle: the listener HMACs its own digest
  per candidate link and constant-time compares). `peer_hello_ack` mirrors it in the other
  direction; both sides must prove before any frame flows.
- **Share list = explicit opt-in, local rows only.** `peering_share_models` /
  `peering_share_groups` reference LOCAL models/groups; synthetic (materialized) models and
  federated groups are refused at the write door. The share list replaces `fed_visibility` for the
  peering principal — user allowlists are never bent to a new principal.
- **Depth cap by construction: 2 hops max.** A hub advertises ONLY its local share list on a link
  (`PeerLinkShareModels/Groups` filter `NOT synthetic`), so partner-learned rows can never hop
  onto another link. A hub DOES relay a link's catalog down to its own SPOKES (negative-Origin
  catalog frames, `peer://c<conn>.p<link>`), which is family access, not a further hop.
- **Prices are gated the same way (#59, #124).** Link-learned catalogs materialize through the
  same `UpsertFedModelGated` choke point as spoke/hub catalogs: a first-learned row is BORN gated
  and a partner re-pushing changed prices for an already-learned row parks the proposal pending —
  either way serving is disabled (on the hub's `peer://p<link>` rows and on spokes'
  `peer://c<conn>.p<link>` rows) until that box's admin accepts — see federation.md →
  *Price-acceptance gate*.
- **Usernames never cross the link.** Frames carry the hub's own `fed_name` slug; the serve side
  derives the metered identity from the local link row. Partner consumption charges the per-link
  virtual account `Peer: <partner>` (id `-1_000_000_000 - linkID`, the #23 pattern).
- **Namespace uniqueness spans both federation tables (#96).** A link's namespace `<partner-slug>/`
  (the partner's handshake-reported federation name, sanitized — the literal `partner` until the
  handshake lands) must not equal any hub connection's slug on this box, and vice versa: link create
  and connection create/PATCH refuse with a 400 naming the colliding slug and the row holding it.
  Both tables mint `<slug>/…` federated rows into ONE flat namespace and each teardown prune
  (`connRemoved` / `linkRemoved`) sweeps a whole `<slug>/` prefix — two owners of one namespace
  would delete each other's groups the moment either side is torn down, until the survivor's next
  frame. Link create also refuses against the OTHER links (#136): a handshaked link whose
  `partner_name` sanitizes to the fresh link's fallback `partner` holds that namespace, and a
  second create on it is refused — never-handshaked links do not count (their `partner` is a
  placeholder with nothing materialized under it, and two pending links is the normal bootstrap).
  Residual (honest): the partner slug is the PARTNER's choice and arrives at the handshake —
  a partner renaming its federation into a local connection's slug cannot be pre-empted by any
  local create door; repair by renaming or deleting one side (colliding rows stay PATCH-able, the
  guard only refuses writes that would MOVE a namespace into another's).

## Link lifecycle

States: `pending` (configured, never handshaked) → `connected` (live channel) → `offline` (was up,
down). A link never returns to pending. The dialer retries forever with backoff; the listener
mounts `GET /federation/v1/peer-connect` always (404 unless role=hub) and resolves the incoming
proof against every enabled link's `own_hash` — no link id rides the wire, so neither side can
lie about which link it claims. Revocation is unilateral: disable/delete/rotate kicks the live
channel immediately, and the Touch sweep (≤30 s) catches revocations that bypassed the API. The
partner's side sees its own channel die and falls to `offline`; its dialer keeps retrying and
stays refused (proof matches no enabled link). A reconnect that publishes a SECOND channel for a
link CLOSES the one it displaces (`superseded` close frame, #234): the displaced channel is
unreachable by the registry's identity-checked clear, by kick, and by the close-and-wait paths,
so leaving it open would leak a socket + its pumps per replacement.

## Setup (both admins, out-of-band token swap)

1. Both boxes: role=hub + `fed_name` set (Federation page) — required, the slug namespaces every
   shared model. (#90: the settings save now enforces the name for role=hub.)
2. Side A (the CA-valid endpoint): Federation page → **Peering** button (page head, hub-only —
   #90 moved the section into a drawer) → New link, direction **listener**. The partner URL is
   **optional for a listener** (#90): A usually has no partner address yet — A dials nobody.
   Response shows A's token once → hand it to B's admin.
3. Side B: New link, direction **dialer**, partner URL = A's address (**required** for a dialer —
   that is the side that dials out), paste A's token. B's
   response shows B's token → hand it to A's admin.
4. A: Edit link → paste B's token (and fill in B's URL whenever it arrives — the listener's empty
   partner_url is a legitimate state until then; it is only used for probing the partner side).
   The channel comes up within the dialer's backoff window; both
   rows read `connected`.
5. Each side: Share → tick the models/groups the partner may see. The push is live (no reconnect).

## Admin API (all admin-only, `/api/admin/peering/links`)

| route | meaning |
|---|---|
| `GET /links` | every link + live `connected` flag; tokens never echoed (`peer_token_set` only) |
| `POST /links` `{name, partner_url, direction, peer_token?}` | create; response carries the minted `hp-` token ONCE; `400` on a CA-invalid endpoint (probe), on `pin`/`hub_pin`, on role≠hub or missing `fed_name`; transient probe failures save with a `warning`. `partner_url` is **required for a dialer, optional for a listener** (#90 — an empty listener URL skips the probe and shows as an empty cell until the partner shares theirs) |
| `PATCH /links/{id}` `{name?, partner_url?, direction?, peer_token?, enabled?}` | edit; kicks the live channel (the change alters handshake identity or the grant); empty `peer_token` keeps the stored one; an empty `partner_url` clears the listener's URL — a dialer keeps it required, judged on the **effective** state after the PATCH, so a direction-only flip of a URL-less listener to dialer is `400` and the row stays a listener (#90) |
| `POST /links/{id}/rotate` | fresh mint-once token; the old one stops verifying; kicks the channel |
| `POST /links/{id}/kick` | drop the live channel now |
| `DELETE /links/{id}` | delete + kick + purge materialized rows and the relay cache |
| `GET /links/{id}/status` | row + live partner identity |
| `GET /links/{id}/share` | current share list + candidate inventory (local models/groups only) |
| `PUT /links/{id}/share` `{model_ids?, group_ids?}` | wholesale replace (omitted half keeps its stored list); pushed to the partner immediately |

Audited as `peering.create/update/rotate/delete/kick/share`. Every read behind these routes (the link list, the status row, the share editor's three reads) runs on the request's context (#187): a peering page that is navigated away from stops mid-read and hands its pooled connection back instead of finishing a query nobody will read. The handshake and dialer paths have no request to hang a ctx on and pass `context.Background()` with the reason at the call.

## Serving & ledger

A partner request arrives on the link channel and serves HERE like a tunneled request: identity =
virtual `Peer: <partner>` account, `LocalOnly` (only this box's local models answer), key bucket
`l:<linkID>` (per-link rate bucket), in-flight cap `RELAY_PEER_MAX_INFLIGHT` (default 16) per
link — enforced in BOTH directions (requests this box opens toward the partner and requests the
partner sends here, so a loud partner cannot pile unbounded serve work on this box; the same
inbound gate guards the hub-spoke receive path since #225 — [federation.md](federation.md) →
*Request tunnel path*; `0`/negative falls back to the federation default 16, it is not an off
switch). Consumption stamps a `consumed` usage row on the virtual account with `fed_link_id=<link>`
and `fed_user=<partner slug>`; the serving box's own users consuming the PARTNER's capacity stay
plain local rows (the credit side of the cap). Spoke→hub→link transit meters a pair on the hub:
`consumed` on the spoke's hub-side owner (no link stamp) + `served` on the virtual account
(stamped) — the org cap (`FedPeerRedCheck`, folded into the same red gate as users) counts the
capacity a partner took through this box; global limit only, `limit=-1` off.

**The serve gate runs on the request's ctx (#205).** `store.PeerLinkSharesModel` — the share-list
check behind `proxy.fedShareVisible` — is the one federation read on the `/v1` request path, and
`handle()` hands it `r.Context()`: a partner that hangs up mid-request stops the gate's query and
returns its pooled connection (the pool is 4) instead of finishing a verdict nobody will act on.
A cancellation is never a policy answer: only "no such row" reads as *not shared* (→ 403), while a
cancelled or failed read is an error and answers 500 — a disconnect cannot be recorded as a
revocation. `FedPeerRedCheck` deliberately keeps `context.Background()`: its ledger walk is one
verdict per partner shared by every waiter, so one waiter's ctx must not cancel the others'.

The cap's **served** side folds two shapes of "this box consumed the partner's capacity" — plain
local rows on the link's synthetic backend, and stamped `served` rows keyed by `fed_link_id` — and
it folds them as a `UNION ALL` of two arms rather than one query with the two shapes `OR`-ed across
`usage_log → model_identity → models → backends` (#196). That sits on the federation REQUEST path,
and the old shape paid for it: a disjunction over joined columns is not seekable, so the planner
walked every row of the window and resolved each row's serving model with three index seeks to test
the arm that needed them — 270 ms at a month window on a 300 k-row ledger, and no index could help,
because 0047's `idx_usage_link_ts` is not pickable when the `fed_link_id` test is buried in an `OR`.
Split, the stamped arm seeks that index (1.3 ms) and the plain arm keeps its window walk but stops
paying a catalog walk per row: the link's model set is evaluated once per copy of the set in the
statement (three `LIST SUBQUERY`s, each with its own bloom filter) rather than per row, the identity
table is seeked per row only for rows whose own model is already on the link, and one extra one-off
`SCAN mi` builds the uid set the first disjunct wants. 173 ms at a month window, and that is the
floor: the bare window walk — a `COUNT(*)` over the same window, nothing else — measures ~130–165 ms
and the fold lands ~20–40 ms above it, because nothing indexes `usage_log.model_id` and the rows that
arm wants carry no stamp.
`UNION ALL`, not `UNION`: the arms are disjoint (a row's `fed_direction` is one value), while each
arm returns one aggregate row that a `UNION` would collapse whenever the two agree digit for digit.
The verdict must not move when the shape does, so the fold is pinned three ways:
`TestFedPeerRedCheckServedFoldMatchesJoinForm` (same rows, every identity shape, both window edges),
`TestFedPeerRedCheckServedArmsAreDisjoint` (nothing double-counts, nothing collapses), and
`TestFedPeerRedCheckServedFoldPlan` (the plan changed — with the same checks run against the old
statement so the pin cannot rot).

## Config

| env | default | meaning |
|---|---|---|
| `RELAY_PEER_MAX_INFLIGHT` | `16` | concurrent tunneled requests per peering link, both directions (one partner's in-flight load on this box, and this box's outbound); `0`/negative → default 16, not off |

## Troubleshooting

- **`pending` forever, dialer side**: partner URL wrong/unreachable, partner's listener down, or
  the token swap incomplete (`needs partner token`). The dialer logs each refusal reason.
- **`no such link on this side`**: the partner presented a proof no enabled link here matches —
  stale token (rotate happened), link disabled, or the two sides point at each other's wrong
  instances.
- **`certificate is not CA-valid`**: the endpoint presents a self-signed/unknown-issuer cert.
  Peering has no pin escape; get a public CA cert (the instance self-signed cert is for spoke
  federation pins only).
- **Partner models missing**: check the partner's share list (explicit opt-in), that the link is
  `connected`, and that the model is enabled on the partner's box.
