# llm-relay HTTP API contract (authoritative)

All error responses (any endpoint): `{"error":{"message":"..."}}` with proper status.
Money is always **integer micro-units** (`*_micro`); display value = `micro / 1e6`.
Prices are micro-units **per 1,000,000 tokens**. Timestamps are RFC3339 UTC.
Dates in query params (`from`, `to`) are `YYYY-MM-DD`, inclusive; default range = last 30 days.

## Dashboard API (JWT) — served on the **admin port** (default `:8081`)

All `/api/*` except login require `Authorization: Bearer <jwt>`. The embedded SPA is served from the same port; this is the port to front with the reverse proxy.

### Auth
- `POST /api/auth/login` — body `{"username","password"}` → `200 {"token":"<jwt>","user":{"id":1,"username":"a","role":"admin"}}` · `401` bad creds · `429` (+`Retry-After`) after repeated failures from one client (per-IP token bucket; any 2xx answer resets it — #231)
- `POST /api/signup` — **no auth**, body `{"username","password","code"}` → `201 {"token":"<jwt>","user":{…}}` (same shape as login — the new account lands straight in). Invite-only registration (ticket #25): `code` is a one-time invite code minted by an admin; without a live code signup is closed. Rides the **same per-IP login bucket** as login (`429` + `Retry-After`; the shared bucket refunds on any 2xx, so a successful signup's `201` restores full credit — #231). Errors: missing / unknown / expired / used / revoked code → `403` with the reason; empty username or password <8 / >72 bytes → `400` (same policy as admin user create); a reserved username → `400` (the audit actors and the usage identity labels — see **Admin — users**); username taken → `409`. The account is a plain user (`role=user`, default multiplier). The audit trail records `user.create` + `invite.use` with the new account as the actor.
- `GET /api/me` → `{"id":1,"username":"a","display_name":"Ada","role":"admin"|"user","disabled":false,"created_at":"..."}`
- `PATCH /api/me` — any of `{"display_name":"..."}` (≤64 bytes), `{"username":"..."}` (#134 self-service rename: create's validation rules apply — trim, ≤64 bytes, reserved names refused (the audit actors and the usage identity labels — see **Admin — users**); a taken name → `409 "username taken"`, matched with login's own case-sensitive lookup semantics; the original name is kept in the admin-only `previous_username` and never returned here; the token epoch is untouched, so the caller's session and API keys survive the rename and login uses the new name immediately) → updated user object. Neither field → `400`.
- `POST /api/auth/change_password` — `{"old_password","new_password"}` (new ≥8, ≤72 bytes) → `204`; `401` when the old password is wrong, `400` on validation. Changing a password revokes every JWT issued earlier for that user (they must sign in again).
- `GET /api/info` → `{"relay_url":"https://relay.example.fi","dashboard_url":"https://llm-relay.example.fi","currency":"EUR","features":["audio","chat","completions","embeddings","images","messages","moderations","responses"]}` (`currency` defaults to `EUR` when unset; empty `relay_url`/`dashboard_url` = not configured; `relay_url` is the configured `PUBLIC_RELAY_URL` root **verbatim** — the dashboard appends `/v1` for the copy field users paste into their apps. The values are validated at boot (#227): a **set** value must start with `http://` or `https://` or the relay refuses to start — a hostname or a plain IP:port origin both work (LAN hosting: `http://192.0.2.10:8080`), unset stays "not configured". When the instance has a self-signed TLS cert, `tls_fingerprint` (`sha256:…`) is added — public-safe (a hash of a public cert), shown so a spoke can pin it; absent when no cert is configured. When the fingerprint lookup itself FAILS (a transient store error, or the read's 5 s deadline expiring under a wedged pool — #243/#274), the payload instead carries `tls_fingerprint_error: true` and no `tls_fingerprint`, while still answering `200` — the flag keeps "lookup failed" distinguishable from "no cert configured", so a transient DB error never tells a spoke admin to skip `hub_pin` (#135). When the self-service backends toggle is ON, `user_backends: true` is added (ticket #35) — the flag the **My backends** nav entry gates on (the settings pair itself is admin-only); absent = off, so an off deployment's payload is exactly the pre-feature one. `features` (ticket #122) is the sorted list of generation features **THIS relay build serves** — derived from the proxy's own route registrations (registered ⇒ advertised, nothing hand-synced), so a spoke or SDK can branch on capability instead of probing-and-guessing. Unlike the ON-only flags it is emitted **ALWAYS** (the enum is the relay's identity, not a flag): absence in a response means an old relay, not a disabled feature)

### Model catalog (all users)
- `GET /api/models` → `{"models":[{"kind":"model","name":"Qwen3.8-flash-next","price_in":100,"price_out":200,"price_cache_read":10,"price_cache_write":40,"context_length":262144,"concurrency_limit":4,"max_tokens_cap":8192,"max_tokens_default":1024,"input_modalities":["text"],"output_modalities":["text"],"bench_tok_per_s":41,"bench_pp_tok_per_s":1850,"bench_at":"2026-11-20T12:00:00Z"}]}` — models usable right now (enabled model on an enabled backend); prices are micro-units per 1M tokens; `context_length`/`concurrency_limit` are admin-set (0 = unset); `max_tokens_cap`/`max_tokens_default` (#37) are the engine's per-request output ceiling / output size when the client omits `max_tokens` — admin-set or probe-proposed, 0 = unset, informational (the relay never clamps); `input_modalities`/`output_modalities` (#119) are the declared capability arrays over `text|image|video|audio` — ALWAYS present (the `["text"]` default is a statement), group rows carry the union over their eligible members; `bench_tok_per_s` (generation, TG) / `bench_pp_tok_per_s` (prompt processing, PP) / `bench_at` are the last admin benchmark (0/"" = never) — a **measured** speed is stored as whole tokens/second, floored at 1 (**#161**: one timed run is an estimate, and the raw float division seeded group weights the editor could not save); either speed may also be set manually by an admin, which leaves `bench_at` empty and is stored exactly as entered (rounding is measured-path only). Internal wiring (backend, upstream id) is not exposed. `kind` is `"model"` or `"group"`: a group row advertises a pooled public name (several machines behind one name) and carries no single flat price — its numeric fields are zero and it carries `ranges` instead (ticket #31): per-column `{"min":…,"max":…}` spans over `price_in`/`price_out`/`price_cache_read`/`price_cache_write`/`bench_tok_per_s`/`bench_pp_tok_per_s`, plus `count` — how many members were folded in (`0` = nothing counted, render a dash; `count > 0` with zero prices is a genuinely **free** pool and renders 0.00). The span covers the members routing can bill **right now** (healthy = member model and backend enabled, backend not draining, backend health-online; when no member is healthy the range falls back to ALL members — the pool is still advertised and bills at these prices when it recovers). This listing reads **last-known** health and never probes (a page load must not become a dial storm; the live dashboard keeps the cache warm). Render min–max, one number when they agree; cost and speed still follow the member that actually serves each request. A group with `expose_members` (a **provider pool**) also lists its member rows beside the pool as ordinary `"model"` rows, each with its own flat prices. `fed` (additive, #87) marks a federated entry — a materialized row, or a group with a **public** federated member (an `expose_members` pool); a hidden-membership group is never marked, because that would disclose that its hidden membership contains a federation member. Absent means local.

### Notices (all users — the dashboard banner stack, ticket #51)
- `GET /api/notices` → `{"notices":[{"id":3,"title":"Maintenance Friday","body":"down 18:00 UTC","severity":"info"|"warn"|"error","created_at":"...","expires_at":"...|null","source":"local"|"hub","key":"local:3"}]}` — every ACTIVE notice (unexpired), newest first: this server's own notices **plus** the hub-cache rows on a spoke (a hub's announcements reach spoke users through that cache, so the read works while the hub is offline). `source` attributes the poster; `key` is the stable dismissal identity (`local:<id>` / `hub:<conn>:<hub id>`) — dismissal is per-browser (localStorage), keyed on it, so a hub set-replace re-delivering the same notice does not resurrect a dismissed one. Bodies are **plain text** (never HTML/markdown — the client renders them as text). Expired rows are never served (lazy read filter). The dashboard shows the stack at the top of every page (max 3 + "+N more"), dismissed ids in localStorage.

### API keys (own)
- `GET /api/keys` → `{"keys":[{"id":1,"name":"laptop","prefix":"sk-abcd1234","created_at":"...","last_used_at":"...|null","revoked_at":"...|null","has_usage":false}]}` — live keys first, revoked last (#148). `has_usage` is the hard-delete verdict below (does `usage_log` still name this key), computed by the same predicate the purge guard uses, so the page never offers a delete the server would refuse
- `POST /api/keys` — body `{"name"}` → `201 {"id":2,"name":"phone","key":"sk-<40hex>","prefix":"sk-abcd1234"}` (full key shown ONLY here)
- `DELETE /api/keys/{id}` → `204` (revokes; own keys only)
- `DELETE /api/keys/{id}/purge` → `204` removes the key ROW for good (#148; own keys only). **Precondition: the key must already be revoked** — a live key is refused with `409 key is still active — revoke it first, then delete it` (usage is recorded after the response ends, so a live key can always have a request in flight whose row would land after the delete; the revoke is what stops new ones). `409` also while `usage_log` still names the key — the key row is what makes that key **filterable** by `key_id` (#44), so a key that ever served is revocable-only and the message says so · `404` unknown or foreign id (no existence leak, the revoke rule) · `400` non-numeric id. Residual window, by design: a request already in flight when the key was revoked can still record its row after the purge. Since #152 every usage row carries its own `key_name` snapshot, so that late row still names the key it was metered under (it does **not** render as `(deleted key)`); what it can no longer do is be filtered by the gone key's id.
- `GET /api/admin/keys?user_id=<id>` (admin, #44) → `{"keys":[{"id":1,"name":"laptop","revoked_at":null}]}` — one user's key rows, **minimal non-secret shape only** (id + name + revoked_at): the `prefix` on the own-keys list is a substring of the secret key and never rides a cross-user surface (review round). Feeds the cascading **Key** filter on the admin usage/history views: the caller picks a user, then lists that user's keys. `400` missing/invalid `user_id` · `404` unknown user · `403` non-admin

### Chat (JWT, any user — the **Chat** page, ticket #87)

The ephemeral backend-testing playground. Dispatch runs **in-process** through the full proxy pipeline with the selected key's identity (no token minting, no loopback): selection, admission, fairness, streaming and metering behave exactly as for `sk-` traffic, and the usage row lands on the selected key with `endpoint=chat`. The key is an **attribution tag** — which of your keys the usage is metered to — it does not gate what you can chat with: model availability is user-wide (the `GET /api/models` catalog: public models, groups, federated rows included). `CHAT_PAGE=0` answers `404` on both routes like they never existed.

- `POST /api/chat/completions` — body `{"key_id":1,"model":"gpt-4","backend_id":3,"messages":[{"role":"user","content":"hi"}]}` (`backend_id` optional; body capped at 8 MiB). Streams the upstream SSE through unbuffered (OpenAI chat-completions shape, `stream` forced on with usage in the final chunk); response carries `X-Relay-Backend` / `X-Relay-Model` headers naming the box and catalog name that actually served (per-reply diagnostics). For a group whose membership is **not** exposed both headers carry the group name — member names are internal wiring and never echoed (same discipline as the #31 attribution echo). `400` bad shape / `unknown or foreign key_id` (same rule as the personal `key_id` filter) / `backend_id does not name one of your backends` (unknown or foreign pin — one shape) / `backend "x" does not serve model "y"` · `403` revoked key · `404` model not in the user-visible catalog · `413` body over the cap. Errors are the OpenAI-style `{"error":{"message":…}}` shape.
- `GET /api/chat/backends?model=<name>` → `{"backends":[{"id":3,"name":"bob-box"}]}` — the pin options for one model: the backends that serve it (a plain model's own, a group's member backends), restricted to those visible to the caller (own servers for users, all for admins) and eligible to serve (member model and backend enabled, not price-gated — a price-pending member is not offered). Empty list = nothing pinnable. `400` missing `model` · `404` model not in the catalog.

### Self-service backends (JWT, any user — the **My backends** page, ticket #35)
Gated by the `user_backends` admin setting (see **Admin — settings**; default **off**).
Off, every route below answers exactly like a route that does not exist (the
plain `404` the SPA fallback returns for unknown `/api/` paths — no auth is
even consulted). On, they serve the caller's **own** backends: rows whose
`owner_user_id` is the caller. Materialized `peer://`/`hub://` rows are never
user-owned or listable here; a `remote://` row can only appear when an admin
assigned it (#19). A created backend's owner is auto-set to the caller, so
its serving credits the caller's fairness ledger (ledger rule 2). Another
user's id answers `404` on every verb (no existence leak). Creation is
rate-limited per user (login-tier sizing: burst 10, one sustained per 5 s →
`429` + `Retry-After`) and capped per user by `USER_BACKENDS_MAX` (default 5,
negative = unlimited → `400` naming the env when reached). `base_url` is
fetched server-side, so unless `user_backends_allow_private` is on it must
resolve (at write time) outside link-local / cloud-metadata ranges
(`169.254.0.0/16`, `fe80::/10`) — private LAN ranges and localhost are
allowed; an unresolvable host is refused (`400`). A `base_url` carrying
userinfo credentials (`user:pass@host`) is refused on **every** backend door,
admin included (`400`, #227) — it would otherwise persist verbatim into the
row and echo into the views and the audit detail. All mutations are audited
under the same `backend.*` actions with the acting user as actor.
- `GET /api/backends` → `{"backends":[ …same row shape as GET /api/admin/backends… ]}` (own rows only, live `online` verdict included)
- `GET /api/backends/{id}` → one backend object (own only) · `404`
- `POST /api/backends` — `{"name","base_url","api_key"?}` → `201` backend object (owner auto-set; `api_key` never echoed, `has_key` marks its presence). `400` blank name / bad URL / blocked address / cap reached · `409` name taken (one namespace with admin backends) · `429` creation rate limit
- `PATCH /api/backends/{id}` — any of `{"name","base_url","api_key","enabled"}` (`api_key:""` clears) → backend object. `owner_user_id` and `draining` are admin-only: **mentioning either is `400`**, not silently ignored. On an admin-assigned `remote://` row a real `base_url` change is `400` (the URL is the registry key; an identical echo passes). `404` not yours · `409` name taken
- `DELETE /api/backends/{id}` → `204` · `409` catalog models still reference the backend (model **removal** stays admin-only — the user surface below manages their settings, not the catalog)
- `POST /api/backends/{id}/probe` → same shape as the admin probe — discovery **proposes**, nothing is auto-added
- `POST /api/backends/{id}/models` — `{"model_ids":[…]}` → `201 {"created":[…],"skipped":[…]}` (same batch rules as the admin route)

### Self-service models (JWT, any user — the **My backends** page, ticket #36)
Rides the same `user_backends` toggle as **Self-service backends** (off = every
route answers the plain `404` of a route that does not exist, no auth consulted).
Covers the models on backends the caller **owns** (guard:
`models.backend_id → backends.owner_user_id = caller`): another user's model,
an admin-owned model, and a materialized `peer://`/`hub://` row are invisible
here — every verb answers the uniform `404`, and the guard runs **before** any
FIELD-DEPENDENT validation, so no field-rule answer can confirm that an id
exists. Two doors sit ahead of the guard and are ownership-independent by
construction — a non-numeric id (`400 "bad id"`) and an undecodable body
(`400 "invalid JSON"`): neither consults the row, firing identically for
foreign and owned ids, so neither leaks existence; a decodable body on a
foreign row still meets the guard first, before any field rule can speak
(the #303 scoping, mirrored from the store-layer header). A model an admin
moves onto another backend simply leaves the caller's reach. Prices set here
are what consumers pay and what the owner earns: they feed billing and the
fairness ledger exactly like admin-set prices (the proxy re-reads the row per
request — an edit bites the very next request). `visibility:"public"` lists
the model in the public catalog with the same semantics as admin-set; sharing
to federation
still needs `fed_visibility` + the allowlist (#21). All mutations are audited
as `model.update` under the same actions the admin surface uses, with the
acting user as the actor.
- `GET /api/models/mine` → `{"models":[ …same row shape as GET /api/admin/models… ]}` — models on the caller's own backends only
- `PATCH /api/models/{id}` — any of `{"enabled","visibility","alias","price_in","price_out","price_cache_read","price_cache_write","price_image","context_length","concurrency_limit","busy_threshold_pct","max_tokens_cap","max_tokens_default","input_modalities","output_modalities","fed_visibility","fed_user_ids","fastpass_mode","fastpass_user_ids","fastpass_schedule","fastpass_limit","fastpass_slots"}` → model object. Same validation, pairing rules (`fed_user_ids` only with `fed_visibility:"allowlist"`, `fastpass_user_ids` only with `fastpass_mode:"allowlist"`, unknown user ids → `400`, both lists capped at 256 entries → `400` naming the cap (#73)) and fast-pass cross-field invariants as the admin model PATCH (see **Admin — models**). `price_image` (#118) is micro-units **per image** (not per 1M), negative → `400`. `input_modalities`/`output_modalities` (#119) are string arrays over `text|image|video|audio` (unknown value → `400`; setting either marks the pair manual). `alias` (#52) is the owner's local second name for a model on their own backend — omitted leaves it alone, `""` clears it; trimmed, refused with `400` when equal to the row's own name, collisions with other rows answering `409 "alias already in use"` (the occupancy disclosure below). Platform fields — `name`, `bench_tok_per_s`, `bench_pp_tok_per_s`, `backend_id`, `group` — stay admin-only (catalog/routing identity spans backends): **mentioning any is `400`**, not silently ignored. `404` not yours / materialized / unknown id · `400` validation
- **Residual occupancy signal on this surface (#303 — accepted risk, disclosed, unchanged by design):** the anti-oracle guarantee above protects ROW identities only. Alias uniqueness is global but app-enforced (the DB index is per-backend, migration 0022), so the alias guard, in its alias arm, counts every other row's name/alias and every non-empty group's name with no owner/visibility filter: a colliding alias answers `409 "alias already in use"` — byte-identical whether the claimant is your own row, another tenant's internal/private model you cannot see, or an ownerless materialized federation row — and the same claimed strings surface through discovery-add's `skipped` list (`POST /api/backends/{id}/models`). Neither response names an owner, an id, or which category collided; subtracting your own visible namespace is what reveals a FOREIGN claim. No public catalog or relay listing exposes aliases or ownership (the relay's `owned_by` is the constant `"llm-relay"`), so there is no way to look up who holds a taken name. Inherent to a globally unique namespace, triaged LOW and accepted (#299); the row-id/ownership `404` discipline is untouched.
- `GET /api/users` → `{"users":[{"id":1,"username":"a","display_name":"Ada"}]}` — the minimal identity list the share / fast-pass allowlist pickers need (no role, multiplier or disabled columns; those stay on `/api/admin/users`)

### Usage (personal endpoints always scope to the caller — admins included; the `/api/admin/usage/*` variants are unscoped and accept `user_id` & `key_id` filters)
Proxy requests may carry `X-Session-Id: <string>`; without it the relay derives a stable session id (hash of key+model+first user message) for conversation-shaped endpoints. Session ids appear on usage rows and as a `group_by` value. Every **client-supplied** id is stored as its stable `h:<sha256>` digest — whatever its length or shape (#72 bounded the stored size, #226 made that normalization total so a client-minted raw id can never impersonate another session's digest) — so a header groups consistently and never lands raw. Ids the relay derives itself skip that seam and persist in their own bounded generated forms — `chat:<16 hex>` for dashboard chat, a bare 16-hex conversation hash (key + model + first user message) otherwise — so those exact shapes appear in `session_id` by design; neither is ever unbounded. Rows written before #226 keep their older form (short ids were stored verbatim), so a session's history can split across the upgrade boundary once.
All four usage reads (`summary`, `detail`, `requests`, `requests/export`) share the `key_id=<id>` filter (#44): narrow everything to the requests made with one access token. `key_id` must be a **positive** integer — `0` (the store's no-filter sentinel) and negatives are `400`, never a silently-widening filter. On the **personal** routes the id must be one of the caller's own keys — a foreign or unknown id is `400` (`unknown or foreign key_id`; the filter must not double as a probe for other users' key ids); a store failure behind that check is `500 "internal error"` like every other DB fault, never a 400 carrying driver text. The **admin** routes may name any key and combine `key_id` with `user_id`. Rows that never had a local key (the synthetic federation key, `api_key_id 0`) stay visible with no key filter and are excluded when a specific key is picked.
- `GET /api/usage/summary?from&to&model=&key_id=&group_by=day|user|user_id|key|model|ip|endpoint|session&tz_offset=` (default `group_by=day`; `model` = **alias-folded** match (#24): matches either the canonical name or the alias of the resolved model row, and `group_by=model` folds alias requests into the canonical bucket — one model never splits across its two names; rows whose model row is gone keep their raw name; `group_by=user_id` (#146) buckets by the account's **id** (`"0"` = this box's own federation identity — a spoke's served rows, which the Total column does not list as an account) instead of the display name, so deleted users never collapse into one bucket — this is what the fairness panel's Total column reads, so that figure is this endpoint's figure by construction)
  → `{"currency":"EUR","totals":{"requests":0,"prompt_tokens":0,"completion_tokens":0,"cached_tokens":0,"cache_write_tokens":0,"cost_micro":0},"groups":[{"key":"2026-11-20","label":"2026-11-20","requests":0,"prompt_tokens":0,"completion_tokens":0,"cached_tokens":0,"cache_write_tokens":0,"cost_micro":0}],"truncated":false,"anchor":"local","since":"2026-11-06T22:00:00Z","until":"2026-12-06T22:00:00Z","from":"2026-11-07","to":"2026-12-06","tz_offset":120}`
  **The resolved window (#154)** — `anchor` / `since` / `until` / `from` / `to` / `tz_offset` say which interval the numbers actually sum, so a client never re-derives one: `anchor` is `"local"` here (the viewer's calendar days), `from`/`to` are the local dates the filter resolved to after defaults were filled in, `tz_offset` is the offset they were read at, and `since`/`until` are the UTC instants those local days compile to (`since` inclusive, `until` **exclusive** — the same pair the SQL bound, computed by `store.UsageFilter.ResolvedBounds`, never a second copy of the arithmetic). The federation stats endpoints answer `anchor:"utc"` instead: the fairness ledger is UTC-anchored **by design** (an accounting artifact reconciled across boxes must not read differently per viewer), so the two surfaces bound different instants under one "last 30 days" label and each payload now states its own anchor instead of leaving the reader to discover it.
  `truncated` (#49): `true` when the bucket list hit the server cap (10 000 buckets). `group_by=session`/`ip` bucket on client-influenced values (the stored session id — an `h:<sha256>` digest for client-supplied ids (#226), a bounded server-generated form otherwise — and the client IP), so the materialized set is hard-bounded; the cap cuts after `ORDER BY key`, so hidden buckets can include cost-heavy ones while `totals` stay exact. Day buckets can never exceed the retention bound, so the flag only ever flips on the client-mintable dimensions. **`group_by=user` is the exception (#150)**: its labels are resolved in Go, so the cap counts distinct **user ids** *before* same-label buckets are folded — when it bites, a label bucket can be **partly** materialized (e.g. `(deleted user)` covering the first few of many deleted accounts) and later labels are dropped whole, where the other dimensions only ever drop whole buckets. The promise is the same either way: `truncated: true` says the list is short and `totals` stay exact. The dashboard banners the note only while it is set AND the breakdown panel is rendering the buckets from that very payload — a stale dimension's retained flag never surfaces under a switched heading, and never beside the panel's error banner (#278).
  (`key`/`label`: day → date string; user → the account's username, plus the **full** identity vocabulary of `usage_log.user_id` (#150): `(deleted user)` **only** for a real `user_id ≥ 1` whose `users` row is gone, `federation` for this box serving the federation (a spoke's own served rows, `user_id 0`), `Federation` for the remote side unsplit (`-1`), `Federation - <hub>` for one federation through one hub connection, and `Peer: <partner>` for a peering partner org — the fairness ledger's own names, so the Usage and Fairness pages cannot name one row differently. Those labels are display text, not keys (a summary bucket carries no id), so a consumer that must tell an account from an identity reads the row's `user_id` on the detail/requests feeds and never infers origin from the label text; key → the key name **as recorded on the row** (`usage_log.key_name`, #152 — it survives the key row being deleted), or `federation` (`federation · <peer>` when the row names a hosting peer) for rows that never had a local key — the synthetic federation key, `api_key_id 0` — and `(deleted key)` only when the row names a local key but carries no name of its own (a row that predates the snapshot and whose key row is gone); model → model name; ip → client IP; endpoint → endpoint id; session → the **full** stored session id — exact-identity grouping (#273 removed the 12-char prefix window that could merge distinct `h:<sha256>` digests sharing their first 40 bits; rows predating #226, stored verbatim, simply bucket finer)
  `tz_offset` (optional, integer **minutes east of UTC**, `-1440..1440`; non-integer or out of range → `400`): the viewer's UTC offset. It moves the **day group key** to the viewer's local date (buckets split at the viewer's local midnight instead of UTC) and reads `from`/`to` as **local** dates (local midnight at the offset; the default last-30-days range anchors on the viewer's today). Absent = `0` = plain UTC, exactly the historical behaviour — callers that do not send it are unaffected. The day keys then carry local dates. **Known limitation (fixed-offset approximation):** one offset applies to the whole range — the viewer's offset of *now* — with no DST history per day. `GET /api/usage/detail` accepts the same parameter for consistent range bounds (it has no day grouping).
- `GET /api/usage/detail?from&to&model=&key_id=&page=1&page_size=50` (`model` filter alias-folded, same rule as the summary; the History feed and its CSV export share it) → `{"total":123,"rows":[{"id":1,"ts":"...","user_id":3,"username":"bob","key_name":"laptop","key_local":true,"fed_peer":null,"client_ip":"1.2.3.4","session_id":"a1b2c3d4e5f6","endpoint":"chat","model_requested":"halogen","prompt_tokens":10,"completion_tokens":20,"cached_tokens":0,"cache_write_tokens":0,"cost_micro":300,"streamed":true,"usage_estimated":false,"status_code":200,"latency_ms":1200,"error":null}]}` (newest first)
  `user_id` (#150) is the row's raw `usage_log.user_id` (a NULL reads as `0`) — the fact `username` is derived from, and the only stable way to say what a row's user **is**: `≥ 1` a local account (its name, or `(deleted user)` when that account row is gone), `0` this box's spoke federation identity, `-1` the plain federation account, `≤ -2` one federation per hub connection, `≤ -1e9` a peering partner org. **Key origin on this id, never on the label text**: every deleted account shares `(deleted user)`, and `Federation - <hub>` / `Peer: <partner>` read whatever the operator named that hub or partner. Those label shapes are refused as usernames, so a real account can never occupy one (#150).
  `key_name` is the key's name **as recorded on the row** (since #152): it does not depend on the `api_keys` row surviving, so a purged key's rows and a deleted account's rows still name the key that served them, and renaming a key never rewrites rows it already billed. A federation row (the synthetic key) always reports an empty `key_name` — the marker below is its label, never a borrowed name. `key_local` says whether the row ever referenced a **local** API key: with an empty `key_name` it separates a genuinely deleted key (`key_local:true` — no name was recorded and the key row is gone, i.e. a row that predates the snapshot) from federation/spoke origin (`key_local:false` — the synthetic federation key, `api_key_id 0`; the dashboard labels those `federation`, appending ` · <peer>` from `fed_peer`, the hosting peer's name). `fed_peer` is admin-view data (another user's peer is wiring): the personal routes zero it, exactly like `model_upstream`.

- `GET /api/usage/requests?from&to&model=&key_id=&session=&page=1&page_size=100` and `GET /api/admin/usage/requests?...&user_id=` — the per-request **History** feed (#27): the same row shape as `/api/usage/detail` (newest first, same `user_id`/`key_local`/`fed_peer` rules below), plus a `session` filter (**exact** `session_id` match). `page_size` defaults to **100**, clamped to 1–500; `page` is 1-based (a page past the end returns empty `rows` with the honest `total`). The admin route additionally accepts `user_id`; on the personal route it is ignored (own rows only, admins included). Rows obey usage retention: purged rows are gone here too. → `{"total":123,"rows":[ …same fields as detail… ]}`
- `GET /api/usage/requests/export?...` / `GET /api/admin/usage/requests/export?...` — the same filters, no paging: streams **all** matching rows as `text/csv` (`Content-Disposition: attachment`, filename `usage-requests-<from>_<to>.csv`), newest first, capped at **50 000 rows**. When the cap bites: `X-Export-Truncated: true` (alongside `X-Total-Count`) and the file ends with a `# truncated: first 50000 of N matching rows …` note line. The read runs on the request context: a client that disconnects mid-download cancels the scan. If the stream dies after the 200 headers were sent, the file ends with a `# incomplete: export stopped after N rows (…)` note line instead (the status cannot change retroactively — the note is the honest signal). Concurrency is bounded process-wide: at most **2** exports at a time, and a request arriving while both slots are busy is refused immediately with `429` + `Retry-After: 5` (no queueing — a waiting client would hold its own request open). Each response's final write also carries a per-response **60 s write deadline** (#229): a download whose reader stalls — stops reading — loses the rest of the file at that point (the same `# incomplete:` note) and gives its slot back at once, so two stalled downloads can no longer lock the export feature out for everyone; honest capped downloads finish in seconds, far inside the bound. Columns: `ts, username, key_name, endpoint, model_requested, session_id, client_ip, prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens, cost_micro, streamed, usage_estimated, status_code, latency_ms, error` (`ts` is the raw UTC RFC3339 stamp; the dashboard renders it local). `model_upstream`/`fed_peer` are not export columns (admin-only wiring on the JSON feed).

### Live dashboard
- `GET /api/live?window=60` and `GET /api/admin/live?window=60` (`window` in minutes, default 60, clamped to 5–360)
  → `{"buckets":[{"minute":"2026-11-21T12:34","requests":0,"prompt_tokens":0,"completion_tokens":0,"cached_tokens":0,"cache_write_tokens":0}],"active":[{"model":"halogen","count":1}],"models":[{"id":1,"name":"halogen","backend":"halogen (iGPU)","online":true,"draining":false,"active":1,"concurrency_limit":4}],"util":[{"model":"halogen","values":[0,12.5],"concurrency_limit":4,"queued":2}]}`
  The live view is **server-wide for every logged-in user** — its job is answering "is the server free" (owner decision); cost is deliberately not exposed here (per-user cost lives on the Usage pages). The admin variant additionally accepts `user_id=<id>` as a drill-down (ignored on the personal route).
  **Admin route only** (absent from the personal response): `connections` — one row per proxied request `{"id","user","key","model","endpoint","session","ip","streaming","running","started_at","ended_at","seconds"}` — active streams (`running:true`, `seconds` = elapsed run time) plus streams that finished within the last 60 s (`running:false`, `ended_at` set, `seconds` = total duration), so short requests are visible between the 5 s polls; in-memory, oldest start first. `id` (ticket #38) is the process-local stream counter: the dashboard renders **one row per running stream** keyed by it (a stream runs once, so running rows equal real concurrency) — `started_at` is second-precision and parallel subagents can start within the same second, so it cannot key rows. Finished streams the dashboard folds per user+key+model+endpoint+session+IP into one dimmed `done Xs ago ×N` row (plan 2026-11-21: keeps a busy session visible across tool-call gaps without one row per turn). Also `last_used` — per-user most recent usage row within 24 h `[{"user","last_used"}]`, newest first. The dashboard renders both as relative times ("1 min ago") and refreshes them with the same 5 s poll. Also `price_pending_count` (#124) — the number of materialized rows awaiting price acceptance; the global warning banner rides this field so it needs no endpoint or poll of its own.
  `buckets`: one entry per minute over the last `window` minutes, zero-filled; a request lands in the minute it **completed** (usage rows are recorded at completion). `active`: in-flight proxied requests per model, all users — in-memory only, cleared by a restart. `models`: enabled catalog models, one row per physical model row with its `id` (group members share a name by design, so consumers must key rows by `id`, not name); `online` = model enabled ∧ backend enabled ∧ backend reachable (GET `/health`, any HTTP answer counts except 5xx — 503 "not ready" and 502/504 from a fronting proxy both mean down; probed at most once per 60 s per backend); `draining` = backend is being taken down (new sessions refused); `concurrency_limit` = that row's slots (0 = unset); `queued` (ticket #33, omitted when 0) = requests waiting for a slot on the row's admission gate (`active` counts running AND queued; honest running = active − queued; under the admin `user_id` drill-down `queued` counts only that user's waiters, so the subtraction never mixes scopes) and `fastpass_armed` (omitted when false) marks the priority window open — pool rows sum members; `upstream` = engine-side model id, **admin route only** (wiring). On the personal route the model list is group-aware: each ENABLED group with a servable member appears as one synthetic pool row keyed by the **group's** public name (`pool: true`, an explicit marker so consumers need not re-derive it; id = `-groupID`, a synthetic marker that cannot collide with a real model row id; pool-total `active`, summed `concurrency_limit` (0 = unknown), zeroed backend/`online`/`draining`); disabled groups and plain internal (non-member) models are hidden; the pool row **shadows** any same-name public standalone row (the store resolves the name to the group, so the shadowed row is hidden too — the live view matches the catalog); internal member names fold into the group name in `active` and `util` for every group, disabled ones included (their members stay requestable by name), while public member names stay as requested. `util`: per-model utilization — busy % of each minute (`values` aligns with `buckets`), from each request's wall-clock duration distributed across the minutes it occupied, **including streams still running** (their elapsed time is folded in live from the in-flight tracker, so a long request shows busy while it runs, not retroactively at completion); >100 % = parallel streams; `concurrency_limit` (0 = unset) lets the client scale the axis to `limit × 100 %`; a federation double entry (two `usage_log` legs for one routed request) contributes **one** window per occupation, so a hub's graph matches the serving spoke's (#165). A util row's `group` (#158, omitted when the row is in no enabled group) names the group the row's model is a member of, so the dashboard folds a member's series under its pool instead of drawing two peer lines for one traffic — on the admin route too, where the server-side member→pool fold does not run; the pool row itself and plain standalone rows carry none, and the fold never sums (the group's series is its own reading, the members stay individual).

### Agent API (relay port, `sk-` keys)
- `GET /v1/agent-guide` (**no auth**, `text/markdown`) — the integration guide to hand to an AI agent: token creation, MCP config, REST usage, status semantics. The `PUBLIC_RELAY_URL` server root (no `/v1` by convention) and `PUBLIC_DASHBOARD_URL` are interpolated verbatim into the text — whatever origin was configured (hostname or IP:port, scheme included) is what the guide's examples show (unset relay keeps the placeholder visible; unset dashboard drops the mention).
- `GET /v1/utilization` (bearer `sk-` key)
  → `{"window_minutes":5,"models":[{"id":7,"name":"halogen","online":true,"draining":false,"active":1,"concurrency_limit":4,"utilization_pct":37.5,"status":"free","queued":0}]}`
  `id` is the physical model row id: same-name rows are distinct members of one model group (several machines behind one public name), so consumers must key rows by `id`.
  Server-wide by design (delegation decisions are global truth). `utilization_pct` credits streams still running (folded from their start time, not waiting for the usage row written at completion). `status`: `offline` (backend unreachable) | `draining` (admin is taking the backend down: new sessions get `503` + `Retry-After: 60`, sessions active within 15 min may continue) | `busy` (`active ≥ concurrency_limit` when set, or mean `utilization_pct ≥` the model's `busy_threshold_pct` over the window; 0 = default 80) | `free`. Visibility: the row list depends on the key's owner. **Non-admin keys receive the advertised catalog** — what `/v1/models` actually serves: one synthetic row per enabled group (name = group name, `id` negative `-groupID` marking the synthetic row, summed member `active` and `concurrency_limit` (0 = unknown), `online` when any servable member's backend answers, `draining` when nothing servable accepts new sessions, `utilization_pct` folding member-keyed busy into the group name; a pool counts `busy` by threshold only when the pooled busy reaches the strictest member threshold — one member below its own threshold keeps the pool readable as not-busy) plus the deduped public rows (enabled model on an enabled backend, same-name rows collapse to the resolver winner, rows shadowed by a group name are dropped). **Admin keys receive the physical rows** — every enabled model including internal group members, keyed by real row id. `group` (#158, omitted when the row is in no ENABLED group) names the model group the row is a member of, so a consumer reads a member row as a child of its pool instead of an independent consumer: it is never set on a pool row (that row IS the group), on a row in no enabled group, or — on the non-admin view — on a member whose group's pool row is not emitted (a disabled group, or one with no servable member, advertises no pool row, so naming it would point at a name the catalog does not serve). Additive by design: the member row is NOT removed or merged away (the payload is public — agents and the MCP `check_utilization` tool read it, and a member a provider pool exposes stays reachable by its own name), and the pool row's `utilization_pct` stays the MAX per-member load, never a sum — a consumer that folds members under their group must show the group's own figure and keep each member's reading individual, because summing the members double-counts the way #165 did for busy time. `queued` (ticket #33, omitted when 0) = requests waiting for a slot on the row's admission gate right now; `active` counts requests in the system (running AND queued), so the honest running count is `active − queued`; `fastpass_armed` (omitted when false) marks the priority window open (pool rows: any member); `max_tokens_cap` (#37, omitted when unset) = the row's per-request output token ceiling — an agent sizes `max_tokens` at or below it; a pool row carries the MIN over its accepting members (an unset `0` never wins over a stated cap). `utilization_pct` counts **one busy window per physical occupation** (#165): a request this box routes to a peer is metered as two `usage_log` legs (spend + credit) and only the primary leg feeds the busy math, so a hub and the serving spoke report the same percentage for the same instant, while a served row that is the only row this box holds — this box served the request itself — counts normally. Values above 100 % stay intended semantics (parallel streams stack), never a doubling.
- `POST /mcp` (bearer `sk-` key) — stateless MCP over streamable HTTP (JSON-RPC 2.0, plain JSON responses; no sessions/SSE). Methods: `initialize` (version negotiation, `serverInfo`, `instructions`), `ping`, `notifications/*` → `202`, `tools/list`, `tools/call`. One tool: `check_utilization` (optional `model` string argument filters the list; a non-string argument → `-32602`, a name matching no enabled model → in-band `isError`), returning the REST payload as `structuredContent` + text. Unknown method → `-32601`, unknown tool → `-32602`, bad JSON → `-32700`, oversize body (>1 MiB) → HTTP 413, tool *execution* failures are in-band (`isError:true`, generic message — internal errors are logged, not leaked). Any notification (absent `id`), malformed or not, gets `202` with no body.

### Admin — users
- `GET /api/admin/users` → `{"users":[{"id":1,"username":"a","display_name":"Ada","role":"admin","disabled":false,"created_at":"...","price_multiplier":1,"pass_changed_at":"...|"}]}` (`pass_changed_at` = last password change; JWTs issued earlier are revoked; `""` = never). A renamed account also carries `previous_username` (#134): the name it was created with, stamped on the first rename and preserved through later ones; absent = never renamed. Admin-only like `price_multiplier` — `userView` (login, `/api/me`) never includes it.
- `POST /api/admin/users` — `{"username","display_name"?,"password","role":"admin"|"user"}` → `201` user object. **Username rules** (one gate for every writer — signup, admin create and both rename routes): trimmed and non-empty, ≤64 bytes, and reserved names refused with `400 "username is reserved"` — the audit actor namespace (`system`, `user#<n>` — #135) and the usage identity vocabulary (`federation`, `Federation`, `Federation - <hub>`, `Peer: <partner>`, `(deleted user)` — #150; exact match for the fixed markers, a prefix rule for the two families whose tail is a hub or partner name). The reason is the same in both cases: a name folded into a machine-owned bucket — an audit actor, or a usage row's federation identity — could never be untangled from it later, so the names are refused at the writers instead of filtered at read.
- `PATCH /api/admin/users/{id}` — any of `{"password","disabled","role","display_name","price_multiplier","fed_red_limit","fed_red_exempt","username"}` → user object. `price_multiplier` (float >0, default 1) scales every cost recorded for that user at request time (snapshot semantics: changing it never rewrites existing rows). Admin-only: `GET /api/me` deliberately omits it. `fed_red_limit` (ticket #26) is the per-user fairness red-limit override: `≥ 0` sets the maximum red for that account (in the global unit), a negative value clears it back to inherit the global limit, absent leaves it unchanged, `> 1e12` → `400`. `fed_red_exempt` (ticket #58) is the explicit exempt switch: `true` marks the account exempt — never cut off whatever the global limit (stored as the negative sentinel `-1`); `false` clears back to inherit (same landing spot as a negative `fed_red_limit`); absent leaves the state unchanged. `fed_red_exempt: true` together with `fed_red_limit` → `400` (contradictory). In the user object the column reads back three-state: `null` = inherit, `-1` = exempt, `≥ 0` = explicit limit. Admin-only like `price_multiplier` (never on `/api/me`); admins are exempt from enforcement anyway. Guard: an update that would leave zero enabled admins → `400`; setting a password >72 bytes → `400`. `username` (#134) renames the account: create's validation applies (trim, ≤64 bytes, reserved names → `400` — the audit actors (#135) and the usage identity labels (#150); see **POST /api/admin/users**), a taken name → `409 "username taken"` (matched with login's case-sensitive lookup semantics — a case variant is legal); the original name is kept in `previous_username` (admin surface only) and the token epoch is untouched — the target's sessions and API keys keep working and login uses the new name immediately. Audited as `user.rename` with `old → new`.
- `DELETE /api/admin/users/{id}` → `204` — permanent removal (the `disabled` toggle stays the soft lever). Guards: your own account → `400`; the last enabled admin → `400`; a user who still owns federation servers → `409` (delete/reassign the servers first). The account's API keys are deleted with it; backends it owned become unowned; `usage_log` rows survive (user_id has no FK — they read as an unknown user); the audit trail keeps the username snapshot of every past act.

### Admin — invites (ticket #25 — the **Users** page)
One-time signup codes. Same token discipline as keys/peer tokens: the code (`inv-<40hex>`) is shown **once** at creation, only its SHA-256 hash is stored, and it never appears in any later response or in the audit trail.
- `GET /api/admin/invites` → `{"invites":[{"id":1,"label":"friend","created_by":1,"created_at":"...","expires_at":"...|","used_by":2|null,"used_at":"...|","revoked_at":"...|","used_by_name":"bob|","status":"unused"|"used"|"revoked"|"expired"}]}` — newest first. `status` is derived (revoked > used > expired > unused); `expires_at:""` = never expires; `used_by_name` is the invitee's username (empty while unused — and if the invitee account was later deleted).
- `POST /api/admin/invites` — `{"label"?,"expires_at"?}` (`label` ≤64 chars; `expires_at` RFC3339, must be in the future) → `201 {"invite":{…},"code":"inv-…"}` — the plaintext code is returned **only here**. `400` on an over-long label or a malformed/past expiry.
- `POST /api/admin/invites/{id}/revoke` → `204` (idempotent — re-revoking is also `204`) · `404` unknown id · `409` the code was already used (revocation is not an undo — the account it created stands).

### Admin — notices (ticket #51 — the **Notices** page)
Admin announcements shown to users as dashboard banners (maintenance windows, incidents, model changes). Any server mode: a hub's set additionally reaches every spoke's users via the fed `notices` frame; a spoke's notices are for its own users only and never travel up. Active until deleted or expired; **at most 10 active** local notices — creating at the cap AUTO-RETIRES the oldest active notice in the same transaction (the response names it and the retirement is audited). All mutations audited (`notice.create` / `notice.retire` / `notice.update` / `notice.delete`).
- `GET /api/admin/notices` → `{"notices":[…same row shape as GET /api/notices…]}` — this server's own active notices, newest first. Hub-cache rows are NOT listed (they are managed at the hub).
- `POST /api/admin/notices` — `{"title","body"?,"severity"?,"expires_at"?}` (`title` required, ≤200 chars; `body` plain text ≤4000 chars; `severity` `info`(default)|`warn`|`error`; `expires_at` RFC3339, must be in the future, omitted = stays until deleted) → `201 {"notice":{…},"retired":{"id":1,"title":"…"}?}` — `retired` present when the create auto-retired the oldest to stay under the cap. `400` on validation.
- `PATCH /api/admin/notices/{id}` — any of `{"title","body","severity","expires_at"}` (`expires_at: null` clears the expiry; a set value must be a future RFC3339) → `200 {"notice":{…}}`. `400` on validation / empty body · `404` unknown id · `409` the row is a hub-cache row (managed at the hub).
- `DELETE /api/admin/notices/{id}` → `204` · `404` unknown id · `409` hub-cache row.

### Admin — backends
- `GET /api/admin/backends` → `{"backends":[{"id":1,"name":"halogen","base_url":"http://llm-host:8731","has_key":false,"enabled":true,"draining":false,"online":true,"health_error":"","last_probe_at":"...|null","last_probe_error":"...|null","server_version":"...|null","created_at":"...","model_count":2,"owner_user_id":2|null}]}` — `online` is the **live** reachability verdict (shared health cache, re-probed at most once per minute per backend; disabled backends are offline without a probe) and `health_error` explains a live `false`; `last_probe_*` are the stored result of the last manual Probe only; `owner_user_id` is the fairness-credit owner (ticket #12) — the user credited in the federation ledger when this backend's own hardware serves; `null` means the **server itself** owns the backend (ticket #47, "Server — free to downstream"): free for this relay's own users and, on a hub, for the whole federation family. On a synthetic `peer://<id>` backend it resolves through the **peer's owner** (the row itself carries none — federated hardware is owned via the peers table), so the Owner column names the account behind the spoke; `hub://` rows and ownerless peers stay `null`
- `POST /api/admin/backends` — `{"name","base_url","api_key"?,"owner_user_id"?}` → `201` backend object. `owner_user_id` (ticket #12) sets the fairness-credit owner up front; a non-existent user id → `400`. A `base_url` carrying `user:pass@` credentials is refused (`400`, #227)
- `POST /api/admin/backends/remote` — `{"name"}` → `201 {"backend":{...},"token":"rb-..."}`: creates a **remote backend** (plan 2026-11-24-remote-backend-v1) — a backend row with `base_url = remote://<id>` and a fresh connect token shown **once** (only its SHA-256 hash is stored). `400` missing name · `409` name taken (one namespace with plain backends)
- `POST /api/admin/backends/{id}/remote/rotate` — replaces a remote backend's connect token (the old one dies with the call, and the live connector channel is dropped) → `200 {"token":"rb-..."}`. `404` unknown id · `400` not a remote backend
- `PATCH /api/admin/backends/{id}` — any of `{"name","base_url","api_key","enabled","draining","owner_user_id"}` (`api_key:""` clears; `owner_user_id:0` clears the fairness owner, a positive id sets it — a non-existent user → `400`) → backend object. On a **remote** row `base_url` edits are refused (`400` — the URL is the registry key), and disabling drops the live channel at once
- `DELETE /api/admin/backends/{id}` → `204` · `409` if catalog models still reference it · a live remote connector channel is dropped
- `POST /api/admin/backends/{id}/probe` → `{"ok":true,"server_version":"0.18.22|","error":"","models":[{"id":"halogen-qwen3.8-flash-next","in_catalog":true,"model_id":3|null,"context_length":262144,"max_tokens_cap":8192,"max_tokens_default":1024,"input_modalities":["image","text"],"output_modalities":["text"],"detected":true}]}` — the meta fields are what the engine advertises on its `/v1/models` entry (#37, each omitted when the engine does not state it): a PROPOSAL only — the probe writes **no catalog value**, so catalog values are never overwritten by a later probe; the sync UI adopts them for the rows the admin adds. What the probe *does* write: its own verdict and the engine's version on the **backend** row (`last_probe_at`/`last_probe_error`/`server_version`, via `RecordProbe`) and, since #132, the **bounded raw `/v1/models` entry** it read for every catalog row whose upstream id it saw (`models.raw_entry`, ≤8 KiB, replaced with a visible marker when the engine sent more) — a diagnostic copy that nothing serves, routes or meters from, overwritten by each probe that sees the row and never by a manual PATCH. `input_modalities`/`output_modalities` + `detected` (#119): the DETECTED modality pair, read from the entry's WHOLE JSON by the embedded detection table (#129) — engine-declared lists at any known path (top level, `architecture.*`, …) → direction cues over `labels`/`recipe`/`id`/`checkpoints` keys (Lemonade-style engines declare no arrays) → pinned name heuristics → `text`/`text`; every cue names ONE direction, so a vision LLM never claims image output, and a specialized-pipeline cue replaces the `text` default on its own side (whisper input is `audio` alone, a generator's output is `image` alone) (#129) — see `docs/workflows/modality-detection.md` — emitted together with `detected:true` only when detection says more than the default; also a proposal only. For a **remote** backend the probe rides the connector's live channel (`GET /health` + `/v1/models` frames answered by the box against its engine); an offline backend fails fast with `ok:false` instead of hanging
- `POST /api/admin/backends/{id}/models` — `{"model_ids":["halogen-qwen3.8-flash-next"],"modalities":{"halogen-qwen3.8-flash-next":{"input_modalities":["text","image"],"output_modalities":["text"]}}}` → `201 {"created":[{"id":3,"name":"halogen-qwen3.8-flash-next","upstream_model":"halogen-qwen3.8-flash-next"}]}` (skips already-present ids). `modalities` (#119, optional): the probe's detected pair per upstream id — a NEW row is born with it and source `auto`; rows already in the catalog are skipped and never touched (a re-scan cannot overwrite declared modalities); a value outside `text|image|video|audio` → `400` and nothing is created

### Admin — models (public catalog)
- `GET /api/admin/models` → `{"models":[{"id":1,"name":"halogen","backend_id":1,"backend_name":"halogen","upstream_model":"halogen-qwen3.8-flash-next","visibility":"public","enabled":true,"price_in":100,"price_out":200,"price_cache_read":10,"price_cache_write":0,"context_length":262144,"concurrency_limit":4,"busy_threshold_pct":80,"max_tokens_cap":8192,"max_tokens_default":1024,"input_modalities":["text"],"output_modalities":["text"],"modalities_source":"auto","bench_tok_per_s":41.2,"bench_pp_tok_per_s":1850.4,"bench_at":"...|","fed_visibility":"off","fed_user_ids":[],"fastpass_mode":"off","fastpass_user_ids":[],"fastpass_schedule":"","fastpass_limit":0,"fastpass_slots":0,"price_pending":false,"has_raw_entry":true,"online":true,"draining":false}]}` — `price_pending` (#59, #124) is `true` on a materialized row whose provider price awaits the admin's acceptance — a re-pushed price change **or a first materialization** (rows are born gated; on a birth-gated row the proposal rides BOTH the active and the pending columns, and accepting is just the flag-clear). Serving and sharing stay off while set; the `pending_price_in/out/cache_read/cache_write` fields carry the proposal (micro-units). `modalities_source` (#119) is `"auto"` (nobody chose: discovery seeded or the plain default) or `"manual"` (an admin/owner set the pair — survives every re-scan). `has_raw_entry` (#132) says a raw `/v1/models` entry is stored for this row (see `…/raw-entry` below) — deliberately a **boolean**, not the entry, so the body never rides a list scan. It appears on the **admin/owner** model payloads only (the ones built from `store.Model`); the public `/api/models` DTO does not carry it, and it is `false` on federated rows. `online`/`draining` (#144) is the dashboard's health-badge data: the same shared-cache read and #113 fold the public `/api/models` listing stamps (#112) — one helper, so the two pages cannot disagree — stamped on every row, disabled ones included (the live view's skip-disabled rule is routing, not display); `draining` rides `online` (a draining backend still serves running conversations). Absent = bundle/server version skew: the page dashes the cell and never claims offline.
- `PATCH /api/admin/models/{id}` — any of `{"name","alias","enabled","visibility","price_in","price_out","price_cache_read","price_cache_write","price_image","context_length","concurrency_limit","busy_threshold_pct","max_tokens_cap","max_tokens_default","input_modalities","output_modalities","bench_tok_per_s","bench_pp_tok_per_s","fed_visibility","fed_user_ids","fastpass_mode","fastpass_user_ids","fastpass_schedule","fastpass_limit","fastpass_slots"}` → model object. `price_image` (#118) is micro-units **per image** (not per 1M), negative → `400`. `input_modalities`/`output_modalities` (#119) are string arrays over the closed enum `text|image|video|audio` (unknown value → `400`, row untouched); setting either writes the mentioned direction(s) and flips `modalities_source` to `"manual"` — a PATCH that mentions neither never disturbs the pair (the re-scan-cannot-touch-it guarantee). The declared INPUT is enforced by the proxy (see the `unsupported_modality` gate under **OpenAI-compatible endpoints**); the declared OUTPUT is advertising only. `visibility` is `"public"` (listed on `/v1/models`) or `"internal"` (hidden from the catalog but still directly requestable); group members are forced `internal` by the store on every membership edit — except in an `expose_members` provider pool, where membership keeps them `public` (ticket #31). `max_tokens_cap`/`max_tokens_default` (#37, int ≥0, `0` = unset) carry the engine's per-request output ceiling / default in the engine's own field names — set by an admin, editable as cells beside Context, proposed by the probe for new models, and surfaced on `/v1/models` and the utilization rows; informational only, the relay never clamps request `max_tokens`. **Pair rule:** a stated `max_tokens_default` may not exceed a stated `max_tokens_cap` — validated on the EFFECTIVE post-PATCH values, else `400` (same discipline as the fast-pass gate invariants); clearing the cap (`0`) keeps a stated default, since `0` states no ceiling to contradict. `bench_tok_per_s`/`bench_pp_tok_per_s` (float ≥0) set the generation/prompt-processing speed manually and clear `bench_at` (configured value, not a measured benchmark). A manual value is stored **exactly as entered** — the benchmark's rounding to whole tokens/second (#161) is measured-path only, so a hand-typed fraction keeps its decimals and a deliberate `0` stays `0` (= no speed, rendered as a dash). `bench_tok_per_s` is additionally capped at **1e12** and must be finite (`400 "bench_tok_per_s is out of range (max 1e12)"` / `"... must be a finite number"`, #163), because a blank group member weight seeds from this column and an absurd speed would create a weight no editor can save; the same ceiling (`store.MaxMemberWeight`) is enforced on the federation wire path too — a peer-supplied speed above it is stored unmeasured (`0`) at materialization and logged, never silently (#166); `bench_pp_tok_per_s` seeds nothing, so it keeps only the ≥0 rule. `busy_threshold_pct` (0–10000, else `400`) is the mean-busy % at which the agent surfaces report `busy`; `0` = default 80, values over 100 require that many parallel streams (300 = busy from 3 concurrent). New models are created with `80`. The federation ingest holds peer frames to these same bounds (#244, extended to `context_length` by #282): materialization clamps an out-of-range `busy_threshold_pct` into `0–10000` and lands a negative `concurrency_limit` or `context_length` as undeclared (`0`) — a borrowed row never carries a numeric the local PATCH doors would refuse, and a frame whose claims are all in range is materialized byte-for-byte as before. **Admission fast-pass (ticket #33)** — `concurrency_limit` is the enforced per-row gate (the N+1th request queues; see `docs/workflows/fairness.md`); the fast-pass fields configure who jumps that queue: `fastpass_mode` `"off"`|`"owner"`|`"allowlist"` (owner = backend owner priority; allowlist = owner + `fastpass_user_ids`), `fastpass_user_ids` (replaces the allowlist wholesale, only together with mode `allowlist` — same pairing rule as `fed_user_ids`), `fastpass_schedule` `"HH:MM-HH:MM"` server-local (end < start wraps midnight, `""` = all day, unparseable → `400`), `fastpass_limit` (dynamic limit while the priority window is armed; `0` = dynamic off; must be ≤ `concurrency_limit` when that is set), `fastpass_slots` (max concurrent priority streams P; `0` = unlimited; ≤ the gate). Cross-field invariants are validated against the EFFECTIVE post-PATCH state in the write transaction — but only while the mode is on: `fastpass_mode` is the **master switch**, and with the effective mode `off` the other four columns are inert, so the write **clears** them (ids, schedule, limit, slots) instead of validating them — values sent together with `off` are dropped, not rejected (an atomic "turn everything off" PATCH must never 400), and moving the mode `allowlist` → `owner` clears the stored id list (a stale list would be a lie the UI could later re-apply). With the mode on: at least one gate is required — `concurrency_limit > 0` OR `fastpass_limit > 0` (zeroing both gates under a live fast-pass is refused the same way), unknown user ids → `400`. Both id lists are capped at **256** entries (#73, same bound as group members): over-size is `400` naming the cap, and existence is checked in one batched query. All five are audited (`fastpass_user_ids` as a count, never the ids). **Federated (materialized) rows** — models on a synthetic `peer://`/`hub://` backend, mirroring a peer's catalog — are split by owner, not simply frozen. **Provider-owned** — the catalog frame (`fed.CatalogModel`) is the provider's word about its own engine, and the materializer refreshes exactly what that frame carries: `name` and `upstream_model`, `context_length`, the **four** token prices (`price_in`/`price_out`/`price_cache_read`/`price_cache_write`), `bench_tok_per_s`, `concurrency_limit`, `busy_threshold_pct`, `max_tokens_cap`/`max_tokens_default`, **four** fast-pass fields (`fastpass_mode`/`fastpass_schedule`/`fastpass_limit`/`fastpass_slots`), `server_owned`, the #113 provider-online stamp and the declared `input_modalities`/`output_modalities` pair (#147 — every catalog push refreshes the pair, and re-detect is refused for synthetic backends, so a re-push is the only repair); the frame's two remaining fields, `owner` and `global_name`, are identity only — they build the row's name and are not columns of their own. A local PATCH may not write any of them. Three other PATCH fields are refused on a borrowed row but **never cross the wire**: `price_image`, `bench_pp_tok_per_s` and `fastpass_user_ids` are **local-only** columns — the fold carries none of them, so a materialized row keeps `0`/empty there (`store.updateModelPriceImageTx` says it outright for `price_image`; the UI renders a borrowed row's `bench_pp_tok_per_s` as an em-dash for the same reason) — the door still refuses them, so a local edit cannot invent a value the provider never declared. `server_owned` is the mirror case: provider-declared on the wire, but **not a field of this endpoint's request struct**, so the reflection sweep never sees it and the decoder does not reject unknown fields. What a body carrying it gets depends on the rest of the body. **Alone** (`{"server_owned":true}`) it is refused `400 "cannot edit a federated model's settings - managed by the peer"` — that is the pre-sweep check firing because the body mentions **none** of the admin-owned fields, not a provider-owned-field refusal — and **riding along** with a permitted field (`{"alias":"x","server_owned":true}`) it is **silently dropped**: `200`, the alias lands, the flag is discarded without a word. On a local row the same field is a no-op `200`, because that pre-sweep check is federated-only. **Admin-owned**: `alias` on **every** federated row (#52 — a local nickname that never crosses the wire, so the materializer leaves an admin alias alone), plus — on a **hub-borrowed** row only (role `hub` AND the row's backend is `peer://<peerID>` with no connection segment; ticket #116) — `enabled` (the "not on my hub" switch, durable: no materializer UPDATE writes it), `visibility`, `fed_visibility` and `fed_peer_ids`. That door is narrower than the local one: `fed_visibility` there is `off`|`all`|`allowlist` (`owner` is user-derived → `400 "fed_visibility on a borrowed model must be off, all or allowlist"`), `fed_peer_ids` rides only with `fed_visibility:"allowlist"` (an empty list is legal — "nobody yet", fail-closed); on a **non-federated** row it is refused with `400 "fed_peer_ids is only editable on a borrowed model"` — that is the local-row check and it runs **after** the sweep, so a spoke/standalone borrowed row never reaches it (the sweep refuses first with `only the alias can be edited…`), and `fed_user_ids` is not part of the door at all. **On a spoke or standalone box the door is alias-only** — the share flags there are inert (a spoke never re-advertises a borrowed row), and spoke-side row forms (`hub://c…`, `peer://c…`) stay alias-only even on a hub. The freeze is a reflection sweep over the request struct, so a field added to this endpoint is refused on a borrowed row the day it exists. A refusal writes nothing, and there are two `400` phrases: `cannot edit a federated model's settings - managed by the peer` when the body mentions **none** of the admin-owned fields (which is why `{}` is refused — nothing was mentioned, not that the row has no writable field), and `only the alias can be edited on a federated model - every other field is managed by the peer` when it mixes an admin-owned field with a provider-owned one. Disabling the whole peer/backend in the Servers section stays the kill switch for a provider; per-row removal is still refused (see DELETE below).
- `POST /api/admin/models/{id}/benchmark` — runs two timed **streaming** calls against the upstream. Decode pass (TG): natural-prose prompt; speed = completion tokens over first→last token, so speculative/MTP decoding is measured at realistic acceptance rates; the first→last span covers any generated-token delta — `content` or `reasoning_content` — so a reasoning model that spends its whole budget on thinking is measured, not refused. Prefill pass (PP): ~10k-token randomized filler prompt (shrunk to ¾ of `context_length` when that is smaller), `max_tokens=1`; speed = `prompt_tokens` over request→first token (prefill completes before the first token is emitted). May take minutes; `409` while another benchmark runs; `400` for a federated (materialized) model — its "upstream" is a peer relay, not an engine. → `{"bench_tok_per_s":41,"completion_tokens":700,"seconds":17.0,"bench_pp_tok_per_s":1850,"prompt_tokens":9876,"pp_seconds":5.3,"bench_at":"..."}`. Both measured speeds are rounded to **whole tokens/second**, floored at 1 (**#161**), and capped at the shared member-weight ceiling `store.MaxMemberWeight` (1e12, **#241** — the numerators are the upstream's own usage JSON, so a buggy or hostile engine claiming absurd token counts clamps at the ceiling instead of storing a speed that would seed unspellable group weights, #166): one timed run of a live engine is an estimate, so the raw division's fourteen decimals claimed a precision the measurement does not have (and seeded group weights the editor could not save); `seconds`/`pp_seconds` still carry the exact timings. A failed prefill pass never voids the decode result: TG is stored, the previous PP value is kept, and the response carries `"pp_error":"..."` instead of the `bench_pp_tok_per_s`/`prompt_tokens`/`pp_seconds` fields.
- `POST /api/admin/models/{id}/redetect` (#119) — re-runs discovery detection for ONE row against its backend's current `/v1/models` entry (engine-declared lists at any known path → direction cues over the entry → pinned name heuristics → `text`/`text`, #129) and stores the result with `modalities_source:"auto"` — the drawer's one-click fix for an engine that advertises wrong. → the updated model object. `400` when the backend no longer offers the row's upstream id (nothing to re-seed — the stored values stand), for a synthetic `peer://`/`hub://` backend (no HTTP engine to ask); `502` when the probe fails (the row is left exactly as it was). It writes the detected pair + `modalities_source:"auto"` **and the raw entry it was read from** in one UPDATE (`store.SetModelDetection`), so the drawer can never show a pair from one probe and the JSON from another (#132). The backend probe writes no catalog value either, but it is a read-only scan the admin fires casually; re-detect is the explicit "apply what the engine says" action, which is why the pair lands here and not there.
- `GET /api/admin/models/{id}/raw-entry` (#132, **admin-gated**) → `{"stored":true,"raw":"{\"id\":\"llava-vl\",\"labels\":[\"vision\"]}","truncated":false}` — the raw `/v1/models` entry the engine replied for this row at its last detection (the exact JSON the #129 detector crawled), stored so the drawer's **Report wrong detection** dialog can show the evidence after the engine moved on. `stored:false` with `raw:""` and `truncated:false` is an honest answer, **not** an error: the row predates migration 0038, has not been probed since, or is a borrowed federation row (a spoke never sees the origin engine's entry). `truncated:true` says the stored copy is a marked prefix (the cap is `store.MaxRawEntryBytes`, 8 KiB), so the body is not valid JSON. `404` unknown model id · `401`/`403` as every admin route. Read-only: nothing here changes state.
- `POST /api/admin/models/{id}/price/accept` — price gate (#59, #124): applies the pending price proposal of a gated materialized row (first materialization included) and restores serving — the admin's ONLY decision; leaving a row gated is the other one (the old `…/price/reject` door is removed — `404`). Body optional: `{"notify":true,"title"?,"body"?}` additionally posts a #51 notice announcing the acceptance (`title`/`body` override the generated defaults — a birth accept generates "Now serving: <name>" with no old→new arrows; a change accept names every pair; the accept UI prefills them editable). → `200 {"model":{…updated…},"notice":{…}?,"retired":{…}?"}` (`notice_error` instead of `notice` if the accept landed but the notice could not be created). `404` unknown id · `409` no pending proposal (never gated, already accepted, or a legacy pre-#124 rejected row) · `400` notice-text validation (checked BEFORE anything applies). Audited `model.price_accept` (+ `notice.create`/`notice.retire` per #51).
- `DELETE /api/admin/models/{id}` → `204`; a federated (materialized) row is refused with `400 "cannot delete a federated model - remove the peer that shares it"` — the row is the peer's mirror, so removal means dropping the peer (Servers page), not deleting the row here.

### Admin — model groups
A group pools several catalog model rows (typically the same model on different backends) under one public name; the proxy resolves the name to one member per session (sessions stay pinned to their member). The group owns its name: it may not collide with a public model name or another group. Members are forced `internal` while they belong to the group and become `public` again when they leave; a member row stays directly requestable either way.
- `GET /api/admin/groups` → `{"groups":[{"id":1,"name":"qwen3-coder","enabled":true,"expose_members":false,"price_model_id":null,"member_count":2,"ranges":{"price_in":{"min":100,"max":300},"price_out":{"min":200,"max":200},"price_cache_read":{"min":0,"max":0},"price_cache_write":{"min":0,"max":0},"bench_tok_per_s":{"min":30,"max":45},"bench_pp_tok_per_s":{"min":900,"max":1850}},"members":[{"model_id":3,"weight":41.2,"position":0,"model_name":"qwen3-coder-a","backend_name":"gpu1","upstream_model":"qwen3-coder","visibility":"internal","model_enabled":true,"backend_enabled":true,"backend_draining":false}]}]}` — `ranges` is the pool's per-column min–max over its **healthy** members (same rule as `GET /api/models`, `count` = members folded in; all members when none are healthy), computed server-side so a client never fetches every member to render the pool. `price_model_id` (#145) is the **hub-price source**: the member whose four prices the group publishes to the hub even when members disagree; `null` = the uniform-member-price rule governs. On a **spoke** every group the publish report covers also carries `publish` — `{"published":bool,"problem?":"the fix line"}` — the verdict of the same report the Federation page shows; absent on hub/standalone, on groups the report does not cover (disabled, all members down) and on a failed report — unknown never renders as a verdict.
- `POST /api/admin/groups` — `{"name"}` → `201` group object (empty `members`). New groups are born **disabled**; enabling requires ≥1 member. `400` blank/invalid name · `409` name taken.
- `GET /api/admin/groups/{id}` → group object (same shape as list entries) · `404` unknown id
- `PATCH /api/admin/groups/{id}` — partial merge of any of `{"name","enabled","expose_members","members","price_model_id"}` → group object. **Frozen when the group row itself is materialized** (`"federated":true` on the group object — a row carried by a frame: a spoke's group on a hub, the hub's groups on a spoke, a partner's shared pool over a peering link; not the same thing as a LOCAL group that pools borrowed members, which stays fully editable): the frames govern the row and every one of the five fields is provider-owned, and — unlike a borrowed MODEL row (#52 carves its `alias` out) — a group has **no locally owned knob**, so the whole PATCH is refused with `400 "cannot edit a federated group - managed by the peer"`, an empty body `{}` included (nothing writable, nothing a PATCH could legally say), ahead of member resolution and every other validation (an unknown member id on a frozen row is still this refusal; an unknown GROUP id keeps its `404`). `store.UpdateGroup` enforces the same invariant structurally (`ErrFederatedGroupEdit` → the same `400`); a call that mentions no field writes nothing and stays legal at that layer. Because the allow-set is empty the refusal is unconditional rather than a reflection sweep — every field present, and every field added later, is covered. Edits belong where the group originates, or at the sharing peer/backend (Servers page); #237 freezes the UPDATE surface only. `members` is a **full replacement** list of `{"model_id","weight","position"}` (≤256 entries, else `400`): `weight` 0/omitted seeds from the model's `bench_tok_per_s` (relative share of new sessions); `position` is the member order. A `weight` must be **finite**, at most **1e12**, and not a positive **subnormal** (below 2^-1022 ≈ 2.2e-308, i.e. `store.MinMemberWeight`: such a value stores at reduced precision and would route to an effectively zero share — an enabled member no session reaches, the same decimal-point-typo class as an absurd ceiling value, #238) — `400 "member weight for model N is out of range (max 1e12); 0 or omitted seeds from the model's benchmark speed"`, or `"... must be a finite number"` (#163); the subnormal refusal carries the same out-of-range wording (#238). A deliberately tiny-but-normal weight (down to exactly 2^-1022) still stores verbatim, and 0/negative keep meaning "seed from the benchmark". The bound is checked on the **effective** weight, so a member whose `bench_tok_per_s` is itself absurd is refused through the seed path even when the request sent no weight; that **seeded** refusal instead names the escape that works on a borrowed row — `"... a blank weight seeds from the model's benchmark speed — on a federated row that speed is provider-owned, so type an explicit weight instead"` (#166), since a materialized row's benchmark is provider-owned and clearing the field re-fails. The bound is **shared with the federation wire path** (`store.MaxMemberWeight` / `store.MinMemberWeight`, #166/#238): a peer-supplied weight or bench speed outside the band (above the ceiling, or a positive subnormal) is quarantined at materialization (the member dropped, the bench stored unmeasured — logged, never silent), so an admin door and a peer cannot disagree about what is storable. Why a ceiling exists: a stored weight at or above 1e21 cannot be spelled back by the dashboard's strict number parser (its fixed digits name a different double — that refusal is deliberate and stays), and because this PATCH replaces the whole member list, one such weight made **every** membership edit unsavable, so the value is bounded where it is created. `encoding/json` cannot carry `NaN`/`±Inf` at all (an oversized number fails to decode → `400 invalid JSON`), so the finite guard covers Go callers and bad seeds. `price_model_id` (#145) is **tri-state**: omitted = unchanged, `null` = clear (the uniform-price rule governs the publish again), a model id = that member sets the hub price. `400` for a non-integer or ≤0 id; `409 "price source must be a group member"` (`ErrPriceSourceNotMember`) when the id is not in the **final** member list — a combined `members`+`price_model_id` PATCH validates against the replacement list. Deleting the source's model row NULLs the column (FK); a membership replacement that drops the source NULLs it in the same transaction — both fall back to the uniform rule, visible again as the hold line. `409` when the name would shadow a public model or another group, when a model already belongs to a different group, when the same model is listed twice in `members`, when enabling a group with no members, or when a **spoke** lists a federated (materialized) model as a member. A member MAY be a federated (materialized, `peer://`) model **on a hub** — a federated group is exactly a group whose members live on other relays. Such a member is disabled (not removed) while its peer is offline, so the group keeps serving from its remaining members; when the peer stops advertising the model the materializer clears the membership before deleting the row, leaving the group intact. On a **spoke** materialized rows are rejected with `409 "federated models cannot be group members on a spoke"` (ticket #31): a spoke's groups pool the spoke's own machines; borrowed rows are served by the hub they came from. `expose_members` marks a **provider pool** (ticket #31): with it set the group's members stay `public` — listed on `/v1/models` and `/api/models` beside the pool name, each billed at its own price, and responses name the member that served — instead of membership hiding them. Joining/leaving under the flag keeps members public (the exposure outlives the membership); flipping the flag re-applies the rule to the current members (off → members `internal`).
- `DELETE /api/admin/groups/{id}` → `204` (members are released, not deleted; an `expose_members` pool leaves its members public)

**Groups on a spoke** (ticket #30): the endpoints above are role-agnostic — a
spoke admin pools models exactly like a hub admin. Publishing differs: an
enabled local group with ≥1 *shareable* member (`fed_visibility:"all"`, model
and backend enabled, local backend) is shared to the hubs as **one** catalog
entry under the group name — the hub materializes a plain federated model row
and is never told a group (or any member) exists. The entry merges the
shareable members conservatively: `context_length`, `bench_tok_per_s`,
`concurrency_limit` and the output limits `max_tokens_cap`/`max_tokens_default`
(#37) take the minimum (an unset `0` never wins over a stated value;
`busy_threshold_pct` defaults to 80 before the min), and the four prices must
be **uniform** across the shareable members — **unless the group carries a
hub-price source** (`price_model_id`, #145): the merged entry then carries the
SOURCE member's four prices and uniformity lifts. The source is read fresh at
push time and its own share state is deliberately NOT filtered (the price is
the operator's label for the pool — a down or unshared source still prices the
entry). Traffic the hub tunnels back to the group bills the spoke's
`fed_direction='served'` usage row at the same published price
(`proxy.servedBillingModel`), so what the hub charged its consumers and what
the spoke credited itself stay equal; image prices never cross the wire and
stay with the serving member. Members of an
*enabled* group are never shared individually; a *disabled* group shares
nothing and its members share by their own `fed_visibility` again. Publish
validation holds back — with an actionable line on
`GET /api/admin/federation`'s `spoke.publish_problems`, on every covered
group's `publish.problem`, and in the relay log —
a duplicate name in the shareable set (`N models share the name X — create a
model group to share them as one`), a mixed-price group without a hub-price
source (`Group X members have different prices — align them or pick one member
as the hub price`) or a group whose members are none of them Share=all
(`Group X has no member set to Share=all — share a member to publish the
group` — this one used to vanish silently). The check re-runs on every
catalog push and every settings read: fixing the data republishes with no
restart. When every member goes down (disabled model/backend) the name drops
from the catalog — a group that cannot serve is not advertised, the same rule
`/v1/models` applies locally.

### Admin — settings
- `GET /api/admin/settings` → `{"currency":"EUR","retention_days":0,"version_warn":true,"user_backends":false,"user_backends_allow_private":false}` —
  `retention_days` is the `usage_log` retention window in days, `0` = keep
  forever (plan 2026-11-25-usage-retention-v1; the default). `version_warn`
  gates the red "this relay is out of date" dashboard banner
  (plan 2026-11-25-version-awareness); absent setting = `true`.
  `user_backends` (ticket #35) gates the self-service backend surface
  (`/api/backends` + the **My backends** nav entry); absent = `false` (off).
  Meant for spoke / standalone deployments — hubs keep it off (user capacity
  arrives through federation). `user_backends_allow_private` relaxes the
  link-local / cloud-metadata block on user-supplied `base_url`s (see
  **Self-service backends**); absent = `false`.
- `PUT /api/admin/settings` — `{"currency":"USD"}` → same shape.
  `retention_days` is optional (absent = unchanged; `0` or `30..3650`,
  anything else → `400`). When present it is stored and a bounded purge runs
  in the request: rows older than the new cutoff go immediately, a larger
  backlog is left to the daily pass (a startup + 24 h loop enforces the
  setting with batched short-transaction deletes). `version_warn` is
  optional too (absent = unchanged): `false` mutes the outdated-version
  banner for all users; the log lines and Federation-page notes are never
  gated. `user_backends` and `user_backends_allow_private` are optional
  booleans (absent = unchanged, ticket #35); the `settings.update` audit line
  carries all five values.

### Federation (plan 2026-11-22-relay-federation, task 1)
Instance role + spoke config, and the peer registry (server tokens a spoke
dials the hub with). Server tokens are `fed-…` strings, stored hashed like
API keys, shown **only** in the create/rotate response. Disabling the
owner user revokes their tokens immediately (same contract as API keys).
Type scoping is
structural: `sk-` keys authenticate `/v1/*` only, `fed-` tokens the
`/federation/*` channel only (separate tables; both directions tested).

Self-service (JWT, any user — the **My Keys** surface):
- `GET /api/peers` → `{"peers":[{"id":1,"name":"home-server","owner_user_id":2,"owner_name":"alice","enabled":true,"last_seen":"","version":"","created_at":"...","shared_models":3}]}` (own peers only)
- `POST /api/peers` — `{"name"}` → `201 {"peer":{…},"token":"fed-…"}` — the raw token appears exactly here
- `POST /api/peers/{id}/rotate` (own only, else `404`) → `{"token":"fed-…"}`; the old token dies immediately, and so does any live federation channel riding it (close `1008 "rotated"`)
- `DELETE /api/peers/{id}` (own only, else `404`) → `204`; a live channel is dropped too (`1008 "deleted"`)

Admin (JWT, admin — the **Servers** page):
- `GET /api/admin/peers` → all peers, same shape plus `online` (live WS channel at this hub; always `false` on a standalone/spoke box) (owner name + `shared_models` = models visible to that peer: every `fed_visibility:"all"` model, the user-allowlist rows its owner is on, and the `"owner"` rows its owner's backends carry) plus `version_state` — this build vs the peer's last reported version: `older` (the peer needs the update — the Federation page shows a small note), `newer` (this server does), `same`, `unknown` (either side unparseable: dev build, bare sha, never reported)
- `POST /api/admin/peers/{id}/rotate` → `{"token":"fed-…"}` · `PATCH /api/admin/peers/{id}` — `{"enabled":true|false}` → peer object (disable is the incident lever: it drops the peer's live channel at once, `1008 "disabled"`) · `DELETE /api/admin/peers/{id}` → `204` (live channel dropped too) — all `404` on unknown id

Federation settings (JWT, admin):
- `GET /api/admin/federation` → `{"role":"standalone","hub_url":"","hub_token_set":false,"hub_pin":"","fed_name":"","version":"v0.1.0","version_warnings":[]}` — `role` is `standalone` (default) | `hub` | `spoke`; the stored spoke token is **never** echoed — the response carries `hub_token_set` (whether the primary connection has a token) and nothing else (ticket #24: since the legacy triple became a hub connection, the token is a create-once credential shown only when it is written, so the read path reports presence only). Spoke config is plaintext-at-rest like other DB secrets here; the spoke must present it verbatim. `hub_pin` (plan 2026-11-24-remote-tls-v1) is the optional hub cert fingerprint the spoke pins — public data, echoed for review. `fed_name` (ticket #22) is the hub's display name — **required while the role is `hub`** (#90: a hub save with an empty or whitespace-only name is `400`; the UI pre-fills an editable suggestion when the role select switches to hub) — public UI text, shown in the top bar to every user while the role is `hub`. When the stored role is `spoke` the response carries `"spoke":{"connected":bool,"hub_name":"…","hub_version":"…","publish_names":[…],"publish_problems":[…]}` — the live channel state and the hub's `hello_ack` identity (empty strings while disconnected) **of the primary connection** (ticket #24: every connection's state is on `GET …/connections`, below), plus the **publish view** (ticket #30): `publish_names` is the exact set of names this spoke shares — one per shared model AND one per shared group (a group publishes as one merged entry; its members are not named) — and `publish_problems` carries one actionable line per entry the publish validation held back (duplicate shared names, mixed-price groups). Both are computed on every read, so the Federation page re-checks continuously; the Federation page badges each hub connection with them and banners the problem lines. `version` is this build's stamp; `version_warnings` lists every live channel whose reported version differs from it: `{"name","kind":"spoke"|"hub"|"remote","version","state":"older"|"newer"}` (state relative to this build; unparseable versions never appear) (plan 2026-11-25-version-awareness).
- `PUT /api/admin/federation` — full replacement `{"role","hub_url","hub_token","hub_pin","fed_name"}` → same shape, plus a `warning` key (a human-readable line) **only** when the settings write committed but the live reconcile failed — the change is live-committed and audited, the degraded reconcile rides the response instead of answering `500` over a committed change (the connection `PATCH`/`DELETE` keep the `500` — no view body to degrade onto — but audit the committed change **before** attempting the reload, so a failed reload never leaves a committed write unaudited). `400` when the role is not one of the three, when role=`hub` carries no `fed_name` (#90 — empty or whitespace-only both refuse), or when a spoke PUT that **does** carry a `hub_url` lacks **https** on it (federation requires TLS — no cleartext, no opt-out) or the `hub_token`; a spoke PUT with an empty triple is a role-only save and is legal with **zero connections** (#90 standby spoke — the dialer idles until a connection is added through `/connections`); a malformed `hub_pin` (not `sha256:` + 64 hex, colons/case tolerated) is `400`; a `fed_name` over 64 characters (after trimming) is `400`. Leaving spoke mode clears `hub_url`/`hub_token`/`hub_pin` and the spoke's last-known hub federation name (ticket #23 — that key belongs to the dialer: re-saving spoke settings leaves it alone); leaving hub mode clears `fed_name`. Live-safe: the spoke dialer starts/stops with the role, and moving away from `hub` closes every live channel (`1008 "role changed"`) — no restart needed. Ticket #24: the legacy triple is now the **primary hub connection** — a spoke PUT carrying a triple upserts that connection's row; a spoke PUT with an empty triple leaves the connection list untouched (a spoke with hubs managed through `/connections` stays valid). Token patch semantics (#49 ocr round): a spoke PUT that re-sends the **stored** `hub_url` with an empty `hub_token` keeps the stored token — the view never echoes it, so a GET→edit→PUT round-trip always sends empty and same URL means same credential (a cosmetic edit — trailing slash, scheme case — still counts as the same URL). Re-pointing at a **different** `hub_url` with an empty `hub_token` is `400`: the previous hub's credential is never carried to a new endpoint. The upsert expresses the intent to be connected, so it also forces that connection **enabled**: if a `PATCH /api/admin/federation/connections/{id}` had disabled the primary, re-saving the legacy form silently resumes dialing (disable lives on the connections surface, not the legacy form).
- `GET /api/admin/federation/connections` (ticket #24) — the spoke's hub-connection list: `[{"id","label","hub_url","hub_pin","enabled","slug","hub_name","token_set","created_at","connected","hub_version"}]`. `slug` is the namespace segment federated names are built from (`<slug>/<owner>/<model>`), renamed automatically when the hub reports a federation name in the handshake; `hub_name` is that last-reported name (display). `token_set` reports a stored `fed-` token without revealing it — the token itself is **never** returned by any read. `connected`/`hub_version` are the live channel state.
- `POST /api/admin/federation/connections` (ticket #24) — `{"label","hub_url","fed_token","hub_pin"?,"enabled"?}` → `201 {"connection":{…}}`. The response carries the created row only — the `fed_token` is **never** echoed back (#110): the spoke already holds the secret it pasted in (it was minted on the hub), so returning it is needless exposure. Every read reports `token_set` only. `400` on an invalid dial triple (same validation as the legacy form). Audited as `hubconn.create` — the audit detail never carries the token.
- `PATCH /api/admin/federation/connections/{id}` (ticket #24) — partial edit `{"label"?,"hub_url"?,"fed_token"?,"hub_pin"?,"enabled"?}` → the updated row. Omitting `fed_token` keeps the stored token (it is never echoed); sending it replaces the stored token. Since #40 an explicitly sent `fed_token` must be non-empty: `""` or whitespace-only is a `400` (it used to be silently ignored as "keep"), and there is no clear-token state — disable with `enabled:false` instead. `404` unknown id, `400` invalid values. Audited as `hubconn.update` (no token in the detail).
- `DELETE /api/admin/federation/connections/{id}` (ticket #24) → `204`: the dialer stops and everything this relay materialized **from that hub** is deleted (other hubs' rows are untouched). Audited as `hubconn.delete`.
- `GET /api/admin/federation/redlimit` (ticket #26) → `{"limit":-1,"unit":"eur","window":"30d"}` — the fairness red-limit block the proxy gates `/v1` consumption on: `limit` is the maximum red (negative net = served − consumed over `window`) a non-admin user may run before being cut off, `-1` = off (the default); `unit` is `eur` (the configured display currency — costs are compared in micro-units) or `tokens` (total tokens); `window` is `7d` | `30d` (rolling) | `week` | `month` (UTC calendar) | `all` (the retained ledger). Public config, echoed back; a stored value that cannot parse falls back to its default (fail-open).
- `PUT /api/admin/federation/redlimit` — full replacement `{"limit","unit","window"}` → the stored block (re-read). `400` when `limit` is neither `-1` nor `0..1e12`, or `unit`/`window` are not one of the documented values. Audited as `federation.redlimit` (`limit=… unit=… window=…`). Takes effect on the proxy within 30 s (verdict cache TTL).

### Peering (ticket #46)

Hub↔hub links between organizations — full runbook in [workflows/peering.md](workflows/peering.md).
Each side mints an `hp-…` link token (shown **once**, stored hashed at rest as the verifier digest;
the partner's token is kept verbatim because this side presents it — reads report `peer_token_set`
only). All routes admin-only:

- `GET /api/admin/peering/links` → every link with live `connected` (never any token).
- `POST /api/admin/peering/links` `{name, partner_url, direction, peer_token?}` → `201`
  `{"link","peer_token","warning?"}`. `400` when role≠hub or `fed_name` unset, `partner_url` is
  not `https://`, a `pin`/`hub_pin` field is present (peering is CA-cert-only, pins refused), or
  the save-time TLS probe finds a CA-invalid certificate at the endpoint. A transient probe
  failure (DNS/refused) saves and reports `warning`. `partner_url` is **required for a dialer
  and optional for a listener** (#90): a listener link with an empty URL is the legitimate
  "the partner has not shared their address yet" state — the probe is skipped and the row shows
  the empty URL until a `PATCH` fills it in.
- `PATCH /api/admin/peering/links/{id}` — partial edit (`name`, `partner_url`, `direction`,
  `peer_token`, `enabled`); kicks the live channel so the change lands both ways. `404` unknown id.
  An empty `partner_url` clears a listener's URL (#90); a dialer keeps it required — the
  **effective** state after the PATCH decides, so a direction-only flip of a URL-less listener
  to `dialer` is also `400` (the row stays a listener).
- `POST /api/admin/peering/links/{id}/rotate` → `{"peer_token"}` (fresh, shown once; the old token
  stops verifying). `POST …/kick` drops the channel. `DELETE …/{id}` deletes + kicks + purges the
  link's materialized rows.
- `GET /api/admin/peering/links/{id}/share` → `{model_ids, group_ids, shared_models,
  shared_groups, candidate_models, candidate_groups}` (candidates are LOCAL rows only — the same
  local-only rule the save enforces). `PUT` `{model_ids?, group_ids?}` replaces the list (an
  omitted half keeps its stored values), `400` on a synthetic/federated id, and pushes the new
  list to the partner immediately.
- `GET /api/admin/tls` → the instance TLS cert view (plan 2026-11-24-remote-tls-v1): `{"configured":false}` when none, else `{"configured":true,"fingerprint":"sha256:…","sans":["relay.example.fi"],"not_after":"…","created_at":"…"}`. The private key is **never** returned.
- `POST /api/admin/tls` — `{"hosts":["relay.example.fi","192.0.2.10"]}` mints (or regenerates) a self-signed cert for those SANs → `200 {"tls":{...view},"cert_pem":"-----BEGIN CERTIFICATE-----…"}` (`cert_pem` is shown once, for an optional install in an external proxy). `400` no valid host (the rejection detail echoes the caller's own host list). An internal generation fault would answer `500` with `"certificate generation failed"` — logged server-side, the cause never rides the wire (#255). Regenerating replaces the key pair: live channels survive, every peer must re-pin before reconnecting.
- `DELETE /api/admin/tls` → removes the row → `200 {"configured":false}`. TLS handshakes fail until a new cert exists (deliberate — no silent fallback).
- `GET /api/federation/role` (JWT, any user) → `{"role":"hub","fed_name":"My Federation"}` — the reconciled role plus the hub's federation name (ticket #22): `fed_name` is the stored name while the role is `hub` and `""` when unset or the role is not hub. The hub-only UI (setup guide, the topbar name chip) gates on it without needing the admin settings payload.
- `GET /api/version` (JWT, any user) → `{"version":"v0.1.0","outdated":false,"newer_than":[],"warn_enabled":true,"update_available":false,"latest_version":null,"checked_at":null,"releases_url":null,"issues_url":"https://github.com/owner/llm-relay/issues"}` — this build's stamp (topbar chip) plus the outdated verdict: `outdated` is true when a connected instance (spoke, hub or remote backend) reports a **newer** version — this server is the old one — and `newer_than` names them (`{name,kind,version,state}`, plan 2026-11-25-version-awareness). `warn_enabled` carries the `version_warn` setting so the UI can hide the red all-user banner without a second round-trip. `update_available`/`latest_version` (#86) carry the GitHub release check: `update_available` is true when a published release is newer than this build, `latest_version` is that tag (`null` until the first successful check or when the check is off). `checked_at` is when the last successful check landed (RFC 3339 UTC, `null` until then) — it tells "checked, no update" apart from "never checked". `releases_url` (#97) is the human releases page of the checked source — the banner's link target, derived once from the same constant the checker polls so the web bundle carries no second copy of the repo path; present whenever the checker is wired, `null` when update checking is off (`UPDATE_CHECK=0`). `issues_url` (#132) is the same repo's **issues page** — the target of the drawer's "Report wrong detection" link — derived from the one `updatecheck.repoPath` constant `releases_url` comes from, so moving the project is still a single Go line and the web bundle carries no copy of the path. Unlike `releases_url` it is **always served** (never `null`): it names the project, not the result of a fetch, so a box with update checking off still knows where to send a bug report.

### Audit log (JWT, admin — the **Audit log** page)
- `GET /api/admin/audit?category=&actor=&q=&page=&page_size=` → `{"entries":[{"id":1,"ts":"…","actor":"admin","action":"backend.create","target":"halogen","detail":"http://…"}],"total":1,"page":1,"page_size":50}` — the append-only trail (plan 2026-11-25-audit-log-v1), newest first. `actor` is a **username snapshot** taken at write time (`system` for machine-channel events), so renames/deletions cannot rewrite history. Filters: `category` = action prefix (`user`, `settings`, `federation`, `backend`, `model`, `group`, `peer`, `tls`, `fed`, `remote`), `actor` exact, `q` substring of actor/action/target/detail; `page` 1-based, `page_size` 1..500 (default 50). Actions are `<category>.<verb>`: `user.create/update/self.update/self.password/delete`, `settings.update`, `federation.update` (role + hub_url + fed_name — never the token), `federation.redlimit` (ticket #26: limit + unit + window), `tls.generate/delete`, `backend.create/update/delete/models.add/remote.create/remote.rotate`, `model.update/benchmark/delete`, `group.create/update/delete`, `peer.create/rotate/update/delete`, and system events `fed.peer.connect/disconnect`, `fed.hub.connect/disconnect`, `remote.backend.connect/disconnect`. Self-service backend mutations (ticket #35) land under the same `backend.*` actions with the acting user as the actor. **There is no write, modify or delete endpoint** — insert happens only inside the mutation handlers, and nothing in the codebase updates or deletes these rows.

Federation stats (plan task 4; fairness scope per plan
2026-11-25-fairness-ledger). Window: `?days=N` (default 30, `1..365` else
`400`) = rolling last-N-days with an open upper bound, `?month=YYYY-MM`
(a UTC calendar month, `[first day, first day of next)`; malformed → `400`),
`?week=YYYY-Www` (a UTC ISO calendar week, `[Mon 00:00, next Mon 00:00)`;
malformed or a week the year does not have → `400`; ticket #26) or `?all=1`
(the **retained** ledger — no lower bound; rows purged by usage retention
are gone; ticket #26). Precedence: `all` > `week` > `month` > `days`. The
response echoes `anchor` (`"utc"`, always), `since` and `until` (`until` is
`""` for rolling and all-time windows). The UTC anchor is a decision, not an
accident (#154): the ledger is reconciled across boxes and read for audit, so
it must not move with the viewer's clock — which is exactly why its "last 30
days" is a different interval from the Usage page's local-day one. A client
labels the window from these echoed values, never by recomputing one.

- `GET /api/admin/federation/stats` (JWT, admin) — the fairness ledger,
  **role-dependent** payload:
  - hub (the fairness ledger — every request on capacity owned by someone
    else is double-entered as the host's `served` and the spender's
    `consumed`, whichever transport it took):
    `{"role":"hub","since":"…","until":"","users":[{"user_id":4,"user":"alice",
    "served":{…},"consumed":{…}}],"peers":[{"peer_id":3,"peer":"home-server",
    "served":{…},"consumed":{…}}],"local_only":[{"user_id":7,"user":"bob",
    "counts":{…}}],"own":[{"user_id":4,"user":"alice","counts":{…}}],"local":[{"user_id":4,"user":"alice","counts":{…}}],"spend":[{"user_id":4,"user":"alice","counts":{…}}],"spend_truncated":false}` — user entries are keyed by `user_id`
    (deleted users share the `"(deleted user)"` label but stay distinct
    entries); a peer's `served` sums the rows naming it as host, its
    `consumed` is owner-level (every consumed row of the peer's owner —
    an owner with several peers carries the same total under each).
    Three of the five passes `FedUserTotals` runs feed the per-user table on a
    hub (passes 4–5 are the spoke's federation passes): (1) cross-peer flows —
    each wrote
    a `consumed` row on the spender and a `served` row on the hosting peer's
    owner (both are real rows, each carrying its own `user_id` — which is why
    the host's `spend` below counts that served row); (2) **hub-hardware
    serving credited through a backend owner**
    (ticket #12): a federated row served by this relay's own hardware
    (`fed_peer_id` NULL) whose serving model's backend has an
    `owner_user_id` credits that owner with the serving; (3) **local
    cross-user traffic** (plan 2026-11-25-fairness-ledger): a plain
    (`fed_direction` empty) row whose backend has an `owner_user_id` other
    than the consuming user credits the owner with serving and charges the
    user's account as consumed — so "account A's hosted models being used by
    account B" appears in the ledger whether B dialed the hub directly or
    arrived via B's spoke. Unpairable rows stay out: self-use (owner ==
    consumer), server-owned backends (`owner_user_id` NULL — the relay itself
    owns that capacity, free within its federation family, ticket #47), and
    anonymous rows (`user_id` NULL/0).
    All attribution is a query-time join (`usage_log → models →
    backends.owner_user_id`), so it covers historical rows the moment an
    owner is set; the local pass is disjoint from the fed passes by
    `fed_direction`, and the hub-owner credit lands on the serving side of
    rows the first pass books as consumed, so no bucket is ever inflated. `local_only` (ticket #13, narrowed by
    2026-11-25-fairness-ledger) names the accounts with window usage the
    ledger cannot show at all — self-use or ownerless-backend usage only, no
    federation rows; anyone the ledger shows (either side of any pass) is
    dropped from it. An empty `users` **and** empty `local_only` means there
    was no usage at all. The UI uses this to say "nothing to attribute
    between accounts" instead of showing a blank that reads as missing data.
    `own` (ticket #29 as `local`, renamed OWN in #56) is the display-only
    **Own** column: each account's self-use — plain rows on a backend whose
    `owner_user_id` **is** the consuming user, exactly the set the ledger
    deliberately excludes — over the same window, same `{…}` bucket.
    `local` (#56) is the display-only **Local** column: each account's
    consumption on the relay's own server-owned backends (`owner_user_id`
    NULL, non-synthetic) — the family-free capacity (#47) the ledger never
    books, now surfaced instead of invisible. HARD RULE (both columns): they
    never enter `served`, `consumed` or any net, anywhere; fairness stays
    cross-party-only and the red limit keeps gating on the ledger net alone.
    `spend` (#146) is the **Total** column and the one honest exception to that
    framing: each account's ACTUAL spend in the window — **every row carrying
    their `user_id`**, self-use and server-owned capacity included, and the
    `served` rows pass 1 wrote in that account's own name included as well (the
    mirror row `proxy.fedMirrorRow` stamps `user_id = host`, so it is a row of
    the host's own and the reconciliation identity depends on it being counted).
    What is NOT in it is the served credit the ledger **derives** from another
    account's row: passes 2 and 3 credit `backends.owner_user_id` from a row
    whose `user_id` is the spender, so that credit moves `served` and Net and is
    not money this account spent. Because the filter is exactly `user_id` +
    window, this figure and `GET /api/usage/summary` for the same account cannot
    drift — stamped or derived, it is the same set of rows. It is produced by
    the Usage page's own aggregation (`store.FedUserSpend` → the bucketed half
    of `SummarizeUsage`, `usageGroups`, `group_by=user_id`, the same
    `since`/`until`), never by a second hand-written sum. Entries are
    sorted by `user_id` ascending (the raw buckets arrive in the TEXT order of
    the cast id), and an account with no entry spent **nothing** — the panel
    renders that as 0 and reserves an em-dash for `spend_truncated` and for a
    derived non-account band (the Federation account or a per-connection row,
    which have no `user_id` bucket to answer with; `user_id` 0 is named the same
    way but no pass emits it).
    `consumed + own + local` does NOT have to equal it: the leftovers are rows
    stamped `served` that carry this account's own id (the mirror credit for
    traffic its own spoke hardware served) and rows whose model row is gone
    (#155) — both counted here and in no fairness column.
    `spend_truncated` (#146) says the store's per-query bucket cap bit — more
    spending accounts in the window than one pass lists. `spend` is then
    **empty** (never a partial list: a missing account would read as "spent
    nothing") and the panel marks the column unavailable. The column is
    display-only, so this never fails the payload: the ledger, own and local
    are still exact, and no stats response turns into a 500 over a
    presentation figure.
  - spoke: `{"role":"spoke","since":"…","until":…,"users":[{"user_id":-1,"user":
    "Federation","served":{…},"consumed":{…}},…],"local_only":[…],"served_by_source":
    [{"fed_user":"hub-alice","counts":{…}}],"served_by_source_truncated":false,
    "consumed":[{"user_id":4,"user":"alice",
    "counts":{…}}],"own":[{"user_id":4,"user":"alice","counts":{…}}],"local":[{"user_id":4,"user":"alice","counts":{…}}],"spend":[{"user_id":4,"user":"alice","counts":{…}}],"spend_truncated":false}` — the spoke's own fairness ledger (plan
    2026-11-25-spoke-fairness): per local user, `consumed` is their local
    cross-user spending **plus** their spending on hub-hosted (synthetic
    backend) models — except hub server-owned rows (ticket #47: the frame
    flagged `server_owned`, the hub's own capacity is free for the family,
    neither side moves), `served` is their owned backends serving other local
    accounts or the incoming hub traffic they host. The **Federation**
    virtual account (`user_id -1`, never a real user) carries the remote
    side: its `served` is what the hub served to this box's users, its
    `consumed` is what the hub took from this box — the exact mirror of
    this box's owner account on the hub. Its label reads
    `Federation - <name>` once the hub has reported its federation name
    (`hello_ack fed_name`, persisted by the dialer — ticket #23); plain
    `Federation` before that or after the hub clears its name. Ticket #24
    splits this bucket **per hub connection**: a spoke dialing N hubs gets
    one row per connection (`user_id ≤ -2`, label `Federation - <hub>` —
    the hub's reported name, else the admin's connection label, else the
    slug), fed by the connection the traffic's synthetic backend names
    (served rows carry `usage_log.fed_conn_id`); rows that predate
    per-connection stamping (`user_id -1`) keep the single bucket.
    The ledger balances exactly when
    every serving backend has a fairness owner — server-owned backends (#47)
    keep the balance by being free on both sides inside their own family.
    The two box-level panels
    stay: what this box served to which hub-stamped identity
    (`served_by_source`), and what local users spent on federated models
    (`consumed`). `served_by_source` is **capped** (#185): `fed_user` is a
    hub-supplied string, so nothing local bounds how many identities a peer can
    stamp, and the list stops at the store's bucket cap (the same bound
    `SummarizeUsage` uses). `served_by_source_truncated` says the cap bit — the
    rows shown are each a complete aggregate (the cut drops whole identities,
    never part of one) and the list is ordered by `fed_user`, so it is the
    deterministic alphabetical prefix — which also names what is missing: the
    alphabetically LAST identities, however heavy their traffic; the panel marks
    the list partial instead of letting a short table read as "everyone we
    served". Unlike `spend`, a
    truncated `served_by_source` still ships its rows: there is no per-figure
    total here to under-report. `own` is the display-only **Own** column, box-scoped
    on a spoke: each account's usage on this box's own (non-synthetic)
    backends — self-use, cross-user local traffic and ownerless backends
    alike; only federated (synthetic-backend) spending stays out. Display-
    only as on the hub — the column never changes served, consumed or Net —
    but unlike the hub its cross-user rows are the same traffic the ledger
    already books there (overlap by design; nothing is double-entered).
    `local` (#56) is the display-only **Local** column: each account's
    spending on `hub://` rows flagged `server_owned` — the hub's own
    capacity, free inside the family, exactly the rows the #47 exemption
    folds out of `consumed` (the positive form of the shared predicate).
  - standalone: `{"role":"standalone"}`.
  - Every `{…}` counts bucket is `{"requests","prompt_tokens",
    "completion_tokens","cached_tokens","cache_write_tokens","cost_micro"}`.
- `GET /api/admin/federation/perf` (JWT, admin) — federation performance,
  **hub-side** (ticket #45): how close real tunnel traffic runs to the
  configured routing ceilings. Same window grammar, precedence and
  `since`/`until` echo as the stats route. Non-hub roles answer the role-only
  payload `{"role":"spoke"|"standalone"}` (the view reads the hub's peer
  channels; a spoke's rows carry no `fed_peer_id` to group by). Hub payload:
  `{"role":"hub","since":…,"until":…,"bucket":"minute"|"hour"|"day","max_inflight":16,`
  `"req_per_min_ceiling":3000,"buckets":["2026-11-28T10:04",…],`
  `"peers":[{"peer_id":3,"peer":"spoke-a","requests":42,"peak_concurrency":5,`
  `"concurrency":[…],"req_per_min":[…],"bandwidth_bytes":[…],`
  `"latency":[{"min":…,"avg":…,"p95":…,"max":…,"n":…}|null,…]}],`
  `"local_latency":[{…}|null,…]}`.
  - **Adaptive buckets (downsampling, ocr round)**: windows up to 24 h use
    `minute` buckets, up to 31 days `hour` (calendar months stay hourly),
    **`day` beyond** — the bucket count stays bounded by the window divided
    by a width that grows with it (days=90 → ~90 buckets, `all=1` bounded
    by retention), coarser buckets rather than truncated points. The axis
    spans exactly the buckets that carry data — an idle window returns
    empty arrays, not a long zero-filled series. Every per-peer series
    array is aligned with `buckets`; `latency` and `local_latency` entries
    are `null` for buckets with no completions. `req_per_min` divides by
    the bucket width, so hour/day buckets show that bucket's average.
  - **Size guard (#49 ocr round)**: a window whose fed rows or reconstructed
    axis exceed the server's reconstruction budget is a client-caused
    condition and answers `400` with `fed perf window too large — narrow
    the time range` (never an opaque silent 500); narrow the window.
  - **Row selection**: exactly one row per peer-hosted request —
    `fed_direction='served' AND fed_peer_id > 0`. The double-entry
    `consumed` twin carries the same ts/latency/peer, so summing both
    directions would double-count every request; requests a peer sent that
    the hub's own hardware served keep `fed_peer_id` NULL and stay out (they
    belong to no peer channel).
  - `concurrency` is the peak **simultaneous** in-flight count per bucket,
    reconstructed from each request's busy window `[ts − latency_ms, ts]`
    (same technique as the dashboard's busy series); `peak_concurrency` is
    its max over the window — read against `max_inflight`, the per-channel
    `MaxInflight` semaphore (a compile-time constant). `req_per_min` is
    completed requests ÷ bucket minutes (hour buckets show the hour's
    average) — read against `req_per_min_ceiling` = 3000, the tier-3b
    default 50/s × 60 s: a policy number, not a live reading of
    `RATELIMIT_V1_KEY_RATE`.
  - `latency` is the per-bucket min/avg/p95/max over requests completing in
    it; **p95 is nearest-rank, computed Go-side** (SQLite has no percentile
    aggregate and the rows are already in memory for the overlap sweep).
    `local_latency` overlays plain (`fed_direction=''`) rows on the same
    buckets. **Caveat**: for streamed requests `latency_ms` is the full
    stream wall time **including queue wait** — the fed-vs-local p95 gap is
    effectively the WAN+tunnel cost, not tunnel overhead alone.
  - `bandwidth_bytes` is an **estimate**, not a wire counter: total tokens
    (prompt + completion) × 4 B × 4/3 (≈33 % base64 tunnel overhead).
- `GET /api/federation/stats` (JWT, any user) — the caller's own fairness
  totals, always scoped to the caller (admins included). Both role payloads carry
  `"currency"` (the display currency, EUR default) so the personal **My
  fairness** page needs no admin endpoint: hub → `{"role":"hub",
  "since":…,"until":…,"totals":[one FedUserTotal],"local_only":[caller's entry
  or empty],"own":[caller's entry or empty],"local":[caller's entry or empty],"spend":[caller's entry or empty],"spend_truncated":false,"currency":"EUR"}` — the caller's served (their hosted models serving other
  accounts, local and federated alike) and consumed (their spending on others'
  hardware); `local_only` carries their unattributable usage when the ledger
  has no entry for them (the personal "nothing to attribute" signal,
  ticket #13); `own` is the caller's own display-only **Own** entry
  (ticket #29 as `local`, renamed #56) and `local` their **Local** entry
  (#56: consumption on the relay's own server-owned backends) — same
  definitions as the admin view's; spoke → `{"role":"spoke",
  "since":…,"until":…,"totals":[one FedUserTotal],"local_only":[…],"consumed":[caller's
  slice],"own":[caller's entry or empty],"local":[caller's entry or empty],"spend":[caller's entry or empty],"spend_truncated":false,"currency":"EUR"}` — the caller's own fairness entry (their owned backends serving others vs
  their spending, local and hub-model alike; the box-level Federation row never
  appears in a personal view) plus the raw federated-model slice (served rows to
  the hub belong to the box, not to a session user); standalone → `{"role":"standalone"}`.

Per-model sharing switch (rides the model object everywhere the admin API
returns models): `PATCH /api/admin/models/{id}` gains `fed_visibility`
(`"off"` default | `"all"` | `"allowlist"` | `"owner"`, else `400`) and
`fed_user_ids` (replaces the **user** allowlist wholesale — a spoke may use
the model when its *owner user* is listed; only accepted together with
`fed_visibility:"allowlist"`, unknown user id → `400`, more than **256**
entries → `400` naming the cap (#73) — the list is re-parsed on every read of
the row, so an oversized one is a permanent cost, not a one-off). `"owner"`
shares the
model only with its backend's fairness owner: that account's relays may pull
it, nobody else (a backend without an owner shares with nobody). On a
**hub-borrowed** (materialized) row `fed_visibility` is the admin's own
re-share switch and the allowlist there names **peers** (`fed_peer_ids`),
not users — `owner` and `fed_user_ids` are both refused on such a row (see
the `PATCH /api/admin/models/{id}` line). On a spoke or standalone box the
pair is not writable on a borrowed row at all. PATCH semantics:
switching to `"allowlist"` without `fed_user_ids` keeps the stored list;
switching to `"off"`/`"all"`/`"owner"` clears it (those modes share with
nobody/everybody/the backend owner). The model row surfaces both as
`fed_visibility` + `fed_user_ids`.

**TLS gate (both channels, plan 2026-11-24-remote-tls-v1):** the three
machine-channel endpoints — `/federation/v1/connect`, `/federation/v1/ping`
and `/remote/v1/connect` — answer `403 "TLS required"` to any request that did
not arrive over TLS: a direct TLS handshake (`r.TLS`), or `X-Forwarded-Proto:
https` when `TRUST_PROXY_HEADERS` is on **and `TLS_PORT=0`** (the
TLS-terminating-proxy deployment — a relay that binds its own TLS listener does
not honour the forgeable header). No opt-out. The dialers require TLS too: a
spoke's `hub_url` and a connector's `RELAY_URL` must be `https://`, and against
a self-signed peer they pin its fingerprint (`hub_pin` / `RELAY_PIN`).

Federation channel (relay port, `fed-` tokens):

- `GET /federation/v1/ping` — token-path probe behind the server-token
  middleware: `200 {"pong":true,"peer_id":1,"peer_name":"home-server"}` ·
  `401` missing/unknown token · `403` peer disabled.
- `GET /federation/v1/connect` — the WebSocket channel (plan
  2026-11-22-relay-federation, task 2). The upgrade request carries the
  `fed-` token as `Authorization: Bearer` (same `401`/`403` taxonomy as
  ping). **Role gate:** unless this instance is `hub`, the endpoint
  answers `404` (standalone/spoke accept nothing). After the upgrade the
  spoke must send `hello {proto:1,name,version}` within **5 s**, else the
  socket closes `1008 "hello required"`; a foreign `proto` is refused
  with close `1002 "proto mismatch"`. The hub answers
  `hello_ack {proto:1,name,version,fed_name?,peer_owner?}` and records the spoke's version.
  `fed_name` (ticket #23) is the hub's federation name (ticket #22): omitted
  when unset, and never sent by a hub that predates #23 — absence and empty
  mean the same. The spoke persists the last-known name (survives disconnects
  and restarts; an ack without a name clears it) and uses it to label the
  fairness **Federation** row.
  `peer_owner` (ticket #151) is the hub-side **username** the spoke's `fed-`
  token maps to (`peers.owner_user_id` — the account the hub meters this
  connection against): omitted when unset and never sent by a hub that predates
  #151, so absence and empty mean the same and the spoke stores NULL. The spoke
  persists it per connection (`hub_connections.hub_owner_name`, migration 0042,
  overwritten by every handshake) and uses it only to recognise its own owner in
  a served row's `fed_user` stamp — see `docs/workflows/fairness.md` → *Spoke
  self-use*. It is never echoed by any read endpoint. Additive and optional in
  both directions: an old spoke ignores the unknown field, an old hub sends
  neither field, and no spoke↔hub version pairing is forced.
  A second connect with the same token **replaces** the live channel
  (old socket closed `1008 "replaced"`).
- Frame envelope: JSON text frames `{"t":<type>,"id"?,"...payload"}`,
  read limit ≈44.7 MiB/frame (derived from the 32 MiB − 4 KiB body cap,
  see below). Types: `hello`, `hello_ack`, `ping`, `pong`,
  `catalog`, `status`, `req`, `res`, `res_body`, `res_end`, `cancel`
  (unknown types are ignored for forward-compat). Binary payloads
  (`req.body`, `res_body.data`) ride base64 inside the JSON.

Remote-backend channel (relay port, `rb-` tokens, plan
2026-11-24-remote-backend-v1):

- `GET /remote/v1/connect` — the WebSocket channel a **remote backend**
  (connector box) dials in on. **Not role-gated**: any relay role accepts
  remote backends. The upgrade request carries the `rb-` connect token as
  `Authorization: Bearer`: `401` missing/unknown token · `403` backend
  disabled. After the upgrade the connector sends
  `hello {proto:1,name,version}` within **5 s** (same close codes as the
  federation channel); the relay answers `hello_ack` and registers the
  channel under the backend id. A second connect with the same token
  **replaces** the live channel. Frames: the same fed envelope and types as
  above minus `catalog`/`status` — the relay sends `req` (paths restricted
  to `/v1/*` and `/health`), the connector answers `res`/`res_body`/
  `res_end` from its local engine and honors `cancel`. Backend health =
  the live channel; token rotate / disable / delete drop it immediately.
- Liveness (both sides): `ping` every **20 s**; the channel must show any
  inbound frame within **10 s** of it or it closes (`1008 "pong
  timeout"`). The hub refreshes the peer's `last_seen` at most once per
  **30 s**. A spoke that drops reconnects with jittered exponential
  backoff 1 s→60 s (reset after 60 s stable). Role changes via
  `PUT /api/admin/federation` take effect live (no restart).
- Revocation: disable/rotate/delete on the peer endpoints drop the live
  channel immediately. Changes that do not pass those endpoints (e.g. the
  owner disabled via the admin users API) are caught by the hub's
  revalidation sweep — the **30 s** touch slot also re-checks the peer
  row; gone, disabled or owner-disabled closes the channel
  (`1008 "revoked"`), so revocation lands within ~30 s either way. A
  spoke reconnects only with a valid token: after a rotate, the old
  channel stays dead until the spoke's config carries the new token.

#### Catalog sync (task 3)

- `catalog {origin?,models,groups}` — the sender's shared catalog.
  `origin` labels whose entries these are: `0`/absent = the sender's own;
  a peer id = another spoke's entries relayed by the hub. `models` and
  `groups` are **always serialized**, and null vs empty differ in meaning:
  `null`/absent = "this frame carries no data for that section" (partial
  or malformed frame — the receiver skips it, never prunes); `[]` = "shares
  nothing" and does prune the materialized rows of that section. A model
  entry carries `name`, `upstream_model`, the four prices, `context_length`
  and the bench/concurrency meta, plus the output-token limits
  `max_tokens_cap`/`max_tokens_default` (#37, optional: an old peer omits
  them and the materialized row keeps `0` = unset), plus optional
  `global_name` (ticket #24:
  the hub stamps its canonical federation-wide name onto relayed
  spoke-origin frames — uniquify suffixes included — and every spoke
  materializes that string **verbatim**, so one federated model has one
  name on every box; absent = an older hub, and the receiver builds the
  name locally); an optional `server_owned` (ticket #47: `true` = the
  provider's relay itself owns the model — its backend has no fairness
  owner — so it is free within the provider's federation family; a spoke
  persists it on the materialized row and zeroes its local fairness
  charge for flagged `hub://` rows, and the hub skips the consume stamp
  on peer traffic for its own server-owned models; absent = not
  server-owned — an old peer keeps today's billing); an optional
  `input_modalities`/`output_modalities` (ticket #147: the provider's declared
  capability pair over the closed enum `text|image|video|audio`; the receiver
  persists it on the borrowed row so its input gate judges the model by what
  the provider's engine accepts instead of the `text` column default, and a
  later re-push that changes it refreshes the row — the provider owns the
  declaration; absent = text, so an old peer's rows land exactly as today and
  no version pairing is forced; a spoke group's merged entry carries the union
  over its shareable members); a group entry carries
  `name` plus members
  as `{model_name,weight}` — **names only, ids never cross the wire**. A group
  frame carries no modality pair (#147): a group's pair is the union over its
  members, which the receiver folds from the member rows it holds.
- A spoke pushes its catalog right after `hello_ack` and after every
  debounced (**500 ms**) local change to model sharing/enabled, backend
  enabled or groups. Only `fed_visibility='all'` models are shared from a
  spoke: `allowlist` names rows of *this* instance's peer table, which a
  spoke does not have, and `owner` resolves against the hub's view of the
  spoke owner — neither means anything at the hub, so the spoke shares
  nobody by name. Ticket #30: an enabled local group rides as **one plain
  model entry** under the group name (merged conservative numbers and the
  union of its shareable members' declared modalities, uniform member prices —
  see *Admin — model groups*); its member rows are never
  sent, and entries the publish validation rejects are held back with a
  logged problem line instead. The hub needs no special case: the entry
  materializes as an ordinary spoke-origin row, and a request for it
  tunnels the plain name home, where the spoke's own group machinery fans
  it out to a local member.
- The hub answers each spoke with the **merged catalog**: every other
  spoke's relayed entries (one frame per origin, `origin=<peer id>`)
  first, then its own frame (`origin:0`) — its `SharedWithPeer`-filtered
  models plus its enabled groups, each pre-filtered to members visible to
  that peer (a group with no visible member is not named at all).
- `status {peer_id,online}` — the hub broadcasts peer liveness on connect
  and channel death; a spoke maps it onto that peer's materialized
  backend (offline = disabled backend, rows kept so model ids survive the
  flap). Direction is **hub→spoke only**: a spoke cannot push status (it
  does not know its own peer id, and a peer that could name a victim could
  flip another peer's backend at the hub), so hub channels ignore inbound
  status frames.

#### Materialization

A peer's catalog becomes ordinary local rows: models on a **synthetic
backend** whose `base_url` is `hub://c<conn>` (a spoke's own view of one
hub connection) or `peer://c<conn>.<peer>` (another spoke's relay as seen
through connection `conn`; a single-hub hub side uses `peer://<peer-id>`),
and, on a spoke, the hub's groups as `model_groups` rows marked
`federated=1`. **Names are namespaced** (ticket #24): a spoke materializes
hub-origin models as `<hub-slug>/<owner>/<model>` (two segments when the
owner is empty) and hub groups as `<hub-slug>/<group>`, where `<hub-slug>`
derives from the hub's federation name (falling back to its host); the
frame's plain wire name is kept as the row's `alias`, so pre-namespacing
clients keep resolving it and each hop forwards the alias its serving
relay expects. On the hub side a spoke-origin row gets the same shape from
the hub's own slug (`<own-slug>/<peer-owner>/<model>`), walked to
`-2`/`-3` when the name is already taken (two spokes owned by one user, or
a spoke row clashing with a hub-local built name) — the hub-local rows
themselves are never renamed. From there HRW affinity,
health, drain, `/v1/models` and metering treat them like local rows.
Rules: upsert by `(backend,name)` keeps row ids stable across catalog
churn; a frame prunes what it no longer advertises (subject to the
null-vs-empty rule above — a section with no data never prunes); a peer
delete removes its backend and rows; a role transition purges
all synthetic rows (they are rebuilt from live frames) — a restart
reconciles instead, upserting by (backend, name) and keeping ids (#155) —
and the purge returns federated-group members to their recorded pre-join
visibility (`prev_visibility`), so leaving the federation undoes what a
federated group did to a local model. The materializer's
UPDATE arms never write `enabled`, `visibility` or `fed_visibility`, so an
admin's edit of those three on a hub-borrowed row is **durable** (#116): a
provider re-push cannot resurrect a disabled row or undo a share override
(only the INSERT takes the defaults `enabled=1` / `public` /
`fed_visibility='all'`). On a spoke or standalone box those three are not
writable at all — see the PATCH line. Synthetic backends are
never HTTP-probed — their health **is** the channel — and the admin probe
and benchmark endpoints refuse them (`400`); the model **delete** refuses a
materialized row the same way (it is the peer's mirror, so removal is
per-peer), while the model **edit** accepts exactly the admin-owned fields
named on the `PATCH /api/admin/models/{id}` line.
Collision policy: a name owned by a local group or a local
(non-synthetic) public model is **skipped with a logged warning** (the
admin renames on their side) — on a spoke this means the *built* namespaced
name, on the hub the built name of a spoke row (plain-name clashes cannot
happen there: the uniquifier walked past them with `-2`); it's fine for two peers to advertise the same name (distinct backends). Group members resolve local-first: a spoke with its
own copy of a member model hashes its own sessions to it — and stays that
member across re-pushes (a member row's membership in the very federated
group being re-applied never disqualifies it). A catalog frame
is dropped (with a log line) when it arrives on a channel the manager no
longer trusts — role changed since the channel opened, or the channel was
replaced — so a dying channel's queued frames cannot re-materialize rows
a role transition just purged.

#### Request tunnel

- `req {id,target?,origin?,fed_user?,method,path,headers,body}` — one
  tunneled request; `target:0` (or absent) means "serve here",
  `target=<peer-id>` means "transit to that spoke" (spoke→spoke via the
  hub; never routes a frame back to its origin — loop guard). `origin` is
  **receiver-derived, never sender-trusted**: each relay labels a request
  with the peer id of the channel it arrived on (a spoke always arrives as
  `0` to its hub; the hub stamps the requesting peer on transit), so a
  spoke cannot claim another peer's id to inherit its sharing rights.
  `fed_user` is the **hub-stamped hub-side identity** on whose behalf the
  request rides: a hub-direct consumer's own username, or the origin
  peer's owner name on transit — a spoke sends nothing (spoke-local
  usernames never leave the spoke), and a serving spoke records it on its
  served usage row.
  `res {id,status,headers}` / `res_body {id,data}`
  / `res_end {id,error?}` stream the answer; `cancel {id}` aborts it.
  Bodies are capped at **32 MiB − 4 KiB** raw per frame (base64 stays
  under the derived read limit, ≈44.7 MiB); an oversized request fails as
  a dial error — and when every candidate of a walk refuses this way the
  client gets `413` naming the cap FLOORED to whole MiB (`31 MiB`; the
  client-facing number never exceeds the enforced limit), not the
  upstream-down `502` (#316).
  At most **16** concurrent tunneled requests per peer channel —
  the cap surfaces as a dial failure, which the group retry loop already
  treats as failover.
- Outbound: a `peer://`/`hub://` backend is dialed through the channel by
  the proxy's scheme-dispatching transport; auth headers and hop-by-hop
  framing are stripped at the hop, `X-Session-Id` survives (affinity
  crosses the tunnel), and the model name on the wire stays the *catalog
  name* — the serving relay applies its own upstream mapping locally.
  **Session stickiness across the hop** (finding, ticket #30): affinity is
  per-hop, not global. When the client sends `X-Session-Id`, that exact
  string reaches the serving relay and pins its member choice end to end.
  When it does not, each relay falls back to its own `DeriveSession` (body
  hash + *local* key id + requested name), so the hub derives one session
  for its own routing and the spoke derives a different one for its group
  fan-out — each stable for one conversation, so stickiness holds at every
  hop, but the two sides' session ids (and their usage rows' `session`
  column) intentionally differ. Cross-correlating hub and spoke usage by
  session therefore only works for clients that send `X-Session-Id`;
  a spoke group request is recorded on the spoke under the *member* model
  and the spoke-derived (or forwarded) session, never under the group name.
- Serving side: the hub serves a spoke's request as the peer's **owner
  user** with a synthetic `federation` key (`api_key_id=0`; the row is
  stamped `consumed`, see Metering below) and enforces the sharing rules —
  a model not shared with the requesting peer answers `403 {"error":
  {"message":"model \"x\" is not shared with this peer"}}`, and group
  members invisible to the peer are dropped before ranking. A spoke serving
  the hub uses local engines only (never re-forwards), applies its own
  stored backend keys, meters the request as a `served` row (see Metering
  below), and enforces **its own** sharing rules on the hub's requests
  too: a model with `fed_visibility='off'` (or `allowlist`/`owner` — neither
  resolves on a spoke, which shares nobody by name) answers the same `403`,
  so a compromised hub cannot name
  a private spoke model into serving. Only `/v1/*` paths are
  served over the tunnel.

#### Metering and attribution (task 4)

`usage_log` carries three federation columns (migration 0013):
`fed_direction` (`''` = plain local traffic | `served` = this relay's
capacity went to a peer | `consumed` = this relay's account used a peer's
capacity), `fed_peer_id` (**always the hosting peer** — the peer whose
hardware served — `NULL` when hub hardware served or the row sits on a
spoke with no local peer row), and `fed_user` (the hub-stamped hub-side
identity a serving spoke sees — spoke-local usernames never travel). The
hub's ledger is **fully double-entry**: every hub row whose resolved
upstream member lives on a synthetic `peer://` backend is mirrored by a
`served` row crediting that backend's owner user with the same token/cost
counts and the same model row (synthetic federation key, `api_key_id=0`).
Because `api_key_id = 0` is exactly "never had a local key", the usage
detail (`key_local`) and the `group_by=key` bucket label use it to tell a
deleted key (a non-zero id whose key row is gone) from federation origin. Such
federation rows carry no `key_name` either: the proxy snapshots a name only for
a real key row (`k.ID != 0` — the federation identity authenticates as the
synthetic key), and the mirror copies the primary row's counts, not its key
identity, so the consumer's key name never lands on the host's credit row
(#152). A reader that meets a synthetic row ignores any name it carries and keeps
the `federation · <peer>` marker.
Uniform rule: a `served` row credits the host (`fed_peer_id` = host); a
`consumed` row identifies the consumer by its `user_id` and names the
host it spent on (`NULL` when hub hardware served). Who stamps what, per
flow:

- **hub user → spoke-hosted model** (direct or via a group): the
  client's ordinary row gains `consumed` + `fed_peer_id` = the hosting
  peer (the resolved member decides — a group that fell over onto a local
  member stays plain), and the hub mirrors a `served` row for the
  hosting peer's owner (`fed_peer_id` = the same host, `fed_user` = the
  consuming hub username); the spoke also records its own `served` row
  (federation identity, `fed_user` = the hub client's username).
- **spoke user → hub-local model**: the spoke meters its own user as plain
  local traffic (the consumed slice is identified by the `hub://` backend
  scheme, not by fed columns — no double-stamp); the hub writes `consumed`
  only, on the peer's owner, `fed_peer_id` NULL (hub hardware served — no
  peer to credit).
- **spoke A → hub serving a model hosted on spoke B**: the hub's row is
  `consumed` on A's owner with `fed_peer_id` = the **hosting** peer B,
  plus the mirrored `served` row (B's owner, `fed_peer_id` = B,
  `fed_user` = A's owner name); A meters its local user plainly and B
  writes its own `served` row with the hub-stamped `fed_user`.
- **spoke A → spoke B (transit)**: A meters its local user plainly (the
  `peer://` row); the hub pumps the frames outside the pipeline and
  writes the same pair manually — `consumed` on A's owner
  (`fed_peer_id` = B) and `served` on B's owner (`fed_peer_id` = B,
  `fed_user` = A's owner name), counts parsed from the response frames;
  transit never enters the pipeline's metering path, so the two cannot
  double-write. B also writes its own `served` row with the hub-stamped
  `fed_user`.
- **plain local traffic** keeps `fed_direction=''` — untouched rows.

Costs on hub-side federation rows are computed from the model's own
pricing (transit rows without a user multiplier — the ledger compares
capacity, not billed money). A hub-hardware serve (a `consumed` row with
`fed_peer_id` NULL) has no hosting peer to credit, so the aggregation derives
its `served` side from the serving backend's `owner_user_id` when one is set
(ticket #12) — see the "Federation stats" note above. The aggregation queries
live in `internal/store/fedstats.go`; the HTTP shape is under "Federation
stats" above.


Admin usage = same summary/detail endpoints under `/api/admin/usage/...` with extra optional `user_id`, `key_id` params; detail rows always include `username`.

## Proxy API (API keys) — served on the **relay port** (default `:8080`)

`Authorization: Bearer sk-...` · `401` unknown/revoked key · `404` unknown or disabled model (OpenAI-style error).
Routes: `POST /v1/chat/completions`, `POST /v1/completions`, `POST /v1/responses`, `POST /v1/messages`, `POST /v1/messages/count_tokens` (pass-through, not logged), `POST /v1/embeddings`, `POST /v1/images/generations`, `POST /v1/images/edits`, `POST /v1/images/variations`, `POST /v1/audio/speech`, `POST /v1/audio/transcriptions`, `POST /v1/audio/translations`, `POST /v1/moderations`, `GET /v1/models`, `GET /v1/models/{name...}` (catch-all — names may contain `/`), `GET /v1/notices`.
**Drain mode**: while the backend serving the requested model has `draining` set, requests starting a *new* session (session id = `X-Session-Id` header or the derived conversation hash; empty counts as new) are refused with `503` + `Retry-After: 60`; sessions active within the last 15 minutes (in-memory tracker, `usage_log` fallback after a relay restart) pass through — graceful shutdown for running conversations.
**Fairness red limit** (ticket #26): when the admin has set a red limit (`GET/PUT /api/admin/federation/redlimit`), a non-admin user whose fairness net (served − consumed over the reset window) falls below −limit is refused with `429` + `Retry-After` (seconds to the next window reset; a fixed 3600 s for the all-time window, which has no reset — climbing out by serving works at any time). Enforced on hub and spoke alike against each box's own ledger; only *consumption* is blocked — serving and metering keep running so the ledger can show the user recovering. Spoke→spoke **transit** through a hub is consumption for the origin peer's hub-side owner, so the hub gates those frames with the same check too — a blocked transit is refused with an error frame and never metered. Admins are exempt; a per-user `fed_red_limit` override replaces the global limit for that account, and a per-user EXEMPT override (`fed_red_exempt: true`, stored as the negative sentinel) disables the check for that account entirely (#58). Verdicts are cached 30 s per user and per settings block; a failed check fails open (logged).
`GET /v1/models` → `{"object":"list","data":[{"id":"<public name>","object":"model","owned_by":"llm-relay","context_length":262144,"max_tokens_cap":8192,"max_tokens_default":1024,"input_modalities":["text"],"output_modalities":["text"]}]}`
`GET /v1/notices` (ticket #51) → `{"notices":[{"id":3,"title":"…","body":"…","severity":"info"|"warn"|"error","created_at":"…","expires_at":"…|null","source":"local"|"hub","key":"local:3"}]}` — the ACTIVE announcements (same set and scoping as the dashboard's `/api/notices`: local notices + hub cache, newest first, expired never served), so a harness or agent can check maintenance windows / incidents / model changes on demand with its own `sk-` key. Plain local read: no metering, no upstream. Documented in the agent guide.
**Sizing extensions** (ticket #37): beside the OpenAI trio an entry carries `context_length`, `max_tokens_cap` (hard per-request output ceiling) and `max_tokens_default` (output size when the client omits `max_tokens`) — the engine's own field names, so a client behind the relay sees the same shape as at the engine. Each is **omitted when unset (0)**: a model without values answers byte-identically to the pre-#37 shape, and OpenAI-compatible clients ignore the extra fields. Group entries carry none (a pool has no single row's numbers). Informational in v1: the relay passes request `max_tokens` through untouched.
**Modality extensions** (ticket #119): every entry ALWAYS carries `input_modalities` and `output_modalities` — JSON arrays over the closed enum `text|image|video|audio` (OpenAI-aligned field names; unlike the sizing trio these are never omitted, the `["text"]` default is a statement). Group entries carry the union over their **eligible** members (a pool routing a vision member is vision-capable; a disabled member contributes nothing, an empty fold is `["text"]`). The declared INPUT is enforced on the generation endpoints: a request carrying content parts for a non-text modality the resolved row does not declare is refused **before any upstream work** with `400 {"error":{"message":"model does not accept image input","type":"invalid_request_error","code":"unsupported_modality"}}` — per-dialect scan of the buffered body (chat `image_url`/`input_audio` parts, Responses `input_image`/`input_audio`, Anthropic `image`/`audio` blocks — a `document` block claims nothing — plus a `{"type":"video"}` part in any dialect). **Text is never blocked** (an empty or corrupt input set still admits text); groups gate on their union; the gate reads the STORED row, never the engine's live claims. The declared OUTPUT is advertising only — the relay does not verify what the engine returns.
**Pool attribution** (ticket #31): a request that went through an `expose_members` group (provider pool) gets its response `model` field rewritten to the relay name of the member that **actually served** it (the walk may have moved off the hashed pick) — non-streaming bodies and every streaming `data:` payload, all three dialect shapes (top-level `model`, `message.model`, `response.model`); the client can audit the reply against that member's price. Hidden-member groups keep byte-for-byte pass-through (their members are not public names). Only successful (200) responses are rewritten. The rewrite is decoration of the FORWARDED bytes only — usage metering always reads the original upstream bytes, and payloads that cannot carry a model field (usage-only chunks, `[DONE]`) pass through unparsed. A payload whose model field already spells the member name in exactly the bytes the relay would write is passed through the same way, without a re-encode (#183): the comparison is on the encoded value, so a stored `"a\/b"` (which decodes to the name but is not the spelling the relay emits) is still rewritten. Since #198 the rewrite is a **byte splice**: the relay finds the byte span of each model field and replaces exactly those bytes, so a rewritten payload keeps the upstream's key order, insignificant whitespace and escaping everywhere except the model value — `{"z":1,"model":"up","a":2}` now arrives as `{"z":1,"model":"member-x","a":2}`, where the old always-re-encode sorted keys and compacted (it used to arrive as `{"a":2,"model":"member-x","z":1}`). Both re-parse to the same value: the relay decorates the reply, it no longer canonicalises it, on the unchanged payload or the changed one. The splice is taken only when a structural scan proves the payload is exactly one JSON object and that no stamped key repeats; anything else (malformed bytes, a duplicate, nesting past the scan's depth) falls back to the map round-trip that ran before, and spliced bytes are re-validated before they are emitted — a client is never sent JSON the relay itself cannot parse (#198). A payload that repeats the `model` key inside one object is **not** passed through: the relay detects the repeat structurally — including a duplicate whose earlier key spells `model` with a unicode escape (`mo\u0064el`), which the lexical count #183 compared could not see — and re-encodes so the duplicate collapses to the value the decoder resolved, **last-wins**, the way every mainstream JSON parser reads it. A legitimate Anthropic or Responses chunk carries two model fields by design (top-level plus `message.model`), and that is not a duplicate (#183, #198). The prefilter is lexical, and a lexical check can be spelled around: since #203 a payload whose stamped key carries a unicode escape (`{"mo\u0064el":…}`) is admitted too. Every letter of `model` lives in U+0064–U+006F, so an escaped spelling always contains a `\u006x` escape, and that band is the probe; a body that cannot be a single JSON object is skipped by an O(1) first-byte check before any scan, so binary replies and `[DONE]` never pay for it. An admitted escaped key is stamped by the same splice (the upstream's key bytes survive; only the value is replaced), and an escaped duplicate collapses through the forced map round-trip exactly like its literal twin. A scan refusal used to leave that lexical count as the only duplicate guard, which left a **depth-band hole** (#224): past the scan's `maxScanDepth` the splice refuses the body while `encoding/json` still decodes and folds it — last-wins — so a refused body carrying an escaped duplicate whose folded value already equalled the member name was forwarded raw with BOTH keys intact, and a first-wins client read the attacker's earlier value. Since #224 both entry points re-check the escape probe on the refusal path and force the collapse when it fires, so at any nesting depth a JSON parser can decode a repeated stamped key no longer reaches the client in the raw bytes — past `encoding/json`'s own nesting ceiling the body still forwards as it arrived, invalid to any conformant parser and read by no one; marker-only refusals keep the lexical guard, which is exact for literal spellings. The probe is re-asked at the refusal branch rather than folded into the prefilter, so the hot path keeps its single-pass admission — and the reconciliation's cost lands only on bodies the scan already refused AND that carry an escape, where the re-encode keeps every nested value verbatim. Escaped spellings outside the band — `\u00e9` in European text — never escalate: they cannot decode to a stamped key, and scanning them would tax every non-ASCII reply (measured: 86 → 519 ns per chunk under a generic `\u` probe, vs 109 ns for the band probe).
**Audio endpoints** (ticket #120): `POST /v1/audio/speech` (OpenAI TTS: JSON `{"model","input","voice"}` in, **binary audio out** — the engine reply is forwarded byte-for-byte with its own Content-Type) and `POST /v1/audio/transcriptions` / `POST /v1/audio/translations` (**multipart in** — the model resolves from the `model` FORM FIELD; the upload reaches the engine byte-identical except the model-field value, which is spliced to the row's upstream name; never re-encoded, an ambiguous structure forwards the client's bytes untouched — JSON `{"text":…}` out). Metering is per direction and honest: an engine `usage` block always wins; otherwise **speech** meters `prompt` = chars/4 estimate of the request's `input` field and `completion` 0 (binary replies never reach the text estimator), **STT** meters `completion` = estimate of the reply's `text` field and `prompt` 0 (audio duration is not measured — not guessed); both flagged `usage_estimated`. Uploads to the two STT endpoints claim audio input at the ENDPOINT level in the #119 gate: a row without `audio` in its input modalities answers the same `400 unsupported_modality` before any dial. The shared 64 MiB body cap bounds an upload (`413` above it); a binary reply over 64 MiB answers `502`. Audio paths are EXPLICITLY refused over the federation (serve gate and hub transit answer `path not served over the federation`), same rule as images.
**Image edits & variations** (ticket #121): `POST /v1/images/edits` (**multipart in** — `image` file, `prompt`, optional `mask` file, `n`, `size`, `quality`) and `POST /v1/images/variations` (**multipart in** — `image`, `n`, `size`) answer the same reply shape as generations (`{created, data:[{b64_json|url}], usage?}`). The model resolves from the `model` FORM FIELD and the upload reaches the engine byte-identical except the model-field value (the #120 splice — the mask is simply a second file part; never re-encoded). Metering is the #118 rule: an engine `usage` block wins; otherwise 0 tokens with **no estimate**, and the image count comes from the reply `data` length, falling back to the request `n` — read from the multipart **form field** here (hostile/absent → 1) — billed per image via `price_image`. Uploads to both endpoints claim `image` input at the ENDPOINT level in the #119 gate: a row without `image` in its input modalities answers `400 unsupported_modality` before any dial. Both paths are EXPLICITLY refused over the federation, same rule as every media path.
**Moderations** (ticket #122): `POST /v1/moderations` passes the OpenAI shape through (`{"model","input"}` → `{id?, model?, results:[{flagged, categories, category_scores}]}`) — plain JSON in, the engine's verdict JSON out, byte-faithful, through the same pipeline as every other endpoint (auth, per-key buckets, red limit, selection, recording). `model` is **required** here, unlike OpenAI's optional default (`text-moderation-stable`): every relayed request is metered against a model row, and a defaulted name would have no row to price — a missing model is the standard `400`. Metering: an engine `usage` block always wins (same authority law everywhere); verdict replies carry none, so the row bills the **input text** — `prompt` = chars/4 estimate of the request's `input` field, `completion` 0, flagged `usage_estimated`. OpenAI allows `input` as a string OR an array of strings; the estimate covers **both** and SUMS all array elements per element (billing only the first would under-bill a batch; a non-string element contributes nothing but never zeroes the batch — `["text", 0]` still bills the text). The verdict reply is never run through the completion text estimator (it is a verdict, not content — estimating it would bill the client's own flagged categories as generated tokens). The path is EXPLICITLY refused over the federation (serve gate + hub transit answer `path not served over the federation`): the transit meter does not name it, so serving it tunneled would move bodies with no fairness row.
**Single-model fetch** (ticket #122): `GET /v1/models/{name...}` answers the entry for one name — same auth as the list, same catalog call (`ListPublicCatalog`), same entry builder, so the entry is **byte-identical** to the list's entry for that name (groups resolve exactly as the list advertises them). The reply is the single entry OBJECT (OpenAI shape — not wrapped in `data[]`). The pattern is a catch-all (`{name...}`, not a single segment): catalog names are free-form and may contain `/` (`vendor/model` upstreams), and every listed name must be fetchable at exactly its listed path. Unknown, disabled and internal-hidden ids all answer the SAME OpenAI 404 `{"error":{"message":"The model 'x' does not exist","type":"invalid_request_error"}}` — no existence leak for rows the catalog deliberately hides.
**Feature advertisement** (ticket #122): every generation route the proxy registers declares its feature in the mux's own registration table — registered ⇒ advertised, nothing hand-synced. `GET /api/info` emits the sorted set as `features` ALWAYS (see the Dashboard API section); the set is the relay's identity (what THIS build serves), distinct from the #119 per-model modality arrays (what a MODEL does).

## Misc
- `GET /healthz` → `200 {"status":"ok"}` (no auth)
- SPA served at `/` (index.html fallback for client-side routes).
