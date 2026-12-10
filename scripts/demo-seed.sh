#!/usr/bin/env bash
# demo-seed.sh — seed a realistic Admin Models catalog for the #53 review.
#
# Starts two mock OpenAI engines (scripts/mock-engine.py, python3 stdlib
# only), then drives the relay's ADMIN API to build a varied catalog:
#   - backend demo-box-a: 7 models (one with a comically long name)
#   - backend demo-box-b: 2 models, one a duplicate-name pair of A's
#     qwen3-coder-32b — the two qwen rows are pooled into one group
#   - 3 users (alice / bob / carol)
#   - prices, contexts and speeds on several rows; one row disabled
#   - a user allowlist (fed_visibility=allowlist) on command-r-plus
#   - fast-pass users (fastpass_mode=allowlist) on llama-3.1-8b-instruct
#
# Federation/materialized rows need a live hub peer and are NOT faked here;
# the locked-row drawer copy is exercised by the backend-list failure path
# instead.
#
# Env:  RELAY_URL    admin API base URL          (default http://127.0.0.1:8081)
#       ADMIN_USER   admin username              (required)
#       ADMIN_PASS   admin password              (required)
#       MOCK_PORT_A  mock engine port for box A  (default 18765)
#       MOCK_PORT_B  mock engine port for box B  (default 18766)
#
# Idempotent: every create is skipped when the object already exists; the
# PATCHes are plain re-writes. The mock engines run only while the script
# runs (they are killed on exit) — the seeded catalog lives in the relay DB.
#
# Usage (relay already running with ADMIN_USERNAME/ADMIN_PASSWORD bootstrapped):
#   RELAY_URL=http://127.0.0.1:8081 ADMIN_USER=admin ADMIN_PASS=secret \
#     scripts/demo-seed.sh
set -euo pipefail
cd "$(dirname "$0")/.."

RELAY_URL="${RELAY_URL:-http://127.0.0.1:8081}"
: "${ADMIN_USER:?ADMIN_USER must be set}"
: "${ADMIN_PASS:?ADMIN_PASS must be set}"
MOCK_PORT_A="${MOCK_PORT_A:-18765}"
MOCK_PORT_B="${MOCK_PORT_B:-18766}"

# Backend A serves 7 models; B serves 2 — qwen3-coder-32b is the deliberate
# duplicate (same name on two backends is legal since 0010 and is exactly
# what a group pools), nova-hybrid-70b is B-only.
MODELS_A=(
  llama-3.1-8b-instruct
  qwen3-coder-32b
  mistral-nemo-12b
  phi-4-mini
  gemma-3-27b-it-instruct-vision-multilingual-finetune-merged-export-v3
  command-r-plus
  solar-pro-preview
)
MODELS_B=(qwen3-coder-32b nova-hybrid-70b)

say() { printf 'demo-seed: %s\n' "$*" >&2; }

MOCK_PIDS=()
# Cleanup mirrors scripts/e2e-federation.sh (#137): "${MOCK_PIDS[@]:-}" is
# safe on an empty array under set -u on bash < 4.4 (macOS still ships 3.2
# and #!/usr/bin/env bash picks it up); SIGTERM gets a bounded wait before
# SIGKILL so a mock that ignores TERM cannot keep 18765/18766 bound and
# poison the next run; INT/TERM trap explicitly so the run ENDS on Ctrl-C
# instead of resuming mid-flight after the EXIT trap.
# Two more rules imported from e2e-federation.sh (#253): a CLEANED guard,
# because cleanup's own `exit` re-triggered the EXIT trap and double-ran
# the kill/wait loop — and NO exit inside cleanup at all: an exit there
# fired before the traps' `exit 130`/`exit 143` (dead code) and made the
# final status a stale `$?`, so an interrupted run could exit 0. The
# trigger now stands on its own through the EXIT trap, and the INT/TERM
# traps deterministically own 130/143.
CLEANED=0
cleanup() {
  [ "$CLEANED" -eq 1 ] && return
  CLEANED=1
  local p
  for p in "${MOCK_PIDS[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null || true; done
  local deadline=$((SECONDS + 5))
  for p in "${MOCK_PIDS[@]:-}"; do
    [ -n "$p" ] || continue
    while kill -0 "$p" 2>/dev/null && [ "$SECONDS" -lt "$deadline" ]; do sleep 0.2; done
    if kill -0 "$p" 2>/dev/null; then
      say "note: pid $p ignored SIGTERM — sending SIGKILL"
      kill -9 "$p" 2>/dev/null || true
    fi
    wait "$p" 2>/dev/null || true
  done
}
trap cleanup EXIT
trap 'cleanup; exit 130' INT
trap 'cleanup; exit 143' TERM

