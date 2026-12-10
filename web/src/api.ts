// Typed fetch wrapper for the llm-relay dashboard API.
// Contract: docs/api-contract.md — errors are {"error":{"message":"..."}}.

export type Role = 'admin' | 'user';

export interface User {
  id: number;
  username: string;
  display_name?: string;
  role: Role;
  disabled?: boolean;
  created_at?: string;
}

export interface Session {
  token: string;
  user: User;
}

export interface ApiKey {
  id: number;
  name: string;
  prefix: string;
  created_at: string;
  last_used_at: string | null;
  revoked_at: string | null;
  /** Server verdict on the hard delete (#148): true when usage rows still name
   *  this key, which is exactly when the purge endpoint refuses. Not a guess
   *  from last_used_at — the recorder's key touch is best-effort and a
   *  retention pass drops usage rows without touching it. */
  has_usage: boolean;
}

export interface CreatedKey {
  id: number;
  name: string;
  key: string;
  prefix: string;
}

/** Minimal non-secret key row from GET /api/admin/keys (#44 review round):
 *  id + name + revoked_at only. The own-keys ApiKey carries `prefix` — a
 *  literal substring of the secret — which must never ride a cross-user
 *  surface, so the admin list is deliberately narrower than ApiKey. */
export interface AdminKeyRow {
  id: number;
  name: string;
  revoked_at: string | null;
}

export interface UsageTotals {
  requests: number;
  prompt_tokens: number;
  completion_tokens: number;
  cached_tokens: number;
  cache_write_tokens: number;
  cost_micro: number;
}

export interface UsageGroup extends UsageTotals {
  key: string;
  label: string;
}

export interface UsageSummary {
  currency: string;
  totals: UsageTotals;
  groups: UsageGroup[];
  /** True when the server capped the bucket list (#49): group_by=session/ip
   *  bucket on client-influenced values, so the materialized set is bounded
   *  and the dropped buckets can include cost-heavy ones (the cap cuts
   *  after lexicographic key order, the table re-sorts by cost). Totals
   *  stay exact. Optional: servers predating the field omit it. */
  truncated?: boolean;
  /** The anchor this payload's window was resolved on (#154): 'local' — the
   *  viewer's calendar days at `tz_offset`. The fairness ledger answers 'utc'
   *  (an accounting artifact must not read differently per viewer), which is
   *  why the two pages can bound different instants under one label. */
  anchor: 'local';
  /** The UTC instant this summary actually summed from (inclusive), and the
   *  exclusive upper bound it summed to ("" = open) — resolved server-side from
   *  from/to/tz_offset, so the UI prints the truth instead of recomputing a
   *  window it cannot see (#154). */
  since: string;
  until: string;
  /** The local calendar dates those instants came from, inclusive, and the
   *  offset in minutes east of UTC they were read at. */
  from: string;
  to: string;
  tz_offset: number;
}

export type GroupBy = 'day' | 'user' | 'key' | 'model' | 'ip' | 'endpoint' | 'session';

export interface UsageRow {
  id: number;
  ts: string;
  /** The row's raw usage_log.user_id (0 when it has none). ≥ 1 is a local
   *  account — its users row may be gone, which is what username's
   *  "(deleted user)" marker means. 0 and every negative band is a NON-USER
   *  ledger identity (this box serving the federation, one federation per
   *  hub connection, a peering partner org) that the server names for you
   *  (#150). Never parse the label to find this out — the id is the fact. */
  user_id: number;
  /** The resolved label for that id: a username, "(deleted user)", or the
   *  federation/peering identity ("Federation - <hub>", "Peer: <partner>").
   *  The same row reads the same here and in the by-user breakdown. */
  username?: string;
  key_name: string;
  /** False when the row never had a local key — it carries the synthetic
   *  federation key (api_key_id 0). With an empty key_name it separates a
   *  genuinely deleted key (true) from federation/spoke origin (false). */
  key_local: boolean;
  /** Hosting peer name for federation rows (admin views only; the personal
   *  route zeroes it). Null for plain local traffic. */
  fed_peer?: string | null;
  client_ip: string;
  session_id: string | null;
  endpoint: string;
  model_requested: string;
  /** Upstream id the chosen member served; for a group this tells the
   *  members apart when their upstream ids differ. */
  model_upstream?: string | null;
  prompt_tokens: number;
  completion_tokens: number;
  cached_tokens: number;
  cache_write_tokens: number;
  cost_micro: number;
  streamed: boolean;
  usage_estimated: boolean;
  status_code: number;
  latency_ms: number;
  error: string | null;
}

export interface UsageDetail {
  total: number;
  rows: UsageRow[];
}

export interface AdminUser {
  id: number;
  username: string;
  display_name?: string;
  role: Role;
  disabled: boolean;
  created_at: string;
  /** The name this account was created with, kept from the first rename on
   *  (#134). Admin-only like price_multiplier — never on /api/me or the
   *  login response. Absent when the account has never been renamed. */
  previous_username?: string;
  /** Admin-only: never exposed on /api/me. */
  price_multiplier: number;
  /** Per-user fairness red-limit override (ticket #26): the maximum red
   *  allowed for this account in the global unit; null = inherit the
   *  global limit; the negative sentinel (-1) = exempt, never cut off
   *  (#58). Admin-only, like price_multiplier. */
  fed_red_limit: number | null;
}

/** One invite_codes row (ticket #25). status is derived server-side:
 *  unused | used | revoked | expired. expires_at "" = never; used_by_name
 *  is the invitee's username ("" until used). The code itself is never
 *  here — only the create response carries it, once. */
export interface Invite {
  id: number;
  label: string;
  created_by: number;
  created_at: string;
  expires_at: string;
  used_by: number | null;
  used_at: string;
  revoked_at: string;
  used_by_name: string;
  status: 'unused' | 'used' | 'revoked' | 'expired';
}

export interface CreatedInvite {
  invite: Invite;
  code: string;
}

export interface Backend {
  id: number;
  name: string;
  base_url: string;
  has_key: boolean;
  enabled: boolean;
  draining: boolean;
  /** Live reachability from the shared health cache (re-probed ≤ once/min). */
  online: boolean;
  health_error?: string;
  last_probe_at: string | null;
  last_probe_error: string | null;
  server_version: string | null;
  created_at: string;
  model_count: number;
  /** Fairness-credit owner (ticket #12): the user credited in the federation
   *  ledger when this backend's own hardware serves. null = server-owned:
   *  free within this relay's federation family (#47). */
  owner_user_id: number | null;
}

export interface ProbeModel {
  id: string;
  in_catalog: boolean;
  model_id: number | null;
  /** Engine-proposed meta (#37), absent when the engine does not advertise
   *  a value. A proposal only: the probe never writes, and the sync flow
   *  applies these to the rows the admin chooses to ADD — never to rows
   *  already in the catalog, so admin-set values always win. */
  context_length?: number;
  max_tokens_cap?: number;
  max_tokens_default?: number;
  /** Detected modalities (#119): engine-declared fields first, pinned name
   *  heuristics second. Present (with `detected`) only when detection says
   *  more than the text/text default — the same "show what was guessed"
   *  idiom as the sizing chips. Sent back with the add call so new rows
   *  are BORN with them (source 'auto'); existing rows are never touched. */
  input_modalities?: string[];
  output_modalities?: string[];
  detected?: boolean;
}

export interface ProbeResult {
  ok: boolean;
  server_version: string;
  error: string;
  /** Null when the probe failed or the upstream list was empty (nil slice → null). */
  models: ProbeModel[] | null;
}

// The models.visibility column is CHECK-constrained to exactly these two
// values (migration 0010); the union is derived FROM the array so a future
// third value is a single-point change.
export const VISIBILITIES = ['public', 'internal'] as const;
export type Visibility = (typeof VISIBILITIES)[number];

/** Catalog row kind on GET /api/models: a plain model row or a model group.
 *  Derived from the array — same single-point convention as Visibility.
 *  (No runtime consumer: the const exists only to derive the union.) */
const CATALOG_KINDS = ['model', 'group'] as const;
export type CatalogKind = (typeof CATALOG_KINDS)[number];

/** Body of PATCH /api/admin/models/{id}: every field is optional (partial
 *  merge). Exported so callers and the api method share one shape. */
export type ModelPatch = Partial<{
  name: string;
  /** Local alias (#52): a second, globally unique name the model answers to
   *  (routes + meters to this row, never advertised on /v1/models). '' clears
   *  it. On federation rows it is the only writable field. */
  alias: string;
  enabled: boolean;
  visibility: Visibility;
  price_in: number;
  price_out: number;
  price_cache_read: number;
  price_cache_write: number;
  /** Per-image price (#118), micro-units PER IMAGE — deliberately not the
   *  per-1M unit the token prices use. 0 = free. */
  price_image: number;
  context_length: number;
  concurrency_limit: number;
  busy_threshold_pct: number;
  /** Engine output-token limits (#37), 0 = unset. Kept in the engine's own
   *  names so clients see the same shape through the relay as at the
   *  engine; informational (the relay never clamps request max_tokens). */
  max_tokens_cap: number;
  max_tokens_default: number;
  bench_tok_per_s: number;
  bench_pp_tok_per_s: number;
  fed_visibility: FedVisibility;
  /** Replaces the allowlist wholesale; only accepted together with
   *  fed_visibility 'allowlist' (server rule). */
  fed_user_ids: number[];
  /** Borrowed-row allowlist (#116): replaces the peer allowlist wholesale;
   *  only accepted together with fed_visibility 'allowlist' on a hub-side
   *  borrowed row (server rule). */
  fed_peer_ids: number[];
  /** Admission fast-pass (ticket #33): 'off' | 'owner' | 'allowlist'. */
  fastpass_mode: FastpassMode;
  /** Replaces the fast-pass user allowlist wholesale; only accepted
   *  together with fastpass_mode 'allowlist' (server rule). */
  fastpass_user_ids: number[];
  /** Daily window 'HH:MM-HH:MM' server-local (end < start wraps midnight),
   *  '' = all day. */
  fastpass_schedule: string;
  /** Dynamic limit while the priority window is armed; 0 = dynamic off. */
  fastpass_limit: number;
  /** Max concurrent priority streams; 0 = unlimited. */
  fastpass_slots: number;
  /** Declared modalities (#119): arrays over the fixed enum
   *  'text' | 'image' | 'video' | 'audio'. Setting either flips the row's
   *  modalities_source to 'manual' (server rule); unknown values 400. */
  input_modalities: string[];
  output_modalities: string[];
}>;

