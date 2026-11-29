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
cleanup() {
  local rc=$?
  for pid in "${MOCK_PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
  exit $rc
}
trap cleanup EXIT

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
TOKEN=$(curl -fsS -X POST "${RELAY_URL}/api/auth/login" \
  -H 'Content-Type: application/json' \
  -d "$(jq -nc --arg u "$ADMIN_USER" --arg p "$ADMIN_PASS" '{username:$u,password:$p}')" \
  | jq -r .token)
[ -n "$TOKEN" ] && [ "$TOKEN" != null ] || { say "login failed for ${ADMIN_USER}"; exit 1; }
say "logged in to ${RELAY_URL}"

api() { # api METHOD PATH [JSON_BODY]
  local method=$1 path=$2 body=${3-}
  if [ -n "$body" ]; then
    curl -fsS -X "$method" "${RELAY_URL}${path}" \
      -H "Authorization: Bearer ${TOKEN}" -H 'Content-Type: application/json' -d "$body"
  else
    curl -fsS -X "$method" "${RELAY_URL}${path}" -H "Authorization: Bearer ${TOKEN}"
  fi
}

backend_id() { # name -> id ("" when absent)
  api GET /api/admin/backends | jq -r --arg n "$1" '.backends[] | select(.name==$n) | .id'
}

add_backend() { # name url -> id
  local name=$1 url=$2 id
  id=$(backend_id "$name")
  if [ -n "$id" ]; then
    say "backend ${name} exists (#${id})"
  else
    id=$(api POST /api/admin/backends \
      "$(jq -nc --arg n "$name" --arg u "$url" '{name:$n,base_url:$u}')" | jq -r .id)
    say "backend ${name} created (#${id})"
  fi
  printf '%s' "$id"
}

sync_models() { # backend_id model_id... (server skips existing names)
  local id=$1
  shift
  local list
  list=$(printf '%s\n' "$@" | jq -Rn '[inputs]')
  api POST "/api/admin/backends/${id}/models" "$(jq -nc --argjson m "$list" '{model_ids:$m}')" >/dev/null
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
sync_models "$BOX_A" "${MODELS_A[@]}"
sync_models "$BOX_B" "${MODELS_B[@]}"
say "models synced"

# ---- users ------------------------------------------------------------------
ALICE=$(ensure_user alice)
BOB=$(ensure_user bob)
CAROL=$(ensure_user carol)

# ---- the group: pool the duplicate-name pair --------------------------------
GROUP_NAME=qwen3-coder-pool
QWEN_A=$(model_id demo-box-a qwen3-coder-32b)
QWEN_B=$(model_id demo-box-b qwen3-coder-32b)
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