# ---- mock upstreams --------------------------------------------------------
python3 scripts/mock-engine.py "$MOCK_PORT_A" "${MODELS_A[@]}" &
MOCK_PIDS+=($!)
python3 scripts/mock-engine.py "$MOCK_PORT_B" "${MODELS_B[@]}" &
MOCK_PIDS+=($!)
# Bounded readiness wait: 50 × 100 ms per engine, hard-fail if still dark.
for port in "$MOCK_PORT_A" "$MOCK_PORT_B"; do
  ready=0
  for _ in $(seq 50); do
    if curl -fsS "http://127.0.0.1:${port}/v1/models" >/dev/null 2>&1; then
      ready=1
      break
    fi
    sleep 0.1
  done
  [ "$ready" = 1 ] || { say "mock engine on :${port} never came up"; exit 1; }
done
say "mock engines up on :${MOCK_PORT_A} and :${MOCK_PORT_B}"

# ---- admin API helpers ------------------------------------------------------
# LOCAL-ONLY assumption (#137), same tradeoff e2e-federation.sh documents
# above its req helper: the admin password (in -d) and the bearer token (in
# -H) ride on the curl command line — visible to any local user via ps /
# /proc/<pid>/cmdline — and the default RELAY_URL is plain HTTP. Point this
# script at a loopback relay only.
# api()-shape login (#253, the class api()'s comment below documents): the
# raw `curl -fsS | jq` assignment ABORTED the script at the assignment
# under set -euo pipefail whenever the relay was unreachable (curl exit 7)
# or answered non-2xx (-f's exit 22) — the friendly guard was unreachable
# for exactly the case it exists for. Capture status + body like api()
# does, name the failure, keep -m 25 as the hang bound.
login_resp=$(curl -sS -m 25 -X POST "${RELAY_URL}/api/auth/login" \
  -H 'Content-Type: application/json' \
  -d "$(jq -nc --arg u "$ADMIN_USER" --arg p "$ADMIN_PASS" '{username:$u,password:$p}')" \
  -w '\n%{http_code}') ||
  { say "login failed: cannot reach ${RELAY_URL} (is the relay up?)"; exit 1; }
login_code=${login_resp##*$'\n'}
login_body=${login_resp%$'\n'*}
case "$login_code" in
  2??) ;;
  *) say "login failed for ${ADMIN_USER}: HTTP $login_code: $(printf '%s' "$login_body" | head -c 300)"; exit 1 ;;
esac
TOKEN=$(printf '%s' "$login_body" | jq -r .token 2>/dev/null || true)
[ -n "$TOKEN" ] && [ "$TOKEN" != null ] || { say "login failed for ${ADMIN_USER} (no token in the 2xx body?)"; exit 1; }
say "logged in to ${RELAY_URL}"

