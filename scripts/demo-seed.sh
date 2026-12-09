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

# api METHOD PATH [JSON_BODY] — prints the response body on stdout; any
# non-2xx (or transport failure) prints status + body to stderr and aborts.
# The old `curl -fsS` shape threw every validation message away and died
# with exit 22 under set -e, so a rejected PATCH gave no clue which call or
# why; and an empty $3 — exactly what a failed $(jq ...) substitution
# produces — silently downgraded to a bodyless request (#137, reusing
# e2e-federation.sh's req shape).
api() {
  local method=$1 path=$2 body=${3-} r code
  case "$method" in
    POST|PATCH|PUT)
      [ -n "$body" ] || { say "api: $method $path called with an empty body (failed jq substitution?)"; exit 1; }
      ;;
  esac
  local args=(-sS -m 25 -X "$method" -H "Authorization: Bearer ${TOKEN}" \
    -H 'Content-Type: application/json' -w '\n%{http_code}')
  # if-form, not `[ -n ] && ...`: a false test as the last command of the
  # function body would trip set -e on every bodyless GET.
  if [ -n "$body" ]; then args+=(--data "$body"); fi
  r=$(curl "${args[@]}" "${RELAY_URL}${path}") || { say "api: transport failure: $method $path"; exit 1; }
  code=${r##*$'\n'}
  case "$code" in
    2??) printf '%s' "${r%$'\n'*}" ;;
    *)
      say "api: $method $path → HTTP $code: $(printf '%s' "${r%$'\n'*}" | head -c 300)"
      exit 1
      ;;
  esac
}

backend_id() { # name -> id ("" when absent)
  api GET /api/admin/backends | jq -r --arg n "$1" '.backends[] | select(.name==$n) | .id'
}

add_backend() { # name url -> id
  local name=$1 url=$2 id
  id=$(backend_id "$name")
  if [ -n "$id" ]; then
    # Re-point the existing row at THIS run's engine (#137): a re-run with
    # different MOCK_PORT_* (or a backend left behind by an earlier run)
    # must not keep syncing from a dead or hijacked old port.
    api PATCH "/api/admin/backends/${id}" "$(jq -nc --arg u "$url" '{base_url:$u}')" >/dev/null
    say "backend ${name} exists (#${id}), base_url re-pointed to ${url}"
  else
    id=$(api POST /api/admin/backends \
      "$(jq -nc --arg n "$name" --arg u "$url" '{name:$n,base_url:$u}')" | jq -r .id)
    say "backend ${name} created (#${id})"
  fi
  printf '%s' "$id"
}

sync_models() { # backend_id backend_name model_id... (server skips existing names)
  local id=$1 bname=$2
  shift 2
  local list resp created m
  list=$(printf '%s\n' "$@" | jq -Rn '[inputs]')
  resp=$(api POST "/api/admin/backends/${id}/models" "$(jq -nc --argjson m "$list" '{model_ids:$m}')")
  # The sync answers 201 {"created":[...]} and silently SKIPS ids already
  # present — throwing the body away made "created 7" and "created nothing
  # because the engine advertises different names" indistinguishable
  # (#137). Report the count, then assert every requested name resolves so
  # the error names the backend/model that is missing.
  created=$(printf '%s' "$resp" | jq -r '.created | length' 2>/dev/null || echo '?')
  say "backend ${bname}: sync created ${created} new row(s)"
  for m in "$@"; do
    if [ -z "$(model_id "$bname" "$m")" ]; then
      say "model ${m} did not resolve on ${bname} after sync — the engine does not advertise it?"
      exit 1
    fi
  done
}

model_id() { # backend_name model_name -> id
  api GET /api/admin/models \
    | jq -r --arg b "$1" --arg n "$2" '.models[] | select(.backend_name==$b and .name==$n) | .id'
}

patch_model() { # id json
  api PATCH "/api/admin/models/$1" "$2" >/dev/null
}

ensure_user() { # username -> id
  local name=$1 id
  id=$(api GET /api/admin/users | jq -r --arg u "$name" '.users[] | select(.username==$u) | .id')
  if [ -z "$id" ]; then
    api POST /api/admin/users \
      "$(jq -nc --arg u "$name" '{username:$u,display_name:$u,password:"demo-user-pass-1",role:"user"}')" >/dev/null
    id=$(api GET /api/admin/users | jq -r --arg u "$name" '.users[] | select(.username==$u) | .id')
    say "user ${name} created (#${id})"
  else
    say "user ${name} exists (#${id})"
  fi
  printf '%s' "$id"
}

