#!/usr/bin/env bash
# Shared helpers for hack/spike scripts: pass/fail reporting for check-*.sh
# assertions, a polling helper, and an exec-into-client-pod helper.
# SPIKE_FAILED is read by the sourcing scripts, not here.
# shellcheck disable=SC2034
set -uo pipefail

CLUSTER_NAME="${CLUSTER_NAME:-hail-spike}"
KUBECTL_CONTEXT="${KUBECTL_CONTEXT:-kind-${CLUSTER_NAME}}"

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

# detect_kind_provider
# Honors a caller-set KIND_EXPERIMENTAL_PROVIDER as-is (e.g. set by the
# Makefile or a CI environment). Otherwise auto-detects: if the `docker` CLI
# on this host is actually talking to a podman machine's Docker-compatible
# socket (common on macOS podman setups), kind's default "docker" provider
# fails to create nodes ("requires setting systemd property Delegate=yes"),
# so select the podman provider instead. Plain Docker hosts are left on
# kind's default. Exports KIND_EXPERIMENTAL_PROVIDER and sets CONTAINER_CLI
# to whichever CLI that provider actually drives, for callers that need to
# inspect kind's node containers directly.
detect_kind_provider() {
  if [[ -z "${KIND_EXPERIMENTAL_PROVIDER:-}" ]]; then
    # Capture into a variable rather than piping into grep: under
    # `pipefail`, `docker version | grep -q ...` can make the pipeline exit
    # non-zero even on a match, because grep -q can exit (and close its
    # stdin) before `docker version` finishes writing, which kills docker
    # with SIGPIPE and pipefail reports that exit status instead.
    local docker_info
    docker_info="$(docker version 2>/dev/null || true)"
    if [[ "$docker_info" == *"Podman Engine"* ]]; then
      KIND_EXPERIMENTAL_PROVIDER=podman
    fi
  fi
  export KIND_EXPERIMENTAL_PROVIDER
  if [[ "${KIND_EXPERIMENTAL_PROVIDER:-}" == "podman" ]]; then
    CONTAINER_CLI=podman
  else
    CONTAINER_CLI=docker
  fi
}
