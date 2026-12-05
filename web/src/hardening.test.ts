// Source-level pins for the ticket #41 hardening items that live in JSX or
// hook wiring the node test runner cannot execute (no DOM harness here —
// same pattern as pages/Backends.test.ts: read the source, fail the suite
// when an invariant disappears). Each pin maps to a real fragility; the
// pure-logic siblings are tested directly (debounce, pagination,
// toastStack, stale, format, api).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

test('#1 ErrorBoundary exists and is wired top-level and per-route', () => {
  const eb = src('./components/ErrorBoundary.tsx');
  assert.match(eb, /getDerivedStateFromError/);
  assert.match(eb, /window\.location\.reload/); // reload affordance
  // Reset runs in render (gDSFP), not from the commit-phase hook: a resetKey
  // change in the same commit as the crash must not double crash/recover
  // (#41 ocr round). Pin the method signature, not the bare word — the
  // comment above explains why the hook was removed.
  assert.match(eb, /getDerivedStateFromProps/);
  assert.doesNotMatch(eb, /componentDidUpdate\(/);
  assert.match(src('./main.tsx'), /<ErrorBoundary>/);
  assert.match(src('./Layout.tsx'), /<ErrorBoundary resetKey=\{pathname\} label=\{`"\$\{pathname\}"`\}>/);
});

test('#2 every request carries an abort deadline; long endpoints declare their own budget', () => {
  const api = src('./api.ts');
  assert.match(api, /AbortSignal\.timeout\(timeoutMs\)/);
  assert.match(api, /opts\.timeoutMs \?\? DEFAULT_REQUEST_TIMEOUT_MS/);
  // The benchmark handler runs up to 10 min server-side: the client budget
  // must outlast it or slow models die client-side (#41 ocr round, HIGH).
  assert.match(api, /benchmarkModel[\s\S]{0,200}timeoutMs: BENCHMARK_TIMEOUT_MS/);
  // The CSV export raw-fetch got its own deadline too.
  assert.match(api, /AbortSignal\.timeout\(EXPORT_TIMEOUT_MS\)/);
  // Signal expiry during body streaming must not resolve null as T.
  assert.match(api, /if \(signal\.aborted \|\| isAbortLike\(e\)\) throw new ApiError\(timeoutMessage\(timeoutMs\), 0\)/);
});

test('#3 the central stale flag has real consumers (no dead API)', () => {
  // #115: the in-flight hint is gone (it blinked every poll); the flag's
  // consumers are the persistent failed-refresh messages — Fairness keeps
  // its own Banner, Backends keeps ITS Banner as the single failure message
  // (no shared-note double-message; #41 honesty) (#115 ocr round).
  assert.match(src('./pages/Fairness.tsx'), /stats\.stale && stats\.error/);
  assert.match(src('./pages/Backends.tsx'), /Refresh failed — showing the last loaded list/);
  assert.ok(!src('./pages/Backends.tsx').includes('<StaleNote'));
});

test('#4/#5 Backends keeps the table on a failed poll and surfaces the users feed', () => {
  const page = src('./pages/Backends.tsx');
  assert.match(page, /Refresh failed — showing the last loaded list/);
  assert.match(page, /Could not load the user list/);
  assert.match(page, /users\.reload\(\)/); // retry affordance
  // One stem for banner + modal note (no drift), and the Owner-column
  // degradation is named (#41 ocr round).
  assert.match(page, /function usersFeedError/);
  assert.match(page, /Owner column shows raw user IDs/);
  assert.match(src('./components/BackendModals.tsx'), /usersNote && <Banner kind="info">/);
});

test('#6 federation warnings ride the client types and the toasts', () => {
  assert.match(src('./api.ts'), /warning\?: string/);
  const fed = src('./pages/AdminFederation.tsx');
  assert.match(fed, /if \(res\.warning\) toast\.push\('error', res\.warning\)/);
  assert.match(fed, /if \(r\.warning\) toast\.push\('error', r\.warning\)/);
});

test('#7 the deep ternary chains became early-return components', () => {
  const fed = src('./pages/AdminFederation.tsx');
  assert.match(fed, /function PublishBadge/);
  assert.match(fed, /function SharedModelsList/);
  assert.match(fed, /<PublishBadge/);
  assert.match(fed, /<SharedModelsList/);
});

test('#8/#9 audit filters debounce and the page reset batches with the filter', () => {
  const audit = src('./pages/AdminAudit.tsx');
  // Ref-held debounced instances with a same-value guard (#141): the commit
  // still batches setFilter + setPage(1) in one update (#41).
  assert.match(audit, /debounce\(\(v: string\) => \{[\s\S]{0,120}setActor\(v\);\s*\n\s*setPage\(1\);/);
  assert.match(audit, /debounce\(\(v: string\) => \{[\s\S]{0,120}setQ\(v\);\s*\n\s*setPage\(1\);/);
  assert.match(audit, /if \(v === actorCommitted\.current\) return;/, 'a no-change commit must not reset the page');
  assert.match(audit, /if \(v === qCommitted\.current\) return;/);
  // The old after-render reset (throwaway request at page>1) must stay gone.
  assert.doesNotMatch(audit, /useEffect\(\(\) => setPage\(1\)/);
  assert.match(audit, /clampPage\(page, data\.data\.total, PAGE_SIZE\)/);
});

test('#10/#11 tzOffset rides every usage/history loader dep, no eslint-disable', () => {
  const usage = src('./pages/Usage.tsx');
  // Exact arrays incl. the #44 keyFilter entry: the pinned invariant is
  // tzOffset riding every window-carrying loader dep.
  assert.match(usage, /\[admin, from, to, userId, keyFilter, groupBy, modelFilter, rangeInvalid, tzOffset\]/);
  assert.match(usage, /\[admin, from, to, userId, keyFilter, modelFilter, page, rangeInvalid, tzOffset\]/);
  const hist = src('./pages/History.tsx');
  assert.doesNotMatch(hist, /eslint-disable-next-line react-hooks\/exhaustive-deps/);
  assert.match(hist, /sessionFilter, tzOffset\]/);
});

test('#12 role revert reads the latest known role, not the change-time prop', () => {
  assert.match(src('./pages/Users.tsx'), /setVal\(latest\.current\)/);
});

test('#13 red-limit PUT response only lands over an unedited form', () => {
  const panel = src('./components/RedLimitPanel.tsx');
  assert.match(panel, /const editMark = edits\.current/);
  assert.match(panel, /if \(edits\.current === editMark\)/);
});

test('#14/#15 submit guards flip synchronously via refs', () => {
  const login = src('./pages/Login.tsx');
  assert.match(login, /if \(busyRef\.current\) return/);
  assert.match(login, /busyRef\.current = true/);
  const keys = src('./pages/Keys.tsx');
  assert.match(keys, /pendingRef\.current\.has\(tag\)/);
  assert.match(keys, /pendingRef\.current\.add\(tag\)/);
});

test('#16/#17 currency failure is admitted and the PUBLIC_RELAY_URL note waits for the load', () => {
  assert.match(src('./pages/Models.tsx'), /Could not load the display currency/);
  assert.match(src('./pages/SetupGuide.tsx'), /info\.data && !hubUrl/);
});

test('#18 settings mutations await their refresh; the form survives a failed re-read', () => {
  const settings = src('./pages/Settings.tsx');
  assert.match(settings, /await settings\.reloadAsync\(\)/);
  assert.match(settings, /await tls\.reloadAsync\(\)/);
  assert.match(src('./useLoad.ts'), /reloadAsync/);
  // A failed re-read keeps the form (the LoadGate early-returns on !data,
  // #141) with an inline banner + retry — the toast's "values shown may be
  // stale" must describe a form that is actually on screen (#41 ocr round).
  assert.match(settings, /<LoadGate load=\{settings\} errorText="Could not load settings\.">/);
  assert.match(settings, /if \(!load\.data\)\s*return \(\s*<Banner>\s*\{load\.error \?\? errorText\}/);
  assert.match(settings, /Refresh failed — showing the last loaded settings/);
  // One shared stale-refresh helper, error logged not discarded. It moved
  // to components/Toast.tsx in the #51 review (the notices admin delete
  // joined as a second caller — two hand-rolled copies drift); the pages
  // import it instead of re-implementing the sentence.
  assert.match(src('./components/Toast.tsx'), /export function staleRefresh/);
  assert.match(src('./components/Toast.tsx'), /console\.error\(`\$\{what\} refresh failed:`, err\)/);
  assert.match(settings, /import \{ useToast, staleRefresh \} from '\.\.\/components\/Toast'/);
});

test('#19 no checkbox-line label nests inside a Field label; shared CheckboxField', () => {
  const settings = src('./pages/Settings.tsx');
  assert.doesNotMatch(settings, /<Field label="[^"]*">\s*<label className="checkbox-line">/);
  // The scaffolding lives once in ui.tsx so the next checkbox field cannot
  // re-introduce the nested-label bug (#41 ocr round).
  assert.match(src('./components/ui.tsx'), /export function CheckboxField/);
  assert.match(settings, /<CheckboxField label="Warn when this relay is out of date">/);
});

test('#20 Modal: labelledby, Escape, trap, render-phase opener, mount-once wiring', () => {
  const ui = src('./components/ui.tsx');
  assert.match(ui, /aria-labelledby=\{titleId\}/);
  assert.match(ui, /e\.key === 'Escape'/);
  assert.match(ui, /e\.key !== 'Tab'/);
  // Opener captured during render (useRef initializer): the passive effect
  // would see the autoFocus'd inner input instead of the trigger (#41 ocr).
  assert.match(ui, /const openerRef = useRef<HTMLElement \| null>\(document\.activeElement/);
  assert.match(ui, /openerRef\.current\?\.focus\?\.\(\)/);
  // autoFocus wins: focus only moves in when nothing inside has it yet.
  assert.match(ui, /!box\.contains\(document\.activeElement\)/);
  // Mount-once wiring: onClose/dismissable ride refs; the deps must NOT
  // list them (inline arrows at every call site re-ran the focus wiring
  // on every parent render, stealing focus mid-typing).
  assert.match(ui, /const closeRef = useRef\(onClose\)/);
  assert.doesNotMatch(ui, /\}, \[dismissable, onClose\]\);/);
  // The trap must skip fieldset-disabled controls (cannot take focus).
  assert.match(ui, /closest\('fieldset:disabled'\)/);
});

test('#21 toast stack: capped, dismissible, stable value, single source of truth', () => {
  const toast = src('./components/Toast.tsx');
  // Pure functional updates only — the stackRef mirror (impure under
  // StrictMode double-invoke, resurrection race) is gone (#41 ocr round).
  assert.match(toast, /pushCapped\(cur, \{ id, kind, text \}\)/);
  assert.doesNotMatch(toast, /stackRef/);
  assert.match(toast, /const value = useMemo\(\(\) => \(\{ push, dismiss \}\)/);
  assert.match(toast, /aria-label="Dismiss notification"/);
  assert.match(toast, /type="button" className="toast-x"/);
  // Live region + shared TTL constant (policy lives in toastStack.ts).
  assert.match(toast, /role="status" aria-live="polite"/);
  assert.match(toast, /TOAST_TTL_MS/);
});

test('#22 LineChart: legend rides the update effect, format ref is effect-written, one dataset builder', () => {
  const chart = src('./components/LineChart.tsx');
  assert.doesNotMatch(chart, /\}, \[multi, legend\]\);/);
  assert.match(chart, /chart\.options\.plugins\?\.legend/);
  assert.match(chart, /formatRef\.current = format;\n  \}, \[format\]\);/);
  assert.match(chart, /function multiDataset/);
  assert.match(chart, /function singleDataset/);
});

test('#24 missing #root renders a visible message, not just a console line', () => {
  const main = src('./main.tsx');
  assert.match(main, /document\.body\.appendChild\(note\)/);
  assert.match(main, /role', 'alert'/);
});

test('#25 auth cleanup restores the handler and never stores an empty token', () => {
  const auth = src('./auth.tsx');
  // #140: setUnauthorizedHandler returns the PREVIOUS handler, not a
  // restore thunk, so the cleanup re-installs it — the old restoreHandler()
  // call invoked the default hard redirect and left the global path on the
  // dead provider's setUser.
  assert.match(auth, /setUnauthorizedHandler\(prevHandler\)/);
  assert.match(auth, /if \(!token\) \{/);
  assert.doesNotMatch(auth, /getToken\(\) \?\? ''/);
  // A stored user without a token (the ''-token half-session older builds
  // wrote) must be erased, not re-booted (#41 ocr round).
  assert.match(auth, /if \(!getToken\(\)\) \{[\s\S]{0,400}clearSession\(\);\s*setUser\(null\);/);
  assert.match(src('./api.ts'), /const prev = onUnauthorized/);
});

test('useLoad generation gate: only the newest load commits (#41 ocr round)', () => {
  const ul = src('./useLoad.ts');
  // Both the effect load and reloadAsync bump the same counter…
  assert.match(ul, /const gen = \+\+genRef\.current;/);
  assert.match(ul, /reloadAsync[\s\S]{0,120}const gen = \+\+genRef\.current;/);
  // …and only the newest generation may write data/error/loading, so a
  // slow older response can never overwrite a fresher one.
  assert.match(ul, /if \(gen === genRef\.current\) setData\(d\);/);
  assert.match(ul, /!cancelled && gen === genRef\.current/);
  assert.match(ul, /if \(gen === genRef\.current\) setLoading\(false\);/);
});

// ---------- scan-2 hardening batch (#50) ----------

test('#50[3] every page is code-split, the shell stays eager', () => {
  const app = src('./App.tsx');
  // 18 routed pages, all behind lazyPage() (lazy + one retry); a new page
  // must join the same pattern. #88 merged three pages into their hosts
  // (Invites → Users drawer (#100), Peering → Federation drawer (#90), Fed
  // performance → Federation drawer); the drawer bodies stay code-split —
  // they lazy-load inside their host page with the same one-retry rule.
  assert.equal((app.match(/lazyPage\(\(\) => import\('\.\/pages\//g) ?? []).length, 18);
  // The perf drawer body stays code-split through the SHARED one-retry rule
  // (#88 fix round): lazyPage.ts is the only definition — neither App nor the
  // Federation page re-implements the retry, so the two cannot drift.
  assert.match(src('./lazyPage.ts'), /lazy\(\(\) => load\(\)\.catch\(\(\) => load\(\)\)/);
  assert.match(src('./App.tsx'), /import \{ lazyPage \} from '\.\/lazyPage'/);
  assert.doesNotMatch(src('./App.tsx'), /function lazyPage</);
  assert.match(src('./pages/AdminFederation.tsx'), /lazyPage\(\(\) => import\('\.\/AdminFedPerf'\)\)/);
  assert.doesNotMatch(src('./pages/AdminFederation.tsx'), /\.catch\(\(\) => import\(/);
  assert.doesNotMatch(app, /^import \w+ from '\.\/pages\//m);
  // Suspense must exist both for the routes outside Layout and inside the
  // content area (the shell must not unmount while a chunk loads).
  assert.match(app, /<Suspense fallback=\{<Loading/);
  assert.match(src('./Layout.tsx'), /<Suspense fallback=\{<Loading label="Loading page…" \/>\}/);
});

test('#50[4]/[5] one route table; admin routes are guarded by construction', () => {
  const app = src('./App.tsx');
  // The ten hand-copied RequireAdmin wrappers are gone: exactly one, in the
  // ADMIN_ROUTES map, so a new admin page cannot be wired unguarded.
  assert.match(app, /ADMIN_ROUTES\.map\(/);
  assert.equal((app.match(/<RequireAdmin>/g) ?? []).length, 1);
  assert.match(app, /element=\{<RequireAdmin>\{ADMIN_ELEMENTS\[r\.path\]\}<\/RequireAdmin>\}/);
  // Every admin element goes through the map — no page is wired outside it.
  assert.doesNotMatch(app, /<Route path=\{ROUTES\.admin[A-Za-z]+\} element=\{<(?!RequireAdmin)/);
  // The sidebar renders the same list instead of re-typing the paths.
  const layout = src('./Layout.tsx');
  assert.match(layout, /ADMIN_ROUTES\.map\(/);
  assert.doesNotMatch(layout, /to="\/admin\//);
  assert.doesNotMatch(layout, /to="\/(usage|history|fairness|keys|servers|agents|setup|models)"/);
});

test('#50[6]/[7] RequireAdmin waits for the session; the version banner needs a list', () => {
  const layout = src('./Layout.tsx');
  assert.match(layout, /export function RequireAdmin[\s\S]{0,500}if \(!ready\) return <Loading/);
  // #99 moved the red banner's guard out of Layout into the pure decision
  // (updatecheck.ts decideVersionBanner) — the rule itself is unchanged:
  // red needs the warning unmuted AND a non-empty newer-than list, and a
  // missing list falls back to [] rather than crashing the banner.
  const uc = src('./updatecheck.ts');
  assert.match(uc, /newer_than \?\? \[\]/);
  assert.match(uc, /warn_enabled && newerThan\.length > 0/);
});

test('#50[10]/[12]/[13]/[20]/[21] modal and cell backstops', () => {
  // The password label reads the imported constant, not a hand-typed 8.
  assert.match(src('./components/AccountModal.tsx'), /min \$\{MIN_PASSWORD_LEN\} (chars|bytes)/);
  // Cancel honours the busy flag like the × and the overlay do.
  assert.match(src('./components/BackendModals.tsx'), /onClick=\{onClose\} disabled=\{busy\}/);
  // A successful add releases the "Adding…" freeze on the normal path.
  assert.match(src('./components/BackendModals.tsx'), /setAdding\(false\);\n\s*setChecked\(new Set\(\)\);/);
  // Fire-and-forget patches carry a rejection handler.
  const omt = src('./components/OwnedModelTable.tsx');
  assert.match(omt, /safePatch\(patch, id, p, \(\) =>/);
  assert.doesNotMatch(omt, /void patch\(/);
  // An over-cap red limit gets the over-cap message, not the parse message.
  assert.match(src('./components/RedLimitPanel.tsx'), /Limit is too large/);
});

test('#50[14]/[15]/[16]/[17]/[18]/[19]/[22]/[23] panel, cells and chart hygiene', () => {
  const fp = src('./components/FairnessPanel.tsx');
  // The deep ternary chains became early-return components (#7 pattern).
  // #56 added OwnColumnFootnote beside LocalColumnFootnote (the old "Local"
  // column became Own, and Local became the server-owned read).
  for (const fn of ['VariantIntro', 'NoFedActivityNote', 'LocalOnlyFootnote', 'OwnColumnFootnote', 'LocalColumnFootnote']) {
    assert.match(fp, new RegExp(`function ${fn}`));
  }
  // The unreachable personal copy of the ledger-state footnote is gone.
  assert.doesNotMatch(fp, /nothing attributable to you this window/);
  // variant and role cannot contradict each other at a call site.
  assert.match(fp, /\{ variant: 'personal'; role: FairnessRole \}/);
  assert.match(src('./pages/AdminFederation.tsx'), /variant="hub"\n\s*\/>/);
  // No unchecked patch casts left in the shared cells; the table-driven keys
  // are constrained to keys ModelPatch can actually carry.
  const mc = src('./components/ModelCells.tsx');
  assert.doesNotMatch(mc, /as ModelPatch\)/);
  assert.match(mc, /satisfies readonly \{ key: PatchableKey/);
  // One enum-select implementation, tooltip on the control itself.
  assert.equal((mc.match(/<EnumSelect/g) ?? []).length, 2);
  assert.match(mc, /function EnumSelect/);
  // The chart guards non-finite values centrally.
  const lc = src('./components/LineChart.tsx');
  assert.match(lc, /Number\.isFinite\(y\)/);
  assert.match(lc, /Number\.isFinite\(n\)/);
  // A dead users feed still shows the stored allowlist (#23).
  assert.match(src('./components/UserAllowlistPicker.tsx'), /stored: \{ids\.map/);
});

test('#50[24]/[25]/[26] dialog focus set, copy timer, confirm backstop', () => {
  const ui = src('./components/ui.tsx');
  // The Tab set excludes controls that cannot take focus.
  assert.match(ui, /button:not\(\[disabled\]\), input:not\(\[disabled\]\):not\(\[type="hidden"\]\)/);
  assert.match(ui, /closest\('\[hidden\]'\)/);
  // One copy hook owns its timer: cleared on re-click and on unmount, and a
  // failed copy is visible.
  assert.match(ui, /function useCopyButton/);
  assert.match(ui, /Copy failed/);
  assert.match(ui, /if \(timer\.current !== null\) window\.clearTimeout\(timer\.current\);/);
  assert.doesNotMatch(ui, /const \[copied, setCopied\] = useState/);
  // A rejected confirm reaches the user, not only the console.
  assert.match(ui, /toast\.push\('error', 'That action failed/);
});

test('#50[35]/[62]/[64]/[65]/[78]/[79] shared provider machinery and useLoad paths', () => {
  const div = src('./useInstanceValue.ts');
  // The providers are one contract now: none clones the writeSeq gate
  // (pricegate folded in with the enabled gate, #141).
  for (const f of ['./fedrole.tsx', './userbackends.tsx', './pricegate.tsx']) {
    const s = src(f);
    // pricegate passes an explicit generic: useInstanceValue<T>({...}).
    assert.match(s, /useInstanceValue[<(]/);
    assert.doesNotMatch(s, /const writeSeq = useRef/);
  }
  // No session (or a disabled gate) ⇒ the value resets (a stale role must
  // not survive a logout).
  assert.match(div, /if \(!ready \|\| !user \|\| !enabled\) \{\n\s*cb\.current\.reset\(\);/);
  // useLoad: one loader closure for both paths, superseded rejections
  // logged, a length-changing deps array called out.
  const ul = src('./useLoad.ts');
  assert.match(ul, /pending = loaderRef\.current\(\);/);
  assert.match(ul, /superseded load rejected/);
  assert.match(ul, /deps length changed/);
  // The userbackends contract now describes what a failed reload does.
  assert.match(src('./userbackends.tsx'), /keeps the last known value/);
});

test('#50[36]/[38]/[39]/[40]/[48]/[rev-fx] admin page honesty', () => {
  // Audit: a failed refresh over retained rows says so persistently — its
  // own Banner is the single message (#115 ocr round: no shared-note
  // double-message; the in-flight blink is gone).
  assert.match(src('./pages/AdminAudit.tsx'), /Refresh failed — showing the last loaded page/);
  assert.ok(!src('./pages/AdminAudit.tsx').includes('<StaleNote'));
  // FedPerf copy no longer asserts server-side constants.
  const perf = src('./pages/AdminFedPerf.tsx');
  assert.doesNotMatch(perf, /tier-3b default/);
  assert.doesNotMatch(perf, /33 %/);
  // Federation: a failed peers reload keeps the table and says so; the
  // enable toggles carry a synchronous per-row guard.
  const fed = src('./pages/AdminFederation.tsx');
  assert.match(fed, /peers\.error && !peers\.data/);
  assert.match(fed, /Refresh failed — showing the last loaded list/);
  assert.match(fed, /pendingRef\.current\.has\(tag\)/);
  assert.match(fed, /withPending\(`peer-\$\{p\.id\}`/);
  // Backends: a down catalog is named inside the sync modal.
  assert.match(src('./pages/Backends.tsx'), /catalogError=\{models\.data \? null : models\.error\}/);
  assert.match(src('./components/BackendModals.tsx'), /could not be loaded \(\{catalogError\}\)/);
  // Dashboard peak caption rounds like the chart does.
  assert.match(src('./pages/Dashboard.tsx'), /axis max \$\{Math\.round\(utilAxis\.max\)\} %/);
});

test('#50[42]/[46]/[47]/[66]/[67]/[70] guides and settings', () => {
  // One home for the relay URL derivation and the example key; no page
  // re-derives /v1 by hand any more.
  for (const f of ['./pages/Keys.tsx', './pages/Settings.tsx', './pages/AgentGuide.tsx']) {
    assert.match(src(f), /relayurl/);
    assert.doesNotMatch(src(f), /replace\(\/\\\/\+\$\/, ''\)/);
  }
  // The snippets are built by the tested pure builder, not inline in JSX:
  // the MCP header map and the curl header line are different strings and
  // only a test can tell them apart (#50 ocr critical).
  const guide = src('./pages/AgentGuide.tsx');
  assert.match(guide, /agentSnippets\(/);
  assert.doesNotMatch(guide, /headers: \{/);
  assert.match(guide, /AUTH_HEADER/);
  // The agent status table covers every status the guide markdown documents.
  for (const status of ['free', 'busy', 'draining', 'offline']) {
    assert.match(guide, new RegExp(`badge (ok|warn|err)">${status}<`));
  }
  // "Not configured" waits for the load, and a failed load says so (#46, ocr).
  assert.match(guide, /Loading server info…/);
  assert.match(guide, /Server info unavailable/);
  // SetupGuide fills RELAY_PIN for a self-signed hub and warns on http.
  const setup = src('./pages/SetupGuide.tsx');
  assert.match(setup, /RELAY_PIN=\$\{hubPin\}/);
  assert.match(setup, /URL that is not <code className="mono">https:\/\/<\/code>\./);
  // The TLS regenerate is a two-step action like the Delete beside it (#70).
  const settings = src('./pages/Settings.tsx');
  assert.match(settings, /label=\{busy \? 'Working…' : 'Regenerate'\}/);
});

test('#50[44]/[45]/[51]/[52]/[68]/[72]/[73]/[74]/[75]/[76]/[77] list pages', () => {
  // History: failed refetch keeps the rows and says so; an in-flight poll is
  // silent (#115) and the shared note covers the failing one; the aux-error
  // seen-set resets on recovery; an export note never describes
  // a query the filter bar no longer shows.
  const hist = src('./pages/History.tsx');
  assert.match(hist, /rows\.error && !rows\.data/);
  assert.match(hist, /Refresh failed — showing the last loaded rows/);
  // #115 ocr round: the Banner is the single failure message — no note on top.
  assert.ok(!hist.includes('<StaleNote'));
  assert.match(hist, /collectErrors\(users\.error, keys\.error, modelSummary\.error\)/);
  assert.match(hist, /diffErrorFeed\(seen\.current, auxErrors\)/);
  assert.match(hist, /JSON\.stringify\(queryRef\.current\) !== askedFor/);
  // Usage: every failing feed toasts through the shared set-sync gate (not the
  // first of an || chain); paging resets in the same commit as the filter; the
  // model option query spreads the shared base instead of copying its fields;
  // and the panels keep their data across a failed refetch.
  const usage = src('./pages/Usage.tsx');
  assert.match(usage, /collectErrors\(\s*daySummary\.error,/);
  assert.match(usage, /diffErrorFeed\(seen\.current, loadErrors\)/);
  assert.doesNotMatch(usage, /const loadError =\n\s+daySummary\.error \|\|/);
  assert.match(usage, /const changeFilter = useCallback/);
  assert.match(usage, /\.\.\.baseQuery,\n\s+model: undefined/);
  assert.doesNotMatch(usage, /useEffect\(\(\) => setPage\(1\)/);
  assert.match(usage, /Refresh failed — showing the last loaded rows/);
  assert.match(usage, /Refresh failed — this empty result may be stale/);
  // Users: delete carries the same double-fire guard as the toggle; the reset
  // modal remounts per user; the role select keeps the user's pick while a
  // PATCH is in flight.
  const users = src('./pages/Users.tsx');
  assert.match(users, /if \(pending\[tag\]\) return;\n\s+setPending\(\(p\) => \(\{ \.\.\.p, \[tag\]: true \}\)\);\n\s+try \{\n\s+await api\.deleteUser/);
  assert.match(users, /key=\{resetFor\}/);
  assert.match(users, /if \(!inFlight\.current\) setVal\(user\.role\)/);
  // MyServers and SetupGuide: the two "stale not surfaced" findings are
  // answered where they live — a written verdict beside the code.
  assert.match(src('./pages/MyServers.tsx'), /render-phase reset below is deliberate/);
  assert.match(src('./pages/SetupGuide.tsx'), /one-shot \(#50 verdict on stale\)/);
});

test('#50[11]/[34] session and mount guards', () => {
  // A sign-in reply is validated before it is persisted: request() resolves
  // null for a 200 that was not JSON, and saving that would write a
  // half-session with an empty bearer.
  const auth = src('./auth.tsx');
  // Module scope (pure guard) and mode-aware: a dropped signup reply must not
  // send the user into an "already taken" failure with "try again" (#50 ocr).
  assert.match(auth, /^function requireSession\(/m);
  assert.match(auth, /requireSession\(await api\.login\(username, password, remember\), 'sign in'\)/);
  assert.match(auth, /requireSession\(await api\.signup\(username, password, code\), 'sign up'\)/);
  assert.match(auth, /your account may already exist/);
  // The mount call itself is guarded, so a createRoot/render throw leaves a
  // message on screen instead of a blank page.
  const main = src('./main.tsx');
  assert.match(main, /try \{\n\s+createRoot\(rootEl\)/);
  assert.match(main, /catch \(e: unknown\) \{/);
});

test('#50[61] dev server exposes only the template dirs it imports', () => {
  const cfg = src('../vite.config.ts');
  // The ?raw imports reach above web/, so fs.allow must exist — but it names
  // the two template directories instead of the whole repo root.
  assert.match(
    cfg,
    /allow: \['\.', '\.\.\/deploy\/remote-backend', '\.\.\/deploy\/full-server'\]/,
  );
  assert.doesNotMatch(cfg, /allow: \['\.\.'\]/);
});

// ---------- ocr round on the #50 batch ----------

test('#50 ocr[30]/[31]/[32]/[35]/[36] route typing, empty-with-error, payload guards', () => {
  // The admin element map is keyed by the union derived from ADMIN_ROUTES, so
  // a menu row without an element is a compile error, not a blank panel.
  const app = src('./App.tsx');
  assert.match(app, /Record<AdminPath, ReactNode>/);
  assert.match(src('./routes.ts'), /export type AdminPath = \(typeof ADMIN_ROUTES\)\[number\]\['path'\]/);
  assert.match(app, /lazyPage\(\(\) => import\('\.\/pages\/Login'\)\)/);
  // A failed reload over an EMPTY registry still says so.
  const fed = src('./pages/AdminFederation.tsx');
  assert.match(fed, /the server list may be incomplete/);
  // A 200 that was not JSON is a load failure, not a TypeError in apply().
  assert.match(src('./fedrole.tsx'), /if \(!r \|\| typeof r !== 'object'/);
  assert.match(src('./useInstanceValue.ts'), /try \{\n\s+cb\.current\.apply\(v\);/);
  // #50 ocr asked that Regenerate never toast on an empty box; #93 answered it
  // by giving the configured view a host box seeded from the certificate's own
  // SANs, so Regenerate reads the box and an empty one is the admin having
  // cleared it — a refusal, never a silent fallback to a list nobody can see.
  const tlsPage = src('./pages/Settings.tsx');
  assert.match(tlsPage, /onConfirm=\{\(\) => generate\(true\)\}/);
  assert.doesNotMatch(tlsPage, /fallbackHosts/);
  // History resets paging in the same commit as the filter, like Usage.
  const hist = src('./pages/History.tsx');
  assert.match(hist, /const changeFilter = useCallback/);
  assert.doesNotMatch(hist, /useEffect\(\(\) => \{\n\s+setPage\(1\);/);
  assert.match(hist, /this empty result may be stale/);
});

// #46 ocr M7: the Peering panel's modal footers use the real stylesheet class.
// `form-actions` has no rule anywhere (AdminNotices.tsx predates the pin and
// carries the same dead class — do NOT copy it); `.modal-actions` is the
// right-aligned footer every other modal uses. A dead class here would render
// the Cancel/Save buttons flush-left and glued together. (#90 moved the panel
// from pages/AdminPeering.tsx to components/PeeringSection.tsx.)
test('AdminPeering modal footers use modal-actions, never the dead form-actions', () => {
  const p = src('./components/PeeringSection.tsx');
  assert.doesNotMatch(p, /className="form-actions"/);
  assert.ok((p.match(/className="modal-actions"/g) ?? []).length >= 3,
    'all three Peering modal footers (minted, link, share) must use modal-actions');
});