# api METHOD PATH OUT_VAR [JSON_BODY] — stores the 2xx response body in
# $OUT_VAR via printf -v; any non-2xx (or transport failure) prints status +
# body to stderr and aborts. The OUT_VAR shape follows e2e-federation.sh's
# api() (#287): a response must NEVER cross a $( ) boundary — a substitution
# subshell ignores errexit, so an api() that exits there returns a swallowed
# status and the run continues with an empty id (the #253 reviewer's live
# cascade: misleading "created (#)" lines, a malformed /backends//models
# URL). Pass _api_drop when the body is unread. History: the old `curl -fsS` shape
# threw every validation message away and died with exit 22 under set -e, so
# a rejected PATCH gave no clue which call or why; and an empty body —
# exactly what a failed $(jq ...) substitution produces — silently
# downgraded to a bodyless request, a guard kept below (#137, reusing
# e2e-federation.sh's req shape).
api() {
  # Internals avoid caller-visible out-var names (payload, not body): a
  # printf -v into a name that collides with a local here would write the
  # LOCAL and leave the caller's variable unbound under set -u (#287 dry run).
  # Guards NAME the failing call (#296): $3 lacked the ${4-}-style default $4
  # has, so a two-argument call aborted under set -u with bash's raw "unbound
  # variable" complaint, naming neither endpoint nor caller; FUNCNAME[1]
  # ("?" at top level) now names WHO made an empty-body call, so the
  # diagnostic never leans on the jq substitution error above it.
  # Every positional defaults (${1-}..${4-}, #300): a call with fewer than two
  # arguments used to die on the RAW $1/$2 expansion before any guard ran —
  # the same complaint class this funnel exists to eliminate.
  # Caller naming reaches ALL THREE refusals (#311): the out-var guard below
  # used to omit it, leaving the two-argument short-call class — the exact
  # fault the arity guard diagnoses — on the funnel's least informative rung.
  # Preposition law (adjudicated once, #311): noun-shaped messages ("call
  # with fewer than two arguments") take "from" — where a faulty call arrived
  # FROM; verb-shaped ones ("called ...") take "by" — WHO made the call (the
  # empty-body sibling agrees). The clause is APPENDED, so prefix-keyed
  # consumers of the old text keep matching.
  local method=${1-} path=${2-} out=${3-} payload=${4-} r code
  local caller=${FUNCNAME[1]:-?}
  # Arity FIRST (#300): with $1/$2 defaulted, a short call would otherwise
  # sail past into the out-var guard below and blame the WRONG fault ("called
  # without an output variable" when nothing was ever going to get that far).
  [ $# -ge 2 ] || { say "api: call with fewer than two arguments from ${caller}"; exit 1; }
  [ -n "$out" ] || { say "api: $method $path called without an output variable by ${caller}"; exit 1; }
  case "$method" in
    POST|PATCH|PUT)
      [ -n "$payload" ] || { say "api: $method $path called with an empty body by ${caller} (failed jq substitution?)"; exit 1; }
      ;;
  esac
  local args=(-sS -m 25 -X "$method" -H "Authorization: Bearer ${TOKEN}" \
    -H 'Content-Type: application/json' -w '\n%{http_code}')
  # if-form, not `[ -n ] && ...`: a false test as the last command of the
  # function body would trip set -e on every bodyless GET.
  if [ -n "$payload" ]; then args+=(--data "$payload"); fi
  r=$(curl "${args[@]}" "${RELAY_URL}${path}") || { say "api: transport failure: $method $path"; exit 1; }
  code=${r##*$'\n'}
  case "$code" in
    2??) printf -v "$out" '%s' "${r%$'\n'*}" ;;
    *)
      say "api: $method $path → HTTP $code: $(printf '%s' "${r%$'\n'*}" | head -c 300)"
      exit 1
      ;;
  esac
}
# Underscore prefix marks INTERNAL use (#296, renamed from the plain DROP):
# throwaway out-var target for api() responses nobody reads — an ordinary
# global name could silently clobber a caller's same-named variable, the
# #287 collision class one level up.
_api_drop=''

add_backend() { # name url out_var -> id into $out_var via printf -v (#287)
  local name=$1 url=$2 out=$3 body id
  api GET /api/admin/backends body
  id=$(printf '%s' "$body" | jq -r --arg n "$name" '.backends[] | select(.name==$n) | .id')
  # Strict null-refusal guard (#297, the != null half of the :134/:204 idiom;
  # the -n leg OMITTED ON PURPOSE — empty legitimately means "row absent,
  # create below"). A present-but-null .id rides through jq -r as the LITERAL
  # "null", passes the bare [ -n ] test below, and PATCHes /backends/null
  # saying "exists (#null)" — the B.101/#287 class #296 closed for models.
  [ "$id" != null ] || { say "backend ${name}: existing row carries no id — refusing to patch a null-shaped URL"; exit 1; }
  if [ -n "$id" ]; then
    # Re-point the existing row at THIS run's engine (#137): a re-run with
    # different MOCK_PORT_* (or a backend left behind by an earlier run)
    # must not keep syncing from a dead or hijacked old port.
    api PATCH "/api/admin/backends/${id}" _api_drop "$(jq -nc --arg u "$url" '{base_url:$u}')"
    say "backend ${name} exists (#${id}), base_url re-pointed to ${url}"
  else
    api POST /api/admin/backends body \
      "$(jq -nc --arg n "$name" --arg u "$url" '{name:$n,base_url:$u}')"
    id=$(printf '%s' "$body" | jq -r '.id')
    # Validate in the main shell right after the call: a 2xx without an id
    # must not ride on as a "created (#null)" line (#287; the :134 TOKEN idiom).
    [ -n "$id" ] && [ "$id" != null ] || { say "backend ${name}: create answer carried no id"; exit 1; }
    say "backend ${name} created (#${id})"
  fi
  printf -v "$out" '%s' "$id"
}