/** Body of PATCH /api/models/{id} (the user surface, #36): the admin-only
 *  keys are OMITTED, not just discouraged — the server refuses them with 400
 *  when mentioned, so the type makes passing one a compile error instead of
 *  a runtime surprise. The alias (#52) is NOT omitted: owners set it on their
 *  own rows. */
export type UserModelPatch = Omit<ModelPatch, 'name' | 'bench_tok_per_s' | 'bench_pp_tok_per_s'>;

export interface CatalogModel {
  id: number;
  name: string;
  backend_id: number;
  backend_name: string;
  upstream_model: string;
  /** 'public' | 'internal' — internal members are requestable but hidden
   *  from /v1/models (group members are set internal by the store). */
  visibility: Visibility;
  enabled: boolean;
  price_in: number;
  price_out: number;
  price_cache_read: number;
  price_cache_write: number;
  /** Per-image price (#118): micro-units PER IMAGE, not per 1M — the
   *  drawer labels the unit out loud. 0 = free. */
  price_image: number;
  context_length: number;
  concurrency_limit: number;
  busy_threshold_pct: number;
  /** Engine output-token limits (#37), 0 = unset — see ModelPatch. */
  max_tokens_cap: number;
  max_tokens_default: number;
  bench_tok_per_s: number;
  bench_pp_tok_per_s: number;
  bench_at: string;
  /** Federation sharing switch ('off' | 'all' | 'allowlist' | 'owner');
   *  fed_user_ids is the allowlist side (user ids, empty unless
   *  fed_visibility is 'allowlist'). */
  fed_visibility: FedVisibility;
  fed_user_ids: number[];
  /** Borrowed-row allowlist side (#116): peer ids when fed_visibility is
   *  'allowlist' on a materialized row ('' row absent = []), empty otherwise.
   *  Peer-based on purpose — usernames never cross spokes. */
  fed_peer_ids: number[];
  /** Local alias (#52): the second, globally unique name this model answers
   *  to ('' = none). On federation rows this starts as the peer wire name. */
  alias: string;
  /** Admission fast-pass (ticket #33): mode + allowlist + daily schedule +
   *  armed dynamic limit + priority slot cap. concurrency_limit (above) is
   *  the permanent gate these configure the priority side of. */
  fastpass_mode: FastpassMode;
  fastpass_user_ids: number[];
  fastpass_schedule: string;
  fastpass_limit: number;
  fastpass_slots: number;
  /** Price-change approval gate (#59): true on a materialized row whose
   *  provider re-pushed different prices — the row does not serve until the
   *  admin accepts (applies the proposal) or the provider restores the old
   *  prices (auto-clear). The pending_* fields carry the proposal (null =
   *  none, e.g. after a reject, where the row stays gated). */
  price_pending: boolean;
  pending_price_in?: number | null;
  pending_price_out?: number | null;
  pending_price_cache_read?: number | null;
  pending_price_cache_write?: number | null;
  /** Provider health stamp (#113): on a materialized row, the PROVIDER's
   *  own probe verdict for the backend behind it ('the provider says its
   *  engine answers'), re-pushed on every health transition. Absent
   *  (undefined) = no claim — an old provider or a local row — treat as
   *  online. Only `=== false` renders offline. */
  fed_provider_online?: boolean;
  /** Declared modalities (#119): what this model eats and produces, over
   *  the fixed enum text|image|video|audio (always present, defaults
   *  text/text). The proxy's input gate enforces input_modalities; output
   *  is advertising, not enforced. */
  input_modalities: string[];
  output_modalities: string[];
  /** 'auto' = nobody chose (discovery seeded or plain default); 'manual' =
   *  an admin/owner set the pair (survives every re-scan). Re-detect
   *  re-seeds from the engine and resets to 'auto'. */
  modalities_source: string;
  /** #132: a raw /v1/models entry is stored for this row (the exact JSON the
   *  engine replied at its last detection), so the drawer can offer "Report
   *  wrong detection". Deliberately a boolean and not the entry: the body has
   *  its own endpoint (modelRawEntry) and rides no list payload. False on
   *  federated rows — the spoke never sees the origin engine's entry. */
  has_raw_entry: boolean;
  /** Health stamp (#144): the dashboard's online/offline verdict — the same
   *  shared-cache read and #113 fold (backend health AND the provider's
   *  stamp on borrowed rows) the user-facing Models page carries (#112), so
   *  the two pages can never disagree. Draining rides online (a draining
   *  backend still serves running conversations). Absent (undefined) =
   *  bundle/server version skew: dash the cell, never claim offline. */
  online?: boolean;
  draining?: boolean;
}

/** GET /api/admin/models/{id}/raw-entry (#132): the stored engine entry for
 *  one model — the bytes the #129 detector crawled — as the "Report wrong
 *  detection" modal shows them. `stored` separates "nothing was ever
 *  captured" (row predates #132, never probed since, or a federated row) from
 *  a real body; `truncated` says the copy is a marked prefix, so the modal
 *  shows it as text instead of failing to format it. */
export interface ModelRawEntry {
  stored: boolean;
  raw: string;
  truncated: boolean;
}

/** Minimal identity row from GET /api/users (ticket #36): id + names only —
 *  exactly what the share / fast-pass allowlist pickers consume, no admin
 *  columns (role, multiplier, disabled state never leave /api/admin/users). */
export interface PublicUser {
  id: number;
  username: string;
  display_name: string;
}

/** Result of POST /api/admin/models/{id}/benchmark. The prefill pass can
 * fail without voiding the decode result: then pp_* are absent and
 * pp_error says why (the stored PP value keeps its previous measurement). */
export interface BenchmarkResult {
  bench_tok_per_s: number;
  completion_tokens: number;
  seconds: number;
  bench_pp_tok_per_s?: number;
  prompt_tokens?: number;
  pp_seconds?: number;
  pp_error?: string;
  bench_at: string;
}

/** Model group as returned by the admin group endpoints: the row plus its
 *  members flattened with the display fields the editor needs. These types
 *  mirror the server response shape, not a render list — fields the UI
 *  never reads (member_count, upstream_model, visibility) stay so the
 *  decoder matches the wire. */
export interface GroupMember {
  model_id: number;
  weight: number;
  position: number;
  model_name: string;
  backend_name: string;
  upstream_model: string;
  visibility: Visibility;
  model_enabled: boolean;
  backend_enabled: boolean;
  backend_draining: boolean;
}

/** One column's min–max span across a group's healthy members (server-
 *  computed, ticket #31): the pool row renders "min–max", one number when
 *  every member agrees. */
export interface MemberRange {
  min: number;
  max: number;
}

/** A group's per-column price/speed ranges, computed server-side over the
 *  members routing can use right now (healthy only). `count` is how many
 *  members were folded in: 0 = nothing counted (dash the columns), while
 *  count > 0 with zero prices is a genuinely FREE pool (render 0.00). */
export interface GroupRanges {
  count: number;
  price_in: MemberRange;
  price_out: MemberRange;
  price_cache_read: MemberRange;
  price_cache_write: MemberRange;
  bench_tok_per_s: MemberRange;
  bench_pp_tok_per_s: MemberRange;
}

/** One group's spoke publish verdict (#145), computed server-side from the
 *  same report the catalog push and the Federation page read. Present on
 *  group views on a spoke only; absent on hub/standalone, on groups the
 *  report does not cover (disabled, all members down) and on a failed
 *  report — unknown never renders as a verdict. */
export interface GroupPublishState {
  published: boolean;
  /** The actionable hold reason (mixed prices, nothing shared, …); empty
   *  when published. */
  problem?: string;
}

export interface ModelGroup {
  id: number;
  name: string;
  enabled: boolean;
  /** Provider-pool flag (ticket #31): members stay public — listed on
   *  /v1/models beside the pool name, each billed at its own price. */
  expose_members: boolean;
  /** Materialized from a hub frame (#30): the hub owns this group's members
   *  and price, so spoke-local publish controls (hub price) do not apply. */
  federated: boolean;
  /** Federation publish price source (#145): the member whose prices the
   *  group publishes to the hub even when members disagree. null/absent =
   *  the uniform-member-price rule governs. */
  price_model_id?: number | null;
  /** Spoke publish verdict (#145); absent off-spoke or when unknown. */
  publish?: GroupPublishState;
  member_count: number;
  members: GroupMember[];
  ranges: GroupRanges;
}

/** One member in a group PATCH: the full member list replaces the stored
 *  one. Omitted weight (or ≤0) seeds from the model's bench_tok_per_s —
 *  the UI leaves the field out for a blank input. */
export interface GroupMemberInput {
  model_id: number;
  weight?: number;
  position: number;
}

/** Body of PATCH /api/admin/groups/{id}: every field is optional (partial
 *  merge; `members` replaces the whole member list). Exported so callers
 *  and the api method share one shape (same convention as ModelPatch).
 *  `price_model_id` is tri-state (#145): omit the key to leave it, send
 *  null to clear it (the uniform-price rule governs again), send a member
 *  id to make that member the hub price source. */
export type GroupPatch = Partial<{
  name: string;
  enabled: boolean;
  expose_members: boolean;
  members: GroupMemberInput[];
  price_model_id: number | null;
}>;

/** Model as exposed to all users on GET /api/models (no internal wiring). */
export interface PublicModel {
  /** Always set by the server; group rows carry no flat price fields (all
   *  zero) — they carry `ranges` instead (ticket #31). */
  kind: CatalogKind;
  name: string;
  /** Group rows only: per-column min–max over the pool's healthy members. */
  ranges?: GroupRanges;
  price_in: number;
  price_out: number;
  price_cache_read: number;
  price_cache_write: number;
  context_length: number;
  concurrency_limit: number;
  /** Engine output-token limits (#37), 0 = unset; group rows carry zeros
   *  (their folded numbers live in `ranges`, price/speed columns only). */
  max_tokens_cap: number;
  max_tokens_default: number;
  bench_tok_per_s: number;
  bench_pp_tok_per_s: number;
  bench_at: string;
  /** True for a federated entry (#87): a materialized row (or a group with
   *  a federated member). Additive — absent means local. */
  fed?: boolean;
  /** Health (#112): the dashboard's badge, folded server-side (shared
   *  health-cache verdict AND, for borrowed rows, the provider's stamp) —
   *  the page never joins the live endpoint. Absent on group rows: a pool
   *  has no per-row status, the client dashes it. */
  online?: boolean;
  draining?: boolean;
  /** Declared modalities (#119): ALWAYS present (the text/text default is
   *  a statement). Group rows carry the union over their eligible members. */
  input_modalities: string[];
  output_modalities: string[];
}

