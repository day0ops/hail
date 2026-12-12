#!/usr/bin/env bash
# Asserts item 8 of the spike gate: Solo Enterprise for kgateway's per-rider
# (JWT `sub`, mapped to x-rider-id) rate limit on /echo, 5 req/s.
#
# Opt-in: needs SOLO_LICENSE_KEY and SPIKE_ENTERPRISE=1, otherwise SKIPs
# without touching the cluster. The enterprise CRDs must replace the OSS
# kgateway-crds release in place (same release name and namespace, per Solo's
# migration docs), a one-way change that cleanup does not revert. Recover with
# `make spike-down spike-up`. Written against the 2.4.x docs and never run
# against a licensed cluster, so expect to debug a first run.
#
# Never prints or logs SOLO_LICENSE_KEY.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"

if [[ -z "${SOLO_LICENSE_KEY:-}" || "${SPIKE_ENTERPRISE:-}" != "1" ]]; then
  echo "SKIP: item 8 (enterprise rate limit) needs SOLO_LICENSE_KEY and SPIKE_ENTERPRISE=1; it replaces the shared kgateway CRDs with the enterprise ones, a one-way change recovered only by 'make spike-down spike-up'"
  exit 0
fi

# shellcheck disable=SC1091
source "$REPO_ROOT/deploy/platform/versions.env"

KCTX=(--context "$KUBECTL_CONTEXT")
WORKDIR="$(mktemp -d)"
JWTGEN="$SCRIPT_DIR/../../bin/jwtgen"
CP_NAMESPACE="spike-enterprise-cp"
GW_URL="http://spike-gw-enterprise.spike-enterprise.svc.cluster.local"

if [[ ! -x "$JWTGEN" ]]; then
  echo "error: $JWTGEN not found or not executable; run hack/spike/images.sh (or make spike-workloads) first" >&2
  exit 1
fi

cleanup() {
  local ok=0
  kubectl "${KCTX[@]}" delete -f "$SCRIPT_DIR/manifests/ratelimit-enterprise.yaml" --ignore-not-found >/dev/null 2>&1 || ok=1
  # The control-plane chart and its license Secret live in their own
  # namespace, so both go away with it. The kgateway-crds release can't be
  # reverted (see the header).
  helm uninstall enterprise-kgateway -n "$CP_NAMESPACE" --kube-context "$KUBECTL_CONTEXT" >/dev/null 2>&1 || true
  kubectl "${KCTX[@]}" delete namespace "$CP_NAMESPACE" --ignore-not-found --wait --timeout=60s >/dev/null 2>&1 || ok=1
  rm -rf "$WORKDIR"
  if (( ok != 0 )); then
    echo "warning: cleanup failed to delete one or more ratelimit-enterprise resources" >&2
  fi
}
trap cleanup EXIT

# -------------------- wait out any leftover run --------------------
kubectl "${KCTX[@]}" delete namespace spike-enterprise --ignore-not-found >/dev/null 2>&1
namespace_gone() {
  ! kubectl "${KCTX[@]}" get namespace spike-enterprise -o name 2>/dev/null | grep -q .
}
if ! wait_for 30 namespace_gone; then
  fail "spike-enterprise namespace from an earlier run was still present after 30s"
  exit "$SPIKE_FAILED"
fi

# -------------------- install the enterprise CRDs (required name/namespace) --------------------
# Must be release "kgateway-crds" in kgateway-system to upgrade the OSS
# release in place; any other name makes Helm see a conflicting release.
echo "warning: replacing the OSS kgateway CRDs with enterprise-kgateway-crds $ENTERPRISE_KGATEWAY_VERSION; recover with 'make spike-down spike-up'" >&2
if ! helm_out=$(helm upgrade --install kgateway-crds \
  oci://us-docker.pkg.dev/solo-public/enterprise-kgateway/charts/enterprise-kgateway-crds \
  --version "$ENTERPRISE_KGATEWAY_VERSION" \
  --namespace kgateway-system \
  --kube-context "$KUBECTL_CONTEXT" 2>&1); then
  echo "error: helm install of enterprise-kgateway-crds failed:" >&2
  echo "$helm_out" >&2
  exit 1
fi