sync_models() { # backend_id backend_name model_id... (server skips existing names)
  local id=$1 bname=$2
  shift 2
  local list resp created m
  list=$(printf '%s\n' "$@" | jq -Rn '[inputs]')
  api POST "/api/admin/backends/${id}/models" resp "$(jq -nc --argjson m "$list" '{model_ids:$m}')"
  # The sync answers 201 {"created":[...]} and silently SKIPS ids already
  # present — throwing the body away made "created 7" and "created nothing
  # because the engine advertises different names" indistinguishable
  # (#137). Report the count, then resolve every requested name through
  # model_id, whose OWN strict gate (#296) IS the assert at THIS site: it
  # names the backend/model and exits before printf -v, so the resolved id
  # (dropped into _api_drop, this script's throwaway out-var idiom) is
  # always valid when control returns. The consumer-side [-z] re-check
  # that used to stand here had no reachable state left to catch and would
  # have spoken a SECOND message for model_id's one failure — dropped for
  # drift resistance (#300). Scope of the drop: THIS site only. The sibling
  # gates below stay per the #296/#297 belt-and-braces stance — they
  # re-assert at the point of consumption, resist drift in the resolver
  # chain, and keep an honest named message if one ever fires. The model_id
  # call stays in DIRECT context (#287): a $( ) capture would swallow an
  # api() failure and misreport it as a missing model.
  created=$(printf '%s' "$resp" | jq -r '.created | length' 2>/dev/null || echo '?')
  say "backend ${bname}: sync created ${created} new row(s)"
  for m in "$@"; do
    model_id "$bname" "$m" _api_drop
  done
}

model_id() { # backend_name model_name out_var -> row id via printf -v; named-error exit when unresolved (#296)
  local body id
  api GET /api/admin/models body
  # `// empty` folds a present-but-null .id to EMPTY at the source: jq -r
  # prints the LITERAL string null for a null .id, which satisfies [ -n ] and
  # then rode into URL paths and jq --argjson (the malformed-URL cascade class
  # #287 closed elsewhere — an unresolved row yielded PATCH /api/admin/models/).
  id=$(printf '%s' "$body" | jq -r --arg b "$1" --arg n "$2" '.models[] | select(.backend_name==$b and .name==$n) | .id // empty')
  # The strict gate every call site inherits: an unresolved row stops HERE with
  # a named error instead of flowing on as "" or "null". Sibling guards below
  # were normalised to this same strict -n + != null form (#296).
  [ -n "$id" ] && [ "$id" != null ] || { say "model ${2} did not resolve on ${1} — deleted mid-run, or the engine does not advertise it?"; exit 1; }
  printf -v "$3" '%s' "$id"
}

patch_model() { # id json
  api PATCH "/api/admin/models/$1" _api_drop "$2"
}

ensure_user() { # username out_var -> id into $out_var via printf -v (#287)
  local name=$1 out=$2 id body
  api GET /api/admin/users body
  id=$(printf '%s' "$body" | jq -r --arg u "$name" '.users[] | select(.username==$u) | .id')
  # Strict null-refusal guard (#305, the != null half of the :134/:204
  # lineage; add_backend's existing-row branch is the structural twin):
  # the -n leg OMITTED ON PURPOSE — empty legitimately means "row absent,
  # create below". A present-but-null .id rides through jq -r as the
  # LITERAL "null", passes the bare [ -z ] test below, and says "exists
  # (#null)" — the audit-trail lie #296/#297 closed elsewhere. Chosen
  # OVER the // empty source-fold: folding collapses "absent" (legal →
  # create) into "present-but-broken" and delegates the refusal to a
  # server-side conflict, masking the cause. User ids feed NO URL here
  # (#305 proved the boundedness) — they ride printf -v into the
  # --argjson allowlists, whose strict gates stay belt-and-braces.
  [ "$id" != null ] || { say "user ${name}: existing row carries no id — refusing to pass a null-shaped id downstream"; exit 1; }
  if [ -z "$id" ]; then
    api POST /api/admin/users _api_drop \
      "$(jq -nc --arg u "$name" '{username:$u,display_name:$u,password:"demo-user-pass-1",role:"user"}')"
    api GET /api/admin/users body
    id=$(printf '%s' "$body" | jq -r --arg u "$name" '.users[] | select(.username==$u) | .id')
    # Validate in the main shell right after the re-read: an empty id here
    # used to flow into later jq --argjson bodies (#287, B.101 residual class).
    [ -n "$id" ] && [ "$id" != null ] || { say "user ${name}: create+re-read answer carried no id"; exit 1; }
    say "user ${name} created (#${id})"
  else
    say "user ${name} exists (#${id})"
  fi
  printf -v "$out" '%s' "$id"
}