export interface Settings {
  currency: string;
  /** usage_log retention window in days; 0 = keep forever (plan
   *  2026-11-25-usage-retention-v1). */
  retention_days: number;
  /** Gate for the red "update this relay" dashboard banner
   *  (plan 2026-11-25-version-awareness); default on. */
  version_warn: boolean;
  /** Self-service backends (ticket #35): gates the /api/backends surface
   *  and the "My backends" nav entry; default off (spoke/standalone feature,
   *  hubs keep it off — user capacity arrives through federation). */
  user_backends: boolean;
  /** Relax the link-local / cloud-metadata block on user-supplied
   *  base_urls; default off. Only meaningful with user_backends on. */
  user_backends_allow_private: boolean;
}

/** The PUT /api/admin/settings wire body, built by buildSettingsPut
 *  (settingsPut.ts): snake_case on the wire, an absent optional field means
 *  "leave alone" server-side — the tri-state that lets the page send only
 *  what changed. The builder and putSettings below MUST share this one
 *  shape: putSettings used to declare camelCase options and re-map them
 *  itself, so feeding it the pre-built body silently dropped every field
 *  but currency (scan2 ocr round, HIGH). */
export interface SettingsPutBody {
  currency: string;
  retention_days?: number;
  version_warn?: boolean;
  user_backends?: boolean;
  user_backends_allow_private?: boolean;
}

/** One connected instance running a different version than this server
 *  (plan 2026-11-25-version-awareness). state is relative to THIS build:
 *  "older" = they need the update, "newer" = this server does. */
export interface VersionWarn {
  name: string;
  kind: 'spoke' | 'hub' | 'remote';
  version: string;
  state: 'older' | 'newer' | 'same' | 'unknown';
}

/** GET /api/admin/audit — one append-only trail row
 *  (plan 2026-11-25-audit-log-v1). actor is a username snapshot. */
export interface AuditEntry {
  id: number;
  ts: string;
  actor: string;
  action: string;
  target: string;
  detail: string;
}

export interface AuditPage {
  entries: AuditEntry[];
  total: number;
  page: number;
  page_size: number;
}

/** GET /api/version (session auth, any user): this build's stamp plus the
 *  outdated verdict driving the red banner for all users. */
export interface VersionInfo {
  version: string;
  outdated: boolean;
  newer_than: VersionWarn[];
  warn_enabled: boolean;
  /** Newer release known on GitHub (#86). Optional for drift: an older server
   *  omits them, and the banner treats "missing" as "no update". */
  update_available?: boolean;
  latest_version?: string | null;
  /** Human releases page the banner links to (#97) — derived once in
   *  internal/updatecheck so the bundle carries no repo path. Optional for
   *  drift: an older server omits it and the version renders without a link. */
  releases_url?: string | null;
  /** The same repo's issues page (#132), derived from the ONE repo-path
   *  constant in internal/updatecheck and served even when update checking is
   *  off — it names the project, not a fetch result. The drawer's "Report
   *  wrong detection" link is built from it, so the bundle holds no second
   *  copy of the path. Optional for drift with an older server. */
  issues_url?: string | null;
}

/** Active-notice cap the server enforces — mirrors store.NoticeCap (the
 *  same pairing as DISPLAY_NAME_MAX_BYTES): posting at the cap auto-retires
 *  the oldest. Kept here so the admin copy quotes the real number instead
 *  of hard-coding it (#51 ocr). */
export const NOTICE_CAP = 10;

/** Notice text bounds the server enforces — mirror store.NoticeTitleMaxRunes
 *  / store.NoticeBodyMaxRunes (same pairing as NOTICE_CAP above): the admin
 *  form's maxLength and the API validation cannot drift apart (#51 ocr). */
export const NOTICE_TITLE_MAX = 200;
export const NOTICE_BODY_MAX = 4000;

/** One active notice (ticket #51), mirrors store.Notice. `source` tags
 *  where it came from ("local" = this server, "hub" = the hub-cache every
 *  hub member keeps); `key` is the stable dismissal identity
 *  ("local:<id>" / "hub:<conn>:<hub id>") — a hub set-replace re-delivering
 *  the same notice keeps the same key, so dismissals survive it. */
export interface Notice {
  id: number;
  title: string;
  body: string;
  severity: 'info' | 'warn' | 'error';
  created_at: string;
  expires_at: string | null;
  source: 'local' | 'hub';
  key: string;
}

/** POST /api/admin/notices response: the created notice plus, when the
 *  create hit the 10-active cap and auto-retired the oldest, which one
 *  made room (its own audit line on the server). */
export interface CreatedNotice {
  notice: Notice;
  retired?: { id: number; title: string };
}

// ---------- federation ----------

/** Instance role; mirrors store.FedRole*. */
export const FED_ROLES = ['standalone', 'hub', 'spoke'] as const;
export type FedRole = (typeof FED_ROLES)[number];

/** GET/PUT /api/admin/federation. The stored hub token is NEVER echoed by
 *  the GET (#24: the primary connection's token is a create-once secret) —
 *  the response carries hub_token_set only. The PUT keeps the legacy
 *  single-hub triple form ('' = leave the connection list alone). */
// FED_NAME_MAX_LEN bounds the federation display name (ticket #22).
// Mirrors fedNameMaxLen in internal/store/federation.go — the server counts
// runes, this caps the input; keep the two in step when either changes.
export const FED_NAME_MAX_LEN = 64;

export interface FedSettings {
  role: FedRole;
  hub_url: string;
  /** PUT only (legacy single-hub form). Never present on the GET response. */
  hub_token?: string;
  /** GET only: whether the primary connection has a token stored. */
  hub_token_set?: boolean;
  /** Spoke role only: the hub cert fingerprint to pin (plan
   *  2026-11-24-remote-tls-v1); empty = verify against the system CA store
   *  (the TLS-terminating-proxy hub). Public data, echoed back for review. */
  hub_pin: string;
  /** Hub role only (ticket #22): the federation's display name, shown in
   *  the top bar to every logged-in user. Cleared when the role is not hub. */
  fed_name: string;
  /** Spoke role only: the live channel state from the dialer's point of
   *  view, with the hub's hello_ack identity (empty while disconnected).
   *  Ticket #30 adds the publish view: `publish_names` is the exact set of
   *  names this spoke shares with its hubs — one per shared model AND one
   *  per shared group (a group publishes as one merged entry; its members
   *  are not named) — and `publish_problems` carries one actionable line
   *  per entry the publish validation held back (duplicate shared names,
   *  mixed-price groups). */
  spoke?: {
    connected: boolean;
    hub_name: string;
    hub_version: string;
    publish_names?: string[];
    publish_problems?: string[];
  };
  /** This build's stamp (plan 2026-11-25-version-awareness). */
  version?: string;
  /** Live-channel version mismatches, both directions and remote
   *  backends included; drives the Federation-page notes. */
  version_warnings?: VersionWarn[];
  /** PUT only (ticket #41): present when the write committed but the live
   *  reload failed — the save is real, the running dialer is not yet in
   *  step. The UI must surface it instead of toasting plain success. */
  warning?: string;
}

/** One spoke→hub connection (ticket #24): a spoke dials a LIST of hubs, each
 *  row one entry. `fed_token` is NEVER part of this payload — the store keeps
 *  it and reports `token_set`; the plaintext comes back exactly once, on
 *  create. `slug` is the namespace segment its materialized model names carry
 *  (`<slug>/<owner>/<model>`), derived by the server and read-only here. */
export interface HubConnection {
  id: number;
  label: string;
  hub_url: string;
  hub_pin: string;
  enabled: boolean;
  slug: string;
  /** Last federation name the hub reported in its hello_ack ('' = none). */
  hub_name: string;
  token_set: boolean;
  created_at: string;
  /** Live channel state (the dialer's view; '' while disconnected). */
  connected: boolean;
  hub_version: string;
}

/** Fairness red-limit block (ticket #26): consuming the federation requires
 *  contributing. `limit` is the maximum red (negative net = served −
 *  consumed) a non-admin user may run over `window` before /v1 consumption
 *  gets 429 + Retry-After; -1 = off. `unit` is 'eur' (the configured display
 *  currency) or 'tokens' (total tokens). `window`: '7d' | '30d' | 'week' |
 *  'month' | 'all'. */
export interface FedRedLimit {
  limit: number;
  unit: 'eur' | 'tokens';
  window: '7d' | '30d' | 'week' | 'month' | 'all';
}

/** Instance TLS certificate view (GET/POST/DELETE /api/admin/tls). The
 *  private key is never sent to the client. `configured` is false when no
 *  cert exists (nothing to pin). `fingerprint` is the `sha256:<hex>` a peer
 *  pastes as hub_pin / RELAY_PIN. */
export interface TlsView {
  configured: boolean;
  fingerprint?: string;
  sans?: string[];
  not_after?: string;
  created_at?: string;
}

/** One peer row on both list surfaces (self-service + admin). `online` is
 *  only ever true on the admin surface (the hub stamps it from its live
 *  registry); the self-service list leaves it false. */
export interface FedPeer {
  id: number;
  name: string;
  owner_user_id: number;
  owner_name: string;
  enabled: boolean;
  last_seen: string;
  version: string;
  created_at: string;
  /** Models this peer may see: every fed_visibility 'all' model, the
   *  user-allowlist rows its owner is on, and the 'owner' rows its owner's
   *  backends carry (computed server-side at list time). */
  shared_models: number;
  online: boolean;
  /** This build vs the peer's last reported version
   *  (plan 2026-11-25-version-awareness): "older" gets a small note. */
  version_state: 'older' | 'newer' | 'same' | 'unknown';
}

/** POST /api/peers — the raw fed- token appears exactly here (and in the
 *  rotate responses), same shown-once contract as API keys. */
export interface CreatedPeer {
  peer: FedPeer;
  token: string;
}

/** One served/consumed bucket; same six counters as UsageTotals. */
export interface FedCounts {
  requests: number;
  prompt_tokens: number;
  completion_tokens: number;
  cached_tokens: number;
  cache_write_tokens: number;
  cost_micro: number;
}