# -------------------- install the enterprise-kgateway control plane --------------------
# Its own namespace, separate from kgateway-system's OSS control plane (the
# docs permit any namespace here; this just keeps the two Deployments apart).
# The license is passed as a Secret built from a short-lived temp file, never
# as a --set/--set-string value, so $SOLO_LICENSE_KEY never appears in this
# script's own output or in `ps` argv for the helm/kubectl processes.
kubectl "${KCTX[@]}" create namespace "$CP_NAMESPACE" --dry-run=client -o yaml | kubectl "${KCTX[@]}" apply -f - >/dev/null

license_file="$WORKDIR/license.key"
(umask 077 && printf '%s' "$SOLO_LICENSE_KEY" > "$license_file")
kubectl "${KCTX[@]}" create secret generic enterprise-kgateway-license \
  -n "$CP_NAMESPACE" \
  --from-file=enterprise-kgateway-license-key="$license_file" \
  --dry-run=client -o yaml | kubectl "${KCTX[@]}" apply -f - >/dev/null
rm -f "$license_file"

values_file="$WORKDIR/enterprise-kgateway-values.yaml"
cat > "$values_file" <<EOF
licensing:
  secretName: enterprise-kgateway-license
  createSecret: false
EOF

if ! helm_out=$(helm upgrade --install enterprise-kgateway \
  oci://us-docker.pkg.dev/solo-public/enterprise-kgateway/charts/enterprise-kgateway \
  --version "$ENTERPRISE_KGATEWAY_VERSION" \
  --namespace "$CP_NAMESPACE" \
  --kube-context "$KUBECTL_CONTEXT" \
  --values "$values_file" 2>&1); then
  echo "error: helm install of enterprise-kgateway failed:" >&2
  echo "$helm_out" >&2
  exit 1
fi

if ! wait_for 60 kubectl "${KCTX[@]}" get gatewayclass enterprise-kgateway; then
  fail "GatewayClass enterprise-kgateway never appeared after installing the enterprise-kgateway control plane"
  exit "$SPIKE_FAILED"
fi

# -------------------- apply the rate limit manifest --------------------
apply_out=$(kubectl "${KCTX[@]}" apply -f "$SCRIPT_DIR/manifests/ratelimit-enterprise.yaml" 2>&1) || {
  echo "error: kubectl apply -f $SCRIPT_DIR/manifests/ratelimit-enterprise.yaml failed:" >&2
  echo "$apply_out" >&2
  exit 1
}
kubectl "${KCTX[@]}" -n spike-enterprise rollout status deploy/spike-gw-enterprise --timeout=120s >/dev/null
# The deployer-managed rate-limiter/ext-cache services take a moment to come
# up after the first Gateway using this GatewayClass is created.
kubectl "${KCTX[@]}" -n "$CP_NAMESPACE" wait deploy \
  -l 'app in (rate-limiter,ext-cache)' --for=condition=Available --timeout=120s >/dev/null 2>&1

# count_status <token> <n> <want>
# Sends n requests to /echo from the spike-app curl pod and prints how many
# returned <want>. The loop runs in the pod: one kubectl exec per request is
# too slow to exceed 5 req/s.
count_status() {
  # shellcheck disable=SC2016
  in_client spike-app sh -c '
    hits=0
    for _ in $(seq 1 "$2"); do
      status=$(curl -s -o /dev/null -w "%{http_code}" --max-time 5 -H "Authorization: Bearer $1" "$3/echo")
      [ "$status" = "$4" ] && hits=$((hits + 1))
    done
    echo "$hits"' _ "$1" "$2" "$GW_URL" "$3" 2>/dev/null || echo 0
}

# -------------------- rapid calls as sub=spam: >= 40/50 429 --------------------
spam_token=$("$JWTGEN" -sub spam -tier beta)
spam_429=$(count_status "$spam_token" 50 429)
if (( spam_429 >= 40 )); then
  pass "50 rapid calls as sub=spam: $spam_429/50 returned 429 (>= 40)"
else
  fail "50 rapid calls as sub=spam: only $spam_429/50 returned 429 (want >= 40)"
fi

# -------------------- same window, sub=rider-1: all 200 --------------------
rider_token=$("$JWTGEN" -sub rider-1 -tier beta)
rider_200=$(count_status "$rider_token" 10 200)
if (( rider_200 == 10 )); then
  pass "10 calls as sub=rider-1 in the same window: 10/10 returned 200 (spam's limit didn't affect rider-1)"
else
  fail "10 calls as sub=rider-1 in the same window: only $rider_200/10 returned 200 (want 10/10)"
fi

exit "$SPIKE_FAILED"