# ---- backends + sync --------------------------------------------------------
# Direct-context calls (#287): ids arrive via printf -v, never a $( ) capture.
add_backend demo-box-a "http://127.0.0.1:${MOCK_PORT_A}" BOX_A
add_backend demo-box-b "http://127.0.0.1:${MOCK_PORT_B}" BOX_B
sync_models "$BOX_A" demo-box-a "${MODELS_A[@]}"
sync_models "$BOX_B" demo-box-b "${MODELS_B[@]}"
say "models synced"

# ---- users ------------------------------------------------------------------
ensure_user alice ALICE
ensure_user bob BOB
ensure_user carol CAROL

# ---- the group: pool the duplicate-name pair --------------------------------
GROUP_NAME=qwen3-coder-pool
model_id demo-box-a qwen3-coder-32b QWEN_A
model_id demo-box-b qwen3-coder-32b QWEN_B
# The members PATCH below feeds these ids to jq --argjson: an unresolved row
# (sync asserted them minutes ago — an out-of-band delete is the likely
# cause) would hand jq an EMPTY string and die with a raw parse error plus
# api()'s generic "empty body" complaint, naming neither model (#253).
# Strict form (#296): -n alone admits the literal string null — model_id now
# refuses null at the source, and the consumer-side gates stay strict anyway.
[ -n "$QWEN_A" ] && [ "$QWEN_A" != null ] && [ -n "$QWEN_B" ] && [ "$QWEN_B" != null ] || { say "group members: qwen3-coder-32b did not resolve on demo-box-a/demo-box-b — deleted mid-run?"; exit 1; }
# GROUP_LIST, NOT GROUPS: bash predefines GROUPS as its group-id ARRAY, and
# printf -v into an array name fails rc=1 — a silent set -e death (#287 dry run).
api GET /api/admin/groups GROUP_LIST
GID=$(printf '%s' "$GROUP_LIST" | jq -r --arg g "$GROUP_NAME" '.groups[] | select(.name==$g) | .id')
# Same strict null-refusal guard as add_backend's existing-row branch (#297):
# the literal "null" from a present-but-null .id passes the bare [ -z ] test
# below, prints "exists (#null)" and PATCHes /api/admin/groups/${GID} twice.
# Empty stays legal — it means "group absent, create below" (whose answer is
# re-validated strictly right under it).
[ "$GID" != null ] || { say "group ${GROUP_NAME}: existing row carries no id — refusing to patch a null-shaped URL"; exit 1; }
if [ -z "$GID" ]; then
  api POST /api/admin/groups GROUP_LIST "$(jq -nc --arg g "$GROUP_NAME" '{name:$g}')"
  GID=$(printf '%s' "$GROUP_LIST" | jq -r '.id')
  [ -n "$GID" ] && [ "$GID" != null ] || { say "group ${GROUP_NAME}: create answer carried no id"; exit 1; }
  say "group ${GROUP_NAME} created (#${GID})"
else
  say "group ${GROUP_NAME} exists (#${GID})"
fi
# Members first (weights explicit so the demo does not depend on bench
# data), then enable — an empty group cannot be enabled, so order matters.
api PATCH "/api/admin/groups/${GID}" _api_drop \
  "$(jq -nc --argjson a "$QWEN_A" --argjson b "$QWEN_B" \
    '{members:[{model_id:$a,weight:40,position:0},{model_id:$b,weight:25,position:1}]}')"