/** Hub ledger row per user (keyed by user_id: deleted users share the
 *  '(deleted user)' label but stay distinct entries). */
export interface FedUserTotals {
  user_id: number;
  user: string;
  served: FedCounts;
  consumed: FedCounts;
}

/** Hub ledger row per peer. served sums the rows naming it as host;
 *  consumed is OWNER-LEVEL (every consumed row of the peer's owner — an
 *  owner with several peers carries the same total under each), so it must
 *  never be summed across rows. */
export interface FedPeerTotals {
  peer_id: number;
  peer: string;
  served: FedCounts;
  consumed: FedCounts;
}

/** Spoke: what this box served to one hub-stamped identity. The LIST of these
 *  is capped server-side — `fed_user` is hub-supplied, so nothing local bounds
 *  how many identities a hub can stamp (#185). When `served_by_source_truncated`
 *  is set, every row shown is complete but the list is not everyone this box
 *  served; the panel says so instead of letting a short list read as the whole
 *  story. */
export interface FedSourceEntry {
  fed_user: string;
  counts: FedCounts;
}

/** Spoke: what one local user spent on federated models. */
export interface FedConsumedEntry {
  user_id: number;
  user: string;
  counts: FedCounts;
}

/** Hub: an account whose window usage is attributable to nobody else —
 *  self-use or ownerless backends only, no federation rows — so the ledger
 *  has no entry for it. The fairness panel names these for the "nothing to
 *  attribute" state (ticket #13, narrowed by 2026-11-25-fairness-ledger). */
export interface FedLocalOnlyEntry {
  user_id: number;
  user: string;
  counts: FedCounts;
}

/** Fairness OWN column entry (ticket #29 as "Local", renamed OWN in #56):
 *  what one account consumed on hardware it OWNS in the window — hub:
 *  self-use on backends they own (disjoint from the ledger); spoke: usage
 *  on this box's own (non-synthetic) engines, whose cross-user rows are
 *  traffic the ledger already books as served/consumed. DISPLAY-ONLY
 *  either way: the column never changes served, consumed or Net. */
export interface FedOwnUsageEntry {
  user_id: number;
  user: string;
  counts: FedCounts;
}

/** Fairness Local column entry (ticket #56): what one account consumed on
 *  SERVER-OWNED capacity — the relay's own engines, free inside the family
 *  (#47), which the fairness ledger deliberately never books. Hub: plain
 *  rows on unowned backends; spoke: hub:// materialized rows flagged
 *  server-owned. DISPLAY-ONLY like Own: never changes served/consumed/Net. */
export interface FedLocalUsageEntry {
  user_id: number;
  user: string;
  counts: FedCounts;
}

/** Fairness Total column entry (ticket #146): what one account ACTUALLY
 *  spent in the window — the Usage page's own figure for that account, not a
 *  fairness fold. Unlike Consumed it counts every row carrying the account's
 *  id: self-use, server-owned capacity and the account's own served-side rows
 *  included. That is the number the panel used to leave the reader to
 *  reconstruct from a second page. */
export interface FedSpendEntry {
  user_id: number;
  user: string;
  counts: FedCounts;
}

export type FedAdminStats =
  | { role: 'hub'; anchor: 'utc'; since: string; until: string; users: FedUserTotals[]; peers: FedPeerTotals[]; local_only: FedLocalOnlyEntry[]; own: FedOwnUsageEntry[]; local: FedLocalUsageEntry[]; spend: FedSpendEntry[]; spend_truncated: boolean }
  | { role: 'spoke'; anchor: 'utc'; since: string; until: string; users: FedUserTotals[]; local_only: FedLocalOnlyEntry[]; served_by_source: FedSourceEntry[]; served_by_source_truncated: boolean; consumed: FedConsumedEntry[]; own: FedOwnUsageEntry[]; local: FedLocalUsageEntry[]; spend: FedSpendEntry[]; spend_truncated: boolean }
  | { role: 'standalone' };

/** One bucket's latency distribution on the fed performance page (ticket
 *  #45). p95 is nearest-rank over the bucket's rows (Go-side, SQLite has no
 *  percentile). */
export interface FedPerfLatency {
  min: number;
  avg: number;
  p95: number;
  max: number;
  n: number;
}

/** One peer's aligned performance series (ticket #45). Every array matches
 *  FedPerfStats' `buckets` axis; latency entries are null for empty buckets. */
export interface FedPerfPeer {
  peer_id: number;
  peer: string;
  requests: number;
  peak_concurrency: number;
  concurrency: number[];
  req_per_min: number[];
  bandwidth_bytes: number[];
  latency: (FedPerfLatency | null)[];
  /** Pong round-trip distribution on this peer's live tunnel channel
   *  (ticket #54): true link latency from the WS keepalive, not the
   *  request. Same gap contract — null where no pong sample landed. */
  link_latency: (FedPerfLatency | null)[];
  /** Whether this peer's tunnel channel is connected right now (#61): the
   *  page captions "history begins after the last restart" while the tunnel
   *  is live but link_latency is still all gaps. Optional for API drift —
   *  an older server omits it and the caption simply never fires. */
  link_live?: boolean;
}

/** This relay's own cgroup CPU/RAM folded onto the perf bucket axis
 *  (ticket #54, #45 phase 2): peak CPU % (of one core) and peak RAM bytes
 *  per bucket. `available` means there is something to draw (#69): at
 *  least one sample landed INSIDE this window's axis — not merely that a
 *  ring exists. `reason` is a warning that can accompany an available
 *  payload — a transient sampler failure shows beside the charts, whose
 *  history stays rendered; only a payload with nothing to draw replaces
 *  the charts with the caption. `reason_kind` is the machine-readable
 *  cause class (ocr round): 'unwired' (sampler not enabled), 'sampler'
 *  (cgroup read failing), 'axis' (no parseable bucket axis), 'window'
 *  (ring holds samples but none inside this window), 'startup' (first
 *  sample pending) — null/absent when healthy; the page shows the cgroup
 *  remediation only for the machine-side kinds. The degraded RAM
 *  definition (#261) is NOT a kind: it rides `note`, an informational
 *  field no remediation keys on (#306). Optional for API drift:
 *  an older server simply omits it. */
export interface FedPerfHost {
  available: boolean;
  reason?: string | null;
  reason_kind?: string | null;
  /** #306: the #261 metric-definition caption — present when the RAM
   *  series fell back to raw memory.current (page cache included).
   *  Informational ONLY: not a failure, never a reason/kind, never the
   *  cgroup cause. Optional for API drift: an older server omits it. */
  note?: string | null;
  mem_limit_bytes?: number | null;
  cpu_pct: (number | null)[];
  mem_bytes: (number | null)[];
}

/** GET /api/admin/federation/perf (ticket #45): hub-side routing headroom.
 *  `bucket` is the adaptive width (minute ≤ 24 h, hour ≤ 31 d, day beyond);
 *  the two ceilings are policy (MaxInflight per channel, tier-3b 50/s × 60). */
export type FedPerfStats =
  | {
      role: 'hub';
      since: string;
      until: string;
      bucket: 'minute' | 'hour' | 'day';
      max_inflight: number;
      req_per_min_ceiling: number;
      buckets: string[];
      peers: FedPerfPeer[];
      local_latency: (FedPerfLatency | null)[];
      host?: FedPerfHost;
    }
  | { role: 'spoke' | 'standalone' };

export type FedMyStats =
  | { role: 'hub'; anchor: 'utc'; since: string; until: string; totals: FedUserTotals[]; local_only: FedLocalOnlyEntry[]; own: FedOwnUsageEntry[]; local: FedLocalUsageEntry[]; spend: FedSpendEntry[]; spend_truncated: boolean; currency: string }
  | { role: 'spoke'; anchor: 'utc'; since: string; until: string; totals: FedUserTotals[]; local_only: FedLocalOnlyEntry[]; consumed: FedConsumedEntry[]; own: FedOwnUsageEntry[]; local: FedLocalUsageEntry[]; spend: FedSpendEntry[]; spend_truncated: boolean; currency: string }
  | { role: 'standalone' };

/** Per-model federation sharing switch; mirrors the store CHECK: 'off'
 *  (default) | 'all' | 'allowlist' (fed_user_ids names USERS; a spoke may
 *  use the model when its OWNER user is listed — ticket #21) | 'owner'
 *  (shared only with the backend's fairness owner: that account's relays
 *  may pull it). On a spoke allowlist and owner are effectively off — a
 *  spoke shares only 'all', it has no peer table of its own. */
export const FED_VISIBILITIES = ['off', 'all', 'allowlist', 'owner'] as const;
export type FedVisibility = (typeof FED_VISIBILITIES)[number];

/** Admission fast-pass mode (ticket #33): who jumps the batch queue —
 *  nobody, the backend owner, or the owner plus a user allowlist. */
export const FASTPASS_MODES = ['off', 'owner', 'allowlist'] as const;
export type FastpassMode = (typeof FASTPASS_MODES)[number];

/** Canonical synthetic-backend predicate: mirrors the store's SQL rule
 *  (`syntheticWhereB` in internal/store/fedmaterialize.go) —
 *  `base_url LIKE 'peer://%' OR base_url LIKE 'hub://%'` — over every
 *  canonical form the store writes: hub-side borrowed `peer://<id>` and
 *  peering `peer://p<link>`; spoke-side hub catalog `hub://c<conn>` and
 *  relayed `peer://c<conn>.<peer>` / `peer://c<conn>.p<link>`; and the
 *  pre-#24 `hub://federation`. One documented divergence: SQLite LIKE
 *  folds ASCII case (the SQL would match `Peer://7`), this predicate does
 *  not — case follows the routing authority `ParseSynthetic`
 *  (strings.CutPrefix), so do NOT "fix" the mismatch by lowercasing the
 *  input. The divergence is unreachable, and so is the prefix rule's one
 *  hazard (a hand-made local backend locked as a mirror with no UI escape,
 *  #108 ocr triage): every base_url write path requires `^https?://`
 *  (urlRe — internal/api/admin.go:351, enforced at admin.go:401/492 and
 *  api/userbackends.go:230/326) and federation writes only the lowercase
 *  forms above, so no write path can mint a non-synthetic base_url on
 *  these schemes. Scheme-only is the whole contract: segment-level parsing
 *  (connection ids, the relay trailing-dot rule) is a separate concern —
 *  the #107 relayConn parser owns it — and must not be re-derived here.
 *  Keep the two in lockstep. */
