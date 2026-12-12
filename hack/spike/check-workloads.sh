#!/usr/bin/env bash
# Asserts the stand-in spike workloads (spike-app/spike-rogue namespaces,
# echo/pricing/matching services, relay, curl clients) are up and reachable.
# Idempotent and read-only. Takes no arguments. Prints one PASS/FAIL line per
# assertion and exits non-zero if any assertion fails.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"

KCTX=(--context "$KUBECTL_CONTEXT")
JWTGEN="$REPO_ROOT/bin/jwtgen"

if [[ ! -x "$JWTGEN" ]]; then
  echo "error: $JWTGEN not found or not executable; run hack/spike/images.sh (or make spike-workloads) first" >&2
  exit 1
fi

# All pods in the spike namespaces are Ready (the "bad" matching pod has no
# readiness probe tied to its 503 response, so it counts as Ready too).
check_all_pods_ready() {
  local ns="$1"
  local lines
  lines=$(kubectl "${KCTX[@]}" -n "$ns" get pods --no-headers 2>/dev/null)
  [[ -n "$lines" ]] || return 1
  ! echo "$lines" | awk '{split($2,a,"/"); if (a[1] != a[2]) print $1}' | grep -q .
}

for ns in spike-app spike-rogue; do
  if wait_for 30 check_all_pods_ready "$ns"; then
    pass "all pods in namespace $ns are Ready"
  else
    fail "not all pods in namespace $ns are Ready"
  fi
done

# curl localhost:8080/echo through kgateway's HTTPRoute returns 200 with
# JSON. /echo requires a valid rider JWT once
# hack/spike/manifests/ingress-jwt.yaml is applied (hack/spike/check-02-jwt.sh
# covers the JWT enforcement itself), so this sends one too.
echo_check() {
  local token body
  token=$("$JWTGEN" -sub rider-1 -tier beta)
  body=$(curl -sf -o - -w '' http://localhost:8080/echo -H "Authorization: Bearer $token") || return 1
  echo "$body" | python3 -c 'import json,sys; json.load(sys.stdin)' >/dev/null 2>&1
}

if wait_for 30 echo_check; then
  pass "GET localhost:8080/echo with a valid token returns 200 with a JSON body"
else
  fail "GET localhost:8080/echo with a valid token did not return 200 with a JSON body"
fi

# in_client spike-app curl pricing returns the VERSION: v1 response header.
pricing_version_check() {
  in_client spike-app curl -sD - -o /dev/null http://pricing.spike-app.svc.cluster.local/ 2>/dev/null \
    | tr -d '\r' | grep -qi '^VERSION: v1$'
}

if wait_for 30 pricing_version_check; then
  pass "curl pricing from spike-app client returns VERSION: v1"
else
  fail "curl pricing from spike-app client did not return VERSION: v1"
fi

exit "$SPIKE_FAILED"
