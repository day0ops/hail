#!/usr/bin/env bash
# Shared helpers for hack/spike scripts: pass/fail reporting for check-*.sh
# assertions, a polling helper, and an exec-into-client-pod helper.
# SPIKE_FAILED is read by the sourcing scripts, not here.
# shellcheck disable=SC2034
set -uo pipefail

CLUSTER_NAME="${CLUSTER_NAME:-hail-spike}"
KUBECTL_CONTEXT="${KUBECTL_CONTEXT:-kind-${CLUSTER_NAME}}"

# shellcheck source=hack/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/../lib.sh"

# Tracks whether any assertion in the current script has failed, so the
# script can exit non-zero after reporting every PASS/FAIL line.
SPIKE_FAILED=0

pass() {
  echo "PASS: $1"
}

fail() {
  echo "FAIL: $1"
  SPIKE_FAILED=1
}

# wait_for <timeout_s> <cmd...>
# Re-runs <cmd...> until it exits 0, or returns its last exit code once
# <timeout_s> seconds have elapsed.
wait_for() {
  local timeout_s="$1"; shift
  local deadline=$(( $(date +%s) + timeout_s ))
  local rc
  while true; do
    "$@" && return 0
    rc=$?
    if (( $(date +%s) >= deadline )); then
      return "$rc"
    fi
    sleep 2
  done
}

# in_client <ns> <cmd...>
# Execs <cmd...> inside the "curl" client pod (label app=curl) of namespace <ns>.
in_client() {
  local ns="$1"; shift
  local pod
  pod=$(kubectl --context "$KUBECTL_CONTEXT" -n "$ns" get pods -l app=curl -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)
  if [[ -z "$pod" ]]; then
    echo "in_client: no curl client pod (label app=curl) found in namespace $ns" >&2
    return 1
  fi
  kubectl --context "$KUBECTL_CONTEXT" -n "$ns" exec "$pod" -- "$@"
}
