# Changelog

All notable changes to this project are documented here. Newest entries at the
top. Every behavior-changing commit adds one line under **Unreleased** (see
AGENTS.md → Releases). When a release is cut, the Unreleased block is renamed
to `vX.X.X — YYYY-MM-DD` and a fresh empty Unreleased block starts above it.

## Unreleased

## v0.3.12 — 2026-12-02

- Federation: the hub admin gets real control over borrowed (spoke-sourced) rows — each materialized row now accepts `enabled`, `visibility`, `fed_visibility` (`off`/`all`/`allowlist`, never `owner`) and a **peer** allowlist (`fed_peer_allowlist`, migration 0034; peer-based because usernames never cross spokes), the materializer's UPDATE arms never re-apply those fields so a provider re-push cannot undo the admin's flags (new rows are born `all` = inherit, migration flips pre-#116 rows), and one shared verdict (`fedBorrowVisible`) gates the relay frame filter, the serve-here gate, the transit forward gate and the group-member filter — a withheld row is not advertised, not served, and not forwarded (`model is not shared with this peer`) (#116)
- Models (user page): the table gained a **Status** column — the dashboard's online/offline badge per row (draining rides online, never alone), served on `/api/models` itself from the shared health cache with the #113 provider-stamp fold, so a borrowed row never reads online here while the dashboard reads it offline; group rows dash (no per-row pool aggregate invented), and the badge is one shared component both pages import (#112)
- Dashboard: background polls are silent — the dim "Refreshing…" line that was inserted above the content on every 10 s refresh (a layout jump for a blink, and hidden exactly when a refresh FAILED) is gone from every polling page; failed refreshes over retained data keep their existing persistent "Refresh failed" Banners as the single failure message (every surface already had one), and the History/Usage key-filter dropdowns keep rendering their retained options during a poll (they stay disabled while stale, so submit-time validity is unchanged) (#115)
- Models: a borrowed row's Share cell now prints the EFFECTIVE federation value instead of **managed by the peer** — **all · via relay** on a hub (the hub's relay re-advertises the row to every other spoke while the provider shares it) and **off · local only** on a spoke (a spoke never re-advertises a borrowed row); the cell stays read-only, and its help now states that the stored flag is `off` by design (materialization never writes it), the relay follows the provider's catalog, and editing here does nothing (#114)
- Federation: a borrowed row's badge is honest about the provider's engine — the catalog frame carries a per-model provider-health stamp (`online`, pointer + omitempty: absent from an old sender = assume online, patch-compatible), a health transition re-pushes the catalog debounced, materialized rows persist `models.fed_provider_online`, the live badge folds "channel alive AND provider says online", and the Federation Servers chips render offline rows visibly as `(offline)` — offline models stay VISIBLE (never withheld); the stamp is probe-granularity (≤1/min), so a just-died engine shows online briefly (#113)
- Federation (spoke): the Add-hub modal no longer baits password managers (the hub URL and the pasted `fed-` token now carry autocomplete hygiene — `new-password` on the secret, `off` on the URL), and adding a hub no longer pops a "copy this token now — shown once" modal (the token was minted on the hub and pasted in, so there is nothing to copy — the row's token-set badge confirms the save); the create API no longer echoes `fed_token` back in its response (#110)
- Federation Servers (hub side): each peer row's expand gained a third group, **Relayed to them** — the models this hub relays to that peer from every OTHER ONLINE spoke's catalog (the union of the other peers' materialized rows, self-excluded and offline-excluded exactly as the server's relay set behaves: destination excluded, dead peers' relay cleared; each chip's tooltip names the source spoke), shown only when non-empty; the Shared column's →/← counts stay share-list figures with relayed rows deliberately not folded in — the spoke side got its mirror in #107 (#109)

## v0.3.11 — 2026-12-02

- Drawer: a drawer body that is focus-empty at mount — a lazy chunk still in flight (Peering, Fed performance, Users→Invites) or a control-less inline body (the fairness breakdown, fully locked model rows) — no longer parks focus on the head's × button; focus rests on the dialog container (a screen reader announces the drawer's title, not a bare "Close"; a `:focus-visible` outline shows sighted users where focus is) and moves into the body when its controls appear, including controls that arrive disabled and enable when their data lands; inline drawers whose bodies have controls at mount keep their exact previous mount focus (#104) The wait also resolves on attribute-only reveals (`disabled`/`hidden` flips, not just new nodes), focus only leaves the container when the move verifiably landed (a focus() no-op keeps the safety net attached), and the observer is bounded — it retires on the verified move, on give-up, and on unmount.
- Models/Backends: spoke-side borrowed rows now render honestly — the spoke's hub catalog (`hub://c<conn>`), the relayed spoke/partner catalogs (`peer://c<conn>.<peer>`, `peer://c<conn>.p<link>`) and the peering catalog (`peer://p<link>`) all get the #105 synthetic treatment (managed-by-the-peer Share row, pp/tg dashes, read-only lock); the client's synthetic predicate matched only the hub-side `peer://<id>` form, so these rows showed editable controls and measured-looking zeros the server already treats as synthetic — the predicate now mirrors the store's SQL rule exactly and carries a truth table over every form the store writes (#108)
- Federation Servers: the Servers section is now bidirectional — the **Shared** column reads `2 → / 1 ←` (models shared **to** the peer / shared **by** it, the bare count until the catalog join data loads) and the expandable row shows two labeled groups, **Shared to them** (the existing outbound list) and **Shared by them** (the rows that spoke materialized on its `peer://<id>` backend, each chip's tooltip naming the provider's own name); the spoke's hub-connections table gained the same expand — **Shared by this hub** (`hub://c<conn>` rows) plus a **Relayed through this hub** group when the hub forwards other spokes' or peering partners' catalogs on that channel (#107)

- Models: the #105 parameter audit's display fixes — a borrowed row's prefill speed (pp) never crosses the catalog wire, so synthetic rows now print `pp —` instead of a measured-looking `pp 0`, and the same dash applies when the provider published no tg benchmark; the speed copy reads "mirrored from the provider" instead of claiming the speeds were set manually or can be benchmarked locally, and the pp/tg render plus the speed help and tooltip are one shared formatter across the table and the drawer (#105)
- Models: federated (materialized) rows no longer print their inert Share value — the drawer's Share row now reads **managed by the peer** and the table omits the share tag on borrowed rows (the federation badge already marks them); the stored value is never written by materialization, so these rows misleadingly showed `local`. The Share help is role-aware: on a spoke it reads consumed-locally-only (a spoke neither re-advertises nor serves borrowed rows), on a hub that the row is re-advertised and served to the other peers (#105)
- Setup guide: "No relay on that machine yet?" is now a section header with "Option A — full relay server" and "Option B — bare engine box (remote backend, no dashboard)" as option headings beneath it — before, Option A was fused into the section heading while Option B sat in a panel of its own (#102)

- Chat: when every candidate fails to dial, the dashboard chat 502 now names the failure class per attempt (connection refused / i/o timeout / DNS / TLS) and the backend names where the requester could already see them — a plain model's box or an `expose_members` pool's members; a hidden-membership pool gets classes only ("tried 2 candidates: connection refused, i/o timeout"). Ordinary `/v1` traffic keeps the exact generic "upstream unavailable" phrase (#101)
- Users/Invites: the invite list moved out of the page body (the section under the users table) into a wide drawer opened from an **Invites** button in the Users page head — the same lazy drawer shape as Peering and Fed performance; the old `/admin/invites` redirect now opens the drawer instead of scrolling to the section (#100)
- Update check: the two version banners — the red "This relay is out of date" (a connected peer runs newer) and the blue "A new version is available" (newer GitHub release) — now escalate into ONE banner: the red alert wins and, when GitHub also has a newer release, carries its releases link so a single banner tells both facts (a release this browser dismissed stays hidden even inside the red banner); dismissal semantics are unchanged (red: admin mute only; blue: dismissible per release) (#99)

## v0.3.10 — 2026-12-01

- Licensing: the project is now released under the Apache License, Version 2.0 (`LICENSE`); the maintainer's private registry/style host moved to a gitignored `local.mk` so no homelab host is committed
- Federation/Peering: hub-connection slugs and peering-link namespaces are now cross-checked at the admin doors — creating or renaming a connection into a `<slug>/` namespace a partner already claims, or creating a link into one a connection claims (the unnamed fallbacks `hub`/`partner` included), is refused with an honest 400 naming the slug and the row that holds it; before, either teardown (conn delete / link delete) swept the whole `<slug>/` prefix and could delete the other side's federated groups until its next catalog frame re-materialized them (#96)
- Update check: the banner's releases link now rides `/api/version` as the new `releases_url` field (derived once from the same Go constant the checker polls) instead of a second hardcoded repo path in the web bundle — a fork or repo move is now a one-line change in `internal/updatecheck` and the dashboard link follows it; the link renders only for absolute `https://` targets, since the field is runtime data (#97)

## v0.3.9 — 2026-12-01

- Peering: deleting a peering link now also prunes the partner's `<slug>/` federated groups (members get their recorded visibility back) — they were materialized from the partner's share frames but only ever pruned by later frames, so a deleted link left them, and the namespace their names reserve, behind forever (#94)

- Logging: a persistent `version_warn` settings-read failure no longer logs on every dashboard version poll — the failure is reported once per process (the warning stays enabled on read failure, as before) (#94)
- Update check: `/api/version` now carries `checked_at` (when the last successful release check landed, null until then) so "checked, no update" is distinguishable from "never checked", and a release JSON that fails to decode (e.g. truncated at the 64 KiB cap) logs one operator line per check instead of vanishing into the debug sink (#94)
- Federation: a peer request served on a peering-link backend (a `peer://p…` partner row) no longer stamps a dangling `fed_peer_id=0` on the usage row or chases a mirror to the nonexistent "peer 0" — the link is the identity, so the consumed row keeps its direction without a peer stamp (#94)
- Chat page: the proxy-side backend-pin backstop now re-applies the store's member eligibility rule (ResolveTarget returns the FULL membership, disabled rows included), so a pin that went stale between validation and dispatch fails the honest 400 instead of a downstream "no available member" 503 (#94)
- Chat page: backend-pin validation now applies the same eligibility rule to plain models as to group members (model enabled, backend enabled, not price-gated), so a pin can never name a row that passes validation and then fails downstream (#94)
- Chat page: every turn of a conversation now carries one stable session id per (key, model) — previously the session was derived from the first message, so it churned when the seed changed and group member affinity (and upstream KV-cache reuse across turns) flipped with it (#94)
- Federation: deleting a hub connection now also removes the federated groups it had materialized (the `<hub-slug>/…` namespaced group rows); previously only catalog frames pruned them, so a deleted connection's groups — and the names they reserved — survived until a restart (#94)
- Release workflow (GitHub mirror) hardening: the tag is no longer interpolated into shell scripts (passed via `env` and shape-validated against `vMAJOR.MINOR.PATCH[-prerelease]`, so a hostile dispatch input or ref name can inject nothing), prerelease tags (`v0.3.9-rc1` style) now publish only the versioned image plus a **prerelease** GitHub Release and never move `:latest`, the `workflow_dispatch` tag input is required with no stale pre-filled default, every action (first- and third-party) is SHA-pinned, the build job gets a 90-minute timeout, the layer cache is shared across releases (`scope=global`), and `contents: write` is split into a separate publish job so the image job never holds it.

## v0.3.8 — 2026-12-01

- Federation setup UX: a spoke now saves the role with **zero hub connections** (standby spoke — the old "spoke requires a hub_url" rule is gone, the dialer idles clean and the status endpoints say so), role=hub **requires a federation name** at the save (400 without one; switching the role select to hub pre-fills an editable `adjective-animal-nn` suggestion and the field is marked required), a peering **listener** link may be created with an **empty partner_url** (required only for a dialer; the UI enables Create accordingly and hints what the URL is for), and the Peering panel moved from an inline Federation-page section into a hub-only **Peering** button in the page head opening a wide lazy drawer — the same shape as Fed performance — so a spoke or standalone never mounts the link list (#90)
- TLS certificate panel: the host-name box now starts from the certificate's own SANs, and a delete keeps the set it just removed, so regenerating or re-issuing after a delete edits the old list instead of starting empty (the names stay editable) (#93)
- Settings page: the panel now spans the page like the rest of the dashboard — the shared 320px form column made every explanation paragraph (retention, update check, user backends, the SSRF note) wrap into a tall stack of short lines; the controls keep a 340px measure so a currency box does not stretch (#92)
- Terminology: the self-service surface is **My backends** wherever the product names it — the nav entry, the page title and its row wording, and the Settings checkboxes now match the admin **Backends** page and the `user_backends` setting; the Keys page's federation-token section keeps its server wording (it lists connected spokes, not owned backends), and the `/servers` route and the file names deliberately stay (no URL churn for a label) (#91)
- Dashboard nav rework: Federation absorbs Peering (a section below the ledger) and Fed performance (a drawer opened from the page head — same data, same actions), Users absorbs Invites (a section below the users table), and the dropped routes `/admin/peering`, `/admin/fedperf`, `/admin/invites` redirect to their merged hosts; admin nav now runs Model catalog → Backends → Notices → Users → All usage → All history → Federation → Settings → Audit log, and the user nav keeps every `My *` entry contiguous with History below them (#88)
- Chat page: TTFT now stops at the first token of any kind — reasoning engines stream `delta.reasoning_content` before visible content, and timing only the answer made PP collapse and TG inflate several-fold; the streaming bubble shows a muted "thinking…" while only reasoning has arrived, and a free model's reply footer reads "free" instead of "≈ 0.0000 EUR" (#89)

- Chat page: an ephemeral dashboard playground for testing backends — pick one of your own keys as the usage-attribution tag, any model visible to you (federated marked), optionally pin a backend; replies stream through the full proxy pipeline in-process (no token minting, no loopback) and meter to the selected key with `endpoint=chat`, each reply showing served-by / time-to-first-token / PP / TG. `CHAT_PAGE` env gates the surface (default on); conversations live in the browser only and nothing is stored server-side (#87)

## v0.3.7 — 2026-11-30

- Update check: the relay now polls GitHub's latest-release endpoint on a timer (`UPDATE_CHECK`, default on; `UPDATE_CHECK_INTERVAL`, default 12h) and shows a dismissible "A new version is available: vX.Y.Z" banner to every user when a newer release exists; the anonymous request carries no instance data, a dev/describe build skips the check entirely, and the mirror's release workflow now publishes a GitHub Release per tag so releases are discoverable (#86)
- Deploy examples now pull `ghcr.io/gizmozator/llm-relay` (root and all `deploy/` compose files, `.env.example`) instead of the maintainer's Gitea registry — public users get releases from the GitHub mirror with no homelab dependency; `make docker-release` still publishes the Gitea-registry mirror for homelab pulls

## v0.3.6 — 2026-11-30

- Live view: a finished stream's end time is now sampled under the tracker's mutex, so concurrent finishes can no longer append the recent-streams list out of End order and trip pruneRecent's window scan (#85)
- Security: a panicking edge-served request now answers the connector box with a generic "internal error" — the panic value, which can embed local paths or URLs, stays in the server log only; the federation side (served requests and both transit pumps) now answers its peer the same generic way (#84)
- Security: signup and admin user create now reject usernames over 64 bytes with a 400, mirroring the password cap — a leaked invite code can no longer buy a megabyte user row plus oversized audit copies; admin create and update also cap display_name at the 64-byte bound the self-service path already enforced, and both rejection texts now derive from the constants (#83)
- Security: the connector-reported hello version is now sanitized at the handshake seam — control characters (CR/LF) stripped and the value capped at 64 runes — so a hostile remote backend can no longer forge log lines or bloat the audit row and the admin page with an oversized version; the federation handshakes (spoke hello, peering hello and peer acks) apply the same shared sanitizer to the remote-reported version and federation-name at their seams (#82)
- Fedperf: a failing host sampler keeps its own reason when the window has no bucket axis (or an unparseable one) — reason_kind precedence is unwired > sampler > axis/window, so an empty window no longer answers a cgroup failure with widen-the-window advice (#81)
- Federation serving: the synthetic-member share gate refuses a peering-link request on its own input (LinkID > 0) instead of relying on the frame server also setting LocalOnly, so a future link path cannot silently make materialized rows servable to a partner with no share-list check (#77)
- Health cache: a probe that panics after claiming its slot now stamps the backend offline with the panic note, so callers parked on that probe get the same degraded answer as the panicking caller instead of the zero entry or a stale "online" from an expired probe (#76)
- Remote edge: the in-flight cancel registry is keyed per backend channel (backend id + request id) instead of by request id alone, so a box that mints an id another box already has is neither refused as a duplicate nor cancelled by the other channel's Cancel (#70)
- Security hardening (review round on #73–#75): the #75 log line now clips the offending value at 80 bytes, and the connect-bucket sites still promising a success-refill (remote-backend runbook, tunnels, the tier's own config doc) now state the time-only refill honestly, NAT fan-out included (#74 #75)
- Security hardening: a user row whose `tokens_valid_after` is non-empty but not RFC3339 now rejects the dashboard token instead of skipping the epoch check (fail closed, logged once per distinct bad value) — a corrupt row can no longer silently switch session revocation off (#75)
- Security hardening: a successful federation/remote connect no longer refills the shared per-source-IP connect bucket — one valid token can no longer keep an unlimited stream of failed token lookups alive from its own address; the bucket refills with time only (#74)
- Security hardening: `fed_user_ids` and `fastpass_user_ids` are capped at 256 entries per model (both admin and self-service model routes) and existence is checked in one batched query — an oversized list can no longer tax every later read of the row, only the save (#73)
- Remote edge: two pump-phase guards after the #62 head timeout — `PROXY_BODY_IDLE_TIMEOUT_SECONDS` (default 300 s) ends a stream that goes silent after its first body byte (arms only after that byte, so a legitimate long non-streaming generation is never cut), and `PROXY_MAX_RESPONSE_SECONDS` (default 3600 s) is a hard total cap on head+body that bounds a headers-then-freeze engine and a slow-drip that resets the idle timer; either frees the tunnel slot and cancels the stalled relay call (#79)
- Fedperf: the host headroom states are distinct and honest — availability is window-scoped (a ring outside the window no longer renders invisible charts), a typed `reason_kind` gates the cgroup-v2 remediation to machine-side causes only, and the no-fed-traffic view derives its time axis from the payload (#69)
- Fedperf: host CPU/RAM headroom stays on screen through a transient sampler blip — availability now follows the samples actually present (and a usable bucket axis), with the sampler's reason shown as a warning beside the charts instead of hiding days of valid ring history (#69)
- Fedperf: the bucket-label layout is now one constant exported by the store and parsed by the API, and an axis that layout cannot parse is logged instead of silently dropping both live-telemetry folds (#68)
- Fedperf: the pong-ring copy-out (`PeerRTTSamples`) now index-walks the ring with a binary-searched window boundary — one allocation per peer per page load instead of two full ring materializations (~60 MB transient at the full 30 240 × 32-peer ring) (#67)
- Federation: admin peer enable/disable reads the peer row before committing — a failing follow-up read (e.g. a concurrent delete) no longer answers 500 after the change already took effect and silently skipped its audit line; the landed change is now always audited (#66)
- Live dashboard: an internal group member whose name a public standalone row also carries now credits its busy to the pool's utilization series (copy, like any public member) — before, both folds skipped it while the pool row's active and limit still counted it, so the pool util under-read its own row (#65)
- Usage recorder: the final shutdown grace is derived as 2×insertTimeout and the writer re-checks the abandon signal between the insert and the key touch, so Close no longer expires its grace beside a healthy writer mid-touch and races db.Close with a misleading "stuck" log (#64)
- Security: a client `X-Session-Id` over 128 bytes is now stored as the sessions tracker's stable SHA-256 digest instead of the raw header, so an oversized id can no longer bloat usage_log (bounded at the proxy boundary, same digest on both sides of a federation hop) (#72)
- Billing: the Anthropic `/v1/messages` estimation fallback no longer fails on string-shaped `content` and now counts `thinking` blocks (non-streaming) and `thinking_delta` (streaming), so reasoning output from usage-less compat engines is no longer billed at Completion 0 (#63)
- Remote edge: configurable head timeout (`PROXY_HEAD_TIMEOUT_SECONDS`, default 900 s) — a stalled-but-alive upstream can no longer pin a tunnel slot forever and wedge the backend's channel; an expired head wait answers 504, cancels the stalled relay call and frees the slot (#62)
- Security hardening: the federation hub and the remote-connect handler now apply the tunnel read limit right after the WS upgrade, before the handshake read, so an oversized first frame is refused (1009) instead of buffered (#71)
- Fedperf charts: sparse series (fewer than 30 samples in the window) now draw visible points instead of an invisible line-only plot, and the link-latency chart captions "history begins after the last restart" while a live tunnel has no samples yet (#61)
- Fairness ledger: compact one-row-per-user table (Net · Served · Consumed · Own · Local) + explained side drawer with the full labeled breakdown — the #56 two-row pair is gone (#60)

## v0.3.5 — 2026-11-30

- Remember-me login (JWT_TTL_REMEMBER, default 1 y) + per-user token epoch: password/role change and admin sign-out-all revoke every dashboard session; the 0032 upgrade itself logs out every existing dashboard session once (#57)
- Red limit: per-user exempt (∞) override — `fed_red_exempt` API flag, three-state Users-page control, audit reads `fed_red_limit=exempt` (#58)
- Price-change approval gate for shared models: a provider re-push with changed prices parks pending and disables serving until the admin accepts (with optional user notice) or the provider complies (#59)
- Fairness OWN/Local rename + real server-owned Local column, two-row fairness table, federation card row (#56)
- Admin-set model aliases on all model types (drawer UI; `fed_wire_name` keeps relay naming safe) (#52)
- Admin Models catalog rework: compact table + explained side drawer (#53)
- Fed performance: link-latency chart from tunnel pong RTT + cgroup CPU/RAM headroom graphs (#54)
- Backends page adopts the compact table + explained drawer design (#55)
- Federation name label now states it is required (peering needs it)
- Peering intro copy: "links to other federation hubs"

## v0.3.4 — 2026-11-29

- Hub↔hub peering links: org-to-org model sharing with HMAC handshake, share lists, virtual peer accounts (#46)
- Attack-scan fixes: fed frame scanner (duplicate-key decode consistency) (#atk1)
- Attack-scan fixes: notices atomicity + bounded shutdown (#atk2)

## v0.3.3 — 2026-11-29

- Admin notices: dashboard banners + hub→spoke broadcast (#51)

## v0.3.2 — 2026-11-28

- Server-owned backends: free inside the federation family (#47)
- Scan-2 hardening batches: fed/remote/config (#48), api/proxy/store (#49), web (#50)
- Scan-2 real-bug batches: 27 Go fixes, 12 web fixes

## v0.3.1 — 2026-11-28

- Federation performance page: routing headroom + latency graphs (#45)
- Filter usage by API key on My/All usage views (#44)
- Web UI hardening sweep (#41), perf batch (#42), api/proxy/store hardening (#40), federation/remote robustness (#39)

## v0.3.0 — 2026-11-27

- Tickets #22–#38 era: federation naming + alias layer, multi-hub spokes, model groups, provider pools, admission queue, fairness ledger, user backends/models, dashboard active connections, and related hardening (see `git log`)

## v0.1.0 – v0.2.1 — 2026-11-25

- Initial releases (see `git log`)
