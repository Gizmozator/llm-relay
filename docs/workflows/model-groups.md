# Model groups — pooled replicas behind one public name

Group = public name (e.g. `qwen3-coder`) backed by N model rows on N backends; one member picked per session (KV-cache warmth). Code: `store/groups.go`, `proxy/groups.go`. Selection internals also in [fairness.md](fairness.md).

## Schema

- `model_groups {id, name UNIQUE, enabled, expose_members, price_model_id}` — default `enabled=0`: a bare insert must not advertise what cannot serve. `expose_members=1` marks a **provider pool** (ticket #31): members stay public beside the pool name (see Admin). `price_model_id` (migration 0040, #145) is the **hub-price source**: a nullable FK → `models` (SET NULL on delete) naming the member whose four prices the group publishes to the hub even when members disagree; a membership replacement that drops the source NULLs it in the same transaction (uniformity-rule fallback).
- `model_group_members {group_id, model_id UNIQUE, weight REAL=1, position INT=0, prev_visibility}` — one group per model (no nesting); `weight` seeds HRW (≤0→1), `position` = display order + tie-break.
- `models.visibility`: joining a group flips member `public→internal` (hidden from `/v1/models`, still directly requestable); leaving restores via `prev_visibility`. Under `expose_members` the rule inverts: joining forces `public`, leaving keeps `public` (the pool exposed the row; the exposure outlives the membership), and a flag flip re-applies the rule to the current members (off → `internal`).
- `models.alias` (ticket #24): globally unique second name; may not land on any other row's name/alias or a non-empty group's name (409). Admin-set on any model row via the model PATCH (**#52**; backend owners set it on their own backends' rows), and on a federated row it is the writable field on **every** role — the only one off the #116 hub-borrowed door, which additionally accepts `enabled`/`visibility`/`fed_visibility`/`fed_peer_ids` (see [federation.md](federation.md)) — the peer wire name lives separately in `models.fed_wire_name`, so claiming the alias cannot break serving.

Name ownership: group name may not collide with a public model name (either direction, `assertNoPublicModelName`/`assertNoGroupName`); group-vs-group via UNIQUE. An **empty** group reserves nothing (deleting its last member frees the name).

## Resolution (`ResolveTarget`)

Requested name → enabled group with ≥1 eligible member (member model enabled AND backend enabled — draining does NOT disqualify here) wins; else enabled model on enabled backend (public preferred, tie → lowest id); else ErrNotFound. Group with no eligible member falls through to same-name model (deliberate: empty/broken group must not dead-end). `ListPublicCatalog` (=`/v1/models`) advertises exactly the resolvable set: enabled groups with eligible member + enabled public models, deduped by name, group shadows same-name model.

## Admin

`GET/POST /api/admin/groups`, `GET/PATCH/DELETE /api/admin/groups/{id}` (members = full replacement list `{model_id,weight,position}`; PATCH also merges `expose_members` and `price_model_id` — tri-state #145: absent = unchanged, `null` = clear, model id = set; non-member source → `409 ErrPriceSourceNotMember` "price source must be a group member", validated against the FINAL membership of a combined PATCH). Enabling a group with zero eligible members → 409 `ErrNoEligibleMember`. Audited `group.create/update/delete`. Members may include synthetic federation backends (subject to fed filters) — but only on a HUB: on a spoke, membership writes naming materialized rows are rejected with 409 `ErrSpokeFedMember` (ticket #31; a spoke's groups pool its own machines). Group views carry `ranges`: per-column price/speed min–max over the healthy members (`store.ComputeGroupRanges`, same exclusions as routing; all members when none are healthy; `count` = members folded in, so a free pool renders 0.00 and only a count-0 group dashes) and — on a spoke, from the same `store.SpokePublishReport` the catalog push reads — `publish` (`{published, problem?}`): the group's verdict in the shared catalog, omitted on hub/standalone, on groups the report does not cover and on a failed report (unknown ≠ a verdict). The public listing (`/api/models`) batches members into ONE query and reads last-known health without probing (`HealthCache.StatusCached`); the admin view probes live.

## Selection at request time (`proxy/groups.go`)

1. `eligibleMembers` hard exclusions: model/backend disabled, backend draining, health-cache offline (one batched cache call), fed filters (`fedMemberFilter`: hub loop guard, spoke local-only). **Saturation never reroutes** (plan Decision 3).
2. `rankMembers`: with session id → weighted rendezvous (HRW) `score=weight/-ln(u)`, u=fnv1a(session‖0x1f‖memberModelID)+splitmix64; deterministic across restarts/instances; session share ∝ weight. Without session → least-loaded by in-flight count on member's model row (own provisional stream excluded), position breaks ties.
3. Request enters `InFlight` between 1 and 2 (provisional identity, corrected via `SetModel`). Pre-first-byte failure walks the ranked list (dial-class only → no double billing); last candidate fails → 502 + metered row. All members excluded → 503 `Retry-After: 60`.

Session key = **requested** name (group name) → affinity survives membership edits; `X-Session-Id` header overrides derivation → see fairness.md §affinity.

## Operator notes

- Utilization/live views show pools as synthetic rows (id `-groupID`): pool busy = EVERY accepting member ≥ its threshold; `utilization_pct` = MAX member load → [fairness.md](fairness.md).
- Draining a backend removes its members from new picks but lets warm sessions finish (drain mode, fairness.md).
- Weight 0 is legal (=1). Reordering `position` changes only tie-breaks/display, not HRW distribution.
- Federated groups arrive as `<slug>/<group>` (`model_groups.federated=1`) → [federation.md](federation.md).
- **Provider pools** (`expose_members=1`, ticket #31): members stay public — `/v1/models` and the Models page list the pool AND each member (users may request the pool for HA routing or a member name to pin the provider and its price). The Models page renders the pool's price/speed columns as the healthy-member range (`min–max`, one number when all agree). Responses to pool requests echo the serving member's name in the `model` field (stream and non-stream; hidden groups untouched) so the client can audit the billed price.
- **Hub price** (`price_model_id`, #145): on a spoke the group's merged catalog entry carries the SOURCE member's four prices even when members disagree — the uniform-price hold lifts. The serve gate is untouched (members must stay Share=all to be servable on the tunnel); the source's own share state does not filter the published price (the operator's label for the pool). Tunnel-served traffic bills the spoke's served usage row at the published price (`servedBillingModel`), so the family books balance; local traffic keeps billing the serving member. The Models page drawer carries the picker (spoke role only) + the publish verdict; the group table badges a held group.