# ---- backends + sync --------------------------------------------------------
BOX_A=$(add_backend demo-box-a "http://127.0.0.1:${MOCK_PORT_A}")
BOX_B=$(add_backend demo-box-b "http://127.0.0.1:${MOCK_PORT_B}")
sync_models "$BOX_A" demo-box-a "${MODELS_A[@]}"
sync_models "$BOX_B" demo-box-b "${MODELS_B[@]}"
say "models synced"

# ---- users ------------------------------------------------------------------
ALICE=$(ensure_user alice)
BOB=$(ensure_user bob)
CAROL=$(ensure_user carol)

# ---- the group: pool the duplicate-name pair --------------------------------
GROUP_NAME=qwen3-coder-pool
QWEN_A=$(model_id demo-box-a qwen3-coder-32b)
QWEN_B=$(model_id demo-box-b qwen3-coder-32b)
# The members PATCH below feeds these ids to jq --argjson: an unresolved row
# (sync asserted them minutes ago — an out-of-band delete is the likely
# cause) would hand jq an EMPTY string and die with a raw parse error plus
# api()'s generic "empty body" complaint, naming neither model (#253).
[ -n "$QWEN_A" ] && [ -n "$QWEN_B" ] || { say "group members: qwen3-coder-32b did not resolve on demo-box-a/demo-box-b — deleted mid-run?"; exit 1; }
GID=$(api GET /api/admin/groups | jq -r --arg g "$GROUP_NAME" '.groups[] | select(.name==$g) | .id')
if [ -z "$GID" ]; then
  GID=$(api POST /api/admin/groups "$(jq -nc --arg g "$GROUP_NAME" '{name:$g}')" | jq -r .id)
  say "group ${GROUP_NAME} created (#${GID})"
else
  say "group ${GROUP_NAME} exists (#${GID})"
fi
# Members first (weights explicit so the demo does not depend on bench
# data), then enable — an empty group cannot be enabled, so order matters.
api PATCH "/api/admin/groups/${GID}" \
  "$(jq -nc --argjson a "$QWEN_A" --argjson b "$QWEN_B" \
    '{members:[{model_id:$a,weight:40,position:0},{model_id:$b,weight:25,position:1}]}')" >/dev/null
api PATCH "/api/admin/groups/${GID}" '{"enabled":true}' >/dev/null
say "group ${GROUP_NAME} pools #${QWEN_A} + #${QWEN_B} and is enabled"

# ---- prices / context / speeds on a few rows --------------------------------
# Prices are micro-currency per 1M: 200000 = 0.2 per 1M.
patch_model "$QWEN_A" '{"price_in":500000,"price_out":2000000,"context_length":32768,"bench_tok_per_s":18.2,"bench_pp_tok_per_s":620,"concurrency_limit":2}'
patch_model "$QWEN_B" '{"price_in":450000,"price_out":1800000,"context_length":32768,"bench_tok_per_s":21.0,"bench_pp_tok_per_s":700,"concurrency_limit":3}'
LLAMA=$(model_id demo-box-a llama-3.1-8b-instruct)
patch_model "$LLAMA" '{"price_in":200000,"price_out":600000,"context_length":131072,"bench_tok_per_s":42.5,"bench_pp_tok_per_s":900}'
GEMMA=$(model_id demo-box-a gemma-3-27b-it-instruct-vision-multilingual-finetune-merged-export-v3)
patch_model "$GEMMA" '{"price_in":100000,"price_out":300000,"context_length":131072,"busy_threshold_pct":90}'
SOLAR=$(model_id demo-box-a solar-pro-preview)
patch_model "$SOLAR" '{"enabled":false}'
say "prices, contexts and speeds set; solar-pro-preview disabled"

# ---- a user allowlist on one model ------------------------------------------
CMDR=$(model_id demo-box-a command-r-plus)
patch_model "$CMDR" "$(jq -nc --argjson a "$ALICE" --argjson b "$BOB" \
  '{fed_visibility:"allowlist",fed_user_ids:[$a,$b],price_in:300000,price_out:1200000,context_length:204800}')"
say "command-r-plus shared with alice+bob only"

# ---- fast-pass users on one model -------------------------------------------
# concurrency_limit is the queue the fast-pass jumps, so arm it first;
# fastpass_limit stays unset (0 = dynamic off) — it may not exceed the gate.
patch_model "$LLAMA" '{"concurrency_limit":4}'
patch_model "$LLAMA" "$(jq -nc --argjson c "$CAROL" \
  '{fastpass_mode:"allowlist",fastpass_user_ids:[$c]}')"
say "llama-3.1-8b-instruct fast-passes carol"

say "done — open ${RELAY_URL} → Model catalog"
