#!/usr/bin/env bash
# Runs the E2E suite (tests/e2e) against a local API and sync worker backed by a real
# MongoDB and a real Redis. It is the proof that the suite follows the current API
# contract: every test runs, none is skipped.
#
#   just start-deps            # MongoDB on 27017 and Redis on 6379
#   ./scripts/run_e2e_local.sh # or: just test-e2e-local
#
# What it does:
#   1. builds the API (cmd/api) and the sync worker (cmd/sync) and starts them with an
#      explicit environment (env -i), so nothing from a developer's .env or shell can
#      point them at a real provider: WhatsApp, SMS (SFMC), Salesforce, Data Relay and the
#      MCP server are off or unset. That is also why the suite may send a verification
#      code here (TEST_ALLOW_OTP_DISPATCH=true) and not against a deployed API.
#   2. runs the suite twice, in strict mode (E2E_REQUIRE_AUTH=true: a missing setting
#      fails instead of skipping): as the citizen of E2E_CPF and as the admin service
#      account of the staging deploy (client rmi-tests, role rmi-admin).
#   3. fails when any test was skipped.
#
# The API does not verify the JWT signature (Istio does, in front of it) and only reads
# its claims, so the tokens are minted here, unsigned, for the local API only.
#
# Settings (all optional): E2E_MONGODB_URI (mongodb://localhost:27017), E2E_MONGODB_DATABASE
# (rmi_e2e, never the MONGODB_DATABASE of the environment), E2E_REDIS_URI (localhost:6379),
# E2E_PORT (18080), E2E_CPF (a synthetic CPF with a valid check digit).
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

MONGODB_URI="${E2E_MONGODB_URI:-mongodb://localhost:27017}"
MONGODB_DATABASE="${E2E_MONGODB_DATABASE:-rmi_e2e}"
REDIS_URI="${E2E_REDIS_URI:-localhost:6379}"
PORT="${E2E_PORT:-18080}"
CPF="${E2E_CPF:-11144477735}"
BASE_URL="http://127.0.0.1:${PORT}/v1"

for tool in go curl; do
  command -v "$tool" >/dev/null || { echo "run_e2e_local: $tool not found" >&2; exit 1; }
done

work="$(mktemp -d)"
pids=()

cleanup() {
  status=$?
  for pid in "${pids[@]:-}"; do
    [ -n "$pid" ] && kill "$pid" 2>/dev/null || true
  done
  wait 2>/dev/null || true
  if [ "$status" -ne 0 ]; then
    for log in api sync; do
      if [ -s "$work/$log.log" ]; then
        echo "---- last lines of the $log log ----" >&2
        tail -n 40 "$work/$log.log" >&2
      fi
    done
  fi
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# The environment of the API and of the worker. The collection names are the ones of
# the PR Quality Gate unit tests; the providers are off or unset.
service_env=(
  "MONGODB_URI=$MONGODB_URI"
  "MONGODB_DATABASE=$MONGODB_DATABASE"
  "MONGODB_CITIZEN_COLLECTION=citizens"
  "MONGODB_SELF_DECLARED_COLLECTION=self_declared"
  "MONGODB_PHONE_MAPPING_COLLECTION=phone_mapping"
  "MONGODB_OPT_IN_HISTORY_COLLECTION=opt_in_history"
  "MONGODB_AUDIT_LOG_COLLECTION=audit_logs"
  "MONGODB_BETA_GROUPS_COLLECTION=beta_groups"
  "MONGODB_WHATSAPP_MEMORY_COLLECTION=whatsapp_memory"
  "MONGODB_AVATARS_COLLECTION=avatars"
  "MONGODB_MAINTENANCE_REQUEST_COLLECTION=maintenance_requests"
  "MONGODB_LEGAL_ENTITY_COLLECTION=legal_entities"
  "MONGODB_CHAT_MEMORY_COLLECTION=chat_memory"
  "MONGODB_CNAE_COLLECTION=cnae"
  "MONGODB_DEPARTMENT_COLLECTION=departments"
  "MONGODB_PET_COLLECTION=pets"
  "MONGODB_PETS_SELF_REGISTERED_COLLECTION=pets_self_registered"
  "REDIS_URI=$REDIS_URI"
  "PORT=$PORT"
  "METRICS_PORT=0"
  "CF_LOOKUP_ENABLED=false"
  "WHATSAPP_ENABLED=false"
  "SFMC_ENABLED=false"
  "MCP_SERVER_URL=http://127.0.0.1:9"
  "MCP_AUTH_TOKEN=unused"
  "WHATSAPP_API_BASE_URL=http://127.0.0.1:9"
  "WHATSAPP_API_USERNAME=unused"
  "WHATSAPP_API_PASSWORD=unused"
  "WHATSAPP_CAMPAIGN_NAME=unused"
  "WHATSAPP_COST_CENTER_ID=1"
  "WHATSAPP_HSM_ID=1"
)

echo "==> Building the API and the sync worker"
go build -o "$work/rmi-api" ./cmd/api
go build -o "$work/rmi-sync" ./cmd/sync

echo "==> Starting them against $MONGODB_URI (database $MONGODB_DATABASE) and $REDIS_URI"
env -i "${service_env[@]}" "$work/rmi-api" >"$work/api.log" 2>&1 &
pids+=("$!")
env -i "${service_env[@]}" "$work/rmi-sync" >"$work/sync.log" 2>&1 &
pids+=("$!")

ready=""
for _ in $(seq 1 60); do
  for pid in "${pids[@]}"; do
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "run_e2e_local: a service exited before the API was healthy" >&2
      exit 1
    fi
  done
  if curl -fsS -o /dev/null "$BASE_URL/health" 2>/dev/null; then
    ready=1
    break
  fi
  sleep 1
done
[ -n "$ready" ] || { echo "run_e2e_local: the API was not healthy after 60 s" >&2; exit 1; }

b64url() { base64 | tr -d '\n=' | tr '+/' '-_'; }

# mint_token <claims JSON>: an unsigned JWT ("alg": "none") carrying the claims.
mint_token() {
  printf '%s.%s.' \
    "$(printf '%s' '{"alg":"none","typ":"JWT"}' | b64url)" \
    "$(printf '%s' "$1" | b64url)"
}

citizen_token="$(mint_token "{\"sub\":\"e2e-citizen\",\"preferred_username\":\"$CPF\",\"name\":\"Cidadao E2E\"}")"
admin_token="$(mint_token '{"sub":"e2e-service-account","azp":"rmi-tests","client_id":"rmi-tests","preferred_username":"service-account-rmi-tests","realm_access":{"roles":["rmi-admin"]}}')"

# run_suite <name> <token>: the citizen runs first, which also creates the citizen the
# admin run reads (GET /citizen/{cpf} creates the record of the citizen's own CPF).
run_suite() {
  local name="$1" token="$2" log="$work/e2e-$1.log"
  echo "==> E2E as $name"
  TEST_BASE_URL="$BASE_URL" \
    TEST_BEARER_TOKEN="$token" \
    TEST_CPF="$CPF" \
    E2E_REQUIRE_AUTH=true \
    TEST_ALLOW_OTP_DISPATCH=true \
    go test -v -count=1 -timeout 5m ./tests/e2e/... 2>&1 | tee "$log"
  if grep -qE -- '--- SKIP' "$log"; then
    echo "run_e2e_local: tests were skipped as $name; the suite must run whole" >&2
    exit 1
  fi
}

run_suite citizen "$citizen_token"
run_suite admin "$admin_token"

echo "==> E2E passed as the citizen and as the admin service account, with no test skipped"
