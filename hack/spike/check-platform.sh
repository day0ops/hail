#!/usr/bin/env bash
# Asserts the spike platform (Istio ambient, kgateway, Gateway API CRDs) is up
# and healthy. Read-only: safe to re-run, makes no changes to the cluster.
# Takes no arguments. Prints one PASS/FAIL line per assertion and exits
# non-zero if any assertion fails.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"

KCTX=(--context "$KUBECTL_CONTEXT")

if kubectl "${KCTX[@]}" -n istio-system wait deploy/istiod --for=condition=Available --timeout=5s >/dev/null 2>&1; then
  pass "istiod Deployment is Available"
else
  fail "istiod Deployment is not Available"
fi

check_daemonset_ready() {
  local ns="$1" name="$2" label="$3"
  local desired ready
  desired=$(kubectl "${KCTX[@]}" -n "$ns" get ds "$name" -o jsonpath='{.status.desiredNumberScheduled}' 2>/dev/null)
  ready=$(kubectl "${KCTX[@]}" -n "$ns" get ds "$name" -o jsonpath='{.status.numberReady}' 2>/dev/null)
  if [[ -n "$desired" && "$desired" != "0" && "$desired" == "$ready" ]]; then
    pass "$label DaemonSet fully ready ($ready/$desired)"
  else
    fail "$label DaemonSet not fully ready (${ready:-0}/${desired:-0})"
  fi
}

check_daemonset_ready istio-system ztunnel ztunnel
check_daemonset_ready istio-system istio-cni-node istio-cni

if kubectl "${KCTX[@]}" -n kgateway-system wait deploy/kgateway --for=condition=Available --timeout=5s >/dev/null 2>&1; then
  pass "kgateway controller Deployment is Available"
else
  fail "kgateway controller Deployment is not Available"
fi

gwclass_accepted=$(kubectl "${KCTX[@]}" get gatewayclass kgateway -o jsonpath='{.status.conditions[?(@.type=="Accepted")].status}' 2>/dev/null)
if [[ "$gwclass_accepted" == "True" ]]; then
  pass "GatewayClass kgateway is Accepted"
else
  fail "GatewayClass kgateway is not Accepted (status=${gwclass_accepted:-<missing>})"
fi

if kubectl "${KCTX[@]}" get crd httproutes.gateway.networking.k8s.io >/dev/null 2>&1; then
  pass "CRD httproutes.gateway.networking.k8s.io present"
else
  fail "CRD httproutes.gateway.networking.k8s.io missing"
fi

if kubectl "${KCTX[@]}" get crd tcproutes.gateway.networking.k8s.io >/dev/null 2>&1; then
  pass "CRD tcproutes.gateway.networking.k8s.io present (experimental channel)"
else
  fail "CRD tcproutes.gateway.networking.k8s.io missing (experimental channel)"
fi

exit "$SPIKE_FAILED"