export function isSyntheticBackendUrl(baseUrl: string): boolean {
  return baseUrl.startsWith('peer://') || baseUrl.startsWith('hub://');
}

/** Remote backends (plan 2026-11-24-remote-backend-v1): base_url remote://<id>,
 *  a NATted box that dials IN over /remote/v1/connect. Mirrors
 *  store.RemoteBackendID. */
export function isRemoteBackendUrl(baseUrl: string): boolean {
  return /^remote:\/\/\d+$/.test(baseUrl);
}

/** One minute of the live dashboard window (GET /api/live). */
export interface LiveBucket {
  minute: string;
  requests: number;
  prompt_tokens: number;
  completion_tokens: number;
  cached_tokens: number;
  cache_write_tokens: number;
}

export interface LiveModel {
  /** Physical model row id: group members share a name, so rows key on id.
   *  On the personal route a group is one pool row with a synthetic
   *  id = -groupId (never collides with a real row id). */
  id: number;
  name: string;
  /** Empty on synthetic pool rows (member wiring is admin-only). */
  backend: string;
  /** Engine-side model id — admin responses only, absent for users. */
  upstream?: string;
  online: boolean;
  draining: boolean;
  active: number;
  /** True on synthetic pool rows (explicit marker; do not re-derive it
   *  from the negative id or the empty backend). Mirrors the wire. */
  pool?: boolean;
  /** Per-member limit for admins; summed pool limit on pool rows
   *  (0 = unknown/auto-scale). Mirrors the wire — the dashboard axis
   *  scales off LiveUtil.concurrency_limit, not this field. */
  concurrency_limit: number;
  /** Admission waiting depth right now (ticket #33); active counts
   *  requests in the system (running AND queued). Omitted when zero. */
  queued?: number;
  /** Priority window open on this row (or any member, for pool rows). */
  fastpass_armed?: boolean;
}

export interface LiveUtil {
  model: string;
  /** Busy % of each minute (aligned with buckets); >100 = parallel streams. */
  values: number[];
  /** Catalog concurrency limit; 0 = unset (frontend auto-scales the axis). */
  concurrency_limit: number;
  /** #158: the enabled model group this row's name is a member of, so the
   *  dashboard folds a member's series under its pool instead of drawing two
   *  peer lines for one traffic. Omitted on pool rows (they ARE the group),
   *  standalone rows, and a member of a group the viewer cannot reach. */
  group?: string;
}

/** One proxied request in the admin connections panel: running now, or
 *  finished within the 60 s memory window (running=false). `id` is the
 *  in-memory stream id (ticket #38): the dashboard keys one running row per
 *  stream by it — started_at is second-precision and parallel subagents can
 *  start in the same second, so it cannot key rows. */
export interface LiveConnection {
  id: number;
  user: string;
  key: string;
  model: string;
  endpoint: string;
  session?: string;
  ip?: string;
  streaming: boolean;
  running: boolean;
  started_at: string;
  ended_at?: string;
  seconds: number;
}

/** One user's most recent completed request within 24 h (admin route only). */
export interface LiveLastUsed {
  user: string;
  last_used: string;
}

export interface LiveResponse {
  buckets: LiveBucket[];
  active: { model: string; count: number }[];
  models: LiveModel[];
  util: LiveUtil[];
  /** Admin route only: who is on which model right now. */
  connections?: LiveConnection[];
  /** Admin route only: per-user most recent usage within 24 h. */
  last_used?: LiveLastUsed[];
  /** Admin route only (#124): materialized rows awaiting price acceptance —
   *  the count the global banner renders. Rides this poll so the banner needs
   *  no endpoint or poll of its own. */
  price_pending_count?: number;
}

export interface Info {
  relay_url: string;
  dashboard_url: string;
  currency: string;
  /** Present only when the instance has a self-signed TLS cert (plan
   *  2026-11-24-remote-tls-v1): the fingerprint spokes/connectors pin. */
  tls_fingerprint?: string;
  /** Present only when the self-service backends toggle is ON (ticket #35):
   *  the flag the "My backends" nav entry gates on (the settings pair itself
   *  is admin-only). Absent = off, so an off deployment's payload is exactly
   *  the pre-feature one. */
  user_backends?: boolean;
  /** Present only when the dashboard chat page is ON (ticket #87, the
   *  CHAT_PAGE env): the flag the Chat nav entry gates on. Absent = off. */
  chat_page?: boolean;
}

export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

export function errMsg(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

/** Server-side password rule (internal/api: create user, reset, change
 *  own password): at least 8 and at most 72 BYTES (Go len(); 72 is bcrypt's
 *  hard input limit). The client counts UTF-8 bytes too — a .length check
 *  counts UTF-16 code units and would reject valid multi-byte passwords
 *  while missing the byte ceiling for long ones (#140). Shared so every
 *  form rejects the same way before a round-trip. */
export const MIN_PASSWORD_LEN = 8;
export const MAX_PASSWORD_BYTES = 72;
export function passwordTooShort(pw: string): boolean {
  return new TextEncoder().encode(pw).length < MIN_PASSWORD_LEN;
}
export function passwordTooLong(pw: string): boolean {
  return new TextEncoder().encode(pw).length > MAX_PASSWORD_BYTES;
}

// ---------- session storage ----------

const TOKEN_KEY = 'llmrel…oken';
const USER_KEY = 'llmrel…user';

export function getToken(): string | null {
  return localStorage.getItem(TOKEN_KEY);
}

export function loadStoredUser(): User | null {
  const raw = localStorage.getItem(USER_KEY);
  if (!raw) return null;
  try {
    return JSON.parse(raw) as User;
  } catch {
    return null;
  }
}

export function saveSession(s: Session): void {
  localStorage.setItem(TOKEN_KEY, s.token);
  localStorage.setItem(USER_KEY, JSON.stringify(s.user));
}

export function clearSession(): void {
  localStorage.removeItem(TOKEN_KEY);
  localStorage.removeItem(USER_KEY);
}

// Called after a 401 clears storage; the auth provider overrides it.
let onUnauthorized: () => void = () => {
  window.location.replace('/login');
};

/** Installs the 401 handler and returns the previous one, so the auth
 *  provider can restore it on unmount instead of leaving a stale closure
 *  wired to the global path (ticket #41). */
export function setUnauthorizedHandler(fn: () => void): () => void {
  const prev = onUnauthorized;
  onUnauthorized = fn;
  return prev;
}

/** The ONE 401 policy: wipe the stored session, then run the installed
 *  unauthorized handler (the auth provider boots the app back to /login).
 *  Extracted from request()'s own branch (#246) so a surface that hand-rolls
 *  its fetch — dashboard chat's stream, which cannot ride request() because
 *  request() JSON-parses — logs out through the SAME implementation instead
 *  of drifting into a bare "request failed (401)" that never ends the
 *  session. */
export function handleUnauthorized(): void {
  clearSession();
  onUnauthorized();
}

// ---------- fetch core ----------

/** Build the Authorization headers under the shared policy: the header is
 *  present ONLY when a token exists. A hand-rolled `'Bearer ' + (getToken()
 *  ?? '')` sends an EMPTY bearer with no session, where this omits the
 *  header entirely (#246). Content-Type stays with the caller: request()
 *  adds it for JSON bodies, a raw fetch declares its own. */
export function authHeaders(): Record<string, string> {
  const headers: Record<string, string> = {};
  const token = getToken();
  if (token) headers['Authorization'] = 'Bearer ' + token;
  return headers;
}

type Query = Record<string, string | number | undefined | null>;

/** Default fetch deadline (ticket #41). A never-settling fetch would wedge a
 *  polling page forever — the caller's inflight flag is only cleared when the
 *  request settles. Sized above every ordinary endpoint (probes ride the
 *  server's own 8–10 s budgets) while still bounding a wedged connection far
 *  under a human's patience. Endpoints whose SERVER budget is longer declare
 *  their own via timeoutMs — benchmark and the CSV export do (#41 ocr round). */
export const DEFAULT_REQUEST_TIMEOUT_MS = 30_000;

/** Benchmark budget: the server handler allows 10 min (admin.go
 *  context.WithTimeout — a 700-token decode pass plus a ~10k-token prefill),
 *  so the client must outlast it: aborting at 30 s would kill slow models
 *  client-side while the server still holds benchMu (next attempt 409s). */
export const BENCHMARK_TIMEOUT_MS = 11 * 60_000;

/** CSV export budget: the export streams up to 50 000 rows; generous, but
 *  the raw-fetch path must not hang the Export button forever either. */
export const EXPORT_TIMEOUT_MS = 5 * 60_000;

/** Dashboard-chat IDLE deadline (#246) — a SILENCE window, not a total cap,
 *  and it governs ONLY the POST-header phase: once response headers have
 *  reached the browser the relay is streaming, and while upstream is silent
 *  it injects a ": keepalive" SSE comment at least every 20 s (proxy.go
 *  keepaliveInterval), so an honest generation emits bytes every ≤20 s no
 *  matter how long it runs — and any FIXED TOTAL bound (the
 *  AbortSignal.timeout shape) would kill slow-but-alive replies, the
 *  honest-arm trap class of #229/#235. Six missed keepalives of total
 *  silence AFTER headers means the socket died mid-stream; it never means
 *  the model is thinking. The value is also generous against the product's
 *  own patience: ordinary endpoints die at 30 s (DEFAULT_REQUEST_TIMEOUT_MS),
 *  so two minutes of NOTHING is already far above what a dashboard call
 *  tolerates anywhere else. The PRE-header phase — admission queue walk,
 *  dial/TLS, upstream header wait — has no keepalive guarantee at all and is
 *  bounded separately by {@link CHAT_CONNECT_TIMEOUT_MS}. */
export const CHAT_STREAM_IDLE_TIMEOUT_MS = 120_000;

/** Dashboard-chat CONNECT budget (#246 review round): the ceiling on TOTAL
 *  silence before the first response header reaches the browser. Nothing is
 *  keepalived pre-header — the proxy writes nothing until copyStream's first
 *  flush — and two DESIGNED phases can be silent for minutes there: the
 *  admission queue walk (server-capped by QUEUE_MAX_WAIT_SECONDS, default
 *  300 s, env-tunable — internal/config/config.go, admission.MaxWait bounds
 *  the WHOLE walk via proxy.go's admissionDeadline) and the upstream leg
 *  (dial + TLS handshake, 10 s each; the response-header wait itself is
 *  unbounded server-side). 360 s ≈ the 300 s queue cap + dial/TLS + walk
 *  margin, hardcoded per the DEFAULT_REQUEST_TIMEOUT_MS precedent — no new
 *  config surface. COUPLING (honest residual): an operator raising
 *  QUEUE_MAX_WAIT_SECONDS above ~340 s can push an honest queued completion
 *  past this budget, and an engine holding headers forever dies here — this
 *  is a BOUND on pre-header silence, not a liveness proof. */
export const CHAT_CONNECT_TIMEOUT_MS = 360_000;

/** The two-phase stream deadline for a chat completion (#246 review round):
 *  armed on creation with the CONNECT budget, switched to the per-chunk IDLE
 *  window by headersArrived() when the response headers land, re-armed by
 *  touch() whenever a chunk arrives, and fires onExpire() exactly once when
 *  the ACTIVE phase's silence exceeds its budget. Expiry is TERMINAL (#276):
 *  the factory sets its own stopped flag BEFORE invoking onExpire(), so a
 *  later touch()/headersArrived() — including one made re-entrantly from
 *  inside the handler — can never re-arm it and onExpire() never fires twice
 *  for one handle; stop() after a natural expiry is an idempotent no-op.
 *  The handle also goes inert on stop(), which the consumer MUST call when
 *  the stream settles, or a timer outlives the send. Deliberately NOT an
 *  AbortSignal.timeout: that shape bounds TOTAL duration and aborts the
 *  response body mid-generation. Both budgets are parameterizable so the
 *  phase boundaries are unit-testable without real minute-long waits. */
export function startStreamDeadline(
  onExpire: () => void,
  connectMs: number = CHAT_CONNECT_TIMEOUT_MS,
  idleMs: number = CHAT_STREAM_IDLE_TIMEOUT_MS,
): { headersArrived(): void; touch(): void; stop(): void } {
  let timer: ReturnType<typeof setTimeout> | null = null;
  let stopped = false;
  let budget = connectMs;
  const arm = () => {
    if (stopped) return;
    if (timer !== null) clearTimeout(timer);
    timer = setTimeout(() => {
      timer = null;
      // Expiry is TERMINAL (#276): the flag is set BEFORE the handler runs,
      // so a re-entrant or late touch()/headersArrived() cannot re-arm a
      // second fire — once-firing is structural, not consumer sequencing.
      stopped = true;
      onExpire();
    }, budget);
  };
  arm();
  return {
    headersArrived: () => {
      budget = idleMs;
      arm();
    },
    touch: arm,
    stop: () => {
      stopped = true;
      if (timer !== null) clearTimeout(timer);
      timer = null;
    },
  };
}

/** The abort shapes AbortSignal.timeout produces (TimeoutError in browsers,
 *  AbortError on some engines/paths). */
function isAbortLike(e: unknown): boolean {
  return e instanceof Error && (e.name === 'TimeoutError' || e.name === 'AbortError');
}

function timeoutMessage(timeoutMs: number): string {
  return `Request timed out after ${Math.round(timeoutMs / 1000)} s — the server did not answer.`;
}

interface RequestOptions {
  body?: unknown;
  query?: Query;
  /**
   * For endpoints where 401 is a normal business error (e.g. wrong old
   * password on change_password): do not clear the session on 401, let the
   * error surface to the caller instead.
   */
  noSessionClear?: boolean;
  /** Per-call override of {@link DEFAULT_REQUEST_TIMEOUT_MS}. */
  timeoutMs?: number;
}

/** Build `path?k=v&…` from a query object, dropping empty values. The one
 *  encoding rule, shared by request() and the raw export fetch so the two
 *  can never drift apart. */
function withQuery(path: string, query?: Query): string {
  if (!query) return path;
  const qs = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v !== undefined && v !== null && v !== '') qs.set(k, String(v));
  }
  const s = qs.toString();
  return s ? path + '?' + s : path;
}

