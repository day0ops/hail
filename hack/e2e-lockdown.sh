#!/usr/bin/env bash
# Runs `make e2e` and `make e2e-ui` under the zero-trust lock-down: advances
# zero-trust to step 2 through ops-api, runs both suites with
# HAIL_LOCKDOWN=1, under which they skip the tests that would change
# scenario state, and always reverts zero-trust on exit.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
# shellcheck source=hack/lib.sh
source "$SCRIPT_DIR/lib.sh"
require_target
CONTEXT="$KUBE_CONTEXT"

body="$(mktemp)"

# zero_trust ACTION runs POST /scenarios/zero-trust/ACTION, leaving the
# scenario's state in $body.
zero_trust() {
  local status
  status="$(ops_api_request POST "/scenarios/zero-trust/$1" "$body")"
  if [[ "$status" != "200" ]]; then
    echo "ERROR: zero-trust $1 failed with HTTP $status:" >&2
    cat "$body" >&2
    echo >&2
    return 1
  fi
}

# wait_waypoints_settled waits until no waypoint still drains filter chains
# from before the lock-down. Envoy closes the connections left on a draining
# chain when its 5 s drain ends, and a request sent on one at that moment
# fails, so the suites start only once that is over.
wait_waypoints_settled() {
  local deadline=$((SECONDS + 120)) draining ns pod n
  while :; do
    draining=""
    while read -r ns pod; do
      n="$(kubectl --context "$CONTEXT" -n "$ns" exec "$pod" -- pilot-agent request GET stats 2>/dev/null |
        sed -n 's/^listener_manager\.total_filter_chains_draining: //p')"
      [[ "$n" == "0" ]] || draining+=" $ns/$pod ($n)"
    done < <(kubectl --context "$CONTEXT" get pods -A -l gateway.istio.io/managed=istio.io-mesh-controller \
      -o jsonpath='{range .items[*]}{.metadata.namespace} {.metadata.name}{"\n"}{end}')
    [[ -z "$draining" ]] && return 0
    if ((SECONDS > deadline)); then
      echo "ERROR: waypoints still draining after 120s:$draining" >&2
      return 1
    fi
    sleep 2
  done
}

on_exit() {
  local rc=$?
  echo "Reverting zero-trust..."
  zero_trust revert || rc=1
  rm -f "$body"
  exit "$rc"
}
trap on_exit EXIT

echo "Locking down (zero-trust step 2)..."
zero_trust revert
zero_trust next
zero_trust next
if ! grep -Eq '"currentStep":[[:space:]]*2[,}]' "$body"; then
  echo "ERROR: zero-trust is not at step 2:" >&2
  cat "$body" >&2
  exit 1
fi

echo "Waiting for the waypoints to drain the open config..."
wait_waypoints_settled

cd "$REPO_ROOT"
HAIL_LOCKDOWN=1 make e2e
HAIL_LOCKDOWN=1 make e2e-ui