api PATCH "/api/admin/groups/${GID}" _api_drop '{"enabled":true}'
say "group ${GROUP_NAME} pools #${QWEN_A} + #${QWEN_B} and is enabled"

# ---- prices / context / speeds on a few rows --------------------------------
# Prices are micro-currency per 1M: 200000 = 0.2 per 1M.
patch_model "$QWEN_A" '{"price_in":500000,"price_out":2000000,"context_length":32768,"bench_tok_per_s":18.2,"bench_pp_tok_per_s":620,"concurrency_limit":2}'
patch_model "$QWEN_B" '{"price_in":450000,"price_out":1800000,"context_length":32768,"bench_tok_per_s":21.0,"bench_pp_tok_per_s":700,"concurrency_limit":3}'
model_id demo-box-a llama-3.1-8b-instruct LLAMA
# Row-id gates, strict form (#296): model_id refuses empty/null itself now and
# each consumer keeps its own named gate — belt AND braces, ONE idiom, so no
# resolved id (LLAMA patches twice below) ever reaches a URL unguarded.
[ -n "$LLAMA" ] && [ "$LLAMA" != null ] || { say "llama-3.1-8b-instruct: row id did not resolve — deleted mid-run?"; exit 1; }
patch_model "$LLAMA" '{"price_in":200000,"price_out":600000,"context_length":131072,"bench_tok_per_s":42.5,"bench_pp_tok_per_s":900}'
model_id demo-box-a gemma-3-27b-it-instruct-vision-multilingual-finetune-merged-export-v3 GEMMA
[ -n "$GEMMA" ] && [ "$GEMMA" != null ] || { say "gemma-3-27b: row id did not resolve — deleted mid-run?"; exit 1; }
patch_model "$GEMMA" '{"price_in":100000,"price_out":300000,"context_length":131072,"busy_threshold_pct":90}'
model_id demo-box-a solar-pro-preview SOLAR
[ -n "$SOLAR" ] && [ "$SOLAR" != null ] || { say "solar-pro-preview: row id did not resolve — deleted mid-run?"; exit 1; }
patch_model "$SOLAR" '{"enabled":false}'
say "prices, contexts and speeds set; solar-pro-preview disabled"

# ---- a user allowlist on one model ------------------------------------------
model_id demo-box-a command-r-plus CMDR
[ -n "$CMDR" ] && [ "$CMDR" != null ] || { say "command-r-plus: row id did not resolve — deleted mid-run?"; exit 1; }
# The named-guard funnel for the --argjson ids below — the B.101 sibling
# residual this ticket closes (#287): an unresolved user id would hand jq an
# EMPTY string and die with a raw parse error plus api()'s generic "empty
# body" complaint, naming neither user. Reachability is lower than the qwen
# path (ensure_user created these moments ago; an out-of-band delete is the
# likely cause), which is exactly why the message has to be honest when it
# fires — same funnel as the group-members guard above (#253).
[ -n "$ALICE" ] && [ "$ALICE" != null ] && [ -n "$BOB" ] && [ "$BOB" != null ] || { say "allowlist: alice/bob user ids did not resolve — deleted mid-run?"; exit 1; }
patch_model "$CMDR" "$(jq -nc --argjson a "$ALICE" --argjson b "$BOB" \
  '{fed_visibility:"allowlist",fed_user_ids:[$a,$b],price_in:300000,price_out:1200000,context_length:204800}')"
say "command-r-plus shared with alice+bob only"

# ---- fast-pass users on one model -------------------------------------------
# concurrency_limit is the queue the fast-pass jumps, so arm it first;
# fastpass_limit stays unset (0 = dynamic off) — it may not exceed the gate.
# LLAMA here is the SAME value strict-gated at its resolution above (#296) —
# one gate per resolved id, not per use.
patch_model "$LLAMA" '{"concurrency_limit":4}'
# B.101 sibling residual (#287), same funnel as the allowlist guard above.
[ -n "$CAROL" ] && [ "$CAROL" != null ] || { say "fastpass: carol user id did not resolve — deleted mid-run?"; exit 1; }
patch_model "$LLAMA" "$(jq -nc --argjson c "$CAROL" \
  '{fastpass_mode:"allowlist",fastpass_user_ids:[$c]}')"
say "llama-3.1-8b-instruct fast-passes carol"

say "done — open ${RELAY_URL} → Model catalog"