// Exported for the timeout test (api.test.ts); pages use the typed
// endpoints below, never this directly.
export async function request<T>(method: string, path: string, opts: RequestOptions = {}): Promise<T> {
  const url = withQuery(path, opts.query);

  const headers = authHeaders(); // the shared token-aware build (#246)
  if (opts.body !== undefined) headers['Content-Type'] = 'application/json';

  // AbortSignal.timeout (ticket #41): without a deadline a hung socket
  // leaves every await on it pending forever — the Dashboard poll would
  // silently stop refreshing with no error anywhere. The signal stays
  // attached to the response BODY too, so the body read below must treat
  // its expiry as a timeout, not a parse failure.
  const timeoutMs = opts.timeoutMs ?? DEFAULT_REQUEST_TIMEOUT_MS;
  const signal = AbortSignal.timeout(timeoutMs);

  let res: Response;
  try {
    res = await fetch(url, {
      method,
      headers,
      body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
      signal,
    });
  } catch (e: unknown) {
    if (isAbortLike(e)) throw new ApiError(timeoutMessage(timeoutMs), 0);
    throw new ApiError('Network error — the server is not reachable.', 0);
  }

  if (res.status === 401 && !path.endsWith('/auth/login') && !opts.noSessionClear) {
    handleUnauthorized(); // the ONE logout path — chat's raw fetch calls it too (#246)
    throw new ApiError('Session expired — please log in again.', 401);
  }

  if (res.status === 204) return undefined as T;

  let data: unknown = null;
  try {
    data = await res.json();
  } catch (e: unknown) {
    // The deadline covers body streaming too (ocr #41): headers arrived but
    // the body stalled and the signal fired — swallowing that as a "non-JSON
    // body" would resolve null as T, a silent empty success (pages render
    // "no rows" instead of the banner). Only a genuine parse miss falls
    // through to the null body.
    if (signal.aborted || isAbortLike(e)) throw new ApiError(timeoutMessage(timeoutMs), 0);
    // A SyntaxError is the one failure that really means "this body is not
    // JSON". Anything else — a transport error raised mid-body (connection
    // reset, truncated chunked stream) — is a dead response, not an empty
    // one: resolving null as T would render "no rows" over a broken
    // connection (#50).
    //
    // Only for a 2xx though (#50 ocr): when the status already says the call
    // failed, the `!res.ok` branch below reports the real code, and callers
    // branch on it (404 "endpoint disabled", 409 conflict, 401/403). A status
    // 0 would erase that.
    if (!(e instanceof SyntaxError) && res.ok) {
      throw new ApiError('Network error — the response was interrupted.', 0);
    }
    // body-less or non-JSON response
  }

  if (!res.ok) {
    const errObj = data as { error?: { message?: string } } | null;
    const msg = errObj?.error?.message ?? `Request failed (HTTP ${res.status}).`;
    throw new ApiError(msg, res.status);
  }

  return data as T;
}

// ---------- endpoints ----------

export type UsageQuery = {
  from: string;
  to: string;
  user_id?: number;
  key_id?: number;
  model?: string;
  /** Viewer's minutes east of UTC (east-positive). Day buckets split at
   *  the viewer's local midnight with it; absent = 0 = UTC. */
  tz_offset?: number;
};

/** Query for the per-request History feed and its CSV export (#27).
 *  `session` is an exact session_id match; paging is 1-based. */
export type UsageRequestQuery = UsageQuery & {
  session?: string;
  page?: number;
  page_size?: number;
};

// Hub peering (ticket #46): one link = one partner org. `state` is the
// persisted truth (pending | connected | offline); `connected` is whether a
// channel is live THIS second.
export interface PeerLink {
  id: number;
  name: string;
  partner_url: string;
  direction: 'dialer' | 'listener';
  state: 'pending' | 'connected' | 'offline';
  enabled: boolean;
  partner_name: string;
  last_seen: string;
  version: string;
  created_at: string;
  updated_at: string;
  peer_token_set: boolean;
  shared_models: number;
  shared_groups: number;
  connected: boolean;
}

// One row a share editor can offer (local model or local group).
export interface ShareCandidate {
  id: number;
  name: string;
  enabled: boolean;
}

export interface PeerLinkShare {
  model_ids: number[];
  group_ids: number[];
  shared_models: ShareCandidate[];
  shared_groups: ShareCandidate[];
  candidate_models: ShareCandidate[];
  candidate_groups: ShareCandidate[];
}

export const api = {
  // auth
  login: (username: string, password: string, remember = false) =>
    request<Session>('POST', '/api/auth/login', { body: { username, password, remember } }),
  // Public invite-gated signup (ticket #25). Same response shape as login:
  // a fresh account lands straight in. Rides the login rate limiter.
  signup: (username: string, password: string, code: string) =>
    request<Session>('POST', '/api/signup', { body: { username, password, code } }),
  me: () => request<User>('GET', '/api/me'),
  patchMe: (patch: { display_name?: string; username?: string }) =>
    request<User>('PATCH', '/api/me', { body: patch }),
  changePassword: (old_password: string, new_password: string) =>
    request<void>('POST', '/api/auth/change_password', {
      body: { old_password, new_password },
      // A 401 here means the old password was wrong, not an expired session.
      noSessionClear: true,
    }),
  info: () => request<Info>('GET', '/api/info'),

  // api keys (own)
  keys: () => request<{ keys: ApiKey[] }>('GET', '/api/keys'),
  createKey: (name: string) => request<CreatedKey>('POST', '/api/keys', { body: { name } }),
  // revokeKey is the SOFT end of a key's life: the row stays (revoked), so the
  // name stays in the usage history. It used to be called `deleteKey`, which
  // promised a removal it never performed (#148).
  revokeKey: (id: number) => request<void>('DELETE', `/api/keys/${id}`),
  // purgeKey is the real removal, and the server refuses it for any key
  // usage_log still names (409 + the reason) — that is what keeps a key that
  // served out of the "(deleted key)" shape of #15. Offer it only on revoked
  // rows the server marked deletable (ApiKey.has_usage).
  purgeKey: (id: number) => request<void>('DELETE', `/api/keys/${id}/purge`),
  // admin — one user's keys (#44): the option list for the cascading Key
  // filter on the admin usage/history views. Minimal non-secret row shape
  // (AdminKeyRow) — the prefix is secret material and stays off cross-user
  // surfaces (review round).
  adminKeys: (user_id: number) =>
    request<{ keys: AdminKeyRow[] }>('GET', '/api/admin/keys', { query: { user_id } }),

  // self-service backends (own, ticket #35 — the My backends page; the whole
  // surface 404s unless an admin turned the user_backends toggle on)
  myBackends: () => request<{ backends: Backend[] }>('GET', '/api/backends'),
  createMyBackend: (name: string, base_url: string, api_key?: string) =>
    request<Backend>('POST', '/api/backends', {
      body: { name, base_url, ...(api_key ? { api_key } : {}) },
    }),
  patchMyBackend: (
    id: number,
    patch: { name?: string; base_url?: string; api_key?: string; enabled?: boolean },
  ) => request<Backend>('PATCH', `/api/backends/${id}`, { body: patch }),
  deleteMyBackend: (id: number) => request<void>('DELETE', `/api/backends/${id}`),
  probeMyBackend: (id: number) => request<ProbeResult>('POST', `/api/backends/${id}/probe`),
  addMyBackendModels: (
    id: number,
    model_ids: string[],
    /** Detected modality seeds (#119) keyed by upstream id; new rows are
     *  born with them (source 'auto'), existing rows are never touched. */
    modalities?: Record<string, { input_modalities: string[]; output_modalities: string[] }>,
  ) =>
    request<{
      created: { id: number; name: string; upstream_model: string }[];
      skipped: string[];
    }>('POST', `/api/backends/${id}/models`, { body: { model_ids, modalities } }),

  // user model settings (models on the caller's own backends, ticket #36 —
  // same user_backends toggle gate as the backends above; the PATCH refuses
  // platform fields: name, bench speeds, backend_id, group — alias is a user
  // field and is accepted, nil = leave alone, "" = clear, #52)
  myModels: () => request<{ models: CatalogModel[] }>('GET', '/api/models/mine'),
  patchMyModel: (id: number, patch: UserModelPatch) =>
    request<CatalogModel>('PATCH', `/api/models/${id}`, { body: patch }),
  // minimal identity list for the share / fast-pass allowlist pickers
  publicUsers: () => request<{ users: PublicUser[] }>('GET', '/api/users'),

  // public model catalog (any user)
  getModels: () => request<{ models: PublicModel[] }>('GET', '/api/models'),
  /** Backend pin options for the chat page (#87): the backends serving one
   *  model that the caller may pin (own for users, all for admins). */
  chatBackends: (model: string) =>
    request<{ backends: { id: number; name: string }[] }>('GET', '/api/chat/backends', {
      query: { model },
    }),

  // usage
  usageSummary: (admin: boolean, q: UsageQuery & { group_by: GroupBy }) =>
    request<UsageSummary>('GET', admin ? '/api/admin/usage/summary' : '/api/usage/summary', {
      query: q,
    }),
  usageDetail: (admin: boolean, q: UsageQuery & { page: number; page_size: number }) =>
    request<UsageDetail>('GET', admin ? '/api/admin/usage/detail' : '/api/usage/detail', {
      query: q,
    }),
  // per-request history (#27): paged feed + CSV export
  usageRequests: (admin: boolean, q: UsageRequestQuery) =>
    request<UsageDetail>('GET', admin ? '/api/admin/usage/requests' : '/api/usage/requests', {
      query: q,
    }),

  // live dashboard
  live: (admin: boolean, window?: number) =>
    request<LiveResponse>('GET', admin ? '/api/admin/live' : '/api/live', {
      query: { window },
    }),

  // admin — users
  users: () => request<{ users: AdminUser[] }>('GET', '/api/admin/users'),
  createUser: (username: string, password: string, role: Role, display_name?: string) =>
    request<AdminUser>('POST', '/api/admin/users', {
      body: display_name ? { username, display_name, password, role } : { username, password, role },
    }),
  patchUser: (
    id: number,
    patch: {
      password?: string;
      disabled?: boolean;
      role?: Role;
      display_name?: string;
      /** Rename the account (#134): create's rules apply server-side, a
       *  taken name rejects with "username taken"; the original name moves
       *  to previous_username and sessions/keys keep working. */
      username?: string;
      price_multiplier?: number;
      /** Fairness red-limit override (ticket #26): ≥ 0 sets it, a negative
       *  value clears it back to inherit; absent leaves it unchanged. */
      fed_red_limit?: number;
      /** Exempt switch for the same override (#58): true stores the exempt
       *  sentinel (never cut off), false clears back to inherit. Mutually
       *  exclusive with fed_red_limit in one PATCH. */
      fed_red_exempt?: boolean;
    },
  ) => request<AdminUser>('PATCH', `/api/admin/users/${id}`, { body: patch }),
  deleteUser: (id: number) => request<void>('DELETE', `/api/admin/users/${id}`),
  // Force-logout (#57): bumps the account's token epoch so every dashboard
  // JWT it holds dies at the next request — the lever for a stolen or
  // forgotten long-lived (remember-me) session. API keys are untouched.
  signOutAll: (id: number) => request<{ ok: true }>('POST', `/api/admin/users/${id}/sign-out-all`),

  // admin — invite codes (ticket #25)
  invites: () => request<{ invites: Invite[] }>('GET', '/api/admin/invites'),
  createInvite: (label?: string, expires_at?: string) =>
    request<CreatedInvite>('POST', '/api/admin/invites', {
      body: { ...(label ? { label } : {}), ...(expires_at ? { expires_at } : {}) },
    }),
  revokeInvite: (id: number) => request<void>('POST', `/api/admin/invites/${id}/revoke`),

  // notices (ticket #51): the merged active set for the banner stack (any
  // user), and the admin CRUD for this server's own notices.
  notices: () => request<{ notices: Notice[] }>('GET', '/api/notices'),
  adminNotices: () => request<{ notices: Notice[] }>('GET', '/api/admin/notices'),
  createNotice: (input: {
    title: string;
    body?: string;
    severity?: string;
    expires_at?: string;
  }) => request<CreatedNotice>('POST', '/api/admin/notices', { body: input }),
  patchNotice: (
    id: number,
    input: { title?: string; body?: string; severity?: string; expires_at?: string | null },
  ) => request<{ notice: Notice }>('PATCH', `/api/admin/notices/${id}`, { body: input }),
  deleteNotice: (id: number) => request<void>('DELETE', `/api/admin/notices/${id}`),

  // admin — backends
  backends: () => request<{ backends: Backend[] }>('GET', '/api/admin/backends'),
  createBackend: (name: string, base_url: string, api_key?: string, owner_user_id?: number) =>
    request<Backend>('POST', '/api/admin/backends', {
      body: {
        name,
        base_url,
        ...(api_key ? { api_key } : {}),
        ...(owner_user_id ? { owner_user_id } : {}),
      },
    }),
  createRemoteBackend: (name: string) =>
    request<{ backend: Backend; token: string }>('POST', '/api/admin/backends/remote', {
      body: { name },
    }),
  rotateRemoteToken: (id: number) =>
    request<{ token: string }>('POST', `/api/admin/backends/${id}/remote/rotate`),
  patchBackend: (
    id: number,
    patch: {
      name?: string;
      base_url?: string;
      api_key?: string;
      enabled?: boolean;
      draining?: boolean;
      owner_user_id?: number | null;
    },
  ) => request<Backend>('PATCH', `/api/admin/backends/${id}`, { body: patch }),
  deleteBackend: (id: number) => request<void>('DELETE', `/api/admin/backends/${id}`),
  probeBackend: (id: number) => request<ProbeResult>('POST', `/api/admin/backends/${id}/probe`),
  addBackendModels: (
    id: number,
    model_ids: string[],
    /** Detected modality seeds (#119) keyed by upstream id; new rows are
     *  born with them (source 'auto'), existing rows are never touched. */
    modalities?: Record<string, { input_modalities: string[]; output_modalities: string[] }>,
  ) =>
    request<{
      created: { id: number; name: string; upstream_model: string }[];
      skipped: string[];
    }>('POST', `/api/admin/backends/${id}/models`, { body: { model_ids, modalities } }),

  // admin — models
  models: () => request<{ models: CatalogModel[] }>('GET', '/api/admin/models'),
  patchModel: (id: number, patch: ModelPatch) =>
    request<CatalogModel>('PATCH', `/api/admin/models/${id}`, { body: patch }),
  deleteModel: (id: number) => request<void>('DELETE', `/api/admin/models/${id}`),
  /** Runs a timed generation upstream; can take minutes (409 if one is running).
   *  The client budget must exceed the server's 10 min (#41 ocr round) or slow
   *  models die client-side while the server still holds the bench lock. */
  benchmarkModel: (id: number) =>
    request<BenchmarkResult>('POST', `/api/admin/models/${id}/benchmark`, {
      timeoutMs: BENCHMARK_TIMEOUT_MS,
    }),
  /** Re-detect (#119): re-run discovery detection for this row against its
   *  engine's current /v1/models entry and store the result with source
   *  'auto'. The one-click fix for an engine that advertises wrong; a
   *  backend that no longer offers the row answers 400 (nothing to
   *  re-detect) and the stored values stay untouched. */
  redetectModel: (id: number) => request<CatalogModel>('POST', `/api/admin/models/${id}/redetect`),
  /** The stored raw /v1/models entry for one row (#132) — what the engine
   *  actually replied, for reporting a wrong detection verbatim. Read-only;
   *  answers stored=false rather than inventing an empty entry. */
  modelRawEntry: (id: number) => request<ModelRawEntry>('GET', `/api/admin/models/${id}/raw-entry`),
  /** Price gate (#59, #124): ACCEPT applies the provider's pending prices
   *  (first materialization included — rows are born gated) and restores
   *  serving; with notify the server also posts a #51 notice (the UI
   *  prefills the default title/body editable). A row with no pending
   *  proposal answers 409. Leaving a row gated IS the no — there is no
   *  reject door (#124). */
  acceptModelPrice: (id: number, input?: { notify?: boolean; title?: string; body?: string }) =>
    request<{ model: CatalogModel; notice?: Notice; notice_error?: string }>(
      'POST',
      `/api/admin/models/${id}/price/accept`,
      { body: input ?? {} },
    ),

  // admin — model groups
  groups: () => request<{ groups: ModelGroup[] }>('GET', '/api/admin/groups'),
  createGroup: (name: string) => request<ModelGroup>('POST', '/api/admin/groups', { body: { name } }),
  patchGroup: (id: number, patch: GroupPatch) =>
    request<ModelGroup>('PATCH', `/api/admin/groups/${id}`, { body: patch }),
  deleteGroup: (id: number) => request<void>('DELETE', `/api/admin/groups/${id}`),

  // admin — settings
  settings: () => request<Settings>('GET', '/api/admin/settings'),
  /** Takes the wire body BUILT by buildSettingsPut (settingsPut.ts) — see
   *  SettingsPutBody for why the builder and this call must agree on the
   *  snake_case wire shape. Undefined fields are dropped by JSON.stringify,
   *  and the server treats an absent field as "leave alone". */
  putSettings: (body: SettingsPutBody) =>
    request<Settings>('PUT', '/api/admin/settings', { body }),

  // build version (session auth, any user) — topbar chip + red banner
  version: () => request<VersionInfo>('GET', '/api/version'),

  // admin — audit log (read-only: there is no write/modify/delete API)
  audit: (q: { category?: string; actor?: string; q?: string; page?: number; page_size?: number }) =>
    request<AuditPage>('GET', '/api/admin/audit', { query: q }),

  // admin — instance TLS certificate (plan 2026-11-24-remote-tls-v1). The
  // private key never comes back to the client; generate returns the cert
  // PEM once (for an optional install in an external proxy) beside the view.
  tls: () => request<TlsView>('GET', '/api/admin/tls'),
  tlsGenerate: (hosts: string[]) =>
    request<{ tls: TlsView; cert_pem: string }>('POST', '/api/admin/tls', { body: { hosts } }),
  tlsDelete: () => request<TlsView>('DELETE', '/api/admin/tls'),

  // federation — role + stats (session auth, any user). fed_name (ticket
  // #22) is the hub's display name, "" when unset or role != hub. Optional
  // so the honest rolling-deploy case (an older backend without the field)
  // is type-checked at the consumers instead of silently undefined.
  fedRole: () => request<{ role: FedRole; fed_name?: string }>('GET', '/api/federation/role'),
  fedMyStats: (q: { days?: number; month?: string; week?: string; all?: number }) =>
    request<FedMyStats>('GET', '/api/federation/stats', { query: q }),

  // federation — own servers (the My Keys surface; token shown once)
  myPeers: () => request<{ peers: FedPeer[] }>('GET', '/api/peers'),
  createPeer: (name: string) => request<CreatedPeer>('POST', '/api/peers', { body: { name } }),
  rotateMyPeer: (id: number) => request<{ token: string }>('POST', `/api/peers/${id}/rotate`),
  deleteMyPeer: (id: number) => request<void>('DELETE', `/api/peers/${id}`),

  // federation — admin: settings pair, peer registry, ledger
  fedSettings: () => request<FedSettings>('GET', '/api/admin/federation'),
  // Object body (not positional strings): hub_pin and fed_name are both
  // optional free text — a positional swap would type-check cleanly and
  // silently write a name into the cert-pin field.
  putFedSettings: (body: { role: FedRole; hub_url: string; hub_token: string; hub_pin: string; fed_name: string }) =>
    request<FedSettings>('PUT', '/api/admin/federation', { body }),
  // hub connections (ticket #24): the spoke's LIST of hubs it dials. The
  // fed- token is entered by the operator (minted on the hub) and is NEVER
  // returned by any endpoint — not even on create (#110).
  hubConnections: () => request<HubConnection[]>('GET', '/api/admin/federation/connections'),
  createHubConnection: (body: {
    label: string;
    hub_url: string;
    fed_token: string;
    hub_pin?: string;
    enabled?: boolean;
  }) =>
    request<{ connection: HubConnection; warning?: string }>(
      // `warning` (ticket #41): the create committed but the dialer
      // reconcile failed — the token is still valid, the dial is late.
      'POST',
      '/api/admin/federation/connections',
      { body },
    ),
  patchHubConnection: (
    id: number,
    body: {
      label?: string;
      hub_url?: string;
      fed_token?: string;
      hub_pin?: string;
      enabled?: boolean;
    },
  ) => request<HubConnection>('PATCH', `/api/admin/federation/connections/${id}`, { body }),
  deleteHubConnection: (id: number) => request<void>('DELETE', `/api/admin/federation/connections/${id}`),
  // Hub peering (ticket #46): the minted hp- token rides the create and
  // rotate responses exactly once and never again.
  peerLinks: () => request<PeerLink[]>('GET', '/api/admin/peering/links'),
  createPeerLink: (body: {
    name: string;
    partner_url: string;
    direction: string;
    peer_token?: string;
  }) => request<{ link: PeerLink; peer_token: string; warning?: string }>('POST', '/api/admin/peering/links', { body }),
  patchPeerLink: (
    id: number,
    body: {
      name?: string;
      partner_url?: string;
      direction?: string;
      peer_token?: string;
      enabled?: boolean;
    },
  ) => request<PeerLink>('PATCH', `/api/admin/peering/links/${id}`, { body }),
  rotatePeerLink: (id: number) => request<{ peer_token: string }>('POST', `/api/admin/peering/links/${id}/rotate`),
  kickPeerLink: (id: number) => request<PeerLink>('POST', `/api/admin/peering/links/${id}/kick`),
  deletePeerLink: (id: number) => request<{ deleted: number }>('DELETE', `/api/admin/peering/links/${id}`),
  peerLinkShare: (id: number) => request<PeerLinkShare>('GET', `/api/admin/peering/links/${id}/share`),
  putPeerLinkShare: (id: number, body: { model_ids?: number[]; group_ids?: number[] }) =>
    request<{ model_ids: number[]; group_ids: number[] }>('PUT', `/api/admin/peering/links/${id}/share`, { body }),
  adminPeers: () => request<{ peers: FedPeer[] }>('GET', '/api/admin/peers'),
  adminRotatePeer: (id: number) => request<{ token: string }>('POST', `/api/admin/peers/${id}/rotate`),
  adminPatchPeer: (id: number, enabled: boolean) =>
    request<FedPeer>('PATCH', `/api/admin/peers/${id}`, { body: { enabled } }),
  adminDeletePeer: (id: number) => request<void>('DELETE', `/api/admin/peers/${id}`),
  fedAdminStats: (q: { days?: number; month?: string; week?: string; all?: number }) =>
    request<FedAdminStats>('GET', '/api/admin/federation/stats', { query: q }),
  // Federation performance (ticket #45): same window grammar as the stats.
  fedAdminPerf: (q: { days?: number; month?: string; week?: string; all?: number }) =>
    request<FedPerfStats>('GET', '/api/admin/federation/perf', { query: q }),

  // fairness red limit (ticket #26): the global block the proxy gates /v1
  // consumption on. Public config: GET echoes, PUT replaces + audits.
  fedRedLimit: () => request<FedRedLimit>('GET', '/api/admin/federation/redlimit'),
  putFedRedLimit: (in_: FedRedLimit) =>
    request<FedRedLimit>('PUT', '/api/admin/federation/redlimit', { body: in_ }),
};

/**
 * Download the History CSV export (#27) with the given filters: the server
 * streams the file as an attachment (capped at 50 000 rows newest-first)
 * and reports truncation in the response headers — mirrored in the return
 * value so the page can say so honestly; the file itself carries a trailing
 * "# truncated: …" note line too. If the stream dies after the 200 headers
 * went out, the file ends with a "# incomplete: …" note line instead — the
 * status cannot say so, so we read the tail and report `incomplete`.
 */
export async function downloadUsageRequestsCsv(
  admin: boolean,
  q: UsageRequestQuery,
): Promise<{ truncated: boolean; total: number; incomplete: boolean }> {
  const path = admin ? '/api/admin/usage/requests/export' : '/api/usage/requests/export';
  const url = withQuery(path, q);
  const headers = authHeaders(); // the shared token-aware build — the export rides it too (#246/#277)
  // The export streams up to 50 000 rows, so it gets its own generous
  // budget — but not no budget: a hung fetch used to wedge the Export
  // button's busy state forever (#41 ocr round).
  const signal = AbortSignal.timeout(EXPORT_TIMEOUT_MS);
  let res: Response;
  try {
    res = await fetch(url, { headers, signal });
  } catch (e: unknown) {
    if (isAbortLike(e) || signal.aborted)
      throw new ApiError(`Export timed out after ${Math.round(EXPORT_TIMEOUT_MS / 1000)} s.`, 0);
    throw new ApiError('Network error — the server is not reachable.', 0);
  }
  if (res.status === 401) {
    handleUnauthorized(); // the ONE logout path — the same helper request() and Chat ride (#246/#277)
    throw new ApiError('Session expired — please log in again.', 401);
  }
  if (!res.ok) {
    // A failed export answers with the standard JSON error envelope —
    // surface its message like every other call does; keep the generic
    // fallback for non-JSON bodies.
    let msg = `Export failed (HTTP ${res.status}).`;
    try {
      const data = (await res.json()) as { error?: { message?: string } } | null;
      msg = data?.error?.message ?? msg;
    } catch {
      // non-JSON or body-less: the generic message stands
    }
    throw new ApiError(msg, res.status);
  }
  const name = /filename="([^"]+)"/.exec(res.headers.get('Content-Disposition') ?? '')?.[1] ?? 'usage-requests.csv';
  let blob: Blob;
  try {
    blob = await res.blob();
  } catch (e: unknown) {
    // Deadline expiring mid-stream: same abort-vs-failure split as request().
    if (signal.aborted || isAbortLike(e))
      throw new ApiError(`Export timed out after ${Math.round(EXPORT_TIMEOUT_MS / 1000)} s.`, 0);
    throw new ApiError('Export failed — the download could not be read.', 0);
  }
  // Mid-stream server failures cannot change the status (200 was already
  // sent), so the file's last line is the only signal: check its tail
  // before handing the file over, so the page can warn instead of
  // celebrating an incomplete export.
  const tail = await blob.slice(-200).text();
  const lastLine = (tail.split('\n').filter((l) => l !== '').pop() ?? '');
  const incomplete = lastLine.startsWith('# incomplete:');
  const href = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = href;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  // Revoke only after the browser has taken the download: revoking in the
  // same tick can cancel the save in some browsers.
  setTimeout(() => URL.revokeObjectURL(href), 30_000);
  return {
    truncated: res.headers.get('X-Export-Truncated') === 'true',
    total: Number(res.headers.get('X-Total-Count') ?? '0'),
    incomplete,
  };
}
